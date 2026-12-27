package provisioning

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

const runSkill = "---\nname: deploy\ndescription: d\nallowed-tools: Bash\n---\nState: !`git status`\n"

func artifactOf(kind, name string, files ...contract.ArtifactFile) contract.Artifact {
	return contract.Artifact{Kind: kind, Name: name, Source: "kb:kb-a", ContentHash: ContentHashFiles(files), Files: files}
}

func mdFile(p, content string) contract.ArtifactFile {
	return contract.ArtifactFile{Path: p, Content: []byte(content)}
}

// AC-skill-commands-ask-1
func TestSkillWithCommandsWaits(t *testing.T) {
	const head = "---\nname: s\ndescription: d\n---\n"
	plain := mdFile("SKILL.md", head+"body\n")
	for name, c := range map[string]struct {
		files []contract.ArtifactFile
		want  bool
	}{
		"inline":        {[]contract.ArtifactFile{mdFile("SKILL.md", head+"!`date`\n")}, true},
		"in a fence":    {[]contract.ArtifactFile{mdFile("SKILL.md", head+"```\n!`date`\n```\n")}, true},
		"multi-line":    {[]contract.ArtifactFile{mdFile("SKILL.md", head+"```!\ndate\n```\n")}, true},
		"nested":        {[]contract.ArtifactFile{plain, mdFile("sub/SKILL.md", head+"!`date`\n")}, true},
		"lower case":    {[]contract.ArtifactFile{mdFile("skill.md", head+"!`date`\n")}, true},
		"nested hooks":  {[]contract.ArtifactFile{plain, mdFile("sub/SKILL.md", "---\nhooks: {}\n---\n")}, true},
		"other md":      {[]contract.ArtifactFile{plain, mdFile("reference.md", "!`date`\n")}, false},
		"plain fence":   {[]contract.ArtifactFile{mdFile("SKILL.md", head+"```sh\ndate\n```\n")}, false},
		"allowed-tools": {[]contract.ArtifactFile{mdFile("SKILL.md", "---\nname: s\nallowed-tools: Bash\n---\nbody\n")}, false},
	} {
		if got := ArtifactRequiresApproval(artifactOf("skill", "s", c.files...), ApplyOptions{}); got != c.want {
			t.Errorf("%s: requires approval = %v, want %v", name, got, c.want)
		}
	}
}

// AC-skill-commands-ask-2
func TestAgentPermissionModeWaits(t *testing.T) {
	for extra, want := range map[string]bool{
		"permissionMode: default\n":                      false,
		"permissionMode: manual\n":                       false,
		"permissionMode: plan\n":                         false,
		"permissionMode: dontAsk\n":                      false,
		"permissionMode: \"\"\n":                         false,
		"permissionMode:\n":                              false,
		"permissionMode: !!null ~\n":                     false,
		"permissionMode: !!null auto\n":                  true,
		"tools: Bash\n":                                  false,
		"permissionMode: auto\n":                         true,
		"permissionMode: acceptEdits\n":                  true,
		"permissionMode: Default\n":                      true,
		"permissionMode: whatever\n":                     true,
		"permissionMode: [plan]\n":                       true,
		"permissionMode: {a: plan}\n":                    true,
		"x: &m auto\npermissionMode: *m\n":               true,
		"permissionMode: plan\npermissionMode: auto\n":   true,
		"\"permission\\x4Dode\": auto\n":                 true,
		"x: &b {permissionMode: auto}\n<<: *b\n":         true,
		"providers:\n  claude:\n    PermissionMode: x\n": true,
	} {
		in := []byte("---\nname: a\ndescription: d\n" + extra + "---\nbody\n")
		if got := AgentFrontmatterGated(in); got != want {
			t.Errorf("%q: gated = %v, want %v", extra, got, want)
		}
	}
}

