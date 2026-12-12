package mcpserver

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/audit"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/lint"
	"github.com/BeppeTemp/cartographer/internal/okf"
	"github.com/BeppeTemp/cartographer/internal/personaldata"
)

const (
	wgEmail = "jane.doe@acme-sample.it"
	wgSeed  = "---\ntype: Note\ntitle: C\n---\n# C\n\nline\n"
)

// AC-pii-net-3: a concept_write, a concept_patch and a concept_batch op that
// introduce an address succeed, and the result's findings hold one
// personal_data finding that names the kind and the body, not the address.
func TestWriteGate_PersonalDataIsReportedNotRefused(t *testing.T) {
	t.Parallel()
	k := gateKB(t)
	s := gateSeed(t, k, map[string]string{"ops/clean": wgSeed})
	head := gitOut(t, k, "rev-parse", "HEAD")

	check := func(name, text string, isErr bool) {
		t.Helper()
		if isErr {
			t.Fatalf("%s refused: %s", name, text)
		}
		if n := strings.Count(text, `"check":"personal_data"`); n != 1 {
			t.Fatalf("%s: %d personal_data findings, want 1: %s", name, n, text)
		}
		if !strings.Contains(text, "personal data: Email in body") {
			t.Fatalf("%s: finding does not name kind and body: %s", name, text)
		}
		if strings.Contains(text, wgEmail) || strings.Contains(text, "jane.doe") {
			t.Fatalf("%s: result echoes the address: %s", name, text)
		}
	}

	args, _ := json.Marshal(map[string]any{"id": "ops/w", "frontmatter": map[string]string{"type": "Note", "title": "W"}, "body": "# W\n\nSee [C](clean.md). Mail " + wgEmail + "\n", "index_entry": true})
	text, isErr := callJSON(t, s, adminCtx, "concept_write", string(args))
	check("concept_write", text, isErr)

	cd, _ := k.ReadConcept("ops/clean")
	pargs, _ := json.Marshal(map[string]string{"id": "ops/clean", "old_string": "line", "new_string": "line " + wgEmail, "if_match": cd.ContentHash})
	text, isErr = callJSON(t, s, adminCtx, "concept_patch", string(pargs))
	check("concept_patch", text, isErr)

	text, isErr = callJSON(t, s, adminCtx, "concept_batch", gateBatch(gateWrite("ops/b", "B", "# B\n\nSee [C](clean.md). Mail "+wgEmail+"\n", true, "")))
	check("concept_batch", text, isErr)

	if gitOut(t, k, "rev-parse", "HEAD") == head {
		t.Fatal("no commit was made")
	}
	for _, id := range []string{"ops/w", "ops/b"} {
		if _, err := k.ReadConcept(okf.ConceptID(id)); err != nil {
			t.Errorf("%s not written: %v", id, err)
		}
	}
}

const (
	wgIBAN  = "IT60X0542811101000000123456"
	wgMail2 = "john.roe@acme-sample.it"
)

