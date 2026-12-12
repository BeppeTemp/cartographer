package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/audit"
)

func TestRunAuditVerifyExitCodes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.jsonl")
	l, err := audit.OpenWithOptions(path, audit.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.AppendEvent(audit.Entry{RequestID: "r", Phase: audit.PhaseAttempt, Tool: "concept_read"}); err != nil {
		t.Fatal(err)
	}
	if _, err := l.AppendEvent(audit.Entry{RequestID: "r", Phase: audit.PhaseCompletion, Tool: "concept_read", Outcome: audit.OutcomeSuccess}); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	kp, err := audit.GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	pub := hex.EncodeToString(kp.Public)
	later := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)

	cases := []struct {
		name string
		f    auditFlags
		want int
	}{
		{"no key, chain only", auditFlags{log: path}, 0},
		{"bad timestamp", auditFlags{log: path, publicKey: pub, signedSince: "yesterday"}, 2},
		{"signed-since without a key", auditFlags{log: path, signedSince: later}, 2},
		{"key and an unsigned log", auditFlags{log: path, publicKey: pub}, 1},
		{"key and a declared start after the log", auditFlags{log: path, publicKey: pub, signedSince: later}, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, code := runAuditVerify(c.f); code != c.want {
				t.Errorf("exit = %d, want %d", code, c.want)
			}
		})
	}
}

