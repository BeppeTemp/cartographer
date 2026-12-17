package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/kb"
)

// impServer is a git KB with a curated map "imp" and a server over it.
func impServer(t *testing.T, k *kb.KB) *Server {
	t.Helper()
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	if r := callTool(t, s, "map_create", `{"name":"imp","title":"Imp"}`); r.IsError {
		t.Fatalf("map_create: %s", resultText(r))
	}
	return s
}

// impPage is a write operation whose body links to the page named next (or to
// the anchor only).
func impPage(id, next string) string {
	body := "# " + id + "\n\n[[anchor]]\n"
	if next != "" {
		body += "\nNext: [[" + next + "]]\n"
	}
	b, _ := json.Marshal(map[string]any{"op": "write", "id": id, "frontmatter": map[string]any{"type": "Note", "title": id}, "body": body, "index_entry": true})
	return string(b)
}

// impCall runs one import_session call through the server and decodes the result.
func impCall(t *testing.T, s *Server, args string) (map[string]interface{}, string) {
	t.Helper()
	r := callTool(t, s, "import_session", args)
	if r.IsError {
		return nil, resultText(r)
	}
	var out map[string]interface{}
	if err := json.Unmarshal([]byte(r.Content[0].Text), &out); err != nil {
		t.Fatalf("result %q: %v", r.Content[0].Text, err)
	}
	return out, ""
}

func impBegin(t *testing.T, s *Server) string {
	t.Helper()
	out, msg := impCall(t, s, `{"action":"begin"}`)
	if msg != "" {
		t.Fatal(msg)
	}
	return out["session"].(string)
}

func impAdd(t *testing.T, s *Server, session string, ops ...string) string {
	t.Helper()
	_, msg := impCall(t, s, fmt.Sprintf(`{"action":"add","session":%q,"operations":[%s]}`, session, strings.Join(ops, ",")))
	return msg
}

func impSessionOpen(k *kb.KB, session string) bool {
	_, err := os.Stat(filepath.Join(k.Root, ".cartographer", importDirName, session))
	return err == nil
}

func impUntouched(t *testing.T, k *kb.KB, head string) {
	t.Helper()
	if now := dryGit(t, k.Root, "rev-parse", "HEAD"); now != head {
		t.Fatalf("HEAD moved: %s -> %s", head, now)
	}
	if st, err := gitx.Status(k.Root); err != nil || strings.TrimSpace(st) != "" {
		t.Fatalf("git status = %q, %v", st, err)
	}
}

