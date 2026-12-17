package mcpserver

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/okf"
)

// logKB builds a KB whose log.md carries the entries of a move to and from
// kb-secret, a move to a reachable KB and a plain entry.
func logKB(t *testing.T) *changesLinksKB {
	t.Helper()
	c := newChangesLinksKB(t)
	now := time.Now()
	for i, e := range []string{
		"concept_transfer (1 concept(s) to kb-secret):\n- ops/page → kb-secret:vault/page",
		"concept_transfer (2 concept(s) from kb-secret):\n- kb-secret:vault/a → ops/a\n- kb-secret:vault/b → ops/b",
		"artifact_move (1 artifact(s) to kb-secret):\n- skills/s/SKILL.md → kb-secret:skills/s/SKILL.md",
		"concept_transfer (1 concept(s) to kb-open):\n- ops/page2 → kb-open:ops/page2",
		"log_append: plain note",
	} {
		if err := c.k.AppendLog(e, now.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	c.commitMsg("seed log")
	return c
}

// docsOnlyCtx reads this KB and kb-open, not kb-secret.
func docsOnlyCtx() requestContext {
	return restrictedContext(auth.Policy{Permissions: []auth.Permission{{KB: "docs"}, {KB: "kb-open"}}})
}

func bothKBsCtx() requestContext {
	return restrictedContext(auth.Policy{Permissions: []auth.Permission{{KB: "docs"}, {KB: "kb-secret"}, {KB: "kb-open"}}})
}

func requireNoSecret(t *testing.T, what, text string) {
	t.Helper()
	for _, leak := range []string{"kb-secret", "vault/", "SKILL.md"} {
		if strings.Contains(text, leak) {
			t.Fatalf("%s leaks %q: %s", what, leak, text)
		}
	}
}

// A server-generated cross-KB log entry names the other KB and its page id
// only to a caller that can reach that KB, in every reader of the log.
func TestLogRedactsTransferEntriesOfUnreachableKBs(t *testing.T) {
	t.Parallel()
	c := logKB(t)
	scoped, wide := docsOnlyCtx(), bothKBsCtx()

	call := func(ctx requestContext, tool, args string) string {
		return rawResult(c.s.callTool(ctx, tool, json.RawMessage(args)))
	}

	requireNoSecret(t, "log_tail", call(scoped, "log_tail", `{}`))
	if text := call(scoped, "log_tail", `{}`); !strings.Contains(text, "kb-open:ops/page2") || !strings.Contains(text, "plain note") || !strings.Contains(text, "concept_transfer:") {
		t.Fatalf("log_tail over-redacts: %s", text)
	}
	if text := call(wide, "log_tail", `{}`); !strings.Contains(text, "kb-secret:vault/page") || !strings.Contains(text, "kb-secret:vault/a → ops/a") {
		t.Fatalf("log_tail hides a reachable KB: %s", text)
	}

	for _, args := range []string{
		`{"id":"log"}`,
		`{"id":"log","with_content":true}`,
		`{"id":"log","outline":true}`,
		`{"id":"log","match":"secret"}`,
		`{"id":"log","match":"vault"}`,
		`{"id":"log","match":"transfer","context":3}`,
		`{"id":"log","match":"concept_transfer","context":20,"section":"# Log"}`,
	} {
		requireNoSecret(t, "concept_read "+args, call(scoped, "concept_read", args))
	}
	if text := call(wide, "concept_read", `{"id":"log"}`); !strings.Contains(text, "kb-secret:vault/page") {
		t.Fatalf("concept_read hides a reachable KB: %s", text)
	}

	// The same log at a past commit.
	sha, err := gitx.HeadSHA(c.k.Root)
	if err != nil {
		t.Fatal(err)
	}
	requireNoSecret(t, "concept_read rev", call(scoped, "concept_read", `{"id":"log","rev":"`+sha+`"}`))
	requireNoSecret(t, "concept_read rev with_content", call(scoped, "concept_read", `{"id":"log","rev":"`+sha+`","with_content":true}`))
	if text := call(wide, "concept_read", `{"id":"log","rev":"`+sha+`"}`); !strings.Contains(text, "kb-secret:vault/page") {
		t.Fatalf("concept_read rev hides a reachable KB: %s", text)
	}

	// The Atlas journal.
	journal := func(ctx requestContext) string {
		w := httptest.NewRecorder()
		uiJournal(w, httptest.NewRequest("GET", "/kbs/docs/journal", nil).WithContext(ctx), c.k)
		return w.Body.String()
	}
	requireNoSecret(t, "journal", journal(scoped))
	if text := journal(wide); !strings.Contains(text, "kb-secret:vault") {
		t.Fatalf("journal hides a reachable KB: %s", text)
	}
}

// A diff side cut in the middle of a heading line is not left half written.
func TestRedactCutLogTextDropsThePartialLine(t *testing.T) {
	t.Parallel()
	text := "## t\n\nconcept_transfer (1 concept(s) to kb-secret):\n- a → kb-secret:b\n"
	cutAt := strings.Index(text, "kb-secret") + 4
	got := redactCutLogText(docsOnlyCtx(), text[:cutAt], true)
	requireNoSecret(t, "cut log", got)
	if !strings.Contains(got, "## t") {
		t.Fatalf("cut log lost its whole lines: %q", got)
	}
}

// The unauthenticated local session reads everything, log included.
func TestRedactLogTextKeepsAWholeReadersLog(t *testing.T) {
	t.Parallel()
	text := "concept_transfer (1 concept(s) to kb-secret):\n- a → kb-secret:b\n"
	if got := redactLogText(authLocalContext(), text); got != text {
		t.Fatalf("local reader's log changed: %q", got)
	}
}

// The Atlas concept and diff routes serve the log as a page: the same redaction.
func TestLogRedactedInAtlasConceptAndDiff(t *testing.T) {
	t.Parallel()
	c := logKB(t)
	sha, err := gitx.HeadSHA(c.k.Root)
	if err != nil {
		t.Fatal(err)
	}
	files, _, err := uiDiffFiles(docsOnlyCtx(), c.k, "log", nil, &uiDiffRev{SHA: sha}, "", "data/log.md")
	if err != nil || len(files) == 0 {
		t.Fatalf("diff files = %v, %v", files, err)
	}
	for _, f := range files {
		requireNoSecret(t, "diff after", f.After)
		requireNoSecret(t, "diff before", f.Before)
	}
	whole, _, err := uiDiffFiles(bothKBsCtx(), c.k, "log", nil, &uiDiffRev{SHA: sha}, "", "data/log.md")
	if err != nil || len(whole) == 0 || !strings.Contains(whole[0].After, "kb-secret:vault/page") {
		t.Fatalf("diff hides a reachable KB: %v, %v", whole, err)
	}

	srv := New("test")
	RegisterKBTools(srv, c.k, Deps{})
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/concept?id=log", nil).WithContext(docsOnlyCtx())
	uiConcept(w, r, c.k, srv)
	requireNoSecret(t, "uiConcept", w.Body.String())
	if !strings.Contains(w.Body.String(), "plain note") {
		t.Fatalf("uiConcept did not serve the log: %d %s", w.Code, w.Body.String())
	}
}

// A write tool answers an id that names a reserved file before reading it:
// the same error whatever the file holds, no hint of a near-miss, no hash.
func TestWriteToolsRefuseReservedIDsBeforeReading(t *testing.T) {
	t.Parallel()
	c := logKB(t)
	// Writes this KB, reads no kb-secret.
	scoped := restrictedContext(auth.Policy{Permissions: []auth.Permission{{KB: "docs", Write: true}}})
	call := func(tool, args string) string {
		return rawResult(c.s.callTool(scoped, tool, json.RawMessage(args)))
	}
	for _, id := range []string{"log", "ops/log", "LOG", "ops/Log", "index", "ops/index"} {
		for _, tc := range []struct{ tool, hit, miss string }{
			{"concept_patch", `{"id":"%s","if_match":"x","old_string":"from kb-secrex"}`, `{"id":"%s","if_match":"x","old_string":"zzzz-not-there"}`},
			{"concept_patch", `{"id":"%s","if_match":"x","edits":[{"old_string":"from kb-secrex","new_string":"a"}]}`, `{"id":"%s","if_match":"x","edits":[{"old_string":"zzzz-not-there","new_string":"a"}]}`},
			{"concept_batch", `{"operations":[{"op":"patch","id":"%s","if_match":"x","old_string":"from kb-secrex","new_string":"a"}]}`, `{"operations":[{"op":"patch","id":"%s","if_match":"x","old_string":"zzzz-not-there","new_string":"a"}]}`},
			{"concept_delete", `{"id":"%s","if_match":"x"}`, `{"id":"%s","if_match":"y"}`},
			{"concept_expand", `{"id":"%s"}`, `{"id":"%s"}`},
		} {
			hit := call(tc.tool, strings.ReplaceAll(tc.hit, "%s", id))
			miss := call(tc.tool, strings.ReplaceAll(tc.miss, "%s", id))
			if hit != miss {
				t.Fatalf("%s %s: answer depends on the content:\n%s\n%s", tc.tool, id, hit, miss)
			}
			if !strings.Contains(hit, "reserved file") {
				t.Fatalf("%s %s: not refused as reserved: %s", tc.tool, id, hit)
			}
			requireNoSecret(t, tc.tool+" "+id, hit)
		}
	}
	// A plain concept id is not caught.
	if _, bad := reservedIDRefusal(c.k, "concept_patch", "ops/page"); bad {
		t.Fatal("a plain id was refused as reserved")
	}
}

// The log is found whatever the case of its id: a case-insensitive filesystem
// opens log.md through "LOG".
func TestIsLogConceptIgnoresCase(t *testing.T) {
	t.Parallel()
	c := logKB(t)
	for _, id := range []string{"log", "LOG", "Log", "ops/log", "ops/Log", "ops/LOG"} {
		if !isLogConcept(c.k, id) {
			t.Fatalf("%q not recognised as the log", id)
		}
	}
	for _, id := range []string{"ops/page", "logbook", "ops/log-notes"} {
		if isLogConcept(c.k, id) {
			t.Fatalf("%q taken for the log", id)
		}
	}
	if f, ok := okf.ReservedIDFile("ops/AGENTS"); !ok || f != "AGENTS.md" {
		t.Fatalf("AGENTS: %q %v", f, ok)
	}
	if f, ok := okf.ReservedIDFile("team/Agents"); !ok || f != "AGENTS.md" {
		t.Fatalf("Agents: %q %v", f, ok)
	}
	if f, ok := okf.ReservedIDFile("team/agents"); ok {
		t.Fatalf("the concept id team/agents taken for %s", f)
	}
}

// "agents" is an ordinary concept id: it stays writable and patchable, while
// AGENTS spelled with any capital is the reserved file.
func TestAgentsConceptIDStaysWritable(t *testing.T) {
	t.Parallel()
	c := newChangesLinksKB(t)
	ctx := restrictedContext(auth.Policy{Permissions: []auth.Permission{{KB: "docs", Write: true}}})
	call := func(tool, args string) ToolResult { return c.s.callTool(ctx, tool, json.RawMessage(args)) }
	w := call("concept_write", `{"id":"ops/agents","frontmatter":{"type":"Note","title":"Agents"},"body":"# Agents\n\nlinks [[anchor]]\n"}`)
	if w.IsError {
		t.Fatalf("concept_write ops/agents: %s", rawResult(w))
	}
	var out struct {
		ContentHash string `json:"content_hash"`
	}
	if err := json.Unmarshal([]byte(w.Content[0].Text), &out); err != nil || out.ContentHash == "" {
		t.Fatalf("write result %s: %v", rawResult(w), err)
	}
	p := call("concept_patch", `{"id":"ops/agents","if_match":"`+out.ContentHash+`","old_string":"# Agents","new_string":"# Agents page"}`)
	if p.IsError {
		t.Fatalf("concept_patch ops/agents: %s", rawResult(p))
	}
	for _, id := range []string{"ops/AGENTS", "ops/Agents"} {
		for _, tool := range []string{"concept_write", "concept_patch"} {
			args := `{"id":"` + id + `","if_match":"x","old_string":"a","new_string":"b","frontmatter":{"type":"Note"},"body":"x"}`
			if res := call(tool, args); !res.IsError || !strings.Contains(rawResult(res), "reserved file") {
				t.Fatalf("%s %s not refused as reserved: %s", tool, id, rawResult(res))
			}
		}
	}
}

// A caller who had something cut holds the hash of the text it holds.
func TestRedactLogDataHashesWhatTheCallerHolds(t *testing.T) {
	t.Parallel()
	c := logKB(t)
	raw, err := c.k.ReadConcept("log")
	if err != nil {
		t.Fatal(err)
	}
	red := redactLogData(docsOnlyCtx(), raw)
	if red.ContentHash == raw.ContentHash || red.ContentHash != okf.ContentHash(red.Content) {
		t.Fatalf("redacted hash %s, raw %s", red.ContentHash, raw.ContentHash)
	}
	if same := redactLogData(bothKBsCtx(), raw); same.ContentHash != raw.ContentHash {
		t.Fatalf("hash changed with nothing cut: %s", same.ContentHash)
	}
}

// concept_transfer refuses a reserved source or target id, in both directions,
// before it reads the source or writes the target: the raw log is never copied
// into a readable page and no reserved file is created or overwritten.
func TestConceptTransferRefusesReservedIDs(t *testing.T) {
	t.Parallel()
	f := newTransferFixture(t)
	xferWrite(t, f.a, "notes/a.md", "---\ntype: Note\ntitle: A\n---\n# A\nbody\n")
	xferCommit(t, f.a)
	if err := f.a.AppendLog("concept_transfer (1 concept(s) to kb-secret):\n- x → kb-secret:vault/p", time.Now()); err != nil {
		t.Fatal(err)
	}
	xferCommit(t, f.a)
	headA, headB := xferHead(t, f.a), xferHead(t, f.b)
	scoped := restrictedContext(auth.Policy{Permissions: []auth.Permission{{KB: "kb-a", Write: true}, {KB: "kb-b", Write: true}}})
	for _, mv := range []string{
		`{"source_id":"log","target_id":"wiki/copy"}`,
		`{"source_id":"notes/Log","target_id":"wiki/copy"}`,
		`{"source_id":"notes/a","target_id":"wiki/log"}`,
		`{"source_id":"notes/a","target_id":"wiki/index"}`,
		`{"source_id":"notes/a","target_id":"wiki/LOG"}`,
	} {
		args := `{"target_kb":"kb-b","moves":[` + mv + `]}`
		for name, ctx := range map[string]requestContext{"local": authLocalContext(), "scoped": scoped} {
			res := f.srvA.callTool(ctx, "concept_transfer", json.RawMessage(args))
			if !res.IsError {
				t.Fatalf("%s %s: not refused: %s", name, mv, xferText(res))
			}
			requireNoSecret(t, name+" "+mv, xferText(res))
			if name == "local" && !strings.Contains(xferText(res), "reserved file") {
				t.Fatalf("%s: not refused as a reserved id: %s", mv, xferText(res))
			}
		}
		if xferHead(t, f.a) != headA || xferHead(t, f.b) != headB {
			t.Fatalf("%s changed a KB", mv)
		}
	}
	if _, err := os.Stat(filepath.Join(f.b.DataRoot(), "wiki", "copy.md")); !os.IsNotExist(err) {
		t.Fatal("the log was copied into a page")
	}
}

// An expanded concept whose folder is called log is a page (its body is
// log/index.md), not the log: it is neither refused as reserved nor redacted.
func TestExpandedConceptNamedLogIsAPage(t *testing.T) {
	t.Parallel()
	c := logKB(t)
	// Only a folder made by hand: a map scaffolds its own log.md, which wins.
	if err := os.Remove(filepath.Join(c.k.DataRoot(), "ops", "log.md")); err != nil {
		t.Fatal(err)
	}
	xferWrite(t, c.k, "ops/log/index.md", "---\ntype: Note\ntitle: Log page\n---\n# Log page\n")
	if isLogConcept(c.k, "ops/log") {
		t.Fatal("the expanded concept ops/log taken for the log")
	}
	if _, bad := reservedIDRefusal(c.k, "concept_patch", "ops/log"); bad {
		t.Fatal("the expanded concept ops/log refused as reserved")
	}
	if _, bad := reservedIDRefusal(c.k, "concept_patch", "other/log"); !bad {
		t.Fatal("other/log (the log file itself) not refused")
	}
}