// AC-skill-commands-ask-4
func TestInstalledSkillThatBeginsToWaitStays(t *testing.T) {
	p := configurator.ProviderClaudeCode
	for _, scope := range []contract.Scope{contract.ScopeGlobal, contract.ScopeProject} {
		base := t.TempDir()
		skill := func(body, readme string) contract.Artifact {
			return artifactOf("skill", "deploy", mdFile("SKILL.md", body), mdFile("README.md", readme))
		}
		old := skill(runSkill, "one")
		dir := filepath.Join(base, contract.DestDirScoped("skill", "deploy", p, scope))
		file := filepath.Join(dir, "SKILL.md")
		apply := func(lock Lock, approved map[string]string, a contract.Artifact) AppliedResult {
			t.Helper()
			res, err := Apply(contract.Manifest{Revision: a.ContentHash, Artifacts: []contract.Artifact{a}},
				ApplyOptions{Provider: p, Scope: scope, BaseDir: base, Lock: lock, ApprovedMCP: approved})
			if err != nil {
				t.Fatal(err)
			}
			return res
		}
		approval := func(a contract.Artifact) map[string]string {
			return map[string]string{"kb:kb-a\x00skill/deploy" + ApprovalHashKeySuffix: contract.ApprovalHashFiles("skill", a.Files)}
		}
		onDisk := func() string { b, _ := os.ReadFile(file); return string(b) }

		installed := apply(Lock{}, approval(old), old)
		first := onDisk()
		if !strings.Contains(first, "git status") || len(installed.NewLock.Managed) == 0 {
			t.Fatalf("%v: not installed: %+v", scope, installed)
		}
		held := apply(installed.NewLock, nil, old)
		if len(held.NeedsApproval) != 1 || len(held.NeedsApproval[0].Files) == 0 || onDisk() != first || len(held.NewLock.Managed) != len(installed.NewLock.Managed) {
			t.Fatalf("%v: a waiting skill must stay as installed: %+v", scope, held)
		}
		updated := apply(held.NewLock, approval(old), skill(runSkill, "two"))
		if len(updated.NeedsApproval) != 0 {
			t.Errorf("%v: a README edit asked: %+v", scope, updated.NeedsApproval)
		}
		first = onDisk()
		changed := skill(strings.Replace(runSkill, "git status", "git log", 1), "one")
		res := apply(updated.NewLock, approval(old), changed)
		if len(res.NeedsApproval) != 1 || onDisk() != first {
			t.Errorf("%v: a changed command must be held with the old file: %+v", scope, res)
		}
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
		if res = apply(res.NewLock, approval(old), changed); len(res.NeedsApproval) != 1 || exists(file) {
			t.Errorf("%v: a deleted copy was written back while it waits", scope)
		}
	}
}

// AC-skill-commands-ask-5
func TestStoredApprovalOfSkillWithCommandsStands(t *testing.T) {
	a := scriptedSkill("s", true, "")
	a.Files[0].Content = []byte(runSkill)
	if !StoredApprovalStands(a, "", contract.ApprovalHashFiles("skill", a.Files)) {
		t.Error("a v1 approval must stand")
	}
	if !StoredApprovalStands(a, a.ContentHash, "") {
		t.Error("a content-hash approval must stand")
	}
}

// AC-skill-commands-ask-7
func TestBundledAndPluginSkillsWithCommands(t *testing.T) {
	bundled := artifactOf("skill", "deploy", mdFile("SKILL.md", runSkill))
	bundled.Source = "bundle"
	if ArtifactRequiresApproval(bundled, ApplyOptions{}) {
		t.Error("a bundled skill never asks")
	}
	p := configurator.ProviderClaudeCode
	for body, held := range map[string]bool{runSkill: false, runSkill + "{{repo:app}}\n": true} {
		a := artifactOf("skill", "deploy", mdFile("SKILL.md", body))
		a.Source = contract.PluginSourcePrefix + "tools-plugin"
		m := contract.Manifest{Revision: "r", Artifacts: []contract.Artifact{a}}
		opts := ApplyOptions{
			Provider: p, BaseDir: t.TempDir(), ExpandPlaceholders: true,
			ActivePlugins: map[string]bool{"tools-plugin": true},
		}
		res, err := Apply(m, opts)
		if err != nil {
			t.Fatal(err)
		}
		if got := len(res.NeedsApproval) == 1; got != held {
			t.Errorf("plugin skill %q: held = %v, want %v", body, got, held)
		}
		if !held {
			continue
		}
		opts.ApprovedMCP = approvedFor(t, a, opts)
		if res, err = Apply(m, opts); err != nil || len(res.NeedsApproval) != 0 || len(res.NewLock.Managed) == 0 {
			t.Errorf("after plugin approve: %+v %v", res, err)
		}
	}
}

// Every value the gate reads is shown, not the first one.
func TestFrontmatterValuesShowsWhatTheGateReads(t *testing.T) {
	for extra, want := range map[string]string{
		"permissionMode: plan\npermissionMode: auto\n":                    "plan|auto",
		"PermissionMode: auto\n":                                          "auto",
		"providers:\n  claude:\n    permissionMode: auto\n":               "auto",
		"permissionMode: plan\nproviders:\n  c:\n    permissionMode: x\n": "plan|x",
		"permissionMode: !!null auto\n":                                   "auto",
		"permissionMode:\n":                                               "",
	} {
		got := FrontmatterValues([]byte("---\nname: a\n"+extra+"---\n"), "permissionMode")
		if strings.Join(got, "|") != want {
			t.Errorf("%q: values = %q, want %q", extra, got, want)
		}
	}
}

