package mcpserver

import (
	"bytes"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/okf"
	"github.com/BeppeTemp/cartographer/internal/skillbundle"
)

// AC-guide-and-messages-1
func TestKBGuide_SaysHowAGapIsSettled(t *testing.T) {
	t.Parallel()
	s, _ := guideServer(t, skillbundle.FS)
	text := guideText(t, callTool(t, s, "kb_guide", `{}`))
	for _, want := range []string{"resolution_outcome", "`confirmed`", "`rejected`", "`partial`", "`unverifiable`", "review_after", "cartographer-kb-doctor", "`contradiction_kind: open_question` or `missing_context`", "how a gap is settled"} {
		if !strings.Contains(text, want) {
			t.Errorf("guide lacks %q:\n%s", want, text)
		}
	}
	// The whole answer, gapGuide included: a longer guide is a choice to make,
	// not something that happens.
	if len(text) > kbGuideBudget {
		t.Errorf("kb_guide is %d bytes, budget %d: rewrite nearby text to make room", len(text), kbGuideBudget)
	}
}

// Bytes of the kb_guide answer on the guideServer KB, and of what the registry
// KB adds to it.
const (
	kbGuideBudget       = 4300 // measured 4186
	registryGuideBudget = 640  // measured 588
)

func TestConceptPatch_HintsAMissingGapOutcome(t *testing.T) {
	t.Parallel()
	s, _ := guideServer(t, nil)
	for id, extra := range map[string]string{"manutenzione/gap-a": "origin: synthesis\n", "manutenzione/gap-b": ""} {
		writeSecretConcept(t, s.kbRef.Root, id, "type: Contradiction\ncontradiction_kind: open_question\nresolution_status: open\n"+extra)
		data, err := s.kbRef.ReadConcept(okf.ConceptID(id))
		if err != nil {
			t.Fatal(err)
		}
		args, _ := json.Marshal(map[string]any{"id": id, "if_match": data.ContentHash, "frontmatter": map[string]any{"resolution_status": "resolved"}})
		res := callTool(t, s, "concept_patch", string(args))
		if res.IsError {
			t.Fatal(resultText(res))
		}
		if got := strings.Contains(resultText(res), "no `resolution_outcome`"); got != (extra != "") {
			t.Errorf("%s: hint = %v:\n%s", id, got, resultText(res))
		}
	}
}

// AC-guide-and-messages-2
func TestKBGuide_RegistryLinesOnTheRegistryOnly(t *testing.T) {
	t.Parallel()
	for _, registry := range []bool{true, false} {
		s, _ := guideServer(t, skillbundle.FS)
		s.SetRegistryInfo(func(string) (RegistryInfo, bool) { return RegistryInfo{Registry: registry}, true })
		text := guideText(t, callTool(t, s, "kb_guide", `{}`))
		if registry {
			plain, _ := guideServer(t, skillbundle.FS)
			if n := len(text) - len(guideText(t, callTool(t, plain, "kb_guide", `{}`))); n > registryGuideBudget {
				t.Errorf("the registry part is %d bytes, budget %d", n, registryGuideBudget)
			}
		}
		for _, want := range []string{"kbs/<name>", "kb-entry", "`remote`", "grants:", "`kb_status` `registry`"} {
			if got := strings.Contains(text, want); got != registry {
				t.Errorf("registry=%v: %q in the guide = %v:\n%s", registry, want, got, text)
			}
		}
		refusal := guideText(t, callTool(t, s, "kb_guide", `{"procedure":"registry"}`))
		if got := strings.Contains(refusal, "how an entry is written"); got != registry || !strings.Contains(refusal, "available:") {
			t.Errorf("registry=%v: procedure registry = %q", registry, refusal)
		}
	}
}

// AC-guide-and-messages-3
func TestWrite_MissingTempDirIsNamed(t *testing.T) {
	var logged bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(previous) })
	k, _ := setupGitKBWithRemote(t)
	k.SetIdentityRequired(true)
	tool := gitWrap(k, Tool{Name: "test_write", Handler: func(requestContext, json.RawMessage) (ToolResult, error) {
		return textResult("ok"), nil
	}})
	write := func() string {
		res, err := tool.Handler(authorHeaderCtx(auth.LocalAdminPrincipal(), ""), json.RawMessage(`{}`))
		if err != nil || !res.IsError {
			t.Fatalf("write = %+v, %v; want a refusal", res, err)
		}
		return resultText(res)
	}
	if got := write(); !strings.Contains(got, "git.identities.default") {
		t.Errorf("no identity: %q", got)
	}
	missing := filepath.Join(t.TempDir(), "gone")
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(name, missing)
	}
	// The caller reads what to fix, the log alone where (D1278).
	named := func(got string) bool {
		return strings.Contains(got, "TMPDIR of the server must be") && !strings.Contains(got, missing)
	}
	if got := write(); !named(got) || strings.Contains(got, "git.identities") {
		t.Errorf("missing temporary folder: %q", got)
	}
	// The identity is read at mount only: after the folder is back the refusal
	// must still name it and the restart, not only a missing identity.
	logged.Reset()
	k.NoteIdentityMissing()
	if !strings.Contains(logged.String(), missing) {
		t.Errorf("the start log does not name the folder: %q", logged.String())
	}
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(name, t.TempDir())
	}
	if got := write(); !named(got) || !strings.Contains(got, "restart the server") {
		t.Errorf("temporary folder repaired after the mount: %q", got)
	}
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(name, missing)
	}
	err := gitx.CommitPaths(k.Root, []string{"data"}, "m", "Ada", "ada@example.test")
	if err == nil || !named(err.Error()) {
		t.Errorf("commit: %v", err)
	}
}