// AC-import-session-25 AC-import-session-30 AC-import-session-31: 120 pages in
// chunks of 20 (the session holds at most importSessionMaxOps, the plan's 300 in
// chunks of 50 no longer fit), linked across chunks, are one commit, one log entry and one
// push; the session is gone; the result carries counts and no per-page entry.
func TestImportCommitIsOneCommitOneLogEntryOnePush(t *testing.T) {
	t.Parallel()
	k, bare := setupGitKBWithRemote(t)
	seedAnchor(t, k)
	s := impServer(t, k)
	session := impBegin(t, s)
	const pages, chunk = 120, 20
	for c := 0; c < pages/chunk; c++ {
		var ops []string
		for i := c * chunk; i < (c+1)*chunk; i++ {
			next := ""
			if i+1 < pages {
				next = fmt.Sprintf("imp/p-%d", i+1)
			}
			ops = append(ops, impPage(fmt.Sprintf("imp/p-%d", i), next))
		}
		if msg := impAdd(t, s, session, ops...); msg != "" {
			t.Fatalf("chunk %d: %s", c, msg)
		}
	}
	branch := dryGit(t, k.Root, "rev-parse", "--abbrev-ref", "HEAD")
	before := remoteCommitCount(t, k.Root, "HEAD")
	remoteBefore := remoteCommitCount(t, bare, branch)

	out, msg := impCall(t, s, fmt.Sprintf(`{"action":"commit","session":%q,"reason":"first import"}`, session))
	if msg != "" {
		t.Fatalf("commit: %s", msg)
	}
	if got := remoteCommitCount(t, k.Root, "HEAD"); got != fmt.Sprint(atoiT(t, before)+1) {
		t.Fatalf("commits %s -> %s, want one more", before, got)
	}
	if got := remoteCommitCount(t, bare, branch); got != fmt.Sprint(atoiT(t, remoteBefore)+1) {
		t.Fatalf("remote commits %s -> %s, want one push of one commit", remoteBefore, got)
	}
	if dryGit(t, bare, "rev-parse", branch) != dryGit(t, k.Root, "rev-parse", "HEAD") {
		t.Fatal("the remote is not at HEAD")
	}
	logText, _ := k.ReadRaw("log.md")
	if n := strings.Count(logText, "import_session (120 operation(s)):"); n != 1 {
		t.Fatalf("log entries = %d", n)
	}
	if !strings.Contains(logText, "… and 20 more") {
		t.Error("the log entry does not cap its id list at 100")
	}
	if subject := dryGit(t, k.Root, "log", "-1", "--format=%s"); subject != "import_session: 120 operations" {
		t.Fatalf("subject = %q", subject)
	}
	if out["committed"] != true || out["operations"].(float64) != 120 || out["written"].(float64) != 120 || out["findings_total"].(float64) != 0 {
		t.Fatalf("result = %v", out)
	}
	if r, _ := out["results"].([]interface{}); len(r) != 0 {
		t.Fatalf("results carry %d entries for pages with no finding", len(r))
	}
	if impSessionOpen(k, session) {
		t.Fatal("the committed session is still on disk")
	}
	if _, msg := impCall(t, s, fmt.Sprintf(`{"action":"status","session":%q}`, session)); msg != "unknown import session" {
		t.Fatalf("status after commit = %q", msg)
	}
}

func atoiT(t *testing.T, s string) int {
	t.Helper()
	var n int
	if _, err := fmt.Sscan(s, &n); err != nil {
		t.Fatal(err)
	}
	return n
}

// AC-import-session-31: only a page with findings or repairs has an entry.
func TestImportSummaryKeepsOnlyPagesWithFindingsOrRepairs(t *testing.T) {
	t.Parallel()
	prep := &preparedBatch{expanded: map[string]bool{"a/b": true}}
	response := map[string]interface{}{"results": []batchResultEntry{
		{ID: "a/clean"},
		{ID: "a/found", Findings: []findingOut{{}, {}}},
		{ID: "a/fixed", Repaired: []repairedOut{{}}},
	}, "curated_indexes": []string{"note"}}
	out := importSummary(3, prep, response)
	r := out["results"].([]batchResultEntry)
	if len(r) != 2 || r[0].ID != "a/found" || r[1].ID != "a/fixed" || out["findings_total"] != 2 || out["expanded"] != 1 || out["curated_indexes"] == nil {
		t.Fatalf("summary = %v", out)
	}
}

// AC-import-session-26: a staged page that changed, was deleted or was created
// by someone else makes the commit refuse, write nothing and keep the session.
func TestImportCommitRefusesAStalePage(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKB(t)
	s := impServer(t, k)
	if r := callTool(t, s, "concept_batch", `{"operations":[`+impPage("imp/b", "")+`,`+impPage("imp/c", "")+`]}`); r.IsError {
		t.Fatalf("seed: %s", resultText(r))
	}
	session := impBegin(t, s)
	patch := func(id string) string {
		return fmt.Sprintf(`{"op":"patch","id":%q,"if_match":%q,"old_string":"[[anchor]]","new_string":"[[anchor]] staged"}`, id, readHash(t, k, id))
	}
	if msg := impAdd(t, s, session, impPage("imp/new", ""), patch("imp/b"), patch("imp/c")); msg != "" {
		t.Fatal(msg)
	}
	commit := fmt.Sprintf(`{"action":"commit","session":%q}`, session)
	someone := func(args string) {
		t.Helper()
		if r := callTool(t, s, "concept_batch", args); r.IsError {
			t.Fatalf("other writer: %s", resultText(r))
		}
	}
	// Changed, deleted and created meanwhile.
	someone(fmt.Sprintf(`{"operations":[{"op":"patch","id":"imp/b","if_match":%q,"old_string":"[[anchor]]","new_string":"[[anchor]] moved"}]}`, readHash(t, k, "imp/b")))
	someone(`{"operations":[{"op":"delete","id":"imp/c"}]}`)
	someone(`{"operations":[` + impPage("imp/new", "") + `]}`)
	head := dryGit(t, k.Root, "rev-parse", "HEAD")
	_, msg := impCall(t, s, commit)
	if !strings.HasPrefix(msg, "import_stale: 3 page(s) changed since they were staged: imp/b, imp/c, imp/new;") {
		t.Fatalf("commit = %q", msg)
	}
	impUntouched(t, k, head)
	if !impSessionOpen(k, session) {
		t.Fatal("a refused commit dropped the session")
	}
}

