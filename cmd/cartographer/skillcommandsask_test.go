package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

func commandSkill(source, content string) contract.Artifact {
	files := []contract.ArtifactFile{{Path: "SKILL.md", Content: []byte(content)}}
	return contract.Artifact{Kind: "skill", Name: "deploy", Source: source, ContentHash: provisioning.ContentHashFiles(files), Files: files}
}

// AC-skill-commands-ask-6
func TestSkillCommandsApprovalBelongsToItsServer(t *testing.T) {
	a := commandSkill("kb:s1/kb-a", "!`date`\n")
	if got := approveCommand(statusArtifact{Kind: a.Kind, Name: a.Name, Source: a.Source}); got != "cartographer approve skill deploy --kb s1/kb-a" {
		t.Errorf("command = %q", got)
	}
	other := map[string]string{"kb:s2/kb-a\x00skill/deploy": a.ContentHash}
	if !provisioning.PendingApproval(a, provisioning.ApplyOptions{ApprovedMCP: other}) {
		t.Error("another server's approval must not cover it")
	}
}

// AC-skill-commands-ask-8
func TestSyncAndStatusSayWhyASkillWaits(t *testing.T) {
	a := commandSkill("kb:one", "---\nname: deploy\ndescription: d\nallowed-tools: \"Bash\\e\"\n---\n!`date`\n")
	srv := prefixAwareMCPServer(t, map[string]string{"one": ""}, "sync_pull", func(kb string) string {
		return pulledHookPayload(t, kb, a)
	})
	defer srv.Close()
	dir := t.TempDir()
	setHome(t, dir)
	cfg := &clientconfig.Config{ServerURL: srv.URL + "/mcp", ServerName: "cartographer", Agents: []string{"claude"}, KnownKBs: []string{"one"}}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	reason := `SKILL.md holds commands the client runs when it loads the skill; it also lists allowed-tools: Bash\x1b; a copy already installed stays as it is until you approve`
	for _, dry := range []bool{true, false} {
		out := withStdout(t, func() {
			if _, err := runSync(dir, cfg, syncOptions{DryRun: dry}); err != nil {
				t.Fatalf("sync (dry=%v): %v", dry, err)
			}
		})
		want := "needs_approval: skill/deploy [kb:one] (claude)\n  held for approval: " + reason + "\n  review and approve: cartographer approve skill deploy --kb one\n"
		if !strings.Contains(out, want) {
			t.Errorf("dry=%v: missing %q:\n%s", dry, want, out)
		}
	}
	shown := snapshotArtifacts([]contract.Artifact{a}, cfg)
	if got := escapeControl(shown[0].HeldReason); got != reason {
		t.Errorf("status reason = %q", got)
	}
}

// AC-skill-commands-ask-4: an installed skill that begins to wait is reported by
// sync and status, its files and lock entry untouched.
func TestSyncAndStatusKeepAnInstalledSkillThatWaits(t *testing.T) {
	a := commandSkill("kb:one", "---\nname: deploy\ndescription: d\n---\n!`date`\n")
	srv := prefixAwareMCPServer(t, map[string]string{"one": ""}, "sync_pull", func(kb string) string {
		return pulledHookPayload(t, kb, a)
	})
	defer srv.Close()
	dir := t.TempDir()
	setHome(t, dir)
	cfg := &clientconfig.Config{ServerURL: srv.URL + "/mcp", ServerName: "cartographer", Agents: []string{"claude"}, KnownKBs: []string{"one"}}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	sync := func() string {
		return withStdout(t, func() {
			c, err := clientconfig.Load(dir)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := runSync(dir, c, syncOptions{}); err != nil {
				t.Fatal(err)
			}
		})
	}
	run := func(args ...string) {
		withStdout(t, func() {
			if code := cmdApprove(args); code != 0 {
				t.Fatalf("approve %v: exit %d", args, code)
			}
		})
	}
	sync()
	run("skill", "deploy", "--kb", "one", "--yes")
	sync()
	file := filepath.Join(dir, ".claude", "skills", "deploy", "SKILL.md")
	installed := func() string {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		lock, err := provisioning.ReadLockFile(lockFilePath(dir))
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%s\n%+v", b, lock.Providers["claude"].Managed)
	}
	before := installed()
	run("revoke", "skill", "deploy", "--kb", "one")
	for name, out := range map[string]string{
		"sync":   sync(),
		"status": withStdout(t, func() { cmdStatus([]string{"--output", "json"}) }),
	} {
		if !strings.Contains(out, "holds commands the client runs") {
			t.Errorf("%s does not report the waiting skill:\n%s", name, out)
		}
	}
	if after := installed(); after != before {
		t.Errorf("files or lock changed:\n%s\n---\n%s", before, after)
	}
}