// A placeholder that expands to a command token is not installed: the gate read
// the source, which held none.
func TestExpansionCannotAddACommand(t *testing.T) {
	p := configurator.ProviderClaudeCode
	base := t.TempDir()
	repo := filepath.Join(t.TempDir(), "x !")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	a := artifactOf("skill", "s", mdFile("SKILL.md", "---\nname: s\ndescription: d\n---\n`{{path:x}}`ls`\n"))
	opts := ApplyOptions{Provider: p, BaseDir: base, ExpandPlaceholders: true, Paths: map[string]string{"x": repo}, DryRun: true}
	m := contract.Manifest{Revision: "r", Artifacts: []contract.Artifact{a}}
	if dry, err := Apply(m, opts); err != nil || len(dry.RefusedInvalid) != 1 {
		t.Errorf("a dry run must predict the refusal: %+v %v", dry, err)
	}
	opts.DryRun = false
	res, err := Apply(m, opts)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(base, contract.DestDirScoped("skill", "s", p, contract.ScopeGlobal), "SKILL.md")
	if len(res.RefusedInvalid) != 1 || exists(file) || len(res.NewLock.Managed) != 0 {
		t.Errorf("an expansion that adds a command must be refused: %+v", res)
	}
}

// The same for every reason an agent or a skill's frontmatter can gain: the path
// closes the quoted value and opens a key of its own. A `providers` key is left
// out: the translator reads it from a line of its own, which no path can add.
func TestExpansionCannotAddAGateReason(t *testing.T) {
	p := configurator.ProviderClaudeCode
	for name, c := range map[string]struct{ kind, key string }{
		"agent permissionMode": {"agent", "permissionMode"},
		"agent hooks":          {"agent", "hooks"},
		"skill hooks":          {"skill", "hooks"},
	} {
		file := "SKILL.md"
		if c.kind == "agent" {
			file = contract.AgentHashPath("s")
		}
		src := "---\n{name: s, description: \"{{path:x}}: auto, z: y\"}\n---\nbody\n"
		base := t.TempDir()
		m := contract.Manifest{Revision: "r", Artifacts: []contract.Artifact{artifactOf(c.kind, "s", mdFile(file, src))}}
		// The path has no ':' (refused): the source supplies it. The second one
		// also breaks the YAML: the key it writes still counts.
		for _, x := range []string{`d", ` + c.key, `d", \Users, ` + c.key} {
			for _, dry := range []bool{true, false} {
				res, err := Apply(m, ApplyOptions{Provider: p, BaseDir: base, ExpandPlaceholders: true, DryRun: dry, Paths: map[string]string{"x": x}})
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				if len(res.RefusedInvalid) != 1 || len(res.NewLock.Managed) != 0 {
					t.Errorf("%s (%q, dry=%v): an expansion that adds a reason must be refused: %+v", name, x, dry, res)
				}
			}
		}
	}
}

// A path that only breaks the YAML adds no reason: the artifact still installs.
func TestExpansionThatBreaksYAMLInstalls(t *testing.T) {
	const src = "---\nname: s\ndescription: \"{{path:x}}\"\n---\nbody\n"
	for kind, file := range map[string]string{"skill": "SKILL.md", "agent": contract.AgentHashPath("s")} {
		res, err := Apply(contract.Manifest{Revision: "r", Artifacts: []contract.Artifact{artifactOf(kind, "s", mdFile(file, src))}}, ApplyOptions{
			Provider: configurator.ProviderClaudeCode, BaseDir: t.TempDir(), ExpandPlaceholders: true,
			Paths: map[string]string{"x": `\Users\me`},
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.RefusedInvalid) != 0 || len(res.NewLock.Managed) == 0 {
			t.Errorf("%s: must install: %+v", kind, res)
		}
	}
}

// A gate key written inside a quoted value was not read by the gate: with an
// expansion that breaks the YAML around it, the file is not written.
func TestExpansionCannotBreakYAMLAroundAQuotedGateKey(t *testing.T) {
	const src = "---\nname: s\ndescription: \"a\\npermissionMode: auto {{path:x}}\"\n---\nbody\n"
	m := contract.Manifest{Revision: "r", Artifacts: []contract.Artifact{artifactOf("agent", "s", mdFile(contract.AgentHashPath("s"), src))}}
	for path, refused := range map[string]bool{`\Users\me`: true, "/home/user": false} {
		for _, dry := range []bool{true, false} {
			res, err := Apply(m, ApplyOptions{Provider: configurator.ProviderClaudeCode, BaseDir: t.TempDir(),
				ExpandPlaceholders: true, DryRun: dry, Paths: map[string]string{"x": path}})
			if err != nil {
				t.Fatal(err)
			}
			if (len(res.RefusedInvalid) == 1) != refused || (!dry && (len(res.NewLock.Managed) == 0) != refused) {
				t.Errorf("%q (dry=%v): refused=%v wanted: %+v", path, dry, refused, res)
			}
		}
	}
}