// AC-import-session-27: a principal narrowed since the add is refused whole,
// and so is a drafts-only one whose staged page is no longer a draft.
func TestImportCommitReauthorizesEveryStagedOperation(t *testing.T) {
	t.Parallel()
	k := draftsKB(t)
	ctx := importCtx("token-a", false)
	session := beginImport(t, k, ctx)
	ops := `[{"op":"write","id":"manutenzione/in","frontmatter":{"type":"Note","title":"In"},"body":"x"},{"op":"write","id":"elsewhere/out","frontmatter":{"type":"Note","title":"Out"},"body":"x"}]`
	if _, msg := importCall(t, k, ctx, fmt.Sprintf(`{"action":"add","session":%q,"operations":%s}`, session, ops)); msg != "" {
		t.Fatal(msg)
	}
	withPolicy := func(p auth.Policy) context.Context {
		return auth.ContextWithPrincipal(context.Background(), auth.Principal{ID: "token-a", Policy: p})
	}
	commit := fmt.Sprintf(`{"action":"commit","session":%q}`, session)
	scoped := auth.Policy{Permissions: []auth.Permission{{KB: "docs", Write: true, Maps: []string{"manutenzione"}}}}
	_, msg := importCall(t, k, withPolicy(scoped), commit)
	if msg == "" || strings.Contains(msg, "elsewhere") || strings.Contains(msg, "operation 2") {
		t.Fatalf("narrowed commit = %q", msg)
	}
	if _, err := k.ReadConcept("manutenzione/in"); err == nil {
		t.Fatal("the in-scope page was written by a refused commit")
	}

	// Drafts-only: a patch of a page that was a draft when it was staged.
	k2 := draftsKB(t)
	session2 := beginImport(t, k2, ctx)
	patch := fmt.Sprintf(`[{"op":"patch","id":"manutenzione/draft","if_match":%q,"old_string":"body","new_string":"body 2"}]`, readHash(t, k2, "manutenzione/draft"))
	if _, msg := importCall(t, k2, ctx, fmt.Sprintf(`{"action":"add","session":%q,"operations":%s}`, session2, patch)); msg != "" {
		t.Fatal(msg)
	}
	page := filepath.Join(k2.DataRoot(), "manutenzione", "draft.md")
	if err := os.WriteFile(page, []byte("---\ntype: Note\ntitle: D\nstatus: active\n---\nbody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, msg = importCall(t, k2, withPolicy(draftsPolicy()), fmt.Sprintf(`{"action":"commit","session":%q}`, session2))
	if msg == "" || strings.Contains(msg, "import_stale") || strings.Contains(msg, "manutenzione/draft") {
		t.Fatalf("drafts-only commit of a page that left draft = %q", msg)
	}
}

// AC-import-session-28: a dry run is a preview judged by the write veto, leaves
// everything as it was and gives the plan_hash a real commit then checks.
func TestImportCommitDryRunThenPlanHash(t *testing.T) {
	t.Parallel()
	k, bare := setupGitKBWithRemote(t)
	seedAnchor(t, k)
	s := impServer(t, k)
	session := impBegin(t, s)
	if msg := impAdd(t, s, session, impPage("imp/a", "imp/b"), impPage("imp/b", "")); msg != "" {
		t.Fatal(msg)
	}
	tool := s.tools["import_session"]
	dry := fmt.Sprintf(`{"action":"commit","session":%q,"dry_run":true}`, session)
	if tool.Previews == nil || !tool.Previews(json.RawMessage(dry)) || tool.WritesNothing(json.RawMessage(dry)) || !callWrites(tool, json.RawMessage(dry)) {
		t.Fatal("a commit dry run must preview and stay visible to the write veto")
	}
	branch := dryGit(t, k.Root, "rev-parse", "--abbrev-ref", "HEAD")
	head, remoteHead := dryGit(t, k.Root, "rev-parse", "HEAD"), dryGit(t, bare, "rev-parse", branch)
	out, msg := impCall(t, s, dry)
	if msg != "" {
		t.Fatalf("dry run: %s", msg)
	}
	hash, _ := out["plan_hash"].(string)
	if hash == "" || out["dry_run"] != true || out["committed"] != false || out["operations"].(float64) != 2 {
		t.Fatalf("dry run = %v", out)
	}
	impUntouched(t, k, head)
	if dryGit(t, bare, "rev-parse", branch) != remoteHead {
		t.Fatal("the dry run pushed")
	}
	if !impSessionOpen(k, session) {
		t.Fatal("the dry run dropped the session")
	}
	if _, msg := impCall(t, s, fmt.Sprintf(`{"action":"commit","session":%q,"plan_hash":"0000"}`, session)); !strings.HasPrefix(msg, "stale_plan:") {
		t.Fatalf("a different plan_hash = %q", msg)
	}
	impUntouched(t, k, head)
	if _, msg := impCall(t, s, fmt.Sprintf(`{"action":"commit","session":%q,"plan_hash":%q}`, session, hash)); msg != "" {
		t.Fatalf("commit with the plan_hash: %s", msg)
	}
}

// A dry run on a dirty tree is refused as concept_batch's is.
func TestImportCommitDryRunRefusesADirtyTree(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKB(t)
	s := impServer(t, k)
	session := impBegin(t, s)
	if msg := impAdd(t, s, session, impPage("imp/a", "")); msg != "" {
		t.Fatal(msg)
	}
	if err := os.WriteFile(filepath.Join(k.DataRoot(), "stray.md"), []byte("---\ntype: Note\ntitle: S\n---\nx\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, msg := impCall(t, s, fmt.Sprintf(`{"action":"commit","session":%q,"dry_run":true}`, session)); !strings.HasPrefix(msg, "dry_run:") {
		t.Fatalf("dry run on a dirty tree = %q", msg)
	}
}

// AC-import-session-29 AC-import-session-30: a gate refusal leaves HEAD and the
// session; the missing page is added and the second commit lands.
func TestImportCommitGateRefusalKeepsTheSession(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKB(t)
	s := impServer(t, k)
	session := impBegin(t, s)
	if msg := impAdd(t, s, session, impPage("imp/a", "imp/missing")); msg != "" {
		t.Fatal(msg)
	}
	head := dryGit(t, k.Root, "rev-parse", "HEAD")
	_, msg := impCall(t, s, fmt.Sprintf(`{"action":"commit","session":%q}`, session))
	if !strings.Contains(msg, "write_gate: refused") || !strings.Contains(msg, "broken_link") {
		t.Fatalf("commit = %q", msg)
	}
	impUntouched(t, k, head)
	if !impSessionOpen(k, session) {
		t.Fatal("a refused commit dropped the session")
	}
	if msg := impAdd(t, s, session, impPage("imp/missing", "")); msg != "" {
		t.Fatalf("add: %s", msg)
	}
	before := atoiT(t, remoteCommitCount(t, k.Root, "HEAD"))
	if _, msg := impCall(t, s, fmt.Sprintf(`{"action":"commit","session":%q}`, session)); msg != "" {
		t.Fatalf("second commit: %s", msg)
	}
	if got := atoiT(t, remoteCommitCount(t, k.Root, "HEAD")); got != before+1 {
		t.Fatalf("commits %d -> %d", before, got)
	}
	if impSessionOpen(k, session) {
		t.Fatal("the committed session is still on disk")
	}
}

// AC-import-session-30 (a failed commit keeps the session): a failure while
// the batch is applied leaves the KB untouched and the session open.
func TestImportCommitApplyFailureKeepsTheKBAndTheSession(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKB(t)
	s := impServer(t, k)
	session := impBegin(t, s)
	if msg := impAdd(t, s, session, impPage("imp/ok", ""), impPage("imp/zz", "")); msg != "" {
		t.Fatal(msg)
	}
	head := dryGit(t, k.Root, "rev-parse", "HEAD")
	// A directory where the page's file goes: the write cannot succeed.
	if err := os.MkdirAll(filepath.Join(k.DataRoot(), "imp", "zz.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, msg := impCall(t, s, fmt.Sprintf(`{"action":"commit","session":%q}`, session)); msg == "" {
		t.Fatal("the commit succeeded")
	}
	impUntouched(t, k, head)
	if _, err := k.ReadConcept("imp/ok"); err == nil {
		t.Fatal("a page of the failed commit is in the KB")
	}
	if !impSessionOpen(k, session) {
		t.Fatal("a failed commit dropped the session")
	}
}

// Wrong principal, unknown session and an empty one.
func TestImportCommitRefusesAForeignUnknownOrEmptySession(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKB(t)
	s := impServer(t, k)
	session := impBegin(t, s)
	if _, msg := impCall(t, s, fmt.Sprintf(`{"action":"commit","session":%q}`, session)); msg != "nothing staged" {
		t.Fatalf("empty = %q", msg)
	}
	if _, msg := impCall(t, s, `{"action":"commit","session":"imp-00000000000000000000000000000000"}`); msg != "unknown import session" {
		t.Fatalf("unknown = %q", msg)
	}
	other := auth.ContextWithPrincipal(context.Background(), auth.Principal{ID: "other", Policy: auth.Policy{Admin: true}})
	if r := s.callTool(other, "import_session", json.RawMessage(fmt.Sprintf(`{"action":"commit","session":%q}`, session))); !r.IsError || resultText(r) != "unknown import session" {
		t.Fatalf("foreign = %v", r)
	}
}

// The whole set is judged again at commit: a page that links to one the session
// deletes, written after the add, refuses the commit and keeps the session.
func TestImportCommitJudgesTheWholeSetAgain(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKB(t)
	s := impServer(t, k)
	if r := callTool(t, s, "concept_batch", `{"operations":[`+impPage("imp/x", "")+`,`+impPage("imp/y", "")+`]}`); r.IsError {
		t.Fatal(resultText(r))
	}
	session := impBegin(t, s)
	del := `{"op":"delete","id":"imp/x"}`
	if msg := impAdd(t, s, session, impPage("imp/a", ""), del); msg != "" {
		t.Fatal(msg)
	}
	// A page links to x after it was staged for deletion: the add judged the
	// KB of its moment, the commit judges the whole set again. The hash of x
	// is unchanged, so the stale check passes and the preflight refuses.
	linker := `{"op":"write","id":"imp/linker","frontmatter":{"type":"Note","title":"L"},"body":"# L\n\n[[imp/x]]\n","index_entry":true}`
	if r := callTool(t, s, "concept_batch", `{"operations":[`+linker+`]}`); r.IsError {
		t.Fatal(resultText(r))
	}
	_, msg := impCall(t, s, fmt.Sprintf(`{"action":"commit","session":%q}`, session))
	if !strings.Contains(msg, "inbound_links") || !strings.Contains(msg, "imp/x") {
		t.Fatalf("commit = %q", msg)
	}
	if !impSessionOpen(k, session) {
		t.Fatal("the session is gone")
	}
}

// The preflight of the whole set words a refusal with the chunk of the add.
func TestImportCommitLabelsAnOperationWithItsChunk(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	raws := []json.RawMessage{json.RawMessage(`{"op":"write","id":"imp/bad","body":"no frontmatter"}`)}
	caps := batchCaps{maxOps: importSessionMaxOps, maxBytes: importSessionMaxBytes,
		opLabel: func(int) string { return "chunk 2, operation 3 of 40" }}
	_, err := batchPreflight(authLocalContext(), k, raws, caps, nil)
	if err == nil || !strings.Contains(err.Error(), "chunk 2, operation 3 of 40 (imp/bad)") {
		t.Fatalf("refusal = %v", err)
	}
}

// A plan_hash from a dry run does not survive an add: the commit it would
// authorize is no longer the one that was previewed.
func TestImportCommitPlanHashCoversTheStagedOperations(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKB(t)
	s := impServer(t, k)
	session := impBegin(t, s)
	if msg := impAdd(t, s, session, impPage("imp/a", "")); msg != "" {
		t.Fatal(msg)
	}
	out, msg := impCall(t, s, fmt.Sprintf(`{"action":"commit","session":%q,"dry_run":true}`, session))
	if msg != "" {
		t.Fatal(msg)
	}
	hash := out["plan_hash"].(string)
	if msg := impAdd(t, s, session, `{"op":"expand","id":"imp/a"}`); msg != "" {
		t.Fatal(msg)
	}
	head := dryGit(t, k.Root, "rev-parse", "HEAD")
	if _, msg := impCall(t, s, fmt.Sprintf(`{"action":"commit","session":%q,"plan_hash":%q}`, session, hash)); !strings.HasPrefix(msg, "stale_plan:") {
		t.Fatalf("commit with the old plan_hash = %q", msg)
	}
	impUntouched(t, k, head)
}

// A type-narrowed token stages the creating write and its expand in one add;
// an add holding only the expand of a page an earlier chunk creates is judged
// without the creating write's type (the documented limitation).
func TestImportAddExpandJoiningAnEarlierChunkNeedsTheTypeInTheSameAdd(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	k.AuthName = "docs"
	policy := auth.Policy{Permissions: []auth.Permission{{KB: "docs", Write: true, Types: []string{"Note"}}}}
	create := `{"op":"write","id":"imp/a","frontmatter":{"type":"Note","title":"A"},"body":"x"}`
	expand := `{"op":"expand","id":"imp/a"}`
	add := func(ops string) error {
		return authorizeTool(policy, k, "docs", "import_session", json.RawMessage(`{"action":"add","session":"s","operations":[`+ops+`]}`))
	}
	if err := add(create + "," + expand); err != nil {
		t.Fatalf("create and expand in one add: %v", err)
	}
	if err := add(expand); err == nil {
		t.Fatal("an expand alone was judged with the creating write's type")
	}
}

// AC-import-session-32: the commit of a session at its limits holds the KB lock
// for work that does not grow with the page count (git runs and graph
// validations, counted) and, off Windows, under 20 seconds; the network
// excluded (this KB has no remote). D-new-import-commit-hold-counted amends
// D2798: the hosted Windows runner varies 7 to 34 s for the same commit.
// Ceilings of the counted work; set after measuring (see the test log line).
const (
	importCommitMaxGitRuns          = 40
	importCommitMaxGraphValidations = 8
)

func TestImportCommitHoldTime(t *testing.T) {
	if testing.Short() || raceEnabled {
		t.Skip("a timing test: not under -short or the race detector")
	}
	k, _ := setupGitKB(t)
	s := impServer(t, k)
	session := impBegin(t, s)
	bodyLen := importSessionMaxBytes/importSessionMaxOps - 400
	pad := strings.Repeat("lorem ipsum dolor ", bodyLen/18+1)[:bodyLen]
	perChunk := min(conceptBatchMaxOps, conceptBatchMaxTotalBytes/(bodyLen+200))
	var ops []string
	flush := func() {
		t.Helper()
		if len(ops) == 0 {
			return
		}
		if msg := impAdd(t, s, session, ops...); msg != "" {
			t.Fatal(msg)
		}
		ops = ops[:0]
	}
	for i := 0; i < importSessionMaxOps; i++ {
		body := fmt.Sprintf("# P%d\n\n[[anchor]]\n", i)
		if i+1 < importSessionMaxOps {
			body += fmt.Sprintf("\nNext: [[imp/h-%d]]\n", i+1)
		}
		b, _ := json.Marshal(map[string]any{"op": "write", "id": fmt.Sprintf("imp/h-%d", i),
			"frontmatter": map[string]any{"type": "Note", "title": fmt.Sprintf("P%d", i)}, "body": body + "\n" + pad, "index_entry": true})
		ops = append(ops, string(b))
		if len(ops) == perChunk {
			flush()
		}
	}
	flush()
	gitBefore, graphBefore := gitx.RunCount(), k.GraphValidations()
	start := time.Now()
	_, msg := impCall(t, s, fmt.Sprintf(`{"action":"commit","session":%q}`, session))
	held := time.Since(start)
	gitRuns, graphRuns := gitx.RunCount()-gitBefore, k.GraphValidations()-graphBefore
	t.Logf("commit of %d operations, %d bytes of body: %s, %d git runs, %d graph validations",
		importSessionMaxOps, importSessionMaxOps*bodyLen, held, gitRuns, graphRuns)
	if msg != "" {
		t.Fatal(msg)
	}
	// The work done under the lock, counted instead of timed. gitx.RunCount
	// sees only the git runs of the counted runner (runGitEnv), not the
	// direct exec paths, and is process-global: it holds because this test is
	// serial and the ceiling leaves a margin of 17 over the measured 23. The
	// graph-validation bound is the one that catches a lintWrittenOnce
	// regression (a pass per page, 125 or more against a measured 3).
	if gitRuns > importCommitMaxGitRuns {
		t.Fatalf("the commit ran git %d times under the lock, over %d: a call per page?", gitRuns, importCommitMaxGitRuns)
	}
	if graphRuns > importCommitMaxGraphValidations {
		t.Fatalf("the commit validated the graph %d times under the lock, over %d: a pass per page?", graphRuns, importCommitMaxGraphValidations)
	}
	// Wall clock only where it is steady: the hosted Windows runner measured
	// 7 to 34 s for the same commit (D-new-import-commit-hold-counted).
	if runtime.GOOS != "windows" && held > 20*time.Second {
		t.Fatalf("the commit held the lock for %s, over the budget of 20s", held)
	}
}

// A refused commit keeps the session and the corrected add replaces the
// staged page (D-new-import-session-add-replaces-staged): its chunk file goes, the old plan_hash is stale, the
// second commit lands, and the refusal speaks of add, not of concept_batch.
func TestImportCorrectedAddReplacesTheStagedPageThenCommits(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKB(t)
	s := impServer(t, k)
	session := impBegin(t, s)
	if msg := impAdd(t, s, session, impPage("imp/a", "imp/missing")); msg != "" {
		t.Fatal(msg)
	}
	_, msg := impCall(t, s, fmt.Sprintf(`{"action":"commit","session":%q}`, session))
	if !strings.Contains(msg, "write_gate: refused") || strings.Contains(msg, "concept_batch is atomic") || !strings.Contains(msg, "add the corrected pages") {
		t.Fatalf("commit = %q", msg)
	}
	out, msg := impCall(t, s, fmt.Sprintf(`{"action":"add","session":%q,"operations":[%s]}`, session, impPage("imp/a", "")))
	if msg != "" {
		t.Fatal(msg)
	}
	if r, _ := out["restaged"].([]interface{}); len(r) != 1 || r[0] != "imp/a" || out["staged_ops"].(float64) != 1 {
		t.Fatalf("add = %v", out)
	}
	chunks, _ := filepath.Glob(filepath.Join(importDirOf(k), session, "chunk-*.json"))
	if len(chunks) != 1 {
		t.Fatalf("chunk files after the replacement = %v", chunks)
	}
	dry, msg := impCall(t, s, fmt.Sprintf(`{"action":"commit","session":%q,"dry_run":true}`, session))
	if msg != "" {
		t.Fatal(msg)
	}
	hash := dry["plan_hash"].(string)
	if msg := impAdd(t, s, session, strings.Replace(impPage("imp/a", ""), "# imp/a", "# imp/a again", 1)); msg != "" {
		t.Fatal(msg)
	}
	if _, msg := impCall(t, s, fmt.Sprintf(`{"action":"commit","session":%q,"plan_hash":%q}`, session, hash)); !strings.HasPrefix(msg, "stale_plan:") {
		t.Fatalf("plan_hash after the replacement = %q", msg)
	}
	if _, msg := impCall(t, s, fmt.Sprintf(`{"action":"commit","session":%q}`, session)); msg != "" {
		t.Fatalf("commit after the correction: %s", msg)
	}
}

// A staged create replaced by a different create, with another staged page
// linking to it: the commit lands with no broken_link, and the old plan_hash
// is refused after the replacement.
func TestImportReplacedCreateKeepsLinksFromOtherStagedPages(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKB(t)
	s := impServer(t, k)
	session := impBegin(t, s)
	if msg := impAdd(t, s, session, impPage("imp/a", ""), impPage("imp/b", "imp/a")); msg != "" {
		t.Fatal(msg)
	}
	dry, msg := impCall(t, s, fmt.Sprintf(`{"action":"commit","session":%q,"dry_run":true}`, session))
	if msg != "" {
		t.Fatal(msg)
	}
	hash := dry["plan_hash"].(string)
	different := strings.Replace(impPage("imp/a", ""), "[[anchor]]", "[[anchor]]\\n\\nrewritten", 1)
	out, msg := impCall(t, s, fmt.Sprintf(`{"action":"add","session":%q,"operations":[%s]}`, session, different))
	if msg != "" {
		t.Fatal(msg)
	}
	if r, _ := out["restaged"].([]interface{}); len(r) != 1 || r[0] != "imp/a" || out["staged_ops"].(float64) != 2 {
		t.Fatalf("add = %v", out)
	}
	if _, msg := impCall(t, s, fmt.Sprintf(`{"action":"commit","session":%q,"plan_hash":%q}`, session, hash)); !strings.HasPrefix(msg, "stale_plan:") {
		t.Fatalf("old plan_hash = %q", msg)
	}
	_, msg = impCall(t, s, fmt.Sprintf(`{"action":"commit","session":%q}`, session))
	if msg != "" || strings.Contains(msg, "broken_link") {
		t.Fatalf("commit = %q", msg)
	}
	c, err := k.ReadConcept("imp/a")
	if err != nil || !strings.Contains(c.Body, "rewritten") {
		t.Fatalf("imp/a = %v, %v", c, err)
	}
}

// An expand of a live page staged alone is replaced by a corrected expand; an
// expand alone over a staged write is refused (it would drop the write).
func TestImportExpandReplacementRules(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKB(t)
	s := impServer(t, k)
	ctx := importCtx("token-a", false)
	for _, id := range []string{"imp/live", "imp/w"} {
		if res, err := toolConceptBatch(k, nil).Handler(ctx, json.RawMessage(fmt.Sprintf(`{"operations":[{"op":"write","id":%q,"frontmatter":{"type":"Note","title":"L"},"body":"live"}]}`, id))); err != nil || res.IsError {
			t.Fatalf("live write: %v %v", res, err)
		}
	}
	session := impBegin(t, s)
	if msg := impAdd(t, s, session, `{"op":"expand","id":"imp/live"}`); msg != "" {
		t.Fatal(msg)
	}
	out, msg := impCall(t, s, fmt.Sprintf(`{"action":"add","session":%q,"operations":[{"op":"expand","id":"imp/live","if_match":%q}]}`, session, readHash(t, k, "imp/live")))
	if msg != "" {
		t.Fatalf("corrected expand = %q", msg)
	}
	if r, _ := out["restaged"].([]interface{}); len(r) != 1 || r[0] != "imp/live" || out["staged_ops"].(float64) != 1 || !strings.Contains(out["note"].(string), "imp/live") {
		t.Fatalf("add = %v", out)
	}
	// A staged write over a live page, then an expand alone: refused.
	if msg := impAdd(t, s, session, fmt.Sprintf(`{"op":"write","id":"imp/w","if_match":%q,"frontmatter":{"type":"Note","title":"W"},"body":"staged"}`, readHash(t, k, "imp/w"))); msg != "" {
		t.Fatal(msg)
	}
	if msg := impAdd(t, s, session, `{"op":"expand","id":"imp/w"}`); !strings.Contains(msg, "duplicate id in import session: imp/w") {
		t.Fatalf("expand alone over a staged write = %q", msg)
	}
}