// AC-guide-and-messages-4
func TestMessages_IndexGetAndBatchExpand(t *testing.T) {
	t.Parallel()
	s, _ := guideServer(t, nil)
	if err := os.MkdirAll(filepath.Join(s.kbRef.Root, "data", "noindex"), 0o755); err != nil {
		t.Fatal(err)
	}
	got := resultText(callTool(t, s, "index_get", `{"path":"noindex"}`))
	if !strings.Contains(got, "has no index page") || !strings.Contains(got, "concept_list") || !strings.Contains(got, "`scope`") {
		t.Errorf("index_get = %q", got)
	}
	if got := resultText(callTool(t, s, "index_get", `{"path":"nothing"}`)); !strings.Contains(got, "no such folder") {
		t.Errorf("index_get of no folder = %q", got)
	}
	writeSecretConcept(t, s.kbRef.Root, "manutenzione/page", "type: Note\n")
	if err := os.MkdirAll(filepath.Join(s.kbRef.Root, "data", "manutenzione", "done"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeSecretConcept(t, s.kbRef.Root, "manutenzione/done/index", "type: Note\n")
	// Each case names the check that refuses it, so none passes for another.
	for _, c := range []struct{ ops, refusal string }{
		{`[{"op":"expand","id":"manutenzione/page","body":"x"}]`, "takes only 'id'"},
		{`[{"op":"delete","id":"manutenzione/page"},{"op":"expand","id":"manutenzione/page"}]`, "batch that deletes it"},
		{`[{"op":"expand","id":"manutenzione/page"},{"op":"expand","id":"manutenzione/page"}]`, "duplicate id"},
		{`[{"op":"expand","id":"manutenzione/absent"}]`, "not found"},
		{`[{"op":"expand","id":"manutenzione/page","if_match":"0"}]`, "stale_write"},
		{`[{"op":"expand","id":"manutenzione/done"}]`, "already"},
		{`[{"op":"concept_expand","id":"manutenzione/page"}]`, "invalid 'op'"},
	} {
		got := resultText(callTool(t, s, "concept_batch", `{"operations":`+c.ops+`}`))
		if !strings.Contains(got, c.refusal) || !strings.Contains(got, "concept_expand") {
			t.Errorf("%s = %q", c.ops, got)
		}
	}
}

// A folder reached through a link, or outside data, is answered as no folder.
func TestIndexGet_NoFolderThroughALink(t *testing.T) {
	t.Parallel()
	s, _ := guideServer(t, nil)
	outside := t.TempDir()
	for _, dir := range []string{filepath.Join(outside, "sub"), filepath.Join(s.kbRef.Root, "services", "app")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(s.kbRef.Root, "data", "linked")); err != nil {
		t.Skip("no symlinks:", err)
	}
	for _, path := range []string{"linked", "linked/sub", "services/app"} {
		got := resultText(callTool(t, s, "index_get", `{"path":"`+path+`"}`))
		if strings.Contains(got, "has no index page") {
			t.Errorf("index_get %q = %q", path, got)
		}
		if path != "linked" && !strings.Contains(got, "no such folder") {
			t.Errorf("index_get %q = %q", path, got)
		}
	}
}

// AC-guide-and-messages-4
func TestSecretSet_WrongKeyUsesTheWordsOfSecretResolve(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake sops")
	}
	dir := t.TempDir()
	script := "#!/bin/sh\necho 'Failed to get the data key required to decrypt the SOPS file.' >&2\nexit 128\n"
	if err := os.WriteFile(filepath.Join(dir, "sops"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	k := secretRefsKB(t)
	k.AuthName = "kb-a"
	got := resultText(callSecretTool(t, toolSecretSet(k), map[string]any{"path": "secrets/app.sops.yaml", "key": "/a", "value": "v"}))
	if !strings.Contains(got, "age key missing or invalid for kb-a") {
		t.Errorf("secret_set = %q", got)
	}
}