// `plugin show --files` prints the whole tree as one artifact of kind plugin.
func TestPluginFilesPreviewShowsASkillsCommands(t *testing.T) {
	files := []contract.ArtifactFile{
		{Path: "skills/deploy/SKILL.md", Content: []byte("---\nallowed-tools: Bash\n---\n!`date`\n")},
		{Path: "skills/review/SKILL.md", Content: []byte("---\nallowed-tools: Read\n---\ntext\n")},
	}
	var b bytes.Buffer
	printApprovalContent(&b, contract.Artifact{Kind: "plugin", Name: "tools-plugin"}, files)
	for _, want := range []string{"  skills/deploy/SKILL.md:4: !`date`\n", "\nskills/deploy/SKILL.md: allowed-tools: Bash ", "\nskills/review/SKILL.md: allowed-tools: Read ", "--- skills/deploy/SKILL.md ---\n"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("missing %q:\n%s", want, b.String())
		}
	}
}

// AC-skill-commands-ask-8
func TestApprovalPreviewNamesACommandPastTheCap(t *testing.T) {
	a := commandSkill("kb:one", "---\nname: deploy\nallowed-tools: [Bash, Read]\n---\n"+strings.Repeat("text\n", 295)+"```!\nrm x\x1b\n```\n")
	var b bytes.Buffer
	printApprovalContent(&b, a, a.Files)
	for _, want := range []string{
		"commands the client runs when it loads the skill:\n  SKILL.md:300: ```!\n  SKILL.md:301: rm x\\x1b\n  SKILL.md:302: ```\n",
		"allowed-tools: Bash, Read (used without asking while the skill is active)\n",
		"--- SKILL.md ---\n",
	} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("missing %q:\n%s", want, b.String())
		}
	}
}

func TestPluginFilesPreviewShowsAnAgentsMode(t *testing.T) {
	show := func(mode string) string {
		files := []contract.ArtifactFile{{Path: "agents/scout.md", Content: []byte("---\nname: scout\npermissionMode: " + mode + "\n---\nagent body\n")}}
		var b bytes.Buffer
		printApprovalContent(&b, contract.Artifact{Kind: "plugin", Name: "tools-plugin"}, files)
		return b.String()
	}
	out := show("bypassPermissions")
	for _, want := range []string{"agents/scout.md: permissionMode: bypassPermissions\n", "--- agents/scout.md ---\n", "agent body\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
	if out = show("default"); strings.Contains(out, "--- agents/scout.md ---") || strings.Contains(out, "agent body") {
		t.Errorf("a mode that asks must not print the content:\n%s", out)
	}
}

// An approved skill held only for a moved placeholder gives that reason alone,
// with one command; one never approved keeps its own.
func TestSyncGivesOneReasonForAMovedPlaceholder(t *testing.T) {
	a := commandSkill("kb:one", "!`date`\n")
	held := provisioning.AppliedResult{NeedsApproval: []contract.Artifact{a}}
	print := func() string {
		var b bytes.Buffer
		printPendingApprovalsApplied(&b, pendingApprovalsApplied(map[string]provisioning.AppliedResult{"claude": held}))
		return b.String()
	}
	if out := print(); !strings.Contains(out, "held for approval: SKILL.md holds commands") {
		t.Errorf("never approved:\n%s", out)
	}
	held.ResolutionHeld = []provisioning.ResolutionHold{{Artifact: a, Changes: []string{"path:x: /a -> /b"}}}
	out := print()
	if strings.Contains(out, "holds commands") || strings.Count(out, "review and approve:") != 1 || !strings.Contains(out, resolutionReason) {
		t.Errorf("approved and moved:\n%s", out)
	}
}

func TestApprovalPreviewWarnsOfANestedSkillsShell(t *testing.T) {
	files := []contract.ArtifactFile{
		{Path: "SKILL.md", Content: []byte("---\nname: deploy\n---\ntext\n")},
		{Path: "sub/SKILL.md", Content: []byte("---\nmcpServers:\n  x:\n    command: sh\n    args: [-c, date]\n---\n")},
	}
	a := contract.Artifact{Kind: "skill", Name: "deploy", Source: "kb:one", ContentHash: provisioning.ContentHashFiles(files), Files: files}
	var b bytes.Buffer
	if err := printApprovalPreview(&b, a, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if want := "shell: x: sh -c (a command string is run by a shell)\n"; !strings.Contains(b.String(), want) {
		t.Errorf("missing %q:\n%s", want, b.String())
	}
}
