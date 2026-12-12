package provisioning

import (
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

func TestApprovalHashKeySuffixMatchesClientConfig(t *testing.T) {
	if ApprovalHashKeySuffix != clientconfig.ApprovalHashKeySuffix {
		t.Fatal("the approval hash key suffix of provisioning and clientconfig differ")
	}
}

const stSkillMD = "---\nname: demo\ndescription: Use when testing.\n---\nBody\n"

func stSkill(body, readme, script string) contract.Artifact {
	files := []contract.ArtifactFile{
		{Path: "SKILL.md", Content: []byte(strings.Replace(stSkillMD, "Body", body, 1))},
		{Path: "README.md", Content: []byte(readme)},
		{Path: "run.sh", Content: []byte(script), Executable: true},
	}
	a := contract.Artifact{Kind: "skill", Name: "demo", Source: "kb:kb-a", Files: files}
	a.ContentHash = contract.HashArtifactFiles(files)
	a.ApprovalHash = contract.ApprovalHashFiles("skill", files)
	return a
}

func stApproved(a contract.Artifact, content, approval string) ApplyOptions {
	key := a.Source + "\x00" + ApprovalName(a)
	m := map[string]string{}
	if content != "" {
		m[key] = content
	}
	if approval != "" {
		m[key+ApprovalHashKeySuffix] = approval
	}
	return ApplyOptions{ApprovedMCP: m}
}

// AC-approval-scope-10
func TestApprovalStands_BodyAndReadmeEditsStand_ScriptAndFrontmatterDoNot(t *testing.T) {
	base := stSkill("Body", "readme", "echo a\n")
	opts := stApproved(base, base.ContentHash, base.ApprovalHash)
	if !artifactAuthorized(base, opts) {
		t.Fatal("the approved artifact is not authorized")
	}
	for name, a := range map[string]contract.Artifact{
		"body":   stSkill("Other body", "readme", "echo a\n"),
		"readme": stSkill("Body", "other readme", "echo a\n"),
	} {
		if a.ContentHash == base.ContentHash {
			t.Fatalf("%s: fixture did not change the content hash", name)
		}
		if !artifactAuthorized(a, opts) || PendingApproval(a, opts) {
			t.Errorf("%s edit asks again", name)
		}
	}
	script := stSkill("Body", "readme", "echo b\n")
	if artifactAuthorized(script, opts) || !PendingApproval(script, opts) {
		t.Error("a script edit stands under the old approval")
	}
	fm := stSkill("Body", "readme", "echo a\n")
	fm.Files[0].Content = []byte(strings.Replace(stSkillMD, "Use when testing.", "Use when changed.", 1))
	fm.ContentHash = contract.HashArtifactFiles(fm.Files)
	if artifactAuthorized(fm, opts) {
		t.Error("a frontmatter edit stands under the old approval")
	}
}

// AC-approval-scope-11
func TestApprovalStands_ContentHashOnlyApproval(t *testing.T) {
	base := stSkill("Body", "readme", "echo a\n")
	opts := stApproved(base, base.ContentHash, "")
	if !ApprovalStands(base, opts) {
		t.Fatal("an unchanged artifact does not stand on its content hash")
	}
	noServerHash := base
	noServerHash.ApprovalHash = ""
	noServerHash.Files = nil
	if !ApprovalStands(noServerHash, opts) {
		t.Fatal("an unchanged artifact does not stand without an approval hash from the server")
	}
	edited := stSkill("Other body", "readme", "echo a\n")
	if ApprovalStands(edited, opts) {
		t.Fatal("a changed content hash stands with no stored approval hash")
	}
}

func TestApprovalStands_Matrix(t *testing.T) {
	base := stSkill("Body", "readme", "echo a\n")
	body := stSkill("Other body", "readme", "echo a\n")
	script := stSkill("Body", "readme", "echo b\n")
	// (a) content equal, approval hash empty
	if !ApprovalStands(base, stApproved(base, base.ContentHash, "")) {
		t.Error("a: content equal must stand")
	}
	// (b) content differs, approval hash stands
	if !ApprovalStands(body, stApproved(base, base.ContentHash, base.ApprovalHash)) {
		t.Error("b: approval hash must stand")
	}
	// (c) both differ
	if ApprovalStands(script, stApproved(base, base.ContentHash, base.ApprovalHash)) {
		t.Error("c: both differ must be pending")
	}
	// (d) no files and no server hash, content differs
	bare := body
	bare.Files, bare.ApprovalHash = nil, ""
	if ApprovalStands(bare, stApproved(base, base.ContentHash, base.ApprovalHash)) {
		t.Error("d: nothing to compare must be pending")
	}
	// the server-sent hash is never trusted over the files
	forged := script
	forged.ApprovalHash = base.ApprovalHash
	if ApprovalStands(forged, stApproved(base, "", base.ApprovalHash)) {
		t.Error("a forged server hash stands")
	}
	// without files an equal server hash is a value nobody recomputed: it never stands
	noFiles := body
	noFiles.Files = nil
	if ApprovalStands(noFiles, stApproved(base, "", base.ApprovalHash)) {
		t.Error("a server hash without files stands")
	}
}

func TestApprovalStands_EmptyContentHashNeverStandsOnContentHash(t *testing.T) {
	a := stSkill("Body", "readme", "echo a\n")
	a.ContentHash, a.Files, a.ApprovalHash = "", nil, ""
	opts := stApproved(a, "", "")
	if ApprovalStands(a, opts) {
		t.Error("an empty content hash with no stored value stands")
	}
	// an empty stored hash does not equal an empty artifact hash either
	opts.ApprovedMCP[a.Source+"\x00"+ApprovalName(a)] = ""
	if ApprovalStands(a, opts) {
		t.Error("two empty content hashes stand")
	}
}

// AC-approval-scope-13
func TestApprovalStands_MalformedStoredHashAuthorizesNothing(t *testing.T) {
	base := stSkill("Body", "readme", "echo a\n")
	body := stSkill("Other body", "readme", "echo a\n")
	good := base.ApprovalHash
	hex := strings.TrimPrefix(good, "v1:")
	for name, stored := range map[string]string{
		"empty":        "",
		"short":        "v1:abcd",
		"upper":        "v1:" + strings.ToUpper(hex),
		"non-hex":      "v1:" + strings.Repeat("z", 64),
		"other scheme": "v9:" + hex,
		"no scheme":    hex,
	} {
		if ApprovalStands(body, stApproved(base, "", stored)) {
			t.Errorf("%s stored value stands", name)
		}
		// with the content hash equal it still falls back to it
		if !ApprovalStands(base, stApproved(base, base.ContentHash, stored)) {
			t.Errorf("%s stored value breaks the content hash fall-back", name)
		}
	}
	// an approval of one kind and name never stands for another
	hook := base
	hook.Kind = "hook"
	opts := stApproved(base, base.ContentHash, base.ApprovalHash)
	if ApprovalStands(hook, opts) {
		t.Error("an approval of skill/demo stands for hook/demo")
	}
}

func TestApprovalStands_BodyEditAddingPlaceholderStaysHeld(t *testing.T) {
	p, base := configurator.ProviderClaudeCode, t.TempDir()
	a := stSkill("Body", "readme", "echo a\n")
	o1 := bindingOpts(p, base, Lock{}, map[string]string{"tools": "/p1"})
	o1.ApprovedMCP = approvedFor(t, a, o1)
	o1.ApprovedMCP[a.Source+"\x00"+ApprovalName(a)+ApprovalHashKeySuffix] = a.ApprovalHash
	delete(o1.ApprovedMCP, a.Source+"\x00"+ApprovalName(a)) // the stored approval is the approval hash alone
	if res := applyWith(t, a, o1); len(res.NeedsApproval) != 0 {
		t.Fatalf("approved skill is pending: %+v", res.NeedsApproval)
	}
	edited := stSkill("Body see {{path:tools}}/x", "readme", "echo a\n")
	res := applyWith(t, edited, o1)
	if len(res.NeedsApproval) != 1 || len(res.ResolutionHeld) != 1 {
		t.Fatalf("a body edit that adds a placeholder must be held: needs=%+v held=%+v", res.NeedsApproval, res.ResolutionHeld)
	}
}