// A stdout that cannot be written (a closed pipe, a full disk) fails the
// export: a truncated document must not look successful (#1500).
func TestAuditExportToAClosedStdoutFails(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.jsonl")
	l, err := audit.OpenWithOptions(path, audit.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.AppendEvent(audit.Entry{RequestID: "r", Phase: audit.PhaseAttempt, Tool: "concept_read"}); err != nil {
		t.Fatal(err)
	}
	if _, err := l.AppendEvent(audit.Entry{RequestID: "r", Phase: audit.PhaseCompletion, Tool: "concept_read", Outcome: audit.OutcomeSuccess}); err != nil {
		t.Fatal(err)
	}
	l.Close()

	closed, err := os.Create(filepath.Join(dir, "stdout"))
	if err != nil {
		t.Fatal(err)
	}
	closed.Close()
	saved := os.Stdout
	os.Stdout = closed
	defer func() { os.Stdout = saved }()
	if code := cmdAuditExport([]string{"--log", path}); code != 1 {
		t.Errorf("exit = %d, want 1", code)
	}
}

// A chain whose server stopped during a call is intact, not corrupt: verify
// exits 3 (not 1) and names the attempt; once a start has closed it, verify is
// clean (exit 0) and counts it as interrupted (#2193).
func TestRunAuditVerifyIncompleteAttemptHasItsOwnExit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	l, err := audit.OpenWithOptions(path, audit.Options{SingleWriter: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.AppendEvent(audit.Entry{RequestID: "r", Phase: audit.PhaseAttempt, Tool: "concept_write"}); err != nil {
		t.Fatal(err)
	}
	_ = l.Close() // the crash: no completion
	f := auditFlags{log: path}
	if _, code := runAuditVerify(f); code != exitAuditIncomplete {
		t.Fatalf("exit = %d, want %d", code, exitAuditIncomplete)
	}
	l, err = audit.OpenWithOptions(path, audit.Options{SingleWriter: true}) // the next start
	if err != nil {
		t.Fatal(err)
	}
	_ = l.Close()
	sum, code := runAuditVerify(f)
	if code != 0 || sum.Interrupted != 1 || sum.Incomplete != 0 {
		t.Errorf("after the next start: exit %d, %+v; want 0 with one interrupted", code, sum)
	}
}

// lastUseLog is a log of three principals, the oldest entry first at 2030-03-01
// 08:00 UTC, one of them a person behind a proxy token.
func lastUseLog(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	l, err := audit.OpenWithOptions(path, audit.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2030, 3, 1, 8, 0, 0, 0, time.UTC)
	for i, e := range []audit.Entry{
		{PrincipalID: "ci", Tool: "concept_read", Timestamp: t0},
		{PrincipalID: "user:alice", Via: "sso", Tool: "search", Timestamp: t0.Add(2 * time.Hour)},
		{PrincipalID: "ci", Tool: "concept_write", Timestamp: t0.Add(time.Hour)},
		{PrincipalID: "deploy", Tool: "concept_read", Timestamp: t0.Add(3 * time.Hour)},
	} {
		e.RequestID, e.Phase = "r"+string(rune('a'+i)), audit.PhaseAttempt
		if _, err := l.AppendEvent(e); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

// AC-auth-hardening-30: one row per principal id with its last use, the oldest
// retained timestamp, --config adding the configured ids never seen as never,
// --json carrying the same data, and no file created.
func TestAuditLastUse(t *testing.T) {
	path := lastUseLog(t)
	dir := filepath.Dir(path)
	cfg := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfg, []byte("auth:\n  tokens:\n    - token: ${NOT_SET}\n      id: spare\n      kind: client\n    - token: ${OTHER}\n      id: ci\n    - token: ${NO_ID}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadDir(dir)

	run := func(f auditFlags, config string, asJSON bool) (string, int) {
		var out, errb bytes.Buffer
		code := runAuditLastUse(&out, &errb, f, config, asJSON)
		if code != 0 && errb.Len() == 0 {
			t.Errorf("exit %d with no message", code)
		}
		return out.String(), code
	}

	out, code := run(auditFlags{log: path}, "", false)
	want := "retained audit since 2030-03-01T08:00:00Z\n" +
		"ID      LAST USE (UTC, RFC 3339)\n" +
		"ci      2030-03-01T09:00:00Z\n" +
		"deploy  2030-03-01T11:00:00Z\n" +
		"sso     2030-03-01T10:00:00Z\n"
	if code != 0 || out != want {
		t.Fatalf("exit %d\n%s\nwant\n%s", code, out, want)
	}

	out, code = run(auditFlags{log: path}, cfg, false)
	if code != 0 || !strings.Contains(out, "spare   never\n") || strings.Contains(out, "NOT_SET") || strings.Count(out, "ci ") != 1 {
		t.Fatalf("--config: exit %d\n%s", code, out)
	}

	out, code = run(auditFlags{log: path}, cfg, true)
	var doc struct {
		Since  string       `json:"since"`
		Tokens []lastUseRow `json:"tokens"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil || code != 0 {
		t.Fatalf("--json: exit %d %v\n%s", code, err, out)
	}
	if doc.Since != "2030-03-01T08:00:00Z" || len(doc.Tokens) != 4 || doc.Tokens[2].ID != "spare" || doc.Tokens[2].LastUse != "" || doc.Tokens[0].LastUse != "2030-03-01T09:00:00Z" {
		t.Fatalf("--json = %+v", doc)
	}

	if _, code := run(auditFlags{}, "", false); code != 2 {
		t.Errorf("no --log: exit %d, want 2", code)
	}
	if _, code := run(auditFlags{log: filepath.Join(dir, "missing.jsonl")}, "", false); code != 1 {
		t.Errorf("a missing log: exit %d, want 1", code)
	}
	if _, code := run(auditFlags{log: path}, filepath.Join(dir, "no-config.yaml"), false); code != 1 {
		t.Errorf("a missing config: exit %d, want 1", code)
	}
	after, _ := os.ReadDir(dir)
	if len(after) != len(before) {
		t.Errorf("the command created files: %v -> %v", before, after)
	}
}

// A log appended to while the command reads it, and a cut final line, do not
// fail it.
func TestAuditLastUseWhileTheLogIsWritten(t *testing.T) {
	path := lastUseLog(t)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(`{"timestamp":"2030-03-02T00:00:00Z","princ`); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := runAuditLastUse(&out, &errb, auditFlags{log: path}, "", false); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
}