// pdKB is a git KB whose settings.yaml sets the personal_data mode, committed
// by the seed.
func pdKB(t *testing.T, mode string, files map[string]string) (*kb.KB, *Server) {
	t.Helper()
	k := gateKB(t)
	if mode != "" {
		if err := os.WriteFile(filepath.Join(k.Root, "settings.yaml"), []byte("personal_data: "+mode+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return k, gateSeed(t, k, files)
}

func pdWrite(t *testing.T, s *Server, id, body string) (string, bool) {
	t.Helper()
	args, _ := json.Marshal(map[string]any{"id": id, "frontmatter": map[string]string{"type": "Note", "title": "W"}, "body": body, "index_entry": true})
	return callJSON(t, s, adminCtx, "concept_write", string(args))
}

// AC-pii-net-6: in block mode a concept_write and a concept_batch that
// introduce a valid IBAN are refused, nothing is committed, the refusal does
// not hold the IBAN; a batch that also removes it in the same call passes.
func TestWriteGate_PersonalDataBlock(t *testing.T) {
	t.Parallel()
	k, s := pdKB(t, "block", map[string]string{"ops/clean": wgSeed})
	head := gitOut(t, k, "rev-parse", "HEAD")
	body := "# W\n\nSee [C](clean.md). Account " + wgIBAN + "\n"

	text, isErr := pdWrite(t, s, "ops/w", body)
	refusedCleanly(t, k, head, text, isErr, "personal_data")
	text2, isErr2 := callJSON(t, s, adminCtx, "concept_batch", gateBatch(gateWrite("ops/w", "W", body, true, "")))
	refusedCleanly(t, k, head, text2, isErr2, "personal_data")
	// AC-pii-net-10: the dry run reports the same refusal.
	text3, isErr3 := callJSON(t, s, adminCtx, "concept_batch", `{"dry_run":true,"operations":[`+gateWrite("ops/w", "W", body, true, "")+`]}`)
	refusedCleanly(t, k, head, text3, isErr3, "personal_data")
	for _, tx := range []string{text, text2, text3} {
		if strings.Contains(tx, wgIBAN) || strings.Contains(tx, "0542811101") {
			t.Fatalf("refusal echoes the IBAN: %s", tx)
		}
		if !strings.Contains(tx, "personal_data key") {
			t.Fatalf("refusal lacks the advice: %s", tx)
		}
	}
	fixed := "# W\n\nSee [C](clean.md). Account on file.\n"
	if text, isErr = pdWrite(t, s, "ops/w", fixed); isErr {
		t.Fatalf("clean write refused: %s", text)
	}
}

// AC-pii-net-10 (warn): a dry-run batch reports the finding and writes nothing.
func TestWriteGate_PersonalDataDryRunWarn(t *testing.T) {
	t.Parallel()
	k, s := pdKB(t, "", map[string]string{"ops/clean": wgSeed})
	head := gitOut(t, k, "rev-parse", "HEAD")
	text, isErr := callJSON(t, s, adminCtx, "concept_batch", `{"dry_run":true,"operations":[`+gateWrite("ops/w", "W", "# W\n\nSee [C](clean.md). Mail "+wgEmail+"\n", true, "")+`]}`)
	if isErr || !strings.Contains(text, `"check":"personal_data"`) || strings.Contains(text, "jane.doe") {
		t.Fatalf("dry run (error=%v): %s", isErr, text)
	}
	gateClean(t, k)
	if gitOut(t, k, "rev-parse", "HEAD") != head {
		t.Fatal("a dry run committed")
	}
}

// AC-pii-net-7: in block mode an edit that leaves the count unchanged, or a
// move of the page, is not refused; one that adds a value is.
func TestWriteGate_PersonalDataBlockIdentity(t *testing.T) {
	t.Parallel()
	page := "---\ntype: Note\ntitle: P\n---\n# P\n\nMail " + wgEmail + "\n"
	k, s := pdKB(t, "block", map[string]string{"ops/clean": wgSeed, "ops/p": page})
	patch := func(id, old, repl string) (string, bool) {
		cd, _ := k.ReadConcept(okf.ConceptID(id))
		b, _ := json.Marshal(map[string]string{"id": id, "old_string": old, "new_string": repl, "if_match": cd.ContentHash})
		return callJSON(t, s, adminCtx, "concept_patch", string(b))
	}
	// The value moves down a line and the line is rewritten: same finding.
	if text, isErr := patch("ops/p", "# P\n\nMail "+wgEmail, "# P\n\nintro\n\nWrite to "+wgEmail); isErr {
		t.Fatalf("an edit that adds no value was refused: %s", text)
	} else if !strings.Contains(text, `"check":"personal_data"`) {
		t.Fatalf("the pre-existing finding is not reported: %s", text)
	}
	head := gitOut(t, k, "rev-parse", "HEAD")
	text, isErr := patch("ops/p", "intro", "intro "+wgMail2)
	refusedCleanly(t, k, head, text, isErr, "personal_data")
	if strings.Contains(text, wgMail2) || strings.Contains(text, wgEmail) {
		t.Fatalf("refusal echoes an address: %s", text)
	}
	mv, _ := json.Marshal(map[string]string{"source_id": "ops/p", "target_id": "ops/q"})
	if text, isErr := callJSON(t, s, adminCtx, "concept_move", string(mv)); isErr {
		t.Fatalf("a move was refused: %s", text)
	}
}

// AC-pii-net-8: off evaluates nothing, absent is warn.
func TestWriteGate_PersonalDataOffAndDefault(t *testing.T) {
	t.Parallel()
	body := "# W\n\nSee [C](clean.md). Mail " + wgEmail + "\n"
	k, s := pdKB(t, "off", map[string]string{"ops/clean": wgSeed})
	_ = k
	if text, isErr := pdWrite(t, s, "ops/w", body); isErr || strings.Contains(text, "personal_data") {
		t.Fatalf("off: error=%v %s", isErr, text)
	}
	_, s = pdKB(t, "", map[string]string{"ops/clean": wgSeed})
	if text, isErr := pdWrite(t, s, "ops/w", body); isErr || !strings.Contains(text, `"check":"personal_data"`) {
		t.Fatalf("absent key: error=%v %s", isErr, text)
	}
}

// A KB that is not a git repository has no gate: block reports, never refuses.
func TestWriteGate_PersonalDataBlockWithoutGit(t *testing.T) {
	t.Parallel()
	k := gateKB(t)
	if err := os.WriteFile(filepath.Join(k.Root, "settings.yaml"), []byte("personal_data: block\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := gateSeed(t, k, map[string]string{"ops/clean": wgSeed})
	if err := os.RemoveAll(filepath.Join(k.Root, ".git")); err != nil {
		t.Fatal(err)
	}
	text, isErr := pdWrite(t, s, "ops/w", "# W\n\nSee [C](clean.md). Mail "+wgEmail+"\n")
	if isErr || !strings.Contains(text, `"check":"personal_data"`) {
		t.Fatalf("error=%v %s", isErr, text)
	}
}

// AC-pii-net-9: a refused personal_data write leaves the value in none of the
// refusal text, the captured stderr, the audit log or the repository objects.
// Not parallel: it swaps os.Stderr.
func TestWriteGate_PersonalDataRefusalLeaksNothing(t *testing.T) {
	k := gateKB(t)
	if err := os.WriteFile(filepath.Join(k.Root, "settings.yaml"), []byte("personal_data: block\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for id, content := range map[string]string{"ops/clean": wgSeed} {
		p := filepath.Join(k.DataRoot(), filepath.FromSlash(id)+".md")
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := k.CommitOpAs("test: seed", "", ""); err != nil {
		t.Fatal(err)
	}
	s, _, auditPath := auditServer(t, audit.Options{})
	RegisterKBTools(s, k, Deps{})
	head := gitOut(t, k, "rev-parse", "HEAD")

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	text, isErr := pdWrite(t, s, "ops/w", "# W\n\nSee [C](clean.md). Account "+wgIBAN+" and "+wgEmail+"\n")
	os.Stderr = old
	w.Close()
	stderr, _ := io.ReadAll(r)
	refusedCleanly(t, k, head, text, isErr, "personal_data")

	auditRaw, err := os.ReadFile(auditPath)
	if err != nil || len(auditRaw) == 0 {
		t.Fatalf("audit log: %v, %d bytes", err, len(auditRaw))
	}
	objects := gitOut(t, k, "cat-file", "--batch-all-objects", "--batch")
	for name, hay := range map[string]string{"refusal": text, "stderr": string(stderr), "audit": string(auditRaw), "git objects": objects} {
		for _, v := range []string{wgIBAN, wgEmail, "0542811101", "jane.doe"} {
			if strings.Contains(hay, v) {
				t.Errorf("%s holds %q", name, v)
			}
		}
	}
}

// AC-pii-net-12 (write side): with an extra kind installed, as a pinned plugin's
// pattern is, a write that introduces a matching text carries a finding whose
// kind is <plugin>/<kind> and that does not hold the text, and block refuses
// it. Not parallel: the installed set is process-wide.
func TestWriteGate_PersonalDataPluginKind(t *testing.T) {
	const sample = "BDG-" + "123456"
	lint.SetExtraPersonalData([]personaldata.Extra{{Kind: "team-data/Badge number", Re: regexp.MustCompile(`BDG-[0-9]{6}`)}})
	t.Cleanup(func() { lint.SetExtraPersonalData(nil) })
	body := "# W\n\nSee [C](clean.md). Badge " + sample + "\n"

	_, s := pdKB(t, "", map[string]string{"ops/clean": wgSeed})
	text, isErr := pdWrite(t, s, "ops/w", body)
	if isErr || !strings.Contains(text, "personal data: team-data/Badge number in body") || strings.Contains(text, sample) || strings.Contains(text, "123456") {
		t.Fatalf("warn: error=%v %s", isErr, text)
	}

	k, s := pdKB(t, "block", map[string]string{"ops/clean": wgSeed})
	head := gitOut(t, k, "rev-parse", "HEAD")
	text, isErr = pdWrite(t, s, "ops/w", body)
	refusedCleanly(t, k, head, text, isErr, "personal_data")
	if strings.Contains(text, sample) || strings.Contains(text, "123456") {
		t.Fatalf("refusal echoes the value: %s", text)
	}
}
