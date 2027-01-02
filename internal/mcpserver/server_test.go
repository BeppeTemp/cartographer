package mcpserver

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/execbit"
	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/gitx/gitxtest"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/kbtest"
	"github.com/BeppeTemp/cartographer/internal/lint"
	"github.com/BeppeTemp/cartographer/internal/okf"
	"github.com/BeppeTemp/cartographer/internal/sqlindex"
)

// setupTestKB creates a temporary KB with minimal content for tests.
// setupTestKB takes a testing.TB so a benchmark can pass its own b: cleanup
// registered on a zero testing.T never runs and leaves the temp KB behind.
func setupTestKB(t testing.TB) *kb.KB {
	t.Helper()
	k := kbtest.New(t)
	// Registered after the directory's removal, so it runs before it.
	t.Cleanup(func() { waitReadRefresh(k) })

	// Create a test archive and concept under the data root.
	os.MkdirAll(filepath.Join(k.DataRoot(), "manutenzione"), 0o755)
	conceptContent := "---\ntype: Runbook\ntitle: Test Runbook\n---\n# Schema\nIl runbook di test.\n"
	os.WriteFile(filepath.Join(k.DataRoot(), "manutenzione", "test-runbook.md"), []byte(conceptContent), 0o644)

	return k
}

// forwardLinks writes, on disk, a page of the fixture's own map that already
// links the ids a test is about to create. The write gate (D907) refuses a new
// page nothing links to, and a test whose subject is not the gate gets its
// page reached this way instead of through a body that the test asserts on:
// the links are broken until the page exists, a finding the fixture had
// before the write and the write resolves.
func forwardLinks(t testing.TB, k *kb.KB, ids ...string) {
	t.Helper()
	var b strings.Builder
	b.WriteString("---\ntype: Note\ntitle: Forward links\n---\n# Forward links\n\n")
	for _, id := range ids {
		b.WriteString("- [[" + id + "]]\n")
	}
	abs := filepath.Join(k.DataRoot(), "manutenzione", "forward-links.md")
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

const initializedNotification = `{"jsonrpc":"2.0","method":"notifications/initialized"}`

// asMCPSession turns a bare message list into a valid MCP session: the SDK
// refuses every method until a client has initialized and confirmed with
// notifications/initialized, which these sequences predate — the hand-written
// dispatch had no session state to confirm.
//
// A sequence that never sends initialize gets a handshake prepended; prepended
// is reported so the caller can drop its response and keep the returned slice
// positionally aligned with the messages the test actually wrote.
func asMCPSession(messages []string) (out []string, prepended bool) {
	hasInit := false
	for _, m := range messages {
		if strings.Contains(m, `"method":"initialize"`) {
			hasInit = true
			break
		}
	}
	if !hasInit {
		out = append(out, `{"jsonrpc":"2.0","id":-1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"test","version":"0"}}}`, initializedNotification)
		prepended = true
	}
	for i, m := range messages {
		out = append(out, m)
		if !strings.Contains(m, `"method":"initialize"`) {
			continue
		}
		if i+1 < len(messages) && strings.Contains(messages[i+1], "notifications/initialized") {
			continue
		}
		out = append(out, initializedNotification)
	}
	return out, prepended
}

// runMCPSequence feeds the server a sequence of JSON-RPC messages and collects
// the responses, in order. Notifications (messages without an "id" field) get
// no response and are not counted.
//
// Requests are sent one at a time, each awaited before the next is written —
// which is what a real MCP client does, and what makes the returned slice
// positionally aligned with the requests. The SDK serves requests
// concurrently, so firing the whole batch and collecting afterwards (which the
// hand-written synchronous loop made safe) returns them interleaved.
//
// The pipe is also held open until the last response has arrived: in MCP stdio
// the client owns the pipe's lifetime and the server tears the session down on
// EOF.
func runMCPSequence(t *testing.T, s *Server, messages []string) []Response {
	t.Helper()

	// The SDK refuses every other method until the client has confirmed the
	// handshake with notifications/initialized, which most of these sequences
	// predate — the hand-written dispatch had no session state to confirm. It
	// is inserted here rather than in ~20 call sites because it says nothing
	// about what any individual test is checking.
	messages, prependedHandshake := asMCPSession(messages)

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()

	runDone := make(chan error, 1)
	go func() { runDone <- s.Run(inR, outW) }()

	dec := json.NewDecoder(outR)
	var responses []Response

	for _, m := range messages {
		if _, err := io.WriteString(inW, m+"\n"); err != nil {
			t.Fatalf("write request: %v", err)
		}
		var probe struct {
			ID json.RawMessage `json:"id"`
		}
		if err := json.Unmarshal([]byte(m), &probe); err == nil && len(probe.ID) == 0 {
			continue // notification: no response to wait for
		}

		type decoded struct {
			resp Response
			err  error
		}
		ch := make(chan decoded, 1)
		go func() {
			var resp Response
			err := dec.Decode(&resp)
			ch <- decoded{resp, err}
		}()

		for waiting := true; waiting; {
			select {
			case d := <-ch:
				if d.err != nil {
					t.Fatalf("decode response: %v", d.err)
				}
				if len(d.resp.ID) == 0 {
					// Server-initiated notification: keep reading.
					go func() {
						var resp Response
						err := dec.Decode(&resp)
						ch <- decoded{resp, err}
					}()
					continue
				}
				responses = append(responses, d.resp)
				waiting = false
			case <-time.After(gitxtest.Deadline(20 * time.Second)):
				t.Fatalf("timed out waiting for a response to %s", m)
			}
		}
	}

	inW.Close()
	<-runDone
	outW.Close()
	outR.Close()
	inR.Close()

	if prependedHandshake && len(responses) > 0 {
		responses = responses[1:]
	}
	return responses
}

// runMCPClient runs one complete stdio session as a named client: initialize,
// the initialized notification, then extra. Each call is a *distinct* client
// from the roster's point of view, which is what a separate connection is in
// MCP — a single session carries one client identity, agreed once at
// initialize, so several identities can no longer be pushed down one stream.
func runMCPClient(t *testing.T, s *Server, name, version string, extra ...string) []Response {
	t.Helper()
	msgs := []string{
		fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":%q,"version":%q}}}`, name, version),
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
	}
	return runMCPSequence(t, s, append(msgs, extra...))
}

func TestServer_Initialize(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("0.1.0-m1")
	RegisterKBTools(s, k, Deps{})

	initMsg := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{}}}`
	resps := runMCPSequence(t, s, []string{initMsg})

	if len(resps) != 1 {
		t.Fatalf("expected 1 response, received %d", len(resps))
	}
	resp := resps[0]
	if resp.Error != nil {
		t.Fatalf("initialize: unexpected error: %v", resp.Error)
	}
	if resp.Result == nil {
		t.Fatal("initialize: result nil")
	}
	resultBytes, _ := json.Marshal(resp.Result)
	var result map[string]interface{}
	json.Unmarshal(resultBytes, &result)

	if _, ok := result["protocolVersion"]; !ok {
		t.Error("initialize: protocolVersion missing in result")
	}
	if info, ok := result["serverInfo"].(map[string]interface{}); !ok || info["name"] != "cartographer" {
		t.Errorf("initialize: unexpected serverInfo: %v", result["serverInfo"])
	}
}

func TestServer_ToolsList(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("0.1.0-m1")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`,
	}
	resps := runMCPSequence(t, s, msgs)

	if len(resps) != 2 {
		t.Fatalf("expected 2 responses, received %d", len(resps))
	}

	listResp := resps[1]
	if listResp.Error != nil {
		t.Fatalf("tools/list: error: %v", listResp.Error)
	}

	resultBytes, _ := json.Marshal(listResp.Result)
	var result map[string]interface{}
	json.Unmarshal(resultBytes, &result)

	toolsRaw, ok := result["tools"]
	if !ok {
		t.Fatal("tools/list: 'tools' missing in result")
	}
	tools := toolsRaw.([]interface{})
	expectedTools := []string{
		"atlas_overview", "index_get", "concept_read", "log_tail",
		"concept_write", "concept_patch", "index_patch", "map_create", "concept_expand", "log_append", "snapshot", "validate",
		"map_list", "graph_neighbors", "search", "reindex",
		"lint", "commit_gate", "gate_check",
	}
	foundTools := map[string]bool{}
	for _, tRaw := range tools {
		tMap := tRaw.(map[string]interface{})
		foundTools[tMap["name"].(string)] = true
	}
	for _, expected := range expectedTools {
		if !foundTools[expected] {
			t.Errorf("tools/list: tool %q not found", expected)
		}
	}

	// D77 WP3: the pre-rename tool names must be gone, with no retrocompat
	// alias.
	for _, removed := range []string{"kb_overview", "archive_create", "dossier_create", "archive_list", "dossier_list"} {
		if foundTools[removed] {
			t.Errorf("tools/list: legacy tool %q must not be registered (D77 rename, no alias)", removed)
		}
	}
}

// TestServer_ToolsList_ReadOnlyHint verifies that tools/list annotates
// read-only tools (D76 WP2) with
// annotations.readOnlyHint=true, and omits it (or leaves it false) for
// write tools.
func TestServer_ToolsList_ReadOnlyHint(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("0.1.0-m1")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`,
	}
	resps := runMCPSequence(t, s, msgs)
	if len(resps) != 2 {
		t.Fatalf("expected 2 responses, received %d", len(resps))
	}
	listResp := resps[1]
	if listResp.Error != nil {
		t.Fatalf("tools/list: error: %v", listResp.Error)
	}

	resultBytes, _ := json.Marshal(listResp.Result)
	var result struct {
		Tools []struct {
			Name        string `json:"name"`
			Annotations *struct {
				ReadOnlyHint bool `json:"readOnlyHint"`
			} `json:"annotations"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(resultBytes, &result); err != nil {
		t.Fatalf("tools/list: decode: %v", err)
	}

	byName := map[string]bool{} // name -> readOnlyHint (true only if annotations present and true)
	for _, tool := range result.Tools {
		byName[tool.Name] = tool.Annotations != nil && tool.Annotations.ReadOnlyHint
	}

	for _, name := range []string{"concept_read", "search", "index_get"} {
		if hint, ok := byName[name]; !ok {
			t.Errorf("tools/list: tool %q not found", name)
		} else if !hint {
			t.Errorf("tools/list: tool %q: expected annotations.readOnlyHint=true", name)
		}
	}
	for _, name := range []string{"concept_write", "concept_patch", "index_patch"} {
		if hint, ok := byName[name]; !ok {
			t.Errorf("tools/list: tool %q not found", name)
		} else if hint {
			t.Errorf("tools/list: tool %q: expected no readOnlyHint=true (write tool)", name)
		}
	}
}

func TestServer_AtlasOverview(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("0.1.0-m1")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"atlas_overview","arguments":{}}}`,
	}
	resps := runMCPSequence(t, s, msgs)

	if len(resps) != 2 {
		t.Fatalf("expected 2 responses, received %d", len(resps))
	}

	callResp := resps[1]
	if callResp.Error != nil {
		t.Fatalf("atlas_overview: RPC error: %v", callResp.Error)
	}

	// Verify the result is a valid ToolResult with content.
	resultBytes, _ := json.Marshal(callResp.Result)
	var tr ToolResult
	if err := json.Unmarshal(resultBytes, &tr); err != nil {
		t.Fatalf("atlas_overview: result is not a ToolResult: %v", err)
	}
	if tr.IsError {
		t.Fatalf("atlas_overview: isError=true: %v", tr.Content)
	}
	if len(tr.Content) == 0 || tr.Content[0].Text == "" {
		t.Fatal("atlas_overview: empty content")
	}
	// setupTestKB creates a flat map ("manutenzione") with a concept file directly
	// inside it (no dossier subdirectory): the overview must report it as a concept,
	// not as 0 dossiers (regression for a flat-KB map being reported as empty).
	if !strings.Contains(tr.Content[0].Text, "**manutenzione** (1 concepts)") {
		t.Fatalf("atlas_overview: expected flat map concept count in output, got: %s", tr.Content[0].Text)
	}
}

func TestParseChangesSince(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, time.July, 24, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		input string
		want  time.Time
		valid bool
	}{
		{name: "default", want: now.Add(-7 * 24 * time.Hour), valid: true},
		{name: "rfc3339", input: "2026-07-22T10:30:00Z", want: time.Date(2026, time.July, 22, 10, 30, 0, 0, time.UTC), valid: true},
		{name: "days", input: "2d", want: now.Add(-48 * time.Hour), valid: true},
		{name: "hours", input: "48h", want: now.Add(-48 * time.Hour), valid: true},
		{name: "garbage", input: "tomorrow", valid: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseChangesSince(tc.input, now)
			if tc.valid {
				if err != nil || !got.Equal(tc.want) {
					t.Fatalf("parseChangesSince(%q) = %v, %v; want %v, nil", tc.input, got, err, tc.want)
				}
				return
			}
			if err == nil {
				t.Fatalf("parseChangesSince(%q) succeeded, want error", tc.input)
			}
		})
	}
}

func TestToolChangesSince(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	if !gitx.IsRepo(k.Root) {
		t.Skip("git not in PATH, skipping changes_since test")
	}

	// setupTestKB's initial commit is deliberately before this window. Keeping
	// the test commits in the near future makes the window independent of the
	// wall-clock instant at which the fixture was initialised.
	base := time.Now().UTC().Truncate(time.Second).Add(5 * time.Minute)
	if err := gitx.Commit(k.Root, "test: fixture", "Fixture", "fixture@example.test"); err != nil {
		t.Fatalf("commit fixture: %v", err)
	}
	commitAt := func(at time.Time, subject, author string) {
		t.Helper()
		err := gitx.Commit(k.Root, subject, author, strings.ToLower(strings.ReplaceAll(author, " ", "."))+"@example.test",
			"GIT_AUTHOR_DATE="+at.Format(time.RFC3339), "GIT_COMMITTER_DATE="+at.Format(time.RFC3339))
		if err != nil {
			t.Fatalf("commit %q: %v", subject, err)
		}
	}
	write := func(rel, content string) {
		t.Helper()
		path := filepath.Join(k.Root, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("MkdirAll %s: %v", rel, err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("WriteFile %s: %v", rel, err)
		}
	}

	// Make a local .cartographer path trackable so the test exercises its
	// explicit exclusion rather than git's usual info/exclude protection.
	if err := os.WriteFile(filepath.Join(k.Root, ".git", "info", "exclude"), nil, 0o644); err != nil {
		t.Fatalf("clear git exclude: %v", err)
	}
	write("data/changes/moved.md", "moved\n")
	write("data/changes/deleted.md", "deleted\n")
	write("data/changes/modified.md", "first\n")
	write("skills/example/SKILL.md", "skill\n")
	write(".cartographer/local.json", "{}\n")
	commitAt(base.Add(time.Minute), "concept_write: seed changes", "Alice")

	write("data/changes/modified.md", "second\n")
	if err := os.Remove(filepath.Join(k.Root, "data/changes/deleted.md")); err != nil {
		t.Fatalf("Remove deleted concept: %v", err)
	}
	write("data/log.md", "# Log\n\nchanged\n")
	commitAt(base.Add(2*time.Minute), "concept_patch: modified\n\nReason: incident 7 follow-up", "Bob")

	if err := os.Rename(filepath.Join(k.Root, "data/changes/moved.md"), filepath.Join(k.Root, "data/changes/renamed.md")); err != nil {
		t.Fatalf("Rename moved concept: %v", err)
	}
	commitAt(base.Add(3*time.Minute), "concept_move: renamed", "Carol")

	call := func(args string) changesSinceResult {
		t.Helper()
		tr, err := toolChangesSince(k).Handler(authLocalContext(), json.RawMessage(args))
		if err != nil || tr.IsError {
			t.Fatalf("changes_since %s: result=%+v err=%v", args, tr, err)
		}
		var result changesSinceResult
		if err := json.Unmarshal([]byte(tr.Content[0].Text), &result); err != nil {
			t.Fatalf("decode changes_since: %v; output=%s", err, tr.Content[0].Text)
		}
		return result
	}

	since := base.Format(time.RFC3339)
	result := call(fmt.Sprintf(`{"since":%q}`, since))
	if result.CommitCount != 3 || result.OtherChanges != 2 || result.Truncated {
		t.Errorf("summary = %+v, want 3 commits, 2 other changes, not truncated", result)
	}
	byID := map[string]changesSinceConcept{}
	for _, concept := range result.Concepts {
		byID[concept.ID] = concept
	}
	for id, want := range map[string]string{
		"changes/renamed":  "moved",
		"changes/deleted":  "deleted",
		"changes/modified": "modified",
	} {
		got, ok := byID[id]
		if !ok || got.Change != want {
			t.Errorf("concept %q = %+v, want change %q", id, got, want)
		}
	}
	if _, found := byID["changes/moved"]; found {
		t.Errorf("rename source must not be returned: %#v", byID["changes/moved"])
	}
	if got := byID["changes/modified"]; len(got.Authors) != 2 || got.Authors[0] != "Bob" || got.Authors[1] != "Alice" {
		t.Errorf("modified authors = %#v, want newest-first Bob and Alice", got.Authors)
	}

	if got := byID["changes/modified"].Reasons; len(got) != 1 || got[0] != "incident 7 follow-up" {
		t.Errorf("modified reasons = %#v, want [incident 7 follow-up]", got)
	}
	if got := byID["changes/renamed"].Reasons; len(got) != 0 {
		t.Errorf("renamed reasons = %#v, want none", got)
	}

	limited := call(fmt.Sprintf(`{"since":%q,"limit":2}`, since))
	if !limited.Truncated || len(limited.Concepts) != 2 {
		t.Errorf("limited result = %+v, want two concepts and truncated=true", limited)
	}
	empty := call(fmt.Sprintf(`{"since":%q}`, base.Add(24*time.Hour).Format(time.RFC3339)))
	if len(empty.Concepts) != 0 || empty.Note == "" {
		t.Errorf("empty window = %+v, want empty concepts and note", empty)
	}

	tr, err := toolChangesSince(k).Handler(authLocalContext(), json.RawMessage(`{"since":"tomorrow"}`))
	if err != nil || !tr.IsError || !strings.Contains(tr.Content[0].Text, "RFC3339") {
		t.Errorf("invalid since = %+v, %v; want accepted-format error", tr, err)
	}
}

func TestServer_Notification(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("0.1.0-m1")
	RegisterKBTools(s, k, Deps{})

	// Notifications (without id) must not generate a response.
	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"ping"}`,
	}
	resps := runMCPSequence(t, s, msgs)

	// Must be 2 responses (initialize + ping), not 3.
	if len(resps) != 2 {
		t.Fatalf("expected 2 responses (notification without response), received %d", len(resps))
	}
}

func TestServer_MethodNotFound(t *testing.T) {
	t.Parallel()
	s := New("0.1.0-m1")
	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"nonEsiste","params":{}}`,
	}
	resps := runMCPSequence(t, s, msgs)
	if len(resps) != 1 {
		t.Fatalf("expected 1 response, received %d", len(resps))
	}
	if resps[0].Error == nil || resps[0].Error.Code != ErrCodeMethodNotFound {
		t.Fatalf("expected method not found error: %v", resps[0])
	}
}

// decodeToolResult extracts the ToolResult from an RPC response and decodes it.
func decodeToolResult(t *testing.T, resp Response) ToolResult {
	t.Helper()
	if resp.Error != nil {
		t.Fatalf("unexpected RPC error: %v", resp.Error)
	}
	b, _ := json.Marshal(resp.Result)
	var tr ToolResult
	if err := json.Unmarshal(b, &tr); err != nil {
		t.Fatalf("decode ToolResult: %v", err)
	}
	return tr
}

func TestServer_ConceptWrite_Creazione(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("0.1.0-m1")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_write","arguments":{"id":"note/nuovo-concept","frontmatter":{"type":"Note","title":"Nuovo Concept"},"body":"# Titolo\n\nContenuto di prova.\n\n[[manutenzione/test-runbook]]\n"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"concept_read","arguments":{"id":"note/nuovo-concept"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)

	if len(resps) != 3 {
		t.Fatalf("expected 3 responses, received %d", len(resps))
	}

	// Verify concept_write returns content_hash without errors.
	tr := decodeToolResult(t, resps[1])
	if tr.IsError {
		t.Fatalf("concept_write: isError=true: %v", tr.Content)
	}
	if !strings.Contains(tr.Content[0].Text, "content_hash") {
		t.Errorf("concept_write: response does not contain content_hash: %s", tr.Content[0].Text)
	}

	// Verify the concept is readable.
	tr2 := decodeToolResult(t, resps[2])
	if tr2.IsError {
		t.Fatalf("concept_read: isError=true: %v", tr2.Content)
	}
	if !strings.Contains(tr2.Content[0].Text, "nuovo-concept") {
		t.Errorf("concept_read: response does not contain expected id: %s", tr2.Content[0].Text)
	}
}

// --- concept_read: outline / section-not-found / size guard (D78) ---

func TestServer_ConceptRead_Outline(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("0.1.0-m1")
	RegisterKBTools(s, k, Deps{})

	body := "# Uno\n\nContenuto uno.\n\n## Sotto\n\nDettaglio.\n\n# Due\n\nContenuto due.\n\n\n[[manutenzione/test-runbook]]\n"
	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_write","arguments":{"id":"note/outline-test","frontmatter":{"type":"Note","title":"Uno"},"body":%q}}}`, body),
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"concept_read","arguments":{"id":"note/outline-test","outline":true}}}`,
	}
	resps := runMCPSequence(t, s, msgs)
	if len(resps) != 3 {
		t.Fatalf("expected 3 responses, received %d", len(resps))
	}
	if tr := decodeToolResult(t, resps[1]); tr.IsError {
		t.Fatalf("concept_write: isError=true: %v", tr.Content)
	}

	tr := decodeToolResult(t, resps[2])
	if tr.IsError {
		t.Fatalf("concept_read outline: isError=true: %v", tr.Content)
	}
	text := tr.Content[0].Text
	for _, want := range []string{"\"outline\"", "\"Uno\"", "\"Sotto\"", "\"Due\"", "\"body_bytes\""} {
		if !strings.Contains(text, want) {
			t.Errorf("concept_read outline: expected %s in response: %s", want, text)
		}
	}
	if strings.Contains(text, "\"content\"") {
		t.Errorf("concept_read outline: must not include full content: %s", text)
	}
}

func TestServer_ConceptRead_SectionNotFound_ListsHeadings(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("0.1.0-m1")
	RegisterKBTools(s, k, Deps{})

	body := "# Uno\n\nContenuto uno.\n\n# Due\n\nContenuto due.\n\n\n[[manutenzione/test-runbook]]\n"
	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_write","arguments":{"id":"note/section-test","frontmatter":{"type":"Note","title":"Uno"},"body":%q}}}`, body),
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"concept_read","arguments":{"id":"note/section-test","section":"# NonEsiste"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)
	if len(resps) != 3 {
		t.Fatalf("expected 3 responses, received %d", len(resps))
	}
	if tr := decodeToolResult(t, resps[1]); tr.IsError {
		t.Fatalf("concept_write: isError=true: %v", tr.Content)
	}

	tr := decodeToolResult(t, resps[2])
	if !tr.IsError {
		t.Fatal("concept_read section not found: expected isError=true")
	}
	errText := tr.Content[0].Text
	if !strings.Contains(errText, "# Uno") || !strings.Contains(errText, "# Due") {
		t.Errorf("concept_read section not found: error must list available headings, got: %s", errText)
	}
}

func TestServer_ConceptRead_SizeGuard_OutlineThenFull(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("0.1.0-m1")
	RegisterKBTools(s, k, Deps{})

	big := "# Grande\n\n" + strings.Repeat("a", conceptReadSizeGuard+1) + "\n"
	// Written on disk: this test is about what concept_read does with a big one.
	writeTestConcept(t, k, "note/big", big)
	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_read","arguments":{"id":"note/big"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"concept_read","arguments":{"id":"note/big","full":true}}}`,
	}
	resps := runMCPSequence(t, s, msgs)
	if len(resps) != 3 {
		t.Fatalf("expected 3 responses, received %d", len(resps))
	}
	trGuarded := decodeToolResult(t, resps[1])
	if trGuarded.IsError {
		t.Fatalf("concept_read (guarded): isError=true: %v", trGuarded.Content)
	}
	guardedText := trGuarded.Content[0].Text
	if !strings.Contains(guardedText, "\"outline\"") || !strings.Contains(guardedText, "\"note\"") {
		t.Errorf("concept_read over size guard: expected outline+note, got: %s", guardedText)
	}
	if strings.Contains(guardedText, strings.Repeat("a", 100)) {
		t.Errorf("concept_read over size guard: must not include the full body")
	}

	trFull := decodeToolResult(t, resps[2])
	if trFull.IsError {
		t.Fatalf("concept_read full=true: isError=true: %v", trFull.Content)
	}
	if !strings.Contains(trFull.Content[0].Text, strings.Repeat("a", 100)) {
		t.Errorf("concept_read full=true: expected full body content")
	}
}

// --- concept_read: the full response carries the concept once (D185) ---

func TestServer_ConceptRead_FullResponse_ContentIsOptIn(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("0.1.0-m1")
	RegisterKBTools(s, k, Deps{})

	body := "# Uno\n\nContenuto uno.\n\n\n[[manutenzione/test-runbook]]\n"
	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_write","arguments":{"id":"note/once","frontmatter":{"type":"Note","title":"Once"},"body":%q}}}`, body),
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"concept_read","arguments":{"id":"note/once"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"concept_read","arguments":{"id":"note/once","with_content":true}}}`,
	}
	resps := runMCPSequence(t, s, msgs)
	if len(resps) != 4 {
		t.Fatalf("expected 4 responses, received %d", len(resps))
	}
	if tr := decodeToolResult(t, resps[1]); tr.IsError {
		t.Fatalf("concept_write: isError=true: %v", tr.Content)
	}

	decode := func(tr ToolResult) map[string]any {
		t.Helper()
		if tr.IsError {
			t.Fatalf("concept_read: isError=true: %v", tr.Content)
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(tr.Content[0].Text), &m); err != nil {
			t.Fatalf("decode concept_read result: %v", err)
		}
		return m
	}

	byDefault := decode(decodeToolResult(t, resps[2]))
	if _, ok := byDefault["content"]; ok {
		t.Errorf("concept_read: 'content' must be opt-in, got it by default: %v", byDefault)
	}
	for _, want := range []string{"body", "content_hash", "frontmatter"} {
		if _, ok := byDefault[want]; !ok {
			t.Errorf("concept_read: missing %q in default response: %v", want, byDefault)
		}
	}
	if _, ok := byDefault["frontmatter_raw"]; ok {
		t.Errorf("concept_read: frontmatter_raw sent next to a parsed frontmatter (D1185): %v", byDefault)
	}

	withContent := decode(decodeToolResult(t, resps[3]))
	content, ok := withContent["content"].(string)
	if !ok {
		t.Fatalf("concept_read with_content: missing 'content': %v", withContent)
	}
	// content is the exact bytes on disk — that is the only reason to ask for
	// it, and the reason it stays available at all.
	raw, err := k.ReadRaw("note/once.md")
	if err != nil {
		t.Fatalf("ReadRaw: %v", err)
	}
	if content != raw {
		t.Errorf("concept_read with_content: content is not the file's bytes\ngot:  %q\nwant: %q", content, raw)
	}
	if _, ok := withContent["body"]; ok {
		t.Errorf("concept_read with_content: 'body' must be omitted (the concept would travel twice): %v", withContent)
	}
	for _, want := range []string{"content_hash", "frontmatter"} {
		if _, ok := withContent[want]; !ok {
			t.Errorf("concept_read with_content: missing %q: %v", want, withContent)
		}
	}
}

func TestServer_ConceptRead_WithContent_IgnoredByOtherBranches(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("0.1.0-m1")
	RegisterKBTools(s, k, Deps{})

	body := "# Uno\n\nContenuto uno.\n\n\n[[manutenzione/test-runbook]]\n"
	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_write","arguments":{"id":"note/branches","frontmatter":{"type":"Note","title":"Uno"},"body":%q}}}`, body),
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"concept_read","arguments":{"id":"note/branches","outline":true,"with_content":true}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"concept_read","arguments":{"id":"note/branches","section":"# Uno","with_content":true}}}`,
	}
	resps := runMCPSequence(t, s, msgs)
	if len(resps) != 4 {
		t.Fatalf("expected 4 responses, received %d", len(resps))
	}

	trOutline := decodeToolResult(t, resps[2])
	if trOutline.IsError {
		t.Fatalf("concept_read outline: isError=true: %v", trOutline.Content)
	}
	var outline map[string]any
	if err := json.Unmarshal([]byte(trOutline.Content[0].Text), &outline); err != nil {
		t.Fatalf("decode outline: %v", err)
	}
	if _, ok := outline["content"]; ok {
		t.Errorf("outline response must not gain 'content' from with_content: %v", outline)
	}

	// The section branch has always carried its own 'content' (the extracted
	// section, not the whole concept) — with_content must not change it.
	trSection := decodeToolResult(t, resps[3])
	if trSection.IsError {
		t.Fatalf("concept_read section: isError=true: %v", trSection.Content)
	}
	var section map[string]any
	if err := json.Unmarshal([]byte(trSection.Content[0].Text), &section); err != nil {
		t.Fatalf("decode section: %v", err)
	}
	if got := section["content"].(string); strings.Contains(got, "---") {
		t.Errorf("section response must stay the section, not the whole concept: %q", got)
	}
	if _, ok := section["body"]; ok {
		t.Errorf("section response must not gain 'body': %v", section)
	}
}

func TestServer_ConceptWrite_StaleWrite(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("0.1.0-m1")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		// First write without if_match.
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_write","arguments":{"id":"note/concept-stale","frontmatter":{"type":"Note"},"body":"# Corpo\n\n[[manutenzione/test-runbook]]\n"}}}`,
		// Second write with wrong if_match.
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"concept_write","arguments":{"id":"note/concept-stale","frontmatter":{"type":"Note"},"body":"# Aggiornato\n\n[[manutenzione/test-runbook]]\n","if_match":"hash-sbagliato-xyz"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)

	if len(resps) != 3 {
		t.Fatalf("expected 3 responses, received %d", len(resps))
	}

	// Verify first write OK.
	tr := decodeToolResult(t, resps[1])
	if tr.IsError {
		t.Fatalf("first concept_write: unexpected isError=true: %v", tr.Content)
	}

	// Verify second write fails with stale_write.
	tr2 := decodeToolResult(t, resps[2])
	if !tr2.IsError {
		t.Fatal("concept_write with wrong if_match: expected isError=true")
	}
	if !strings.Contains(tr2.Content[0].Text, "stale_write") {
		t.Errorf("concept_write: message does not contain 'stale_write': %s", tr2.Content[0].Text)
	}
}

func TestServer_ConceptDelete(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("0.1.0-m1")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_write","arguments":{"id":"note/da-cancellare","frontmatter":{"type":"Note","title":"Da Cancellare"},"body":"# Corpo\n\n[[manutenzione/test-runbook]]\n"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"concept_delete","arguments":{"id":"note/da-cancellare"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"concept_read","arguments":{"id":"note/da-cancellare"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)

	if len(resps) != 4 {
		t.Fatalf("expected 4 responses, received %d", len(resps))
	}

	if tr := decodeToolResult(t, resps[1]); tr.IsError {
		t.Fatalf("concept_write: unexpected isError=true: %v", tr.Content)
	}

	trDelete := decodeToolResult(t, resps[2])
	if trDelete.IsError {
		t.Fatalf("concept_delete: unexpected isError=true: %v", trDelete.Content)
	}
	if !strings.Contains(trDelete.Content[0].Text, "deleted note/da-cancellare") {
		t.Errorf("concept_delete: unexpected message: %s", trDelete.Content[0].Text)
	}
	if strings.Contains(trDelete.Content[0].Text, "Warning") {
		t.Errorf("concept_delete: no inbound links, expected no warning: %s", trDelete.Content[0].Text)
	}

	trRead := decodeToolResult(t, resps[3])
	if !trRead.IsError {
		t.Fatal("concept_read after concept_delete: expected isError=true (concept removed)")
	}

	if _, err := os.Stat(filepath.Join(k.DataRoot(), "note", "da-cancellare.md")); !os.IsNotExist(err) {
		t.Errorf("concept_delete: file still present on disk, err=%v", err)
	}
}

func TestServer_ConceptDelete_StaleWrite(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("0.1.0-m1")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_write","arguments":{"id":"note/stale-delete","frontmatter":{"type":"Note"},"body":"# Corpo\n\n[[manutenzione/test-runbook]]\n"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"concept_delete","arguments":{"id":"note/stale-delete","if_match":"hash-sbagliato-xyz"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)

	if len(resps) != 3 {
		t.Fatalf("expected 3 responses, received %d", len(resps))
	}

	if tr := decodeToolResult(t, resps[1]); tr.IsError {
		t.Fatalf("concept_write: unexpected isError=true: %v", tr.Content)
	}

	trDelete := decodeToolResult(t, resps[2])
	if !trDelete.IsError {
		t.Fatal("concept_delete with wrong if_match: expected isError=true")
	}
	if !strings.Contains(trDelete.Content[0].Text, "stale_write") {
		t.Errorf("concept_delete: message does not contain 'stale_write': %s", trDelete.Content[0].Text)
	}

	if _, err := os.Stat(filepath.Join(k.DataRoot(), "note", "stale-delete.md")); err != nil {
		t.Errorf("concept_delete: file should still be present after stale_write rejection, err=%v", err)
	}
}

func TestServer_ConceptDelete_ReservedAndNotFound(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("0.1.0-m1")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_delete","arguments":{"id":"index"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"concept_delete","arguments":{"id":"note/non-esiste"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)

	if len(resps) != 3 {
		t.Fatalf("expected 3 responses, received %d", len(resps))
	}

	trReserved := decodeToolResult(t, resps[1])
	if !trReserved.IsError {
		t.Fatal("concept_delete on reserved file (index): expected isError=true")
	}

	trNotFound := decodeToolResult(t, resps[2])
	if !trNotFound.IsError {
		t.Fatal("concept_delete on nonexistent concept: expected isError=true")
	}
	if !strings.Contains(trNotFound.Content[0].Text, "not found") {
		t.Errorf("concept_delete: expected 'not found' message: %s", trNotFound.Content[0].Text)
	}
}

func TestServer_MapCreate(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("0.1.0-m1")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"map_create","arguments":{"name":"test-map","title":"Test Map","kind":"map"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)

	if len(resps) != 2 {
		t.Fatalf("expected 2 responses, received %d", len(resps))
	}

	tr := decodeToolResult(t, resps[1])
	if tr.IsError {
		t.Fatalf("map_create: isError=true: %v", tr.Content)
	}
	if !strings.Contains(tr.Content[0].Text, "created") {
		t.Errorf("map_create: response does not contain 'created': %s", tr.Content[0].Text)
	}
}

func TestServer_MapCreate_Journal(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("0.1.0-m1")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"map_create","arguments":{"name":"incidents","title":"Incidents","kind":"journal"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)

	if len(resps) != 2 {
		t.Fatalf("expected 2 responses, received %d", len(resps))
	}

	tr := decodeToolResult(t, resps[1])
	if tr.IsError {
		t.Fatalf("map_create: isError=true: %v", tr.Content)
	}
	content, err := k.ReadRaw("incidents/_map.md")
	if err != nil {
		t.Fatalf("ReadRaw incidents/_map.md: %v", err)
	}
	if !strings.Contains(content, "kind: journal") {
		t.Errorf("map_create: expected kind: journal in _map.md, got: %q", content)
	}
}

func TestServer_MapCreate_Contract(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	resps := runMCPSequence(t, s, []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"map_create","arguments":{"name":"contract-map","title":"Contract","required_fields":{"*":["timestamp","timestamp"],"Runbook":["provenance"]}}}}`,
	})
	tr := decodeToolResult(t, resps[1])
	if tr.IsError {
		t.Fatalf("map_create: %v", tr.Content)
	}
	content, err := k.ReadRaw("contract-map/_map.md")
	if err != nil || !strings.Contains(content, "required_fields.*: [timestamp]") || !strings.Contains(content, "required_fields.Runbook: [provenance]") || strings.Contains(content, "require_index_entry") {
		t.Fatalf("contract descriptor = %q, %v", content, err)
	}
}

func TestServer_MapCreateUpdate_FieldValues(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	resps := runMCPSequence(t, s, []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"map_create","arguments":{"name":"fv-map","title":"FV","field_values":{"*":{"status":["active","draft"]},"Incident":{"outcome":["open","resolved"]}},"forbidden_fields":["state"]}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"map_update","arguments":{"map":"fv-map","field_values":{"*":{"status":["active"]},"Incident":{"outcome":["open","resolved"]}},"forbidden_fields":[],"reason":"the state field is allowed again"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"map_create","arguments":{"name":"fv-bad","title":"Bad","field_values":{"*":{"status":[]}}}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"map_update","arguments":{"map":"fv-map","field_values":{"T":{"a.b":["x"]}}}}}`,
	})
	if tr := decodeToolResult(t, resps[1]); tr.IsError {
		t.Fatalf("map_create: %v", tr.Content)
	}
	tr := decodeToolResult(t, resps[2])
	if tr.IsError || !strings.Contains(tr.Content[0].Text, `"field_values"`) || !strings.Contains(tr.Content[0].Text, `"outcome"`) {
		t.Fatalf("map_update: %v", tr.Content)
	}
	content, _ := k.ReadRaw("fv-map/_map.md")
	if !strings.Contains(content, "field_values.*.status: [active]") || !strings.Contains(content, "field_values.Incident.outcome: [open, resolved]") || strings.Contains(content, "forbidden_fields") {
		t.Fatalf("descriptor = %q", content)
	}
	for _, r := range resps[3:] {
		if !decodeToolResult(t, r).IsError {
			t.Fatalf("malformed field_values accepted: %v", r)
		}
	}
}

func TestServer_MapCreate_RejectsEmptyContractNames(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	resps := runMCPSequence(t, s, []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"map_create","arguments":{"name":"bad-field","title":"Bad","required_fields":{"*":[" "]}}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"map_create","arguments":{"name":"bad-type","title":"Bad","required_fields":{" ":["owner"]}}}}`,
	})
	for _, response := range resps[1:] {
		if result := decodeToolResult(t, response); !result.IsError {
			t.Fatalf("map_create accepted an empty contract name: %#v", result)
		}
	}
}

// TestServer_MapDelete_NonEmpty verifies that map_delete refuses to remove a
// map that still holds concepts, and the error lists them (D88 WP2).
func TestServer_MapDelete_NonEmpty(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("0.1.0-m1")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"map_create","arguments":{"name":"test-map-nonempty","title":"Test Map","kind":"map"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"concept_batch","arguments":{"operations":[{"op":"write","id":"test-map-nonempty/keeper","frontmatter":{"type":"Note","title":"Keeper"},"body":"# Corpo\n\n[[manutenzione/test-runbook]]\n","index_entry":true}]}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"map_delete","arguments":{"map":"test-map-nonempty"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)

	if tr := decodeToolResult(t, resps[1]); tr.IsError {
		t.Fatalf("map_create: unexpected isError=true: %v", tr.Content)
	}
	if tr := decodeToolResult(t, resps[2]); tr.IsError {
		t.Fatalf("concept_write: unexpected isError=true: %v", tr.Content)
	}

	trDelete := decodeToolResult(t, resps[3])
	if !trDelete.IsError {
		t.Fatal("map_delete on non-empty map: expected isError=true")
	}
	if !strings.Contains(trDelete.Content[0].Text, "test-map-nonempty/keeper") {
		t.Errorf("map_delete: expected error to list the remaining concept: %s", trDelete.Content[0].Text)
	}

	if _, err := os.Stat(filepath.Join(k.DataRoot(), "test-map-nonempty")); err != nil {
		t.Errorf("map_delete: map directory should still be present after refusal, err=%v", err)
	}
}

func TestServer_ConceptExpand(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("0.1.0-m1")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_write","arguments":{"id":"manutenzione/rotazione-cert","frontmatter":{"type":"note","title":"Rotazione Cert"},"body":"Body.\n\n[[manutenzione/test-runbook]]\n"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"concept_expand","arguments":{"id":"manutenzione/rotazione-cert"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"concept_read","arguments":{"id":"manutenzione/rotazione-cert"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)

	if len(resps) != 4 {
		t.Fatalf("expected 4 responses, received %d", len(resps))
	}

	trExpand := decodeToolResult(t, resps[2])
	if trExpand.IsError {
		t.Fatalf("concept_expand: isError=true: %v", trExpand.Content)
	}
	if !strings.Contains(trExpand.Content[0].Text, "expanded") {
		t.Errorf("concept_expand: expected 'expanded' in response: %s", trExpand.Content[0].Text)
	}

	trRead := decodeToolResult(t, resps[3])
	if trRead.IsError {
		t.Fatalf("concept_read after expand: isError=true: %v", trRead.Content)
	}
	if !strings.Contains(trRead.Content[0].Text, "Rotazione Cert") {
		t.Errorf("concept_read after expand: content not preserved: %s", trRead.Content[0].Text)
	}

	if _, err := k.ReadRaw("manutenzione/rotazione-cert/index.md"); err != nil {
		t.Errorf("expected manutenzione/rotazione-cert/index.md to exist: %v", err)
	}
}

func TestServer_ConceptExpand_AlreadyExpanded(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("0.1.0-m1")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_write","arguments":{"id":"manutenzione/rotazione-cert","frontmatter":{"type":"note","title":"Rotazione Cert"},"body":"Body.\n\n[[manutenzione/test-runbook]]\n"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"concept_expand","arguments":{"id":"manutenzione/rotazione-cert"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"concept_expand","arguments":{"id":"manutenzione/rotazione-cert"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)

	if len(resps) != 4 {
		t.Fatalf("expected 4 responses, received %d", len(resps))
	}
	tr := decodeToolResult(t, resps[3])
	if !tr.IsError {
		t.Fatal("concept_expand on an already-expanded concept: expected isError=true")
	}
	if !strings.Contains(tr.Content[0].Text, "already_expanded") {
		t.Errorf("concept_expand: expected 'already_expanded': %s", tr.Content[0].Text)
	}
}

func TestServer_ConceptExpand_Child_Error(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("0.1.0-m1")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_write","arguments":{"id":"manutenzione/rotazione-cert/step1","frontmatter":{"type":"note","title":"Step 1"},"body":"Body.\n"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"concept_expand","arguments":{"id":"manutenzione/rotazione-cert/step1"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)

	if len(resps) != 3 {
		t.Fatalf("expected 3 responses, received %d", len(resps))
	}
	tr := decodeToolResult(t, resps[2])
	if !tr.IsError {
		t.Fatal("concept_expand on a 3-segment (child) id: expected isError=true")
	}
}

func TestServer_LogAppend(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("0.1.0-m1")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"log_append","arguments":{"entry":"voce-di-test-univoca-123"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"log_tail","arguments":{"n":5}}}`,
	}
	resps := runMCPSequence(t, s, msgs)

	if len(resps) != 3 {
		t.Fatalf("expected 3 responses, received %d", len(resps))
	}

	tr := decodeToolResult(t, resps[1])
	if tr.IsError {
		t.Fatalf("log_append: isError=true: %v", tr.Content)
	}

	// Verify log_tail contains the just-inserted entry.
	tr2 := decodeToolResult(t, resps[2])
	if tr2.IsError {
		t.Fatalf("log_tail: isError=true: %v", tr2.Content)
	}
	if !strings.Contains(tr2.Content[0].Text, "voce-di-test-univoca-123") {
		t.Errorf("log_tail: entry not found in log: %s", tr2.Content[0].Text)
	}
}

func TestServer_LogTail_PathPrefixedEntries(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("0.1.0-m1")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"log_append","arguments":{"entry":"voce-manutenzione-univoca","path":"manutenzione"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"log_tail","arguments":{"path":"manutenzione","n":5}}}`,
	}
	resps := runMCPSequence(t, s, msgs)
	if len(resps) != 3 {
		t.Fatalf("expected 3 responses, received %d", len(resps))
	}
	if tr := decodeToolResult(t, resps[1]); tr.IsError {
		t.Fatalf("log_append: isError=true: %v", tr.Content)
	}

	tr := decodeToolResult(t, resps[2])
	if tr.IsError {
		t.Fatalf("log_tail: isError=true: %v", tr.Content)
	}
	if !strings.Contains(tr.Content[0].Text, "voce-manutenzione-univoca") {
		t.Errorf("log_tail(path=manutenzione): entry not found: %s", tr.Content[0].Text)
	}
}

func TestServer_LogTail_EmptyReturnsNote(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("0.1.0-m1")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"log_tail","arguments":{"path":"nessuna-voce-qui"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)
	if len(resps) != 2 {
		t.Fatalf("expected 2 responses, received %d", len(resps))
	}

	tr := decodeToolResult(t, resps[1])
	if tr.IsError {
		t.Fatalf("log_tail: isError=true: %v", tr.Content)
	}
	text := tr.Content[0].Text
	if !strings.Contains(text, "\"entries\":0") || !strings.Contains(text, "\"note\"") {
		t.Errorf("log_tail without entries: expected a JSON note, got: %s", text)
	}
}

func TestServer_Validate(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	// Manually write a concept without the required type field.
	badContent := "---\ntitle: Senza Tipo\n---\n# Corpo\n"
	os.WriteFile(filepath.Join(k.DataRoot(), "manutenzione", "senza-tipo.md"), []byte(badContent), 0o644)

	s := New("0.1.0-m1")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"validate","arguments":{}}}`,
	}
	resps := runMCPSequence(t, s, msgs)

	if len(resps) != 2 {
		t.Fatalf("expected 2 responses, received %d", len(resps))
	}

	// validate always returns textResult (not errorResult) — validation errors
	// are application results, not tool errors.
	tr := decodeToolResult(t, resps[1])
	if tr.IsError {
		t.Fatal("validate: expected isError=false (validation errors are application results)")
	}
	if !strings.Contains(tr.Content[0].Text, "senza-tipo.md") {
		t.Errorf("validate: output does not contain expected error: %s", tr.Content[0].Text)
	}
}

// D135: semantic and hybrid search are gone. The schema no longer offers a
// mode, and a stale caller that still passes one gets an error instead of
// keyword results it did not ask for.
func TestSearch_RemovedModeArgumentsRejected(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	search := toolSearch(k, newSearchReconciler(k, nil), nil, nil, Deps{})
	if strings.Contains(string(search.InputSchema), `"mode"`) || strings.Contains(string(search.InputSchema), "use_semantic") {
		t.Fatalf("search schema still offers the removed arguments: %s", search.InputSchema)
	}

	for _, args := range []string{
		`{"query":"runbook","mode":"semantic"}`,
		`{"query":"runbook","mode":"hybrid"}`,
		`{"query":"runbook","mode":"keyword"}`,
		`{"query":"runbook","use_semantic":true}`,
	} {
		result, err := search.Handler(authLocalContext(), json.RawMessage(args))
		if err != nil {
			t.Fatalf("search %s: %v", args, err)
		}
		if !result.IsError || !strings.Contains(result.Content[0].Text, "have been removed") {
			t.Fatalf("search %s: expected a rejection, got %+v", args, result)
		}
	}

	// Only query/scope: still the ordinary keyword search.
	result, err := search.Handler(authLocalContext(), json.RawMessage(`{"query":"runbook"}`))
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if result.IsError || !strings.Contains(result.Content[0].Text, `"mode":"keyword"`) {
		t.Fatalf("plain keyword search got %+v", result)
	}
}

func TestServer_Search(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("0.3.0-m3")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"search","arguments":{"query":"runbook"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)

	if len(resps) != 2 {
		t.Fatalf("expected 2 responses, received %d", len(resps))
	}

	tr := decodeToolResult(t, resps[1])
	if tr.IsError {
		t.Fatalf("search: isError=true: %v", tr.Content)
	}
	if !strings.Contains(tr.Content[0].Text, "test-runbook") {
		t.Errorf("search: expected 'test-runbook' in results: %s", tr.Content[0].Text)
	}
}

func TestServer_SearchNoResults(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("0.3.0-m3")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"search","arguments":{"query":"nonexistentkeyword"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)

	tr := decodeToolResult(t, resps[1])
	if tr.IsError {
		t.Fatalf("search: isError=true: %v", tr.Content)
	}
	if !strings.Contains(tr.Content[0].Text, `"count":0`) {
		t.Errorf("search: expected count 0: %s", tr.Content[0].Text)
	}
}

func TestServer_SearchScope(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	// Add a concept outside the manutenzione archive.
	os.MkdirAll(filepath.Join(k.DataRoot(), "notes"), 0o755)
	os.WriteFile(filepath.Join(k.DataRoot(), "notes", "test-runbook.md"),
		[]byte("---\ntype: Note\n---\n# Another Runbook\n"), 0o644)

	s := New("0.3.0-m3")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"search","arguments":{"query":"runbook","scope":"manutenzione/"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)

	tr := decodeToolResult(t, resps[1])
	if tr.IsError {
		t.Fatalf("search scope: isError=true: %v", tr.Content)
	}
	if !strings.Contains(tr.Content[0].Text, "manutenzione/test-runbook") {
		t.Errorf("search scope: expected manutenzione hit: %s", tr.Content[0].Text)
	}
	if strings.Contains(tr.Content[0].Text, "notes/test-runbook") {
		t.Errorf("search scope: should NOT contain notes/ hit: %s", tr.Content[0].Text)
	}
}

// D136: the full rebuild lives in reindex(full=true) and works with no
// SQLite index, exactly as index_rebuild did. Since D245 a file added outside
// MCP is already found before any reindex; the rebuild keeps finding it.
func TestServer_ReindexFull(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("0.3.0-m3")
	RegisterKBTools(s, k, Deps{})

	// Add a new concept after initial index build.
	os.WriteFile(filepath.Join(k.DataRoot(), "manutenzione", "new-concept.md"),
		[]byte("---\ntype: Note\n---\n# Fresh Concept\nkeyword42\n"), 0o644)

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		// Before rebuild: already found (D245).
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"search","arguments":{"query":"keyword42"}}}`,
		// Rebuild.
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"reindex","arguments":{"full":true}}}`,
		// After rebuild: should find the new concept.
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"search","arguments":{"query":"keyword42"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)

	if len(resps) != 4 {
		t.Fatalf("expected 4 responses, received %d", len(resps))
	}

	tr1 := decodeToolResult(t, resps[1])
	if tr1.IsError || !strings.Contains(tr1.Content[0].Text, "new-concept") {
		t.Errorf("search before rebuild: expected 'new-concept': %+v", tr1)
	}

	// Rebuild OK.
	tr2 := decodeToolResult(t, resps[2])
	if tr2.IsError {
		t.Fatalf("reindex full: isError=true: %v", tr2.Content)
	}
	if !strings.Contains(tr2.Content[0].Text, "rebuilt") {
		t.Errorf("reindex full: expected 'rebuilt': %s", tr2.Content[0].Text)
	}

	// After rebuild: found.
	tr3 := decodeToolResult(t, resps[3])
	if tr3.IsError {
		t.Fatalf("search after rebuild: isError=true: %v", tr3.Content)
	}
	if !strings.Contains(tr3.Content[0].Text, "new-concept") {
		t.Errorf("search after rebuild: expected 'new-concept': %s", tr3.Content[0].Text)
	}
}

func TestServer_MapList(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("0.3.0-m3")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"map_create","arguments":{"name":"test-map","title":"Test Map","kind":"journal","concept_types":["Runbook","Note"]}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"map_list","arguments":{}}}`,
	}
	resps := runMCPSequence(t, s, msgs)

	if len(resps) != 3 {
		t.Fatalf("expected 3 responses, received %d", len(resps))
	}

	tr := decodeToolResult(t, resps[2])
	if tr.IsError {
		t.Fatalf("map_list: isError=true: %v", tr.Content)
	}
	if !strings.Contains(tr.Content[0].Text, "test-map") {
		t.Errorf("map_list: expected 'test-map': %s", tr.Content[0].Text)
	}
	if !strings.Contains(tr.Content[0].Text, "Test Map") {
		t.Errorf("map_list: expected title 'Test Map': %s", tr.Content[0].Text)
	}
	if !strings.Contains(tr.Content[0].Text, `"kind":"journal"`) {
		t.Errorf("map_list: expected kind 'journal' in output: %s", tr.Content[0].Text)
	}
}

func TestServer_ConceptList(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	// setupTestKB already provides manutenzione/test-runbook (type Runbook, title "Test Runbook").
	os.MkdirAll(filepath.Join(k.DataRoot(), "entities"), 0o755)
	os.WriteFile(filepath.Join(k.DataRoot(), "entities", "bar.md"),
		[]byte("---\ntype: Entity\ntitle: Bar\n---\nBar entity.\n"), 0o644)
	os.WriteFile(filepath.Join(k.DataRoot(), "entities", "foo.md"),
		[]byte("---\ntype: Entity\ntitle: Foo\n---\nFoo entity.\n"), 0o644)
	os.MkdirAll(filepath.Join(k.DataRoot(), "topics"), 0o755)
	os.WriteFile(filepath.Join(k.DataRoot(), "topics", "baz.md"),
		[]byte("---\ntype: Topic\ntitle: Baz\n---\nBaz topic.\n"), 0o644)

	s := New("0.3.0-m3")
	RegisterKBTools(s, k, Deps{})

	type entry struct {
		ID    string `json:"id"`
		Title string `json:"title"`
		Type  string `json:"type"`
	}
	type listResult struct {
		Count     int     `json:"count"`
		Results   []entry `json:"results"`
		Truncated bool    `json:"truncated"`
		Total     int     `json:"total"`
	}
	decode := func(t *testing.T, resp Response) listResult {
		t.Helper()
		tr := decodeToolResult(t, resp)
		if tr.IsError {
			t.Fatalf("concept_list: isError=true: %v", tr.Content)
		}
		var lr listResult
		if err := json.Unmarshal([]byte(tr.Content[0].Text), &lr); err != nil {
			t.Fatalf("concept_list: invalid JSON result: %v; text=%s", err, tr.Content[0].Text)
		}
		return lr
	}

	// Full list, no scope.
	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_list","arguments":{}}}`,
	}
	resps := runMCPSequence(t, s, msgs)
	lr := decode(t, resps[1])
	if lr.Count != 4 || len(lr.Results) != 4 {
		t.Fatalf("concept_list no scope: expected 4 results, got count=%d len=%d", lr.Count, len(lr.Results))
	}
	wantOrder := []string{"entities/bar", "entities/foo", "manutenzione/test-runbook", "topics/baz"}
	for i, id := range wantOrder {
		if lr.Results[i].ID != id {
			t.Errorf("concept_list no scope: result[%d].ID = %q, want %q (order: %v)", i, lr.Results[i].ID, id, lr.Results)
		}
	}
	// title/type from frontmatter.
	for _, e := range lr.Results {
		if e.ID == "entities/foo" && (e.Title != "Foo" || e.Type != "Entity") {
			t.Errorf("concept_list: entities/foo title/type = %q/%q, want Foo/Entity", e.Title, e.Type)
		}
		if e.ID == "manutenzione/test-runbook" && (e.Title != "Test Runbook" || e.Type != "Runbook") {
			t.Errorf("concept_list: manutenzione/test-runbook title/type = %q/%q, want \"Test Runbook\"/Runbook", e.Title, e.Type)
		}
	}

	// Scope prefix.
	msgs = []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_list","arguments":{"scope":"entities/"}}}`,
	}
	resps = runMCPSequence(t, s, msgs)
	lr = decode(t, resps[1])
	if lr.Count != 2 {
		t.Fatalf("concept_list scope=entities/: expected 2 results, got %d (%v)", lr.Count, lr.Results)
	}
	for _, e := range lr.Results {
		if !strings.HasPrefix(e.ID, "entities/") {
			t.Errorf("concept_list scope=entities/: unexpected id %q outside scope", e.ID)
		}
	}

	// Limit with truncation.
	msgs = []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_list","arguments":{"scope":"entities/","limit":1}}}`,
	}
	resps = runMCPSequence(t, s, msgs)
	lr = decode(t, resps[1])
	if lr.Count != 1 || len(lr.Results) != 1 {
		t.Fatalf("concept_list limit=1: expected 1 result, got count=%d len=%d", lr.Count, len(lr.Results))
	}
	if !lr.Truncated {
		t.Errorf("concept_list limit=1: expected truncated=true")
	}
	if lr.Total != 2 {
		t.Errorf("concept_list limit=1: expected total=2, got %d", lr.Total)
	}
	if lr.Results[0].ID != "entities/bar" {
		t.Errorf("concept_list limit=1: expected first result entities/bar (sorted), got %q", lr.Results[0].ID)
	}
}

func TestServer_ConceptList_Facets(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	write := func(name, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(k.DataRoot(), "facets"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(k.DataRoot(), "facets", name+".md"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("a", "---\ntype: Note\ntags: [red, blue]\nresource: api\ntimestamp: 2025-01-02\n---\n")
	write("b", "---\ntype: Runbook\ntags: [red]\nresource: worker\ntimestamp: not-a-date\n---\n")
	write("c", "---\ntype: Note\n---\n")
	write("d", "---\ntype: Note\ntags: [blue]\nresource: a=b\ntimestamp: 2025-02-01T00:00:00Z\n---\n")

	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{})
	call := func(args string) (map[string]interface{}, ToolResult) {
		t.Helper()
		responses := runMCPSequence(t, s, []string{
			`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
			`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_list","arguments":` + args + `}}`,
		})
		tr := decodeToolResult(t, responses[1])
		if tr.IsError {
			return nil, tr
		}
		var result map[string]interface{}
		if err := json.Unmarshal([]byte(tr.Content[0].Text), &result); err != nil {
			t.Fatal(err)
		}
		return result, tr
	}
	ids := func(result map[string]interface{}) []string {
		t.Helper()
		var got []string
		for _, raw := range result["results"].([]interface{}) {
			got = append(got, raw.(map[string]interface{})["id"].(string))
		}
		return got
	}

	result, _ := call(`{"scope":"facets","where":["type=Runbook"]}`)
	if got := strings.Join(ids(result), ","); got != "facets/b" {
		t.Errorf("type filter = %q", got)
	}
	result, _ = call(`{"scope":"facets","where":["tags=red"]}`)
	if got := strings.Join(ids(result), ","); got != "facets/a,facets/b" {
		t.Errorf("list filter = %q", got)
	}
	result, _ = call(`{"scope":"facets","where":["resource=a=b"]}`)
	if got := strings.Join(ids(result), ","); got != "facets/d" {
		t.Errorf("custom value containing = filter = %q", got)
	}
	result, _ = call(`{"scope":"facets","where":["resource!=api"]}`)
	if got := strings.Join(ids(result), ","); got != "facets/b,facets/c,facets/d" {
		t.Errorf("inequality/missing-key filter = %q", got)
	}
	result, _ = call(`{"scope":"facets","where":["type=Note"],"timestamp_after":"2024-12-31"}`)
	if got := strings.Join(ids(result), ","); got != "facets/a,facets/d" {
		t.Errorf("date filter = %q", got)
	}
	if result["examined"].(float64) != 4 || result["skipped_timestamp"].(float64) != 1 {
		t.Errorf("filter accounting = %#v", result)
	}
	result, _ = call(`{"scope":"facets","where":["type=Note"],"timestamp_before":"2025-01-02"}`)
	if len(ids(result)) != 0 || result["skipped_timestamp"].(float64) != 1 {
		t.Errorf("timestamp_before must be strict: %#v", result)
	}
	result, _ = call(`{"scope":"facets","where":["type=Note"],"timestamp_after":"2025-01-02"}`)
	if got := strings.Join(ids(result), ","); got != "facets/d" || result["skipped_timestamp"].(float64) != 1 {
		t.Errorf("timestamp_after boundary must be strict: %#v", result)
	}
	result, _ = call(`{"scope":"facets","where":["unknown=value"]}`)
	if len(ids(result)) != 0 {
		t.Errorf("unknown key should match nothing: %v", ids(result))
	}
	result, _ = call(`{"scope":"facets","where":["type=Note"],"limit":1}`)
	if got := strings.Join(ids(result), ","); got != "facets/a" {
		t.Errorf("limit must apply after filtering: %q", got)
	}
	_, tr := call(`{"where":["bad-filter"]}`)
	if !tr.IsError || !strings.Contains(tr.Content[0].Text, "key=value") {
		t.Errorf("malformed where must error clearly: %#v", tr)
	}
	_, tr = call(`{"timestamp_before":"2025-99-99"}`)
	if !tr.IsError || !strings.Contains(tr.Content[0].Text, "timestamp_before") {
		t.Errorf("malformed timestamp must error clearly: %#v", tr)
	}
	_, tr = call(`{"where":["=value"]}`)
	if !tr.IsError || !strings.Contains(tr.Content[0].Text, "key must not be empty") {
		t.Errorf("empty filter key must error clearly: %#v", tr)
	}
	write("empty", "---\ntype: Note\nempty_scalar:\nempty_list: [\"\"]\n---\n")
	result, _ = call(`{"scope":"facets","where":["empty_scalar="]}`)
	if got := strings.Join(ids(result), ","); got != "facets/empty" {
		t.Errorf("empty scalar value must match explicitly empty value: %q", got)
	}
	result, _ = call(`{"scope":"facets","where":["empty_list="]}`)
	if got := strings.Join(ids(result), ","); got != "facets/empty" {
		t.Errorf("empty list element must match: %q", got)
	}
	write("no-frontmatter", "body without frontmatter\n")
	write("malformed", "---\ntags: [unclosed\n---\nbody\n")
	result, _ = call(`{"scope":"facets","where":["type!=Note"]}`)
	if got := strings.Join(ids(result), ","); got != "facets/b,facets/no-frontmatter" {
		t.Errorf("empty/malformed frontmatter must not panic or spuriously match: %q", got)
	}
}

func TestServer_GraphNeighbors(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	// Create linked concepts.
	os.MkdirAll(filepath.Join(k.DataRoot(), "manutenzione"), 0o755)
	os.WriteFile(filepath.Join(k.DataRoot(), "manutenzione", "a.md"),
		[]byte("---\ntype: Note\n---\nSee [b](b.md) and [test-runbook](test-runbook.md).\n"), 0o644)

	s := New("0.3.0-m3")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"graph_neighbors","arguments":{"id":"manutenzione/a"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)

	if len(resps) != 2 {
		t.Fatalf("expected 2 responses, received %d", len(resps))
	}

	tr := decodeToolResult(t, resps[1])
	if tr.IsError {
		t.Fatalf("graph_neighbors: isError=true: %v", tr.Content)
	}
	if !strings.Contains(tr.Content[0].Text, "manutenzione/b") {
		t.Errorf("graph_neighbors: expected 'manutenzione/b': %s", tr.Content[0].Text)
	}
	if !strings.Contains(tr.Content[0].Text, "manutenzione/test-runbook") {
		t.Errorf("graph_neighbors: expected 'manutenzione/test-runbook': %s", tr.Content[0].Text)
	}
}

func TestServer_GraphNeighbors_DirectionAndOrder(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(k.DataRoot(), "manutenzione", name+".md"), []byte("---\ntype: Note\n---\n"+body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("a", "[b](b.md)\n")
	write("b", "")
	write("c", "[a](a.md)\n")
	write("d", "[c](c.md)\n")
	write("e", "[b](b.md) and [gone](gone.md)\n")

	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{})
	call := func(args string) (map[string]interface{}, ToolResult) {
		t.Helper()
		responses := runMCPSequence(t, s, []string{
			`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
			`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"graph_neighbors","arguments":` + args + `}}`,
		})
		tr := decodeToolResult(t, responses[1])
		if tr.IsError {
			return nil, tr
		}
		var result map[string]interface{}
		if err := json.Unmarshal([]byte(tr.Content[0].Text), &result); err != nil {
			t.Fatal(err)
		}
		return result, tr
	}
	neighborIDs := func(result map[string]interface{}) []string {
		var ids []string
		for _, raw := range result["neighbors"].([]interface{}) {
			ids = append(ids, raw.(map[string]interface{})["id"].(string))
		}
		return ids
	}

	result, _ := call(`{"id":"manutenzione/a"}`)
	if result["direction"] != "out" || result["depth"].(float64) != 1 || strings.Join(neighborIDs(result), ",") != "manutenzione/b" {
		t.Errorf("default outbound result: %#v", result)
	}
	result, _ = call(`{"id":"manutenzione/a","direction":"in","depth":2}`)
	if strings.Join(neighborIDs(result), ",") != "manutenzione/c,manutenzione/d" {
		t.Errorf("inbound depth/order result: %#v", result)
	}
	result, _ = call(`{"id":"manutenzione/a","direction":"both","depth":1}`)
	if strings.Join(neighborIDs(result), ",") != "manutenzione/b,manutenzione/c" {
		t.Errorf("both/order result: %#v", result)
	}
	// A link target that is not a concept is flagged, a real neighbour is
	// not (D241); both stay in the list, in order.
	result, _ = call(`{"id":"manutenzione/e"}`)
	entries := result["neighbors"].([]interface{})
	if len(entries) != 2 {
		t.Fatalf("e neighbours = %#v", entries)
	}
	real, gone := entries[0].(map[string]interface{}), entries[1].(map[string]interface{})
	if real["id"] != "manutenzione/b" || real["missing"] != nil {
		t.Errorf("real neighbour = %#v, want no missing flag", real)
	}
	if gone["id"] != "manutenzione/gone" || gone["missing"] != true {
		t.Errorf("broken target = %#v, want missing: true", gone)
	}
	_, tr := call(`{"id":"manutenzione/a","direction":"sideways"}`)
	if !tr.IsError || !strings.Contains(tr.Content[0].Text, "expected out, in, or both") {
		t.Errorf("invalid direction must error clearly: %#v", tr)
	}
}

func TestServer_Lint_BrokenLink(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	os.WriteFile(filepath.Join(k.DataRoot(), "manutenzione", "with-broken-link.md"),
		[]byte("---\ntype: Note\n---\nSee [missing](nonexistent.md).\n"), 0o644)

	s := New("0.4.0-m4")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"lint","arguments":{}}}`,
	}
	resps := runMCPSequence(t, s, msgs)

	tr := decodeToolResult(t, resps[1])
	if tr.IsError {
		t.Fatalf("lint: isError=true: %v", tr.Content)
	}
	if !strings.Contains(tr.Content[0].Text, "broken_link") {
		t.Errorf("lint: expected broken_link finding: %s", tr.Content[0].Text)
	}
}

func TestServer_Lint_Clean(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("0.4.0-m4")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"lint","arguments":{"scope":"manutenzione"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)

	tr := decodeToolResult(t, resps[1])
	if tr.IsError {
		t.Fatalf("lint clean: isError=true: %v", tr.Content)
	}
}

func TestServer_CommitGate_Pass(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("0.4.0-m4")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"commit_gate","arguments":{"changed_ids":["manutenzione/test-runbook"]}}}`,
	}
	resps := runMCPSequence(t, s, msgs)

	tr := decodeToolResult(t, resps[1])
	if tr.IsError {
		t.Fatalf("commit_gate: isError=true: %v", tr.Content)
	}
	if !strings.Contains(tr.Content[0].Text, `"pass":true`) {
		t.Errorf("commit_gate: expected pass=true: %s", tr.Content[0].Text)
	}
}

func TestServer_CommitGate_Blocked(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	// Create an open contradiction involving test-runbook.
	os.MkdirAll(filepath.Join(k.DataRoot(), "conflicts"), 0o755)
	os.WriteFile(filepath.Join(k.DataRoot(), "conflicts", "c1.md"),
		[]byte("---\ntype: Contradiction\nresolution_status: open\ninvolves: [manutenzione/test-runbook]\ncontradiction_kind: factual\nreason: Outdated info\n---\n# Contradiction\n"), 0o644)

	s := New("0.4.0-m4")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"commit_gate","arguments":{"changed_ids":["manutenzione/test-runbook"]}}}`,
	}
	resps := runMCPSequence(t, s, msgs)

	tr := decodeToolResult(t, resps[1])
	if tr.IsError {
		t.Fatalf("commit_gate blocked: isError=true: %v", tr.Content)
	}
	if !strings.Contains(tr.Content[0].Text, `"pass":false`) {
		t.Errorf("commit_gate: expected pass=false: %s", tr.Content[0].Text)
	}
	if !strings.Contains(tr.Content[0].Text, "factual") {
		t.Errorf("commit_gate: expected 'factual' kind: %s", tr.Content[0].Text)
	}
}

func TestServer_KBStatus_ByStatus(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	// setupTestKB already creates one Runbook concept with no status.
	os.WriteFile(filepath.Join(k.DataRoot(), "manutenzione", "open-1.md"),
		[]byte("---\ntype: Note\nstatus: open\n---\n# Open 1\n"), 0o644)
	os.WriteFile(filepath.Join(k.DataRoot(), "manutenzione", "open-2.md"),
		[]byte("---\ntype: Note\nstatus: open\n---\n# Open 2\n"), 0o644)
	os.WriteFile(filepath.Join(k.DataRoot(), "manutenzione", "done-1.md"),
		[]byte("---\ntype: Note\nstatus: done\n---\n# Done 1\n"), 0o644)
	os.WriteFile(filepath.Join(k.DataRoot(), "manutenzione", "no-status.md"),
		[]byte("---\ntype: Note\n---\n# No Status\n"), 0o644)

	s := New("0.4.0-m4")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"kb_status","arguments":{}}}`,
	}
	resps := runMCPSequence(t, s, msgs)

	tr := decodeToolResult(t, resps[1])
	if tr.IsError {
		t.Fatalf("kb_status: isError=true: %v", tr.Content)
	}

	var result struct {
		ByStatus map[string]int `json:"by_status"`
	}
	if err := json.Unmarshal([]byte(tr.Content[0].Text), &result); err != nil {
		t.Fatalf("decode kb_status result: %v", err)
	}
	want := map[string]int{"open": 2, "done": 1}
	if len(result.ByStatus) != len(want) {
		t.Fatalf("by_status = %v, want %v", result.ByStatus, want)
	}
	for status, count := range want {
		if result.ByStatus[status] != count {
			t.Errorf("by_status[%q] = %d, want %d", status, result.ByStatus[status], count)
		}
	}
}

func TestServer_KBStatus_ByStatus_Empty(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	// setupTestKB creates only a concept with no status: by_status must have no entries.

	s := New("0.4.0-m4")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"kb_status","arguments":{}}}`,
	}
	resps := runMCPSequence(t, s, msgs)

	tr := decodeToolResult(t, resps[1])
	if tr.IsError {
		t.Fatalf("kb_status: isError=true: %v", tr.Content)
	}

	var result struct {
		ByStatus map[string]int `json:"by_status"`
	}
	if err := json.Unmarshal([]byte(tr.Content[0].Text), &result); err != nil {
		t.Fatalf("decode kb_status result: %v", err)
	}
	if len(result.ByStatus) != 0 {
		t.Errorf("by_status = %v, want empty", result.ByStatus)
	}
}

// kbStatusResult runs kb_status against s and returns the decoded payload.
func kbStatusResult(t *testing.T, s *Server) map[string]json.RawMessage {
	t.Helper()
	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"kb_status","arguments":{}}}`,
	}
	resps := runMCPSequence(t, s, msgs)
	tr := decodeToolResult(t, resps[1])
	if tr.IsError {
		t.Fatalf("kb_status: isError=true: %v", tr.Content)
	}
	var result map[string]json.RawMessage
	if err := json.Unmarshal([]byte(tr.Content[0].Text), &result); err != nil {
		t.Fatalf("decode kb_status result: %v", err)
	}
	return result
}

// D145: kb_status is the agent-visible tool, so a reader can tell from it
// whether the KB has a remote: a KB with one syncs, one without never contacts
// anything (D903).
func TestServer_KBStatus_NoRemote(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("0.7.0")
	RegisterKBTools(s, k, Deps{})

	result := kbStatusResult(t, s)
	for field, want := range map[string]string{
		"has_remote":       "false",
		"remote_url":       `""`,
		"unpushed_commits": "null",
		"behind_commits":   "null",
		"last_push_at":     "null",
		"last_sync_in_at":  "null",
	} {
		got, ok := result[field]
		if !ok {
			t.Fatalf("kb_status: missing field %q", field)
		}
		if string(got) != want {
			t.Errorf("kb_status[%q] = %s, want %s", field, got, want)
		}
	}
	if _, ok := result["push_state"]; !ok {
		t.Error("kb_status: missing field push_state")
	}
}

// #1092: kb_status carries the branch the KB commits to and why, from the same
// snapshot as sync_status, so the Atlas needs no second call.
func TestServer_KBStatus_Branch(t *testing.T) {
	t.Parallel()
	k, bare := setupGitKBWithRemote(t)
	if err := k.SyncOut(); err != nil {
		t.Fatalf("seed SyncOut: %v", err)
	}
	s := New("0.7.0")
	RegisterKBTools(s, k, Deps{})

	cur, err := gitx.Branch(k.Root)
	if err != nil || cur == "" {
		t.Fatalf("Branch = %q, %v", cur, err)
	}
	result := kbStatusResult(t, s)
	if string(result["branch"]) != `"`+cur+`"` || string(result["branch_source"]) != `"remote"` {
		t.Errorf("branch = %s, branch_source = %s, want %q and \"remote\"", result["branch"], result["branch_source"], cur)
	}

	// settings.yaml on the remote's default branch names the branch.
	if out, err := exec.Command("git", "-C", bare, "symbolic-ref", "HEAD", "refs/heads/"+cur).CombinedOutput(); err != nil {
		t.Fatalf("set remote HEAD: %v\n%s", err, out)
	}
	work := filepath.Join(t.TempDir(), "teammate")
	for _, args := range [][]string{
		{"clone", "-q", bare, work},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if err := os.WriteFile(filepath.Join(work, kb.SettingsFile), []byte("branch: "+cur+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"add", kb.SettingsFile},
		{"-c", "user.name=user", "-c", "user.email=user@example.com", "commit", "-q", "-m", "settings: branch"},
		{"push", "-q", "origin", cur},
	} {
		if out, err := exec.Command("git", append([]string{"-C", work}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	// The first kb_status read may have started a background SyncIn (readSyncWrap):
	// one that fetched before the push above would leave the freshness window
	// open and turn the explicit SyncIn below into a no-op, or overwrite its
	// result. Let it finish and sync with no window (#1217).
	waitReadRefresh(k)
	k.SyncInWindow = 0
	syncInForTest(t, k)
	result = kbStatusResult(t, s)
	if string(result["branch_source"]) != `"settings"` {
		t.Errorf("branch_source = %s, want \"settings\"", result["branch_source"])
	}
}

func TestServer_KBStatus_NoBranchWithoutRepo(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	if err := os.RemoveAll(filepath.Join(k.Root, ".git")); err != nil {
		t.Fatal(err)
	}
	s := New("0.7.0")
	RegisterKBTools(s, k, Deps{})

	result := kbStatusResult(t, s)
	for _, f := range []string{"branch", "branch_source"} {
		if _, ok := result[f]; ok {
			t.Errorf("kb_status reports %s for a KB that is not a repository", f)
		}
	}
	if string(result["push_state"]) != `"disabled"` {
		t.Errorf("push_state = %s, want disabled", result["push_state"])
	}
}

func TestServer_KBStatus_RemoteRedacted(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	if !gitx.IsRepo(k.Root) {
		t.Skip("KB root is not a git repository")
	}
	if err := gitx.AddRemote(k.Root, "origin", "https://user:ghp_secret@127.0.0.1:1/o/wiki.git"); err != nil {
		t.Fatalf("AddRemote: %v", err)
	}
	s := New("0.7.0")
	RegisterKBTools(s, k, Deps{})

	result := kbStatusResult(t, s)
	if string(result["has_remote"]) != "true" {
		t.Errorf("has_remote = %s, want true", result["has_remote"])
	}
	if string(result["remote_url"]) != `"https://127.0.0.1:1/o/wiki.git"` {
		t.Errorf("remote_url = %s, want the redacted URL", result["remote_url"])
	}
	if strings.Contains(string(result["remote_url"]), "ghp_secret") {
		t.Error("remote_url leaked credential material")
	}
	// The workflow keys went with the server git profile (D903).
	for _, gone := range []string{"git_workflow", "git_profile", "git_sync", "pr_number", "pr_url", "last_forge_error"} {
		if _, ok := result[gone]; ok {
			t.Errorf("kb_status still reports %s", gone)
		}
	}
}

// D144: on a client with a flat MCP tool namespace, kb_status is the only
// protocol-level way to tell which KB actually answered.
func TestServer_KBStatus_KBName(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("0.7.0")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"kb_status","arguments":{}}}`,
	}
	tr := decodeToolResult(t, runMCPSequence(t, s, msgs)[1])
	if tr.IsError {
		t.Fatalf("kb_status: isError=true: %v", tr.Content)
	}
	var result struct {
		KB string `json:"kb"`
	}
	if err := json.Unmarshal([]byte(tr.Content[0].Text), &result); err != nil {
		t.Fatalf("decode kb_status result: %v", err)
	}
	if want := filepath.Base(k.Root); result.KB != want {
		t.Errorf("kb_status kb = %q, want %q", result.KB, want)
	}
}

// makeCleanKB turns the test KB into one the lint has nothing to say about: the
// runbook's title matches its heading, a described map with a curated index
// lists both pages, and the two pages link each other (a finding is a problem,
// D947, so a gate that is meant to pass needs a KB with none).
func makeCleanKB(t testing.TB, k *kb.KB) {
	t.Helper()
	d := filepath.Join(k.DataRoot(), "manutenzione")
	for name, content := range map[string]string{
		"_map.md":         "---\ntype: Map\nkind: map\ntitle: Manutenzione\n---\n# Manutenzione\n",
		"index.md":        "---\ntype: Index\ntitle: Manutenzione\n---\n# Manutenzione\n\n- [Test Runbook](test-runbook.md): the test runbook\n- [Related](related.md): the related page\n",
		"test-runbook.md": "---\ntype: Runbook\ntitle: Test Runbook\n---\n# Test Runbook\n\nIl runbook di test, vedi [Related](related.md).\n",
		"related.md":      "---\ntype: Note\ntitle: Related\n---\n# Related\n\nTorna a [Test Runbook](test-runbook.md).\n",
	} {
		if err := os.WriteFile(filepath.Join(d, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if f, err := lint.Run(k, "", false); err != nil || len(f) != 0 {
		t.Fatalf("the fixture KB must be clean: %v %+v", err, f)
	}
}

func TestServer_GateCheck_Pass(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	makeCleanKB(t, k)
	s := New("0.5.0-m5")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"gate_check","arguments":{"changed_ids":["manutenzione/test-runbook"]}}}`,
	}
	resps := runMCPSequence(t, s, msgs)

	tr := decodeToolResult(t, resps[1])
	if tr.IsError {
		t.Fatalf("gate_check: isError=true: %v", tr.Content)
	}
	if !strings.Contains(tr.Content[0].Text, `"pass":true`) {
		t.Errorf("gate_check: expected pass=true: %s", tr.Content[0].Text)
	}
}

// --- gate_check / lint: a finding is a problem, counts, scope (D186, D947) ---

// setupProblemsKB adds three findings of different kinds to the test KB:
// open_marker (a TODO), broken_link and expanded_ambiguous (from a concept that
// exists both as a file and as a directory).
func setupProblemsKB(t *testing.T, k *kb.KB) {
	t.Helper()
	root := k.DataRoot()
	todo := "---\ntype: Note\ntitle: Todo\n---\n# Todo\n\nTODO: write this up.\n"
	if err := os.WriteFile(filepath.Join(root, "manutenzione", "todo.md"), []byte(todo), 0o644); err != nil {
		t.Fatalf("write todo: %v", err)
	}
	broken := "---\ntype: Note\ntitle: Broken\n---\nSee [missing](nonexistent.md).\n"
	if err := os.WriteFile(filepath.Join(root, "manutenzione", "broken.md"), []byte(broken), 0o644); err != nil {
		t.Fatalf("write broken: %v", err)
	}
	ambiguous := "---\ntype: Note\ntitle: Ambiguous\n---\nBoth forms exist.\n"
	if err := os.WriteFile(filepath.Join(root, "manutenzione", "dossier.md"), []byte(ambiguous), 0o644); err != nil {
		t.Fatalf("write dossier: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(root, "manutenzione", "dossier"), 0o755); err != nil {
		t.Fatalf("mkdir dossier: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "manutenzione", "dossier", "index.md"), []byte(ambiguous), 0o644); err != nil {
		t.Fatalf("write dossier index: %v", err)
	}
}

// gateResponse is the subset of gate_check's payload these tests assert on.
type gateResponse struct {
	Pass         bool `json:"pass"`
	LintFindings []struct {
		Path  string `json:"path"`
		Check string `json:"check"`
	} `json:"lint_findings"`
	LintCount     int            `json:"lint_count"`
	CountsByCheck map[string]int `json:"counts_by_check"`
}

func decodeGate(t *testing.T, tr ToolResult) gateResponse {
	t.Helper()
	if tr.IsError {
		t.Fatalf("gate_check: isError=true: %v", tr.Content)
	}
	var g gateResponse
	if err := json.Unmarshal([]byte(tr.Content[0].Text), &g); err != nil {
		t.Fatalf("decode gate_check: %v", err)
	}
	return g
}

// D947: every finding is a problem. The whole-KB gate lists them all, in the
// registry's category order, counts them by check, and fails on any of them.
func TestServer_GateCheck_EveryFindingFailsTheGate(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	setupProblemsKB(t, k)
	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{})

	// An empty changed_ids is the whole-KB gate (D318): the fixture's findings
	// live on different concepts, and a changed_ids-scoped gate (D312) would
	// see only one.
	resps := runMCPSequence(t, s, []string{
		initMsg,
		artifactCallMsg(t, 2, "gate_check", map[string]any{"changed_ids": []string{}}),
	})
	tr := decodeToolResult(t, resps[1])
	g := decodeGate(t, tr)
	if g.Pass {
		t.Error("a KB with findings must not pass the whole-KB gate")
	}
	for _, want := range []string{"open_marker", "broken_link", "expanded_ambiguous"} {
		if g.CountsByCheck[want] == 0 {
			t.Fatalf("fixture produced no %s finding: %v", want, g.CountsByCheck)
		}
	}
	// Nothing is hidden: the findings listed are the findings counted.
	total := 0
	for _, n := range g.CountsByCheck {
		total += n
	}
	if total != g.LintCount || len(g.LintFindings) != g.LintCount {
		t.Errorf("counts_by_check totals %d, lint_count %d, %d findings listed", total, g.LintCount, len(g.LintFindings))
	}
	// No severity anywhere in the answer, and no floor that hid findings.
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(tr.Content[0].Text), &raw); err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{"counts_by_severity", "findings_omitted"} {
		if _, ok := raw[gone]; ok {
			t.Errorf("gate_check still answers %s", gone)
		}
	}
	if strings.Contains(tr.Content[0].Text, "severity") {
		t.Errorf("gate_check answer names a severity: %s", tr.Content[0].Text)
	}
}

// D947: the lint and gate_check tools take no severity: neither the schema nor
// the description names one.
func TestServer_LintAndGateCheckHaveNoSeverity(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	for _, tool := range []Tool{toolLint(k), toolGateCheck(k)} {
		if strings.Contains(strings.ToLower(string(tool.InputSchema)+tool.Description), "severity") {
			t.Errorf("%s still names a severity: %s %s", tool.Name, tool.Description, tool.InputSchema)
		}
	}
}

func TestServer_GateCheck_Scope(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	setupProblemsKB(t, k)
	if err := os.MkdirAll(filepath.Join(k.DataRoot(), "altrove"), 0o755); err != nil {
		t.Fatalf("mkdir altrove: %v", err)
	}
	if err := os.WriteFile(filepath.Join(k.DataRoot(), "altrove", "pulito.md"),
		[]byte("---\ntype: Note\ntitle: Pulito\n---\nNiente da segnalare, vedi [[altrove/vicino]].\n"), 0o644); err != nil {
		t.Fatalf("write pulito: %v", err)
	}
	// A folder with concepts and no descriptor is an unmapped_folder (D357).
	if err := os.WriteFile(filepath.Join(k.DataRoot(), "altrove", "_map.md"),
		[]byte("---\ntype: Map\nkind: map\ntitle: Altrove\n---\n# Altrove\n"), 0o644); err != nil {
		t.Fatalf("write altrove map: %v", err)
	}
	if err := os.WriteFile(filepath.Join(k.DataRoot(), "altrove", "index.md"),
		[]byte("---\ntype: Index\ntitle: Altrove\n---\n# Altrove\n\n- [Pulito](pulito.md)\n- [Vicino](vicino.md)\n"), 0o644); err != nil {
		t.Fatalf("write altrove index: %v", err)
	}
	// A clean page is linked: an isolated one is an orphan wherever it sits.
	if err := os.WriteFile(filepath.Join(k.DataRoot(), "altrove", "vicino.md"),
		[]byte("---\ntype: Note\ntitle: Vicino\n---\nTorna a [[altrove/pulito]].\n"), 0o644); err != nil {
		t.Fatalf("write vicino: %v", err)
	}
	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{})

	resps := runMCPSequence(t, s, []string{
		initMsg,
		artifactCallMsg(t, 2, "gate_check", map[string]any{"changed_ids": []string{"manutenzione/test-runbook"}, "scope": "manutenzione"}),
		artifactCallMsg(t, 3, "gate_check", map[string]any{"changed_ids": []string{"manutenzione/test-runbook"}, "scope": "altrove"}),
	})

	inScope := decodeGate(t, decodeToolResult(t, resps[1]))
	if len(inScope.LintFindings) == 0 {
		t.Fatal("scope=manutenzione: expected the fixture's findings")
	}
	for _, f := range inScope.LintFindings {
		if !strings.HasPrefix(f.Path, "manutenzione") {
			t.Errorf("scope=manutenzione returned a finding outside it: %s", f.Path)
		}
	}

	outOfScope := decodeGate(t, decodeToolResult(t, resps[2]))
	if len(outOfScope.LintFindings) != 0 {
		t.Errorf("scope=altrove: expected no findings, got %v", outOfScope.LintFindings)
	}
}

// D947: one finding of any kind fails the gate, a broken link as much as a
// page without a title; a KB without findings passes it.
func TestServer_GateCheck_OneBrokenLinkFails(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	makeCleanKB(t, k)
	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{})
	gate := func(ids ...string) gateResponse {
		args, _ := json.Marshal(map[string]any{"changed_ids": append([]string{}, ids...)})
		return decodeGate(t, callTool(t, s, "gate_check", string(args)))
	}
	if g := gate("manutenzione/test-runbook"); !g.Pass || g.LintCount != 0 {
		t.Fatalf("clean KB, changed concept: %+v", g)
	}
	if g := gate(); !g.Pass {
		t.Fatalf("clean KB, whole-KB gate: %+v", g)
	}
	broken := "---\ntype: Runbook\ntitle: Test Runbook\n---\n# Test Runbook\n\nVedi [Related](related.md) e [gone](gone.md).\n"
	if err := os.WriteFile(filepath.Join(k.DataRoot(), "manutenzione", "test-runbook.md"), []byte(broken), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, g := range map[string]gateResponse{"changed concept": gate("manutenzione/test-runbook"), "whole KB": gate()} {
		if g.Pass || g.CountsByCheck["broken_link"] != 1 {
			t.Errorf("%s: one broken link must fail the gate: %+v", name, g)
		}
	}
}

func TestServer_GateCheck_Blocked(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	os.MkdirAll(filepath.Join(k.DataRoot(), "conflicts"), 0o755)
	os.WriteFile(filepath.Join(k.DataRoot(), "conflicts", "c1.md"),
		[]byte("---\ntype: Contradiction\nresolution_status: open\ninvolves: [manutenzione/test-runbook]\ncontradiction_kind: factual\nreason: Outdated\n---\n# C\n"), 0o644)

	s := New("0.5.0-m5")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"gate_check","arguments":{"changed_ids":["manutenzione/test-runbook"]}}}`,
	}
	resps := runMCPSequence(t, s, msgs)

	tr := decodeToolResult(t, resps[1])
	if tr.IsError {
		t.Fatalf("gate_check blocked: isError=true: %v", tr.Content)
	}
	if !strings.Contains(tr.Content[0].Text, `"pass":false`) {
		t.Errorf("gate_check: expected pass=false: %s", tr.Content[0].Text)
	}
	if !strings.Contains(tr.Content[0].Text, "factual") {
		t.Errorf("gate_check: expected factual blocker: %s", tr.Content[0].Text)
	}
}

func TestServer_GateCheck_BlockedByRequiredField(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	os.WriteFile(filepath.Join(k.DataRoot(), "manutenzione", "_map.md"), []byte("---\ntype: Map\nrequired_fields: [provenance]\n---\n"), 0o644)
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	resps := runMCPSequence(t, s, []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"gate_check","arguments":{"changed_ids":["manutenzione/test-runbook"]}}}`,
	})
	tr := decodeToolResult(t, resps[1])
	if tr.IsError || !strings.Contains(tr.Content[0].Text, `"pass":false`) || !strings.Contains(tr.Content[0].Text, "missing_required_field") {
		t.Fatalf("gate_check contract result: %#v", tr)
	}
}

func TestServer_E2E_WriteQueryLint(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)

	// Init no longer generates AGENTS.md/.gitignore (D62): the KB is mediated
	// entirely by the server, never edited directly by an agent.
	if _, err := os.Stat(filepath.Join(k.Root, "AGENTS.md")); !os.IsNotExist(err) {
		t.Errorf("AGENTS.md should not be generated by Init: %v", err)
	}
	if _, err := os.Stat(filepath.Join(k.Root, ".gitignore")); !os.IsNotExist(err) {
		t.Errorf(".gitignore should not be generated by Init: %v", err)
	}

	s := New("0.5.0-m5")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		// 1. Initialize
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		// 2. Create map
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"map_create","arguments":{"name":"docs","title":"Documentation"}}}`,
		// 2b. The map lists its pages itself: a satellite of an expanded concept
		// has no index_entry, and a curated dossier index would need an edit.
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"map_update","arguments":{"map":"docs","index":"generated"}}}`,
		// 3. Write the "architecture" concept...
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"concept_batch","arguments":{"operations":[{"op":"write","id":"docs/architecture","frontmatter":{"type":"Note","title":"Architecture"},"body":"# Architecture\n\n[[manutenzione/test-runbook]]\n","index_entry":true}]}}}`,
		// 4. ...and expand it into a directory so it can grow satellite concepts.
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"concept_expand","arguments":{"id":"docs/architecture"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)

	// The index of an expanded concept is curated even in a generated map
	// (D312): the hub lists the satellite in the batch that creates it.
	read, err := s.Tools()["concept_read"].Handler(authLocalContext(), json.RawMessage(`{"id":"docs/architecture"}`))
	if err != nil {
		t.Fatalf("concept_read: %v", err)
	}
	var hub struct {
		ContentHash string `json:"content_hash"`
	}
	if err := json.Unmarshal([]byte(read.Content[0].Text), &hub); err != nil {
		t.Fatalf("concept_read: %v: %s", err, read.Content[0].Text)
	}
	msgs = []string{
		// 5. Write a satellite concept under the expanded "docs/architecture", and list it in the hub
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"concept_batch","arguments":{"operations":[{"op":"patch","id":"docs/architecture","if_match":"` + hub.ContentHash + `","old_string":"[[manutenzione/test-runbook]]","new_string":"[[manutenzione/test-runbook]]\n\n- [[docs/architecture/stack]]"},{"op":"write","id":"docs/architecture/stack","frontmatter":{"type":"Reference","title":"Tech Stack","status":"active"},"body":"# Tech Stack\n\nPostgreSQL for persistence, Redis for caching.\n"},{"op":"write","id":"docs/overview","frontmatter":{"type":"Note","title":"Overview"},"body":"# Overview\n\nThe [[docs/architecture/stack]] and the [[manutenzione/test-runbook]].\n","index_entry":true}]}}}`,
		// 6. Rebuild index to include new concept
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"reindex","arguments":{"full":true}}}`,
		// 7. Search for the concept
		`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"search","arguments":{"query":"postgresql redis"}}}`,
		// 8. Lint scoped to changed concept + neighbors
		`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"lint","arguments":{"scope":"docs","scope_neighbors":true}}}`,
		// 9. Gate check
		`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"gate_check","arguments":{"changed_ids":["docs/architecture/stack"]}}}`,
	}
	resps = append(resps, runMCPSequence(t, s, msgs)...)

	if len(resps) != 10 {
		t.Fatalf("expected 10 responses, received %d", len(resps))
	}

	// Verify map_create OK
	tr2 := decodeToolResult(t, resps[1])
	if tr2.IsError {
		t.Fatalf("map_create: %v", tr2.Content)
	}

	if tr3 := decodeToolResult(t, resps[3]); tr3.IsError {
		t.Fatalf("concept_batch (architecture): %v", tr3.Content)
	}

	// Verify concept_expand OK
	tr4 := decodeToolResult(t, resps[4])
	if tr4.IsError {
		t.Fatalf("concept_expand: %v", tr4.Content)
	}

	// Verify concept_write (satellite) OK
	tr5 := decodeToolResult(t, resps[5])
	if tr5.IsError {
		t.Fatalf("concept_batch (satellite): %v", tr5.Content)
	}

	// Verify search finds the concept
	tr7 := decodeToolResult(t, resps[7])
	if tr7.IsError {
		t.Fatalf("search: %v", tr7.Content)
	}
	if !strings.Contains(tr7.Content[0].Text, "docs/architecture/stack") {
		t.Errorf("search: expected to find docs/architecture/stack: %s", tr7.Content[0].Text)
	}

	// Verify lint clean
	tr8 := decodeToolResult(t, resps[8])
	if tr8.IsError {
		t.Fatalf("lint: %v", tr8.Content)
	}

	// Verify gate_check passes
	tr9 := decodeToolResult(t, resps[9])
	if tr9.IsError {
		t.Fatalf("gate_check: %v", tr9.Content)
	}
	if !strings.Contains(tr9.Content[0].Text, `"pass":true`) {
		t.Errorf("gate_check: expected pass=true: %s", tr9.Content[0].Text)
	}
}

// TestServer_SkillInstall verifies that skill_install copies the bundled skill
// into k.Root/skills/<name>/ and that skill_list shows it as [installed].
func TestServer_SkillInstall(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)

	bundleFS := fstest.MapFS{
		"bundled/kb-create/SKILL.md": &fstest.MapFile{
			Data: []byte("---\nname: kb-create\ndescription: Guide KB creation\nversion: \"1.0\"\n---\nBody here.\n"),
		},
	}

	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{BundleFS: bundleFS})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"skill_install","arguments":{"name":"kb-create"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)

	if len(resps) != 2 {
		t.Fatalf("expected 2 responses, received %d", len(resps))
	}

	tr := decodeToolResult(t, resps[1])
	if tr.IsError {
		t.Fatalf("skill_install: isError=true: %v", tr.Content)
	}
	if !strings.Contains(tr.Content[0].Text, "installed") {
		t.Errorf("skill_install: expected 'installed' in result: %s", tr.Content[0].Text)
	}

	// Verify the SKILL.md file was written to the KB.
	installedPath := filepath.Join(k.Root, "skills", "kb-create", "SKILL.md")
	if _, err := os.Stat(installedPath); err != nil {
		t.Errorf("SKILL.md not found at expected path %s: %v", installedPath, err)
	}
}

// TestServer_SkillInstall_AlreadyInstalled verifies that a second install without force fails.
func TestServer_SkillInstall_AlreadyInstalled(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)

	bundleFS := fstest.MapFS{
		"bundled/kb-create/SKILL.md": &fstest.MapFile{
			Data: []byte("---\nname: kb-create\ndescription: Guide\nversion: \"1.0\"\n---\nBody.\n"),
		},
	}

	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{BundleFS: bundleFS})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"skill_install","arguments":{"name":"kb-create"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"skill_install","arguments":{"name":"kb-create"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)

	if len(resps) != 3 {
		t.Fatalf("expected 3 responses, received %d", len(resps))
	}

	// First install succeeds.
	tr1 := decodeToolResult(t, resps[1])
	if tr1.IsError {
		t.Fatalf("first skill_install: unexpected error: %v", tr1.Content)
	}

	// Second install without force must fail.
	tr2 := decodeToolResult(t, resps[2])
	if !tr2.IsError {
		t.Fatal("second skill_install without force: expected isError=true")
	}
	if !strings.Contains(tr2.Content[0].Text, "force=true") {
		t.Errorf("skill_install: expected 'force=true' in error message: %s", tr2.Content[0].Text)
	}
}

// TestServer_SkillInstall_Unknown verifies that installing an unknown skill fails.
func TestServer_SkillInstall_Unknown(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)

	bundleFS := fstest.MapFS{
		"bundled/kb-create/SKILL.md": &fstest.MapFile{
			Data: []byte("---\nname: kb-create\ndescription: Guide\n---\nBody.\n"),
		},
	}

	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{BundleFS: bundleFS})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"skill_install","arguments":{"name":"nonexistent"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)

	tr := decodeToolResult(t, resps[1])
	if !tr.IsError {
		t.Fatal("skill_install unknown: expected isError=true")
	}
	if !strings.Contains(tr.Content[0].Text, "unknown bundled skill") {
		t.Errorf("skill_install: expected 'unknown bundled skill': %s", tr.Content[0].Text)
	}
}

// TestServer_ConceptWrite_UpdatesIndex verifies that after a successful
// concept_write the keyword index is updated immediately, so search finds
// the concept without a prior reindex call.
func TestServer_ConceptWrite_UpdatesIndex(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{})

	// Use a keyword that is not present in the initial KB content.
	uniqueKW := "xylophonequartz9981"

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		// Write a new concept containing the unique keyword.
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_write","arguments":{"id":"notes/kw-test","frontmatter":{"type":"Note","title":"KW Test"},"body":"# Body\n\n` + uniqueKW + `\n\n[[manutenzione/test-runbook]]\n"}}}`,
		// Search immediately — must find the concept without reindex.
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"search","arguments":{"query":"` + uniqueKW + `"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)

	if len(resps) != 3 {
		t.Fatalf("expected 3 responses, received %d", len(resps))
	}

	// concept_write must succeed.
	trWrite := decodeToolResult(t, resps[1])
	if trWrite.IsError {
		t.Fatalf("concept_write: unexpected error: %v", trWrite.Content)
	}

	// Search must return the written concept without any reindex.
	trSearch := decodeToolResult(t, resps[2])
	if trSearch.IsError {
		t.Fatalf("search after concept_write: unexpected error: %v", trSearch.Content)
	}
	if !strings.Contains(trSearch.Content[0].Text, "notes/kw-test") {
		t.Errorf("search after concept_write: expected 'notes/kw-test' in results (index not auto-updated?): %s", trSearch.Content[0].Text)
	}
}

// D136: reindex is one tool with two levels of thoroughness. No arguments
// keeps the incremental reconciliation — with or without SQLite since D245;
// full=true rebuilds everything.
func TestServer_Reindex_Modes(t *testing.T) {
	t.Parallel()
	callReindex := func(t *testing.T, s *Server, args string) ToolResult {
		t.Helper()
		msgs := []string{
			`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
			`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"reindex","arguments":` + args + `}}`,
		}
		return decodeToolResult(t, runMCPSequence(t, s, msgs)[1])
	}

	t.Run("incremental with sqlite", func(t *testing.T) {
		k := setupTestKB(t)
		sqlIdx, err := sqlindex.Open(filepath.Join(t.TempDir(), "index.db"))
		if err != nil {
			t.Fatalf("sqlindex.Open: %v", err)
		}
		defer sqlIdx.Close()
		s := New("1.0.0")
		RegisterKBTools(s, k, Deps{SQLIndex: sqlIdx})
		writeOutOfBand(t, k)

		tr := callReindex(t, s, "{}")
		if tr.IsError {
			t.Fatalf("reindex: %v", tr.Content)
		}
		var counters map[string]int
		if err := json.Unmarshal([]byte(tr.Content[0].Text), &counters); err != nil {
			t.Fatalf("decode reindex result: %v", err)
		}
		for _, key := range []string{"indexed", "updated", "removed"} {
			if _, ok := counters[key]; !ok {
				t.Errorf("reindex result missing %q: %s", key, tr.Content[0].Text)
			}
		}
		if counters["indexed"] != 1 {
			t.Errorf("reindex indexed = %d, want the one out-of-band concept: %s", counters["indexed"], tr.Content[0].Text)
		}
	})

	t.Run("incremental without sqlite", func(t *testing.T) {
		k := setupTestKB(t)
		s := New("1.0.0")
		RegisterKBTools(s, k, Deps{})
		writeOutOfBand(t, k)

		tr := callReindex(t, s, "{}")
		if tr.IsError || !strings.Contains(tr.Content[0].Text, `"indexed":1`) {
			t.Fatalf("reindex without SQLite: expected one indexed concept, got %+v", tr)
		}
	})

	t.Run("full with sqlite", func(t *testing.T) {
		k := setupTestKB(t)
		sqlIdx, err := sqlindex.Open(filepath.Join(t.TempDir(), "index.db"))
		if err != nil {
			t.Fatalf("sqlindex.Open: %v", err)
		}
		defer sqlIdx.Close()
		s := New("1.0.0")
		RegisterKBTools(s, k, Deps{SQLIndex: sqlIdx})

		tr := callReindex(t, s, `{"full":true}`)
		if tr.IsError {
			t.Fatalf("reindex full: %v", tr.Content)
		}
		var result struct {
			Status          string `json:"status"`
			ConceptsIndexed int    `json:"concepts_indexed"`
			SQLUpserted     *int   `json:"sql_upserted"`
		}
		if err := json.Unmarshal([]byte(tr.Content[0].Text), &result); err != nil {
			t.Fatalf("decode reindex full result: %v", err)
		}
		if result.Status != "rebuilt" {
			t.Errorf("status = %q, want rebuilt", result.Status)
		}
		want, _ := sqlIdx.Count()
		if result.ConceptsIndexed != want {
			t.Errorf("concepts_indexed = %d, want the KB's %d concepts", result.ConceptsIndexed, want)
		}
		if result.SQLUpserted == nil {
			t.Error("sql_upserted missing with a SQLite index present")
		}
	})

	t.Run("full without sqlite", func(t *testing.T) {
		k := setupTestKB(t)
		s := New("1.0.0")
		RegisterKBTools(s, k, Deps{})

		// A concept added out of band is invisible until a full rebuild.
		os.WriteFile(filepath.Join(k.DataRoot(), "manutenzione", "outofband.md"),
			[]byte("---\ntype: Note\n---\n# Out of band\nbanana8821zebra\n"), 0o644)

		tr := callReindex(t, s, `{"full":true}`)
		if tr.IsError {
			t.Fatalf("reindex full without SQLite: %v", tr.Content)
		}
		if !strings.Contains(tr.Content[0].Text, `"status":"rebuilt"`) {
			t.Errorf("expected a rebuilt status: %s", tr.Content[0].Text)
		}
		if strings.Contains(tr.Content[0].Text, "sql_upserted") {
			t.Errorf("sql_upserted must be absent without a SQLite index: %s", tr.Content[0].Text)
		}

		found := decodeToolResult(t, runMCPSequence(t, s, []string{
			`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
			`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"search","arguments":{"query":"banana8821zebra"}}}`,
		})[1])
		if found.IsError || !strings.Contains(found.Content[0].Text, "outofband") {
			t.Errorf("search after a full rebuild does not find the out-of-band concept: %+v", found)
		}
	})

	t.Run("full must be a boolean", func(t *testing.T) {
		k := setupTestKB(t)
		s := New("1.0.0")
		RegisterKBTools(s, k, Deps{})

		tr := callReindex(t, s, `{"full":"yes"}`)
		if !tr.IsError || !strings.Contains(tr.Content[0].Text, "invalid params") {
			t.Fatalf("reindex with a non-boolean full: expected a decode error, got %+v", tr)
		}
	})
}

// TestServer_ConceptWrite_UpdatesSQLIndex verifies that, with an active
// SQLIndex, a concept_write is immediately searchable — both on the FTS5 path
// and on the in-memory fallback path (exercised here by closing the SQLite
// index before searching, so SearchFTS fails and toolSearch falls back to the
// in-memory index, which was also updated by concept_write).
func TestServer_ConceptWrite_UpdatesSQLIndex(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	dbPath := filepath.Join(t.TempDir(), "index.db")
	sqlIdx, err := sqlindex.Open(dbPath)
	if err != nil {
		t.Fatalf("sqlindex.Open: %v", err)
	}
	// An open SQLite handle keeps the file locked: on Windows the TempDir
	// cleanup then fails to remove it and the test fails after it has passed.
	defer sqlIdx.Close()

	uniqueKW := "marmalade7723quokka"

	writeAndSearch := func(t *testing.T, s *Server) (trWrite, trSearch ToolResult) {
		t.Helper()
		msgs := []string{
			`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
			`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_write","arguments":{"id":"notes/sql-kw-test","frontmatter":{"type":"Note","title":"SQL KW Test"},"body":"# Body\n\n` + uniqueKW + `\n\n[[manutenzione/test-runbook]]\n"}}}`,
			`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"search","arguments":{"query":"` + uniqueKW + `"}}}`,
		}
		resps := runMCPSequence(t, s, msgs)
		if len(resps) != 3 {
			t.Fatalf("expected 3 responses, received %d", len(resps))
		}
		return decodeToolResult(t, resps[1]), decodeToolResult(t, resps[2])
	}

	t.Run("fts5", func(t *testing.T) {
		s := New("1.0.0")
		RegisterKBTools(s, k, Deps{SQLIndex: sqlIdx})

		trWrite, trSearch := writeAndSearch(t, s)
		if trWrite.IsError {
			t.Fatalf("concept_write: unexpected error: %v", trWrite.Content)
		}
		if trSearch.IsError {
			t.Fatalf("search after concept_write: unexpected error: %v", trSearch.Content)
		}
		if !strings.Contains(trSearch.Content[0].Text, "notes/sql-kw-test") {
			t.Errorf("search after concept_write (fts5): expected 'notes/sql-kw-test' in results: %s", trSearch.Content[0].Text)
		}
		if !strings.Contains(trSearch.Content[0].Text, "keyword_fts5") {
			t.Errorf("search after concept_write: expected mode 'keyword_fts5': %s", trSearch.Content[0].Text)
		}
	})

	t.Run("fallback", func(t *testing.T) {
		k := setupTestKB(t)
		dbPath := filepath.Join(t.TempDir(), "index.db")
		sqlIdx, err := sqlindex.Open(dbPath)
		if err != nil {
			t.Fatalf("sqlindex.Open: %v", err)
		}
		// Close the underlying DB so SearchFTS fails and toolSearch falls back
		// to the in-memory index, which concept_write must have kept in sync.
		sqlIdx.Close()

		s := New("1.0.0")
		RegisterKBTools(s, k, Deps{SQLIndex: sqlIdx})

		trWrite, trSearch := writeAndSearch(t, s)
		if trWrite.IsError {
			t.Fatalf("concept_write: unexpected error: %v", trWrite.Content)
		}
		if trSearch.IsError {
			t.Fatalf("search after concept_write: unexpected error: %v", trSearch.Content)
		}
		if !strings.Contains(trSearch.Content[0].Text, "notes/sql-kw-test") {
			t.Errorf("search after concept_write (fallback): expected 'notes/sql-kw-test' in results: %s", trSearch.Content[0].Text)
		}
		if !strings.Contains(trSearch.Content[0].Text, `"mode":"keyword"`) {
			t.Errorf("search after concept_write: expected fallback mode 'keyword': %s", trSearch.Content[0].Text)
		}
	})
}

// TestServer_ConceptMove_UpdatesIndexes verifies that concept_move keeps both
// the in-memory keyword index and the SQLite FTS5 index in sync: a search on
// the concept's content after the move must return only the new ID, never
// the old (stale) one. Covers the in-memory-only path (no SQLIndex), the
// FTS5 path, and the FTS5-closed fallback path (mirroring
// TestServer_ConceptWrite_UpdatesSQLIndex).
func TestServer_ConceptMove_UpdatesIndexes(t *testing.T) {
	t.Parallel()
	uniqueKW := "flamingo4471tesseract"

	writeMoveSearch := func(t *testing.T, s *Server) (trWrite, trMove, trSearch ToolResult) {
		t.Helper()
		msgs := []string{
			`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
			`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_write","arguments":{"id":"notes/move-src","frontmatter":{"type":"Note","title":"Move Src"},"body":"# Body\n\n` + uniqueKW + `\n\n[[manutenzione/test-runbook]]\n"}}}`,
			`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"concept_move","arguments":{"source_id":"notes/move-src","target_id":"notes/move-dst"}}}`,
			`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"search","arguments":{"query":"` + uniqueKW + `"}}}`,
		}
		resps := runMCPSequence(t, s, msgs)
		if len(resps) != 4 {
			t.Fatalf("expected 4 responses, received %d", len(resps))
		}
		return decodeToolResult(t, resps[1]), decodeToolResult(t, resps[2]), decodeToolResult(t, resps[3])
	}

	assertSearchResult := func(t *testing.T, trWrite, trMove, trSearch ToolResult) {
		t.Helper()
		if trWrite.IsError {
			t.Fatalf("concept_write: unexpected error: %v", trWrite.Content)
		}
		if trMove.IsError {
			t.Fatalf("concept_move: unexpected error: %v", trMove.Content)
		}
		if trSearch.IsError {
			t.Fatalf("search after concept_move: unexpected error: %v", trSearch.Content)
		}
		text := trSearch.Content[0].Text
		if !strings.Contains(text, "notes/move-dst") {
			t.Errorf("search after concept_move: expected 'notes/move-dst' in results: %s", text)
		}
		if strings.Contains(text, "notes/move-src") {
			t.Errorf("search after concept_move: stale 'notes/move-src' still present in results: %s", text)
		}
	}

	t.Run("in-memory", func(t *testing.T) {
		k := setupTestKB(t)
		s := New("1.0.0")
		RegisterKBTools(s, k, Deps{})

		trWrite, trMove, trSearch := writeMoveSearch(t, s)
		assertSearchResult(t, trWrite, trMove, trSearch)
	})

	t.Run("fts5", func(t *testing.T) {
		k := setupTestKB(t)
		dbPath := filepath.Join(t.TempDir(), "index.db")
		sqlIdx, err := sqlindex.Open(dbPath)
		if err != nil {
			t.Fatalf("sqlindex.Open: %v", err)
		}
		defer sqlIdx.Close()
		s := New("1.0.0")
		RegisterKBTools(s, k, Deps{SQLIndex: sqlIdx})

		trWrite, trMove, trSearch := writeMoveSearch(t, s)
		assertSearchResult(t, trWrite, trMove, trSearch)
		if !strings.Contains(trSearch.Content[0].Text, "keyword_fts5") {
			t.Errorf("search after concept_move: expected mode 'keyword_fts5': %s", trSearch.Content[0].Text)
		}
	})

	t.Run("fallback", func(t *testing.T) {
		k := setupTestKB(t)
		dbPath := filepath.Join(t.TempDir(), "index.db")
		sqlIdx, err := sqlindex.Open(dbPath)
		if err != nil {
			t.Fatalf("sqlindex.Open: %v", err)
		}
		// Close the underlying DB so SearchFTS fails and toolSearch falls back
		// to the in-memory index, which concept_move must have kept in sync.
		sqlIdx.Close()

		s := New("1.0.0")
		RegisterKBTools(s, k, Deps{SQLIndex: sqlIdx})

		trWrite, trMove, trSearch := writeMoveSearch(t, s)
		assertSearchResult(t, trWrite, trMove, trSearch)
		if !strings.Contains(trSearch.Content[0].Text, `"mode":"keyword"`) {
			t.Errorf("search after concept_move: expected fallback mode 'keyword': %s", trSearch.Content[0].Text)
		}
	})
}

// TestServer_ConceptMove_StubsImplicitDossierIndex verifies that concept_move
// (D72 WP4) inherits WriteConcept's implicit-dossier stub: moving a concept
// into a new, previously non-existent archive/dossier path creates the
// dossier's index.md, so index_get never fails on a real dossier.
func TestServer_ConceptMove_StubsImplicitDossierIndex(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_write","arguments":{"id":"notes/move-src","frontmatter":{"type":"Note","title":"Move Src"},"body":"# Body\n\n[[manutenzione/test-runbook]]\n"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"concept_move","arguments":{"source_id":"notes/move-src","target_id":"notes/sub-topic/moved"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)
	if len(resps) != 3 {
		t.Fatalf("expected 3 responses, received %d", len(resps))
	}
	trWrite := decodeToolResult(t, resps[1])
	if trWrite.IsError {
		t.Fatalf("concept_write: unexpected error: %v", trWrite.Content)
	}
	trMove := decodeToolResult(t, resps[2])
	if trMove.IsError {
		t.Fatalf("concept_move: unexpected error: %v", trMove.Content)
	}

	content, err := os.ReadFile(filepath.Join(k.DataRoot(), "notes", "sub-topic", "index.md"))
	if err != nil {
		t.Fatalf("expected stub index.md for implicitly created dossier notes/sub-topic: %v", err)
	}
	if !strings.Contains(string(content), "type: Index") || !strings.Contains(string(content), "title: Sub Topic") {
		t.Errorf("unexpected stub index.md content: %q", content)
	}
}

// writeTestConcept writes a minimal concept file directly to disk under k's
// DataRoot (bypassing concept_write), creating parent directories as needed.
// Used by concept_move batch tests (D72 WP1) to set up link fixtures.
func writeTestConcept(t *testing.T, k *kb.KB, id, body string) {
	t.Helper()
	absPath := filepath.Join(k.DataRoot(), id+".md")
	if err := os.MkdirAll(filepath.Dir(absPath), 0o755); err != nil {
		t.Fatalf("writeTestConcept: mkdir: %v", err)
	}
	content := "---\ntype: Note\ntitle: " + id + "\n---\n" + body
	if err := os.WriteFile(absPath, []byte(content), 0o644); err != nil {
		t.Fatalf("writeTestConcept: %v", err)
	}
}

// readTestConceptContent reads a concept's raw file content (frontmatter +
// body) directly from disk under k's DataRoot.
func readTestConceptContent(t *testing.T, k *kb.KB, id string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(k.DataRoot(), id+".md"))
	if err != nil {
		t.Fatalf("readTestConceptContent %q: %v", id, err)
	}
	return string(data)
}

// TestServer_ConceptMove_BatchRewriteLinks covers D72 WP1: a batch of 3
// moves plus the default backlink rewrite, checking all three link forms
// (simple wiki-link, wiki-link with an anchor, relative markdown link) and
// that the search index reflects the new IDs.
func TestServer_ConceptMove_BatchRewriteLinks(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	writeTestConcept(t, k, "notes/x1", "# X1\n\nuniqueKeywordX1Zephyr\n")
	writeTestConcept(t, k, "notes/x2", "# X2\n")
	writeTestConcept(t, k, "notes/x3", "# X3\n")
	writeTestConcept(t, k, "notes/linker",
		"Wiki simple: [[notes/x1]]\n\nWiki anchor: [[notes/x2#Section]]\n\nMarkdown rel: [text](x3.md)\n")

	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{})

	moveArgs := `{"moves":[` +
		`{"source_id":"notes/x1","target_id":"notes/moved-x1"},` +
		`{"source_id":"notes/x2","target_id":"notes/moved-x2"},` +
		`{"source_id":"notes/x3","target_id":"notes/moved-x3"}` +
		`]}`
	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_move","arguments":` + moveArgs + `}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"search","arguments":{"query":"uniqueKeywordX1Zephyr"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)
	if len(resps) != 3 {
		t.Fatalf("expected 3 responses, got %d", len(resps))
	}

	trMove := decodeToolResult(t, resps[1])
	if trMove.IsError {
		t.Fatalf("concept_move: unexpected error: %v", trMove.Content)
	}

	var result struct {
		Moves []struct {
			SourceID string `json:"source_id"`
			TargetID string `json:"target_id"`
		} `json:"moves"`
		Rewritten []struct {
			ID           string `json:"id"`
			Replacements int    `json:"replacements"`
		} `json:"rewritten"`
	}
	if err := json.Unmarshal([]byte(trMove.Content[0].Text), &result); err != nil {
		t.Fatalf("decode concept_move result: %v\n%s", err, trMove.Content[0].Text)
	}
	if len(result.Moves) != 3 {
		t.Fatalf("expected 3 applied moves, got %d: %v", len(result.Moves), result.Moves)
	}

	foundLinker := false
	for _, r := range result.Rewritten {
		if r.ID == "notes/linker" {
			foundLinker = true
			if r.Replacements != 3 {
				t.Errorf("notes/linker: expected 3 replacements, got %d", r.Replacements)
			}
		}
	}
	if !foundLinker {
		t.Fatalf("expected notes/linker in rewritten list: %v", result.Rewritten)
	}

	linkerBody := readTestConceptContent(t, k, "notes/linker")
	for _, want := range []string{"[[notes/moved-x1]]", "[[notes/moved-x2#Section]]", "(moved-x3.md)"} {
		if !strings.Contains(linkerBody, want) {
			t.Errorf("notes/linker: expected %q in rewritten body, got:\n%s", want, linkerBody)
		}
	}
	for _, unwanted := range []string{"[[notes/x1]]", "[[notes/x2#Section]]", "(x3.md)"} {
		if strings.Contains(linkerBody, unwanted) {
			t.Errorf("notes/linker: stale link %q still present:\n%s", unwanted, linkerBody)
		}
	}

	trSearch := decodeToolResult(t, resps[2])
	if trSearch.IsError {
		t.Fatalf("search: unexpected error: %v", trSearch.Content)
	}
	searchText := trSearch.Content[0].Text
	if !strings.Contains(searchText, `"id":"notes/moved-x1"`) {
		t.Errorf("search: expected id 'notes/moved-x1' in results: %s", searchText)
	}
	if strings.Contains(searchText, `"id":"notes/x1"`) {
		t.Errorf("search: stale id 'notes/x1' still present: %s", searchText)
	}
}

// TestServer_ConceptMove_BatchInvalidEntry_NoMoveApplied verifies that
// validation runs over the whole batch before any move is applied: one
// invalid entry (a target that is already occupied) must abort the entire
// call, leaving the KB untouched.
func TestServer_ConceptMove_BatchInvalidEntry_NoMoveApplied(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	writeTestConcept(t, k, "notes/p1", "# P1\n")
	writeTestConcept(t, k, "notes/p2", "# P2\n")
	writeTestConcept(t, k, "notes/occupied", "# Occupied\n")

	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{})

	moveArgs := `{"moves":[` +
		`{"source_id":"notes/p1","target_id":"notes/moved-p1"},` +
		`{"source_id":"notes/p2","target_id":"notes/occupied"}` +
		`]}`
	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_move","arguments":` + moveArgs + `}}`,
	}
	resps := runMCPSequence(t, s, msgs)
	tr := decodeToolResult(t, resps[1])
	if !tr.IsError {
		t.Fatalf("expected concept_move to fail on conflicting target, got: %v", tr.Content)
	}

	if _, err := os.Stat(filepath.Join(k.DataRoot(), "notes", "p1.md")); err != nil {
		t.Errorf("notes/p1.md should still exist: %v", err)
	}
	if _, err := os.Stat(filepath.Join(k.DataRoot(), "notes", "p2.md")); err != nil {
		t.Errorf("notes/p2.md should still exist: %v", err)
	}
	if _, err := os.Stat(filepath.Join(k.DataRoot(), "notes", "moved-p1.md")); !os.IsNotExist(err) {
		t.Errorf("notes/moved-p1.md should not exist (batch must be atomic), stat err=%v", err)
	}
}

// TestServer_ConceptMove_SingleFormBackCompat verifies that the top-level
// source_id/target_id form still works exactly as before batching was
// introduced, and that mixing it with 'moves' is rejected.
func TestServer_ConceptMove_SingleFormBackCompat(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	writeTestConcept(t, k, "notes/single-src", "# Src\n")

	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_move","arguments":{"source_id":"notes/single-src","target_id":"notes/single-dst"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)
	tr := decodeToolResult(t, resps[1])
	if tr.IsError {
		t.Fatalf("concept_move (single form): unexpected error: %v", tr.Content)
	}
	if !strings.Contains(tr.Content[0].Text, `"notes/single-dst"`) {
		t.Errorf("expected 'notes/single-dst' in result: %s", tr.Content[0].Text)
	}
	if _, err := os.Stat(filepath.Join(k.DataRoot(), "notes", "single-dst.md")); err != nil {
		t.Errorf("notes/single-dst.md should exist: %v", err)
	}

	msgs2 := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_move","arguments":{"source_id":"a","target_id":"b","moves":[{"source_id":"c","target_id":"d"}]}}}`,
	}
	resps2 := runMCPSequence(t, s, msgs2)
	tr2 := decodeToolResult(t, resps2[1])
	if !tr2.IsError {
		t.Fatalf("expected error when mixing 'moves' with top-level source_id/target_id, got: %v", tr2.Content)
	}
}

// TestServer_ConceptMove_ChainedLinksBetweenMovedConcepts verifies that when
// a moved concept links to another concept moved in the same batch, the
// backlink rewrite pass applies the full old→new map on the already-
// relocated file (post-move state), not the pre-move one.
func TestServer_ConceptMove_ChainedLinksBetweenMovedConcepts(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	writeTestConcept(t, k, "dossier/a", "Links to [[dossier/b]].\n")
	writeTestConcept(t, k, "dossier/b", "# B\n")

	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{})

	moveArgs := `{"moves":[` +
		`{"source_id":"dossier/a","target_id":"newdossier/moved-a"},` +
		`{"source_id":"dossier/b","target_id":"newdossier/moved-b"}` +
		`]}`
	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_move","arguments":` + moveArgs + `}}`,
	}
	resps := runMCPSequence(t, s, msgs)
	tr := decodeToolResult(t, resps[1])
	if tr.IsError {
		t.Fatalf("concept_move: unexpected error: %v", tr.Content)
	}

	movedABody := readTestConceptContent(t, k, "newdossier/moved-a")
	if !strings.Contains(movedABody, "[[newdossier/moved-b]]") {
		t.Errorf("expected moved-a to link to moved-b's new id, got:\n%s", movedABody)
	}
	if strings.Contains(movedABody, "[[dossier/b]]") {
		t.Errorf("stale link to dossier/b still present:\n%s", movedABody)
	}
}

// TestEnsureSQLIndexFresh_ColdStart reproduces the cold-start bug: a KB with
// concepts already on disk (as after a fresh git clone) but a brand-new,
// empty SQLite index (.cartographer/index.db is gitignored). EnsureSQLIndexFresh
// must rebuild the FTS5 table from disk so keyword search finds the concepts
// without requiring a manual reindex call.
func TestEnsureSQLIndexFresh_ColdStart(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t) // already has manutenzione/test-runbook

	os.MkdirAll(filepath.Join(k.DataRoot(), "manutenzione"), 0o755)
	os.WriteFile(filepath.Join(k.DataRoot(), "manutenzione", "second.md"),
		[]byte("---\ntype: Note\ntitle: Second\n---\n# Second\nkeywordAlpha\n"), 0o644)
	os.WriteFile(filepath.Join(k.DataRoot(), "manutenzione", "third.md"),
		[]byte("---\ntype: Note\ntitle: Third\n---\n# Third\nkeywordBeta\n"), 0o644)

	dbPath := filepath.Join(t.TempDir(), "index.db")
	sqlIdx, err := sqlindex.Open(dbPath)
	if err != nil {
		t.Fatalf("sqlindex.Open: %v", err)
	}
	defer sqlIdx.Close()

	if n, err := sqlIdx.Count(); err != nil || n != 0 {
		t.Fatalf("precondition: expected empty index, got count=%d err=%v", n, err)
	}

	stats, err := EnsureSQLIndexFresh(k, sqlIdx)
	if err != nil {
		t.Fatalf("EnsureSQLIndexFresh: %v", err)
	}
	if stats.Indexed != 3 || stats.Updated != 0 || stats.Removed != 0 {
		t.Errorf("EnsureSQLIndexFresh: got %+v, want indexed=3", stats)
	}

	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{SQLIndex: sqlIdx})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"search","arguments":{"query":"keywordAlpha"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)
	tr := decodeToolResult(t, resps[1])
	if tr.IsError {
		t.Fatalf("search: isError=true: %v", tr.Content)
	}
	if !strings.Contains(tr.Content[0].Text, "manutenzione/second") {
		t.Errorf("search after cold-start rebuild: expected 'manutenzione/second': %s", tr.Content[0].Text)
	}
	if !strings.Contains(tr.Content[0].Text, "keyword_fts5") {
		t.Errorf("search after cold-start rebuild: expected mode 'keyword_fts5': %s", tr.Content[0].Text)
	}

	// A second call on an already-populated, unchanged index is a no-op.
	stats2, err := EnsureSQLIndexFresh(k, sqlIdx)
	if err != nil {
		t.Fatalf("EnsureSQLIndexFresh (second call): %v", err)
	}
	if stats2 != (ReconcileStats{}) {
		t.Errorf("EnsureSQLIndexFresh (second call): expected no-op, got %+v", stats2)
	}
}

func TestReconcileIndex_OutOfBandChanges(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	sqlIdx, err := sqlindex.Open(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer sqlIdx.Close()

	if stats, err := EnsureSQLIndexFresh(k, sqlIdx); err != nil || stats.Indexed == 0 {
		t.Fatalf("initial reconcile = %+v, %v", stats, err)
	}
	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{SQLIndex: sqlIdx})

	newPath := filepath.Join(k.DataRoot(), "manutenzione", "out-of-band.md")
	if err := os.WriteFile(newPath, []byte("---\ntype: Note\n---\n# Out of band\nreconcileunique\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"reindex","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"search","arguments":{"query":"reconcileunique"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)
	if got := decodeToolResult(t, resps[1]); got.IsError || !strings.Contains(got.Content[0].Text, `"indexed":1`) {
		t.Fatalf("reindex add = %+v", got)
	}
	if got := decodeToolResult(t, resps[2]); got.IsError || !strings.Contains(got.Content[0].Text, "manutenzione/out-of-band") {
		t.Fatalf("search after add = %+v", got)
	}

	if err := os.Remove(newPath); err != nil {
		t.Fatal(err)
	}
	msgs = []string{
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"reindex","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"search","arguments":{"query":"reconcileunique"}}}`,
	}
	resps = runMCPSequence(t, s, msgs)
	if got := decodeToolResult(t, resps[0]); got.IsError || !strings.Contains(got.Content[0].Text, `"removed":1`) {
		t.Fatalf("reindex remove = %+v", got)
	}
	if got := decodeToolResult(t, resps[1]); got.IsError || !strings.Contains(got.Content[0].Text, `"count":0`) {
		t.Fatalf("search after removal = %+v", got)
	}
	if stats, err := ReconcileIndex(k, nil, sqlIdx); err != nil || stats != (ReconcileStats{}) {
		t.Fatalf("unchanged reconcile = %+v, %v", stats, err)
	}
}

func TestEnsureSQLIndexFresh_ReconcilesNonEmptyDrift(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	sqlIdx, err := sqlindex.Open(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer sqlIdx.Close()
	if _, err := EnsureSQLIndexFresh(k, sqlIdx); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(k.DataRoot(), "manutenzione", "test-runbook.md")
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(content, []byte("\nbootreconcileunique\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	stats, err := EnsureSQLIndexFresh(k, sqlIdx)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Updated != 1 || stats.Indexed != 0 || stats.Removed != 0 {
		t.Fatalf("startup drift reconcile = %+v, want one updated", stats)
	}
}

// TestServer_SyncCheck verifies that sync_check returns a non-empty revision
// and that in_sync=true when the applied_revision matches the manifest's.
func TestServer_SyncCheck(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)

	bundleFS := fstest.MapFS{
		"bundled/kb-create/SKILL.md": &fstest.MapFile{
			Data: []byte("---\nname: kb-create\ndescription: Guide KB creation\nversion: \"1.0\"\n---\nBody.\n"),
		},
	}

	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{BundleFS: bundleFS})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"sync_check","arguments":{}}}`,
	}
	resps := runMCPSequence(t, s, msgs)

	if len(resps) != 2 {
		t.Fatalf("expected 2 responses, received %d", len(resps))
	}

	tr := decodeToolResult(t, resps[1])
	if tr.IsError {
		t.Fatalf("sync_check: isError=true: %v", tr.Content)
	}

	// Verify the response contains revision and artifacts.
	var result map[string]interface{}
	if err := json.Unmarshal([]byte(tr.Content[0].Text), &result); err != nil {
		t.Fatalf("sync_check: response is not JSON: %v", err)
	}
	rev, ok := result["revision"].(string)
	if !ok || rev == "" {
		t.Errorf("sync_check: revision empty or missing: %v", result)
	}
	if _, ok := result["in_sync"]; !ok {
		t.Error("sync_check: in_sync field missing")
	}
	if _, ok := result["artifacts"]; !ok {
		t.Error("sync_check: artifacts field missing")
	}

	// Second check with the correct revision → in_sync=true.
	argsInSync := fmt.Sprintf(`{"applied_revision":"%s"}`, rev)
	msgs2 := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"sync_check","arguments":` + argsInSync + `}}`,
	}
	resps2 := runMCPSequence(t, s, msgs2)
	tr2 := decodeToolResult(t, resps2[1])
	var result2 map[string]interface{}
	json.Unmarshal([]byte(tr2.Content[0].Text), &result2)
	if result2["in_sync"] != true {
		t.Errorf("sync_check: expected in_sync=true with the correct revision: %v", result2)
	}
}

// TestServer_SyncPull verifies that sync_pull returns a revision and each
// artifact's file contents (base64), decodable and consistent with the test bundle.
func TestServer_SyncPull(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	skillDir := filepath.Join(k.Root, "skills", "binary")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: binary\ndescription: test\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "asset.bin"), []byte{0, 0xff, 1}, 0o755); err != nil {
		t.Fatal(err)
	}
	commitFixtures(t, k.Root)

	bundleFS := fstest.MapFS{
		"bundled/kb-create/SKILL.md": &fstest.MapFile{
			Data: []byte("---\nname: kb-create\ndescription: Guide KB creation\nversion: \"1.0\"\n---\nBody sync_pull.\n"),
		},
	}

	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{BundleFS: bundleFS})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"sync_pull","arguments":{}}}`,
	}
	resps := runMCPSequence(t, s, msgs)

	if len(resps) != 2 {
		t.Fatalf("expected 2 responses, received %d", len(resps))
	}

	tr := decodeToolResult(t, resps[1])
	if tr.IsError {
		t.Fatalf("sync_pull: isError=true: %v", tr.Content)
	}

	var result struct {
		Revision  string `json:"revision"`
		Artifacts []struct {
			Kind        string `json:"kind"`
			Name        string `json:"name"`
			Source      string `json:"source"`
			ContentHash string `json:"content_hash"`
			Signed      bool   `json:"signed"`
			BuiltIn     bool   `json:"built_in"`
			Files       []struct {
				Path       string `json:"path"`
				ContentB64 string `json:"content_b64"`
				Executable bool   `json:"executable"`
			} `json:"files"`
		} `json:"artifacts"`
	}
	if err := json.Unmarshal([]byte(tr.Content[0].Text), &result); err != nil {
		t.Fatalf("sync_pull: response is not JSON: %v", err)
	}
	if result.Revision == "" {
		t.Error("sync_pull: empty revision")
	}
	// 2 artifacts expected: the bundled kb-create skill + the imprinting
	// "instructions" artifact that BuildManifest always generates, one per KB (D56).
	if len(result.Artifacts) != 3 {
		t.Fatalf("sync_pull: expected 3 artifacts, got %d: %+v", len(result.Artifacts), result.Artifacts)
	}
	var art, instr *struct {
		Kind        string `json:"kind"`
		Name        string `json:"name"`
		Source      string `json:"source"`
		ContentHash string `json:"content_hash"`
		Signed      bool   `json:"signed"`
		BuiltIn     bool   `json:"built_in"`
		Files       []struct {
			Path       string `json:"path"`
			ContentB64 string `json:"content_b64"`
			Executable bool   `json:"executable"`
		} `json:"files"`
	}
	for i := range result.Artifacts {
		switch result.Artifacts[i].Kind {
		case "skill":
			if result.Artifacts[i].Name == "kb-create" {
				art = &result.Artifacts[i]
			}
		case "instructions":
			instr = &result.Artifacts[i]
		}
	}
	if art == nil {
		t.Fatalf("sync_pull: no skill artifact found: %+v", result.Artifacts)
	}
	if instr == nil {
		t.Fatalf("sync_pull: no instructions artifact found: %+v", result.Artifacts)
	}
	if instr.Source == "bundle" || len(instr.Files) != 1 || instr.Files[0].Path != "instructions.md" {
		t.Errorf("sync_pull: unexpected instructions artifact: %+v", instr)
	}
	if art.Name != "kb-create" || art.Source != "bundle" || art.Signed || !art.BuiltIn {
		t.Errorf("sync_pull: unexpected artifact: %+v", art)
	}
	if len(art.Files) != 1 || art.Files[0].Path != "SKILL.md" {
		t.Fatalf("sync_pull: expected 1 SKILL.md file, got %+v", art.Files)
	}
	decoded, err := base64.StdEncoding.DecodeString(art.Files[0].ContentB64)
	if err != nil {
		t.Fatalf("sync_pull: content_b64 not decodable: %v", err)
	}
	if !strings.Contains(string(decoded), "Body sync_pull.") {
		t.Errorf("sync_pull: unexpected decoded content: %s", decoded)
	}
	foundBinary := false
	for _, a := range result.Artifacts {
		if a.Name != "binary" {
			continue
		}
		foundBinary = true
		assetB64 := ""
		assetExec := false
		for i := range a.Files {
			if a.Files[i].Path == "asset.bin" {
				assetB64, assetExec = a.Files[i].ContentB64, a.Files[i].Executable
			}
		}
		if assetB64 == "" || (execbit.Supported && !assetExec) {
			t.Fatalf("sync_pull: binary skill mode missing: %+v", a.Files)
		}
		got, err := base64.StdEncoding.DecodeString(assetB64)
		if err != nil || string(got) != string([]byte{0, 0xff, 1}) {
			t.Fatalf("sync_pull binary bytes: %x %v", got, err)
		}
	}
	if !foundBinary {
		t.Fatal("sync_pull: binary artifact missing")
	}
}

// listToolNames issues initialize + tools/list against s and returns the
// advertised tool names.
func listToolNames(t *testing.T, s *Server) map[string]bool {
	t.Helper()
	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`,
	}
	resps := runMCPSequence(t, s, msgs)
	if len(resps) != 2 || resps[1].Error != nil {
		t.Fatalf("tools/list: unexpected responses: %+v", resps)
	}
	resultBytes, _ := json.Marshal(resps[1].Result)
	var result struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(resultBytes, &result); err != nil {
		t.Fatalf("tools/list: decode: %v", err)
	}
	names := map[string]bool{}
	for _, tool := range result.Tools {
		names[tool.Name] = true
	}
	return names
}

// The _meta key lifts the agent profile only: a read-only session still lists
// no write tool, and a read-min one only its own set (#2923).
func TestServer_AllToolsKeyKeepsTheSessionFilters(t *testing.T) {
	t.Parallel()
	s := New("test")
	RegisterKBTools(s, setupTestKB(t), Deps{})
	s.SetToolsProfile("agent")
	list := func() []string {
		resps := runMCPSequence(t, s, []string{
			`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
			`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{"_meta":{"` + MetaAllTools + `":true}}}`,
		})
		b, _ := json.Marshal(resps[1].Result)
		var r struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		}
		if err := json.Unmarshal(b, &r); err != nil || len(r.Tools) == 0 {
			t.Fatalf("tools/list: %v %s", err, b)
		}
		var names []string
		for _, tool := range r.Tools {
			names = append(names, tool.Name)
		}
		return names
	}
	s.readOnlySession = true
	ro := list()
	if !slices.Contains(ro, "graph_path") {
		t.Errorf("read-only: the key lists no advanced read tool: %v", ro)
	}
	for _, n := range ro {
		if s.toolWrites(n) {
			t.Errorf("read-only: write tool %q listed", n)
		}
	}
	s.readOnlySession, s.readMinSession = false, true
	for _, n := range list() {
		if !inReadMinProfile(n) {
			t.Errorf("read-min: %q listed", n)
		}
	}
}

// TestServer_ToolsProfile is the golden test for the tools profile (D65):
// under "agent" tools/list advertises exactly the core set below; everything
// else must be classified in advancedToolNames (visibility.go). Adding a tool
// without classifying it fails this test. Hidden tools stay callable via
// tools/call.
func TestServer_ToolsProfile(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("test")
	bundleFS := fstest.MapFS{
		"bundled/kb-create/SKILL.md": &fstest.MapFile{
			Data: []byte("---\nname: kb-create\ndescription: Guide KB creation\nversion: \"1.0\"\n---\nBody here.\n"),
		},
	}
	RegisterKBTools(s, k, Deps{BundleFS: bundleFS})

	// Default (no SetToolsProfile): full list, historical behavior.
	all := listToolNames(t, s)
	if len(all) != len(s.Tools()) {
		t.Errorf("default profile: expected all %d tools advertised, got %d", len(s.Tools()), len(all))
	}

	// Agent profile: exactly the core set.
	s.SetToolsProfile("agent")
	agentVisible := []string{
		"atlas_overview", "index_get", "concept_read", "concept_history", "log_tail", "changes_since",
		"concept_write", "concept_new", "concept_patch", "concept_batch", "import_session", "index_patch", "map_create", "map_update", "map_delete", "concept_expand", "log_append", "snapshot",
		"map_list", "concept_list", "graph_neighbors", "graph_context", "link_suggest", "search",
		"supersede", "concept_move", "concept_delete",
		"conflicts_list", "git_conflict_resolve",
		"artifact_read", "artifact_write", "artifact_delete", "template_list",
		"asset_read", "asset_list", "asset_write", "asset_delete",
		"validate", "lint", "gate_check", "kb_status", "kb_repair", "kb_review", "work_list", "source_register", "source_list", "ingest_setup", "kb_guide",
		"secret_set", "secret_resolve", "secret_list", "service_get",
	}
	got := listToolNames(t, s)
	for _, name := range agentVisible {
		if !got[name] {
			t.Errorf("agent profile: core tool %q not advertised", name)
		}
	}
	if len(got) != len(agentVisible) {
		for name := range got {
			if !ToolAdvanced(name) {
				continue
			}
			t.Errorf("agent profile: advanced tool %q must not be advertised", name)
		}
		t.Errorf("agent profile: expected %d tools, got %d", len(agentVisible), len(got))
	}

	// The _meta key lists the advanced tools too (#2923).
	all2 := runMCPSequence(t, s, []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{"_meta":{"` + MetaAllTools + `":true}}}`,
	})
	if b, _ := json.Marshal(all2[1].Result); !strings.Contains(string(b), `"name":"lease"`) {
		t.Errorf("tools/list with %s does not list lease: %s", MetaAllTools, b)
	}

	// Classification completeness: every registered tool is either core or advanced.
	coreSet := map[string]bool{}
	for _, name := range agentVisible {
		coreSet[name] = true
	}
	for name := range s.Tools() {
		if !coreSet[name] && !ToolAdvanced(name) {
			t.Errorf("tool %q is neither in the agent core set nor in advancedToolNames: classify it (visibility.go)", name)
		}
		if coreSet[name] && ToolAdvanced(name) {
			t.Errorf("tool %q is both core and advanced", name)
		}
	}

	// Hidden tools stay callable via tools/call under the agent profile.
	callResps := runMCPSequence(t, s, []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"reindex","arguments":{"full":true}}}`,
	})
	tr := decodeToolResult(t, callResps[1])
	if tr.IsError {
		t.Errorf("agent profile: hidden tool reindex must stay callable, got error: %v", tr.Content)
	}

	// D123: the descriptor-bound governance loop must be advertised with the
	// read-only hint, matching their ReadOnly:true classification.
	listResp := runMCPSequence(t, s, []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`,
	})
	resultBytes, _ := json.Marshal(listResp[1].Result)
	var listResult struct {
		Tools []struct {
			Name        string `json:"name"`
			Annotations struct {
				ReadOnlyHint bool `json:"readOnlyHint"`
			} `json:"annotations"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(resultBytes, &listResult); err != nil {
		t.Fatalf("tools/list: decode: %v", err)
	}
	toolsByName := map[string]bool{}
	for _, tl := range listResult.Tools {
		toolsByName[tl.Name] = tl.Annotations.ReadOnlyHint
	}
	for _, name := range []string{"validate", "lint", "gate_check", "kb_status"} {
		readOnlyHint, ok := toolsByName[name]
		if !ok {
			t.Errorf("agent profile: governance tool %q not advertised", name)
			continue
		}
		if !readOnlyHint {
			t.Errorf("agent profile: governance tool %q must advertise readOnlyHint:true", name)
		}
	}

	// D906: unlisted does not mean refused. An advanced tool, absent from the
	// list above, is served when a call names it.
	if got["graph_path"] || !ToolAdvanced("graph_path") {
		t.Fatal("graph_path must be an advanced tool for this check")
	}
	resps := runMCPSequence(t, s, []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"graph_path","arguments":{}}}`,
	})
	if len(resps) != 2 || resps[1].Error != nil {
		t.Fatalf("tools/call of an advanced tool: unexpected responses: %+v", resps)
	}
	if b, _ := json.Marshal(resps[1].Result); strings.Contains(string(b), "tool not found") {
		t.Errorf("an advanced tool hidden from tools/list must stay callable by name, got %s", b)
	}

	// Full profile: everything advertised again.
	s.SetToolsProfile("full")
	if got := listToolNames(t, s); len(got) != len(s.Tools()) {
		t.Errorf("full profile: expected all %d tools advertised, got %d", len(s.Tools()), len(got))
	}
}

func TestServer_AssetToolsRoundTripAndClassification(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	if err := k.ExpandConcept("manutenzione/test-runbook"); err != nil {
		t.Fatalf("ExpandConcept: %v", err)
	}
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	for _, name := range []string{"asset_read", "asset_list"} {
		if !s.Tools()[name].ReadOnly || ToolRequiresWrite(name) {
			t.Errorf("%s must be read-only", name)
		}
	}
	for _, name := range []string{"asset_write", "asset_delete"} {
		if s.Tools()[name].ReadOnly || !ToolRequiresWrite(name) {
			t.Errorf("%s must require rw", name)
		}
	}
	if ToolAdvanced("asset_delete") || ToolAdvanced("asset_write") {
		t.Error("asset visibility classification is wrong")
	}

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"asset_write","arguments":{"concept_id":"manutenzione/test-runbook","path":"evidence/raw.bin","content":"/wA=","encoding":"base64","executable":true}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"asset_read","arguments":{"concept_id":"manutenzione/test-runbook","path":"evidence/raw.bin"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"asset_list","arguments":{"concept_id":"manutenzione/test-runbook"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)
	for _, i := range []int{1, 2, 3} {
		if tr := decodeToolResult(t, resps[i]); tr.IsError {
			t.Fatalf("asset tool %d: %v", i, tr.Content)
		}
	}
	var read struct {
		Content    string `json:"content"`
		Encoding   string `json:"encoding"`
		SHA256     string `json:"sha256"`
		Executable bool   `json:"executable"`
	}
	if err := json.Unmarshal([]byte(decodeToolResult(t, resps[2]).Content[0].Text), &read); err != nil {
		t.Fatal(err)
	}
	if read.Encoding != "base64" || read.Content != "/wA=" || (execbit.Supported && !read.Executable) || read.SHA256 == "" {
		t.Fatalf("asset_read lost binary data: %+v", read)
	}
	if _, err := k.WriteAsset("manutenzione/test-runbook", "evidence/search.txt", []byte("asset-only-keyword"), "", nil); err != nil {
		t.Fatalf("WriteAsset search fixture: %v", err)
	}
	searchResult, err := s.Tools()["search"].Handler(authLocalContext(), json.RawMessage(`{"query":"asset-only-keyword"}`))
	if err != nil {
		t.Fatalf("search handler: %v", err)
	}
	// D277: a text asset is searchable, and the hit is its owner concept, never
	// a per-asset result. The binary asset written above stays out of the index.
	if !strings.Contains(searchResult.Content[0].Text, "manutenzione/test-runbook") || strings.Contains(searchResult.Content[0].Text, "\"asset\"") {
		t.Fatalf("text asset not found through its owner: %s", searchResult.Content[0].Text)
	}
	deleteMsg := `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"asset_delete","arguments":{"concept_id":"manutenzione/test-runbook","path":"evidence/raw.bin","if_match":"` + read.SHA256 + `"}}}`
	deleteResp := runMCPSequence(t, s, []string{deleteMsg})
	if tr := decodeToolResult(t, deleteResp[0]); tr.IsError {
		t.Fatalf("asset_delete: %v", tr.Content)
	}
}

func TestServer_ExpandedMoveAndDeleteProtectAssets(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	if err := k.ExpandConcept("manutenzione/test-runbook"); err != nil {
		t.Fatal(err)
	}
	exec := true
	if _, err := k.WriteAsset("manutenzione/test-runbook", "reports/one.csv", []byte("one"), "", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := k.WriteAsset("manutenzione/test-runbook", "scripts/check.sh", []byte("#!/bin/sh\n"), "", &exec); err != nil {
		t.Fatal(err)
	}
	fm, _ := okf.ParseFrontmatter("type: Note\ntitle: Satellite")
	if _, err := k.WriteConcept("manutenzione/test-runbook/child", fm, "# Child\nsatellite-index-keyword\n", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := k.WriteConcept("manutenzione/ref", fm, "# Ref\n[[manutenzione/test-runbook/child]]\n", ""); err != nil {
		t.Fatal(err)
	}
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	move := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"concept_move","arguments":{"source_id":"manutenzione/test-runbook","target_id":"manutenzione/moved"}}}`
	resps := runMCPSequence(t, s, []string{move})
	if tr := decodeToolResult(t, resps[0]); tr.IsError {
		t.Fatalf("concept_move: %v", tr.Content)
	}
	if info, err := os.Stat(filepath.Join(k.DataRoot(), "manutenzione", "moved", "scripts", "check.sh")); err != nil || (execbit.Supported && info.Mode()&0o111 == 0) {
		t.Fatalf("moved executable asset: info=%v err=%v", info, err)
	}
	if _, err := os.Stat(filepath.Join(k.DataRoot(), "manutenzione", "moved", "reports", "one.csv")); err != nil {
		t.Fatalf("moved nested asset: %v", err)
	}
	ref, err := k.ReadConcept("manutenzione/ref")
	if err != nil || !strings.Contains(ref.Body, "[[manutenzione/moved/child]]") {
		t.Fatalf("satellite backlink was not rewritten: data=%+v err=%v", ref, err)
	}
	searchResult, err := s.Tools()["search"].Handler(authLocalContext(), json.RawMessage(`{"query":"satellite-index-keyword"}`))
	if err != nil || !strings.Contains(searchResult.Content[0].Text, "manutenzione/moved/child") || strings.Contains(searchResult.Content[0].Text, "test-runbook/child") {
		t.Fatalf("satellite index mapping: result=%+v err=%v", searchResult, err)
	}

	deleteWithoutForce := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_delete","arguments":{"id":"manutenzione/moved"}}}`
	resps = runMCPSequence(t, s, []string{deleteWithoutForce})
	if tr := decodeToolResult(t, resps[0]); !tr.IsError {
		t.Fatal("concept_delete without force should reject owned assets")
	} else if text := tr.Content[0].Text; !strings.Contains(text, "2 asset(s)") || !strings.Contains(text, "reports/one.csv") || !strings.Contains(text, "scripts/check.sh") {
		t.Fatalf("asset-delete refusal must list count and paths: %s", text)
	}
	if _, err := os.Stat(filepath.Join(k.DataRoot(), "manutenzione", "moved", "reports", "one.csv")); err != nil {
		t.Fatalf("refused delete removed asset: %v", err)
	}
	deleteForce := `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"concept_delete","arguments":{"id":"manutenzione/moved","force":true}}}`
	resps = runMCPSequence(t, s, []string{deleteForce})
	if tr := decodeToolResult(t, resps[0]); tr.IsError {
		t.Fatalf("concept_delete force: %v", tr.Content)
	}
	if _, err := os.Stat(filepath.Join(k.DataRoot(), "manutenzione", "moved", "index.md")); !os.IsNotExist(err) {
		t.Fatalf("force delete kept index: %v", err)
	}
	if _, err := os.Stat(filepath.Join(k.DataRoot(), "manutenzione", "moved", "child.md")); err != nil {
		t.Fatalf("force delete removed satellite: %v", err)
	}
}

func TestServer_ExpandedMoveBatchSwapIsRejectedBeforeRename(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	fm, _ := okf.ParseFrontmatter("type: Note\ntitle: Owner")
	for _, id := range []string{"manutenzione/test-runbook", "manutenzione/second"} {
		if id == "manutenzione/second" {
			if _, err := k.WriteConcept(okf.ConceptID(id), fm, "# Second\n", ""); err != nil {
				t.Fatal(err)
			}
		}
		if err := k.ExpandConcept(okf.ConceptID(id)); err != nil {
			t.Fatal(err)
		}
	}
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	msg := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"concept_move","arguments":{"moves":[{"source_id":"manutenzione/test-runbook","target_id":"manutenzione/second"},{"source_id":"manutenzione/second","target_id":"manutenzione/test-runbook"}]}}}`
	resps := runMCPSequence(t, s, []string{msg})
	if tr := decodeToolResult(t, resps[0]); !tr.IsError {
		t.Fatal("expanded batch swap should be rejected")
	}
	for _, name := range []string{"test-runbook", "second"} {
		if _, err := os.Stat(filepath.Join(k.DataRoot(), "manutenzione", name, "index.md")); err != nil {
			t.Fatalf("swap validation renamed %s before rejection: %v", name, err)
		}
	}
}

// --- concept_patch (D70) ---

// conceptHash decodes the content_hash out of a concept_write/concept_patch
// ToolResult.
func conceptHash(t *testing.T, tr ToolResult) string {
	t.Helper()
	var result struct {
		ContentHash string `json:"content_hash"`
	}
	if err := json.Unmarshal([]byte(tr.Content[0].Text), &result); err != nil {
		t.Fatalf("decode content_hash: %v", err)
	}
	if result.ContentHash == "" {
		t.Fatalf("empty content_hash in response: %s", tr.Content[0].Text)
	}
	return result.ContentHash
}

func TestServer_ConceptPatch_HappyPath(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_write","arguments":{"id":"note/patch-happy","frontmatter":{"type":"Note","title":"Patch Happy"},"body":"# Titolo\n\nRiga uno.\nRiga due.\n\n[[manutenzione/test-runbook]]\n"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)
	trWrite := decodeToolResult(t, resps[1])
	if trWrite.IsError {
		t.Fatalf("concept_write: unexpected error: %v", trWrite.Content)
	}
	hash := conceptHash(t, trWrite)

	patchArgs := fmt.Sprintf(`{"id":"note/patch-happy","old_string":"Riga uno.","new_string":"Riga modificata.","if_match":%q}`, hash)
	resps2 := runMCPSequence(t, s, []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_patch","arguments":` + patchArgs + `}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"concept_read","arguments":{"id":"note/patch-happy"}}}`,
	})

	trPatch := decodeToolResult(t, resps2[1])
	if trPatch.IsError {
		t.Fatalf("concept_patch: unexpected error: %v", trPatch.Content)
	}
	if !strings.Contains(trPatch.Content[0].Text, "content_hash") {
		t.Errorf("concept_patch: response missing content_hash: %s", trPatch.Content[0].Text)
	}

	trRead := decodeToolResult(t, resps2[2])
	if trRead.IsError {
		t.Fatalf("concept_read: unexpected error: %v", trRead.Content)
	}
	if !strings.Contains(trRead.Content[0].Text, "Riga modificata.") {
		t.Errorf("concept_patch: expected patched line present: %s", trRead.Content[0].Text)
	}
	if strings.Contains(trRead.Content[0].Text, "Riga uno.") {
		t.Errorf("concept_patch: old_string should have been replaced: %s", trRead.Content[0].Text)
	}
	if !strings.Contains(trRead.Content[0].Text, "Riga due.") {
		t.Errorf("concept_patch: untouched line should still be present: %s", trRead.Content[0].Text)
	}
}

func TestServer_ConceptPatch_StaleWrite(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_write","arguments":{"id":"note/patch-stale","frontmatter":{"type":"Note"},"body":"# Corpo\n\nTesto originale.\n\n[[manutenzione/test-runbook]]\n"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"concept_patch","arguments":{"id":"note/patch-stale","old_string":"Testo originale.","new_string":"Testo nuovo.","if_match":"hash-sbagliato-xyz"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)

	if tr := decodeToolResult(t, resps[1]); tr.IsError {
		t.Fatalf("concept_write: unexpected error: %v", tr.Content)
	}
	trPatch := decodeToolResult(t, resps[2])
	if !trPatch.IsError {
		t.Fatal("concept_patch with wrong if_match: expected isError=true")
	}
	if !strings.Contains(trPatch.Content[0].Text, "stale_write") {
		t.Errorf("concept_patch: expected 'stale_write': %s", trPatch.Content[0].Text)
	}
}

func TestServer_ConceptPatch_OldStringNotFound(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_write","arguments":{"id":"note/patch-notfound","frontmatter":{"type":"Note"},"body":"# Corpo\n\nTesto presente.\n\n[[manutenzione/test-runbook]]\n"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)
	trWrite := decodeToolResult(t, resps[1])
	if trWrite.IsError {
		t.Fatalf("concept_write: unexpected error: %v", trWrite.Content)
	}
	hash := conceptHash(t, trWrite)

	patchArgs := fmt.Sprintf(`{"id":"note/patch-notfound","old_string":"Testo assente","new_string":"x","if_match":%q}`, hash)
	resps2 := runMCPSequence(t, s, []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_patch","arguments":` + patchArgs + `}}`,
	})
	trPatch := decodeToolResult(t, resps2[1])
	if !trPatch.IsError {
		t.Fatal("concept_patch with absent old_string: expected isError=true")
	}
	if !strings.Contains(trPatch.Content[0].Text, "old_string_not_found") {
		t.Errorf("concept_patch: expected 'old_string_not_found': %s", trPatch.Content[0].Text)
	}
}

func TestServer_ConceptPatch_OldStringAmbiguous(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_write","arguments":{"id":"note/patch-ambiguous","frontmatter":{"type":"Note"},"body":"# Corpo\n\nripetuto qui, ripetuto ancora, e ripetuto di nuovo.\n\n[[manutenzione/test-runbook]]\n"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)
	trWrite := decodeToolResult(t, resps[1])
	if trWrite.IsError {
		t.Fatalf("concept_write: unexpected error: %v", trWrite.Content)
	}
	hash := conceptHash(t, trWrite)

	// Without replace_all: ambiguous (3 occurrences of "ripetuto").
	patchArgs := fmt.Sprintf(`{"id":"note/patch-ambiguous","old_string":"ripetuto","new_string":"unico","if_match":%q}`, hash)
	resps2 := runMCPSequence(t, s, []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_patch","arguments":` + patchArgs + `}}`,
	})
	trPatch := decodeToolResult(t, resps2[1])
	if !trPatch.IsError {
		t.Fatal("concept_patch with ambiguous old_string: expected isError=true")
	}
	if !strings.Contains(trPatch.Content[0].Text, "old_string_ambiguous") {
		t.Errorf("concept_patch: expected 'old_string_ambiguous': %s", trPatch.Content[0].Text)
	}
}

func TestServer_ConceptPatch_ReplaceAll(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_write","arguments":{"id":"note/patch-replaceall","frontmatter":{"type":"Note"},"body":"# Corpo\n\nripetuto qui, ripetuto ancora, e ripetuto di nuovo.\n\n[[manutenzione/test-runbook]]\n"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)
	trWrite := decodeToolResult(t, resps[1])
	if trWrite.IsError {
		t.Fatalf("concept_write: unexpected error: %v", trWrite.Content)
	}
	hash := conceptHash(t, trWrite)

	patchArgs := fmt.Sprintf(`{"id":"note/patch-replaceall","old_string":"ripetuto","new_string":"unico","replace_all":true,"if_match":%q}`, hash)
	resps2 := runMCPSequence(t, s, []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_patch","arguments":` + patchArgs + `}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"concept_read","arguments":{"id":"note/patch-replaceall"}}}`,
	})
	trPatch := decodeToolResult(t, resps2[1])
	if trPatch.IsError {
		t.Fatalf("concept_patch replace_all: unexpected error: %v", trPatch.Content)
	}
	var patchResult struct {
		Replacements int `json:"replacements"`
	}
	if err := json.Unmarshal([]byte(trPatch.Content[0].Text), &patchResult); err != nil {
		t.Fatalf("decode concept_patch result: %v", err)
	}
	if patchResult.Replacements != 3 {
		t.Errorf("concept_patch replace_all: expected 3 replacements, got %d", patchResult.Replacements)
	}

	trRead := decodeToolResult(t, resps2[2])
	if trRead.IsError {
		t.Fatalf("concept_read: unexpected error: %v", trRead.Content)
	}
	if strings.Contains(trRead.Content[0].Text, "ripetuto") {
		t.Errorf("concept_patch replace_all: 'ripetuto' should have been fully replaced: %s", trRead.Content[0].Text)
	}
}

// --- concept_patch batch edits (D76 WP1) ---

func TestServer_ConceptPatch_BatchEdits(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_write","arguments":{"id":"note/patch-batch","frontmatter":{"type":"Note"},"body":"# Titolo\n\nRiga uno.\nRiga due.\nRiga tre.\n\n[[manutenzione/test-runbook]]\n"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)
	trWrite := decodeToolResult(t, resps[1])
	if trWrite.IsError {
		t.Fatalf("concept_write: unexpected error: %v", trWrite.Content)
	}
	hash := conceptHash(t, trWrite)

	// Third edit matches text introduced by the second edit, verifying
	// sequential application (each edit sees the previous edit's result).
	patchArgs := fmt.Sprintf(`{"id":"note/patch-batch","edits":[{"old_string":"Riga uno.","new_string":"Prima riga."},{"old_string":"Riga due.","new_string":"Seconda riga, con MARKER."},{"old_string":"MARKER","new_string":"segnaposto"}],"if_match":%q}`, hash)
	resps2 := runMCPSequence(t, s, []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_patch","arguments":` + patchArgs + `}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"concept_read","arguments":{"id":"note/patch-batch"}}}`,
	})

	trPatch := decodeToolResult(t, resps2[1])
	if trPatch.IsError {
		t.Fatalf("concept_patch batch: unexpected error: %v", trPatch.Content)
	}
	var patchResult struct {
		Replacements int `json:"replacements"`
	}
	if err := json.Unmarshal([]byte(trPatch.Content[0].Text), &patchResult); err != nil {
		t.Fatalf("decode concept_patch result: %v", err)
	}
	if patchResult.Replacements != 3 {
		t.Errorf("concept_patch batch: expected 3 replacements, got %d", patchResult.Replacements)
	}

	trRead := decodeToolResult(t, resps2[2])
	if trRead.IsError {
		t.Fatalf("concept_read: unexpected error: %v", trRead.Content)
	}
	text := trRead.Content[0].Text
	for _, want := range []string{"Prima riga.", "Seconda riga, con segnaposto.", "Riga tre."} {
		if !strings.Contains(text, want) {
			t.Errorf("concept_patch batch: expected %q present: %s", want, text)
		}
	}
	for _, unwanted := range []string{"Riga uno.", "Riga due.", "MARKER"} {
		if strings.Contains(text, unwanted) {
			t.Errorf("concept_patch batch: unexpected %q still present: %s", unwanted, text)
		}
	}
}

func TestServer_ConceptPatch_BatchEdits_FailsMidway(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{})

	body := "# Titolo\n\nRiga uno.\nRiga due.\n\n[[manutenzione/test-runbook]]\n"
	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_write","arguments":{"id":"note/patch-batch-fail","frontmatter":{"type":"Note"},"body":"` + strings.ReplaceAll(body, "\n", `\n`) + `"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)
	trWrite := decodeToolResult(t, resps[1])
	if trWrite.IsError {
		t.Fatalf("concept_write: unexpected error: %v", trWrite.Content)
	}
	hash := conceptHash(t, trWrite)

	// Second edit's old_string does not exist: the whole batch must fail and
	// nothing (not even the first edit) must be written.
	patchArgs := fmt.Sprintf(`{"id":"note/patch-batch-fail","edits":[{"old_string":"Riga uno.","new_string":"Prima riga."},{"old_string":"Testo assente","new_string":"x"}],"if_match":%q}`, hash)
	resps2 := runMCPSequence(t, s, []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_patch","arguments":` + patchArgs + `}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"concept_read","arguments":{"id":"note/patch-batch-fail"}}}`,
	})

	trPatch := decodeToolResult(t, resps2[1])
	if !trPatch.IsError {
		t.Fatal("concept_patch batch with failing edit: expected isError=true")
	}
	if !strings.Contains(trPatch.Content[0].Text, "old_string_not_found") {
		t.Errorf("concept_patch batch: expected 'old_string_not_found': %s", trPatch.Content[0].Text)
	}
	if !strings.Contains(trPatch.Content[0].Text, "edit 2 of 2") {
		t.Errorf("concept_patch batch: expected failing edit index in message: %s", trPatch.Content[0].Text)
	}

	trRead := decodeToolResult(t, resps2[2])
	if trRead.IsError {
		t.Fatalf("concept_read: unexpected error: %v", trRead.Content)
	}
	if !strings.Contains(trRead.Content[0].Text, "Riga uno.") {
		t.Errorf("concept_patch batch: body should be unchanged after mid-batch failure: %s", trRead.Content[0].Text)
	}
	if strings.Contains(trRead.Content[0].Text, "Prima riga.") {
		t.Errorf("concept_patch batch: first edit must not have been applied after mid-batch failure: %s", trRead.Content[0].Text)
	}
}

func TestServer_ConceptPatch_EditsAndTopLevelMutuallyExclusive(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_write","arguments":{"id":"note/patch-mutex","frontmatter":{"type":"Note"},"body":"# Corpo\n\nTesto.\n\n[[manutenzione/test-runbook]]\n"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)
	trWrite := decodeToolResult(t, resps[1])
	if trWrite.IsError {
		t.Fatalf("concept_write: unexpected error: %v", trWrite.Content)
	}
	hash := conceptHash(t, trWrite)

	patchArgs := fmt.Sprintf(`{"id":"note/patch-mutex","old_string":"Testo.","new_string":"x","edits":[{"old_string":"Testo.","new_string":"y"}],"if_match":%q}`, hash)
	resps2 := runMCPSequence(t, s, []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_patch","arguments":` + patchArgs + `}}`,
	})
	trPatch := decodeToolResult(t, resps2[1])
	if !trPatch.IsError {
		t.Fatal("concept_patch with both edits and top-level old_string: expected isError=true")
	}
	if !strings.Contains(trPatch.Content[0].Text, "mutually exclusive") {
		t.Errorf("concept_patch: expected mutual-exclusion error: %s", trPatch.Content[0].Text)
	}
}

func TestServer_ConceptPatch_EmptyEditsArray(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_write","arguments":{"id":"note/patch-empty-edits","frontmatter":{"type":"Note"},"body":"# Corpo\n\nTesto.\n\n[[manutenzione/test-runbook]]\n"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)
	trWrite := decodeToolResult(t, resps[1])
	if trWrite.IsError {
		t.Fatalf("concept_write: unexpected error: %v", trWrite.Content)
	}
	hash := conceptHash(t, trWrite)

	patchArgs := fmt.Sprintf(`{"id":"note/patch-empty-edits","edits":[],"if_match":%q}`, hash)
	resps2 := runMCPSequence(t, s, []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_patch","arguments":` + patchArgs + `}}`,
	})
	trPatch := decodeToolResult(t, resps2[1])
	if !trPatch.IsError {
		t.Fatal("concept_patch with empty edits: expected isError=true")
	}
	if !strings.Contains(trPatch.Content[0].Text, "cannot be empty") {
		t.Errorf("concept_patch: expected 'cannot be empty' error: %s", trPatch.Content[0].Text)
	}
}

func TestServer_ConceptPatch_BatchEditsWithFrontmatter(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_write","arguments":{"id":"note/patch-batch-fm","frontmatter":{"type":"Note","status":"draft"},"body":"# Corpo\n\nRiga uno.\nRiga due.\n\n[[manutenzione/test-runbook]]\n"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)
	trWrite := decodeToolResult(t, resps[1])
	if trWrite.IsError {
		t.Fatalf("concept_write: unexpected error: %v", trWrite.Content)
	}
	hash := conceptHash(t, trWrite)

	patchArgs := fmt.Sprintf(`{"id":"note/patch-batch-fm","edits":[{"old_string":"Riga uno.","new_string":"Prima."},{"old_string":"Riga due.","new_string":"Seconda."}],"frontmatter":{"status":"final"},"if_match":%q}`, hash)
	resps2 := runMCPSequence(t, s, []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_patch","arguments":` + patchArgs + `}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"concept_read","arguments":{"id":"note/patch-batch-fm"}}}`,
	})

	trPatch := decodeToolResult(t, resps2[1])
	if trPatch.IsError {
		t.Fatalf("concept_patch batch+frontmatter: unexpected error: %v", trPatch.Content)
	}

	trRead := decodeToolResult(t, resps2[2])
	if trRead.IsError {
		t.Fatalf("concept_read: unexpected error: %v", trRead.Content)
	}
	text := trRead.Content[0].Text
	if !strings.Contains(text, "Prima.") || !strings.Contains(text, "Seconda.") {
		t.Errorf("concept_patch batch+frontmatter: expected both edits applied: %s", text)
	}
	if !strings.Contains(text, "status: final") && !strings.Contains(text, `"status":"final"`) && !strings.Contains(text, "status:final") {
		t.Errorf("concept_patch batch+frontmatter: expected frontmatter status=final: %s", text)
	}
}

// --- concept_patch frontmatter null-as-unset (D88 WP1) ---

// TestServer_ConceptPatch_UnsetKey verifies that passing null for a
// frontmatter key in concept_patch removes it (rather than setting it to a
// literal null value).
func TestServer_ConceptPatch_UnsetKey(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_write","arguments":{"id":"note/patch-unset","frontmatter":{"type":"Note","status":"imported"},"body":"# Corpo\n\n[[manutenzione/test-runbook]]\n"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)
	trWrite := decodeToolResult(t, resps[1])
	if trWrite.IsError {
		t.Fatalf("concept_write: unexpected error: %v", trWrite.Content)
	}
	hash := conceptHash(t, trWrite)

	patchArgs := fmt.Sprintf(`{"id":"note/patch-unset","old_string":"# Corpo","new_string":"# Corpo","frontmatter":{"status":null},"if_match":%q}`, hash)
	resps2 := runMCPSequence(t, s, []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_patch","arguments":` + patchArgs + `}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"concept_read","arguments":{"id":"note/patch-unset"}}}`,
	})

	trPatch := decodeToolResult(t, resps2[1])
	if trPatch.IsError {
		t.Fatalf("concept_patch: unexpected error: %v", trPatch.Content)
	}

	trRead := decodeToolResult(t, resps2[2])
	if trRead.IsError {
		t.Fatalf("concept_read: unexpected error: %v", trRead.Content)
	}
	if strings.Contains(trRead.Content[0].Text, "status") {
		t.Errorf("concept_patch: expected 'status' key to be removed, got: %s", trRead.Content[0].Text)
	}
}

// TestServer_ConceptPatch_UnsetProtectedKey verifies that null-ing out a
// required key ("type") fails with the existing write-path validation error,
// rather than silently producing a concept without a type.
func TestServer_ConceptPatch_UnsetProtectedKey(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_write","arguments":{"id":"note/patch-unset-protected","frontmatter":{"type":"Note"},"body":"# Corpo\n\n[[manutenzione/test-runbook]]\n"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)
	trWrite := decodeToolResult(t, resps[1])
	if trWrite.IsError {
		t.Fatalf("concept_write: unexpected error: %v", trWrite.Content)
	}
	hash := conceptHash(t, trWrite)

	patchArgs := fmt.Sprintf(`{"id":"note/patch-unset-protected","old_string":"# Corpo","new_string":"# Corpo","frontmatter":{"type":null},"if_match":%q}`, hash)
	resps2 := runMCPSequence(t, s, []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_patch","arguments":` + patchArgs + `}}`,
	})

	trPatch := decodeToolResult(t, resps2[1])
	if !trPatch.IsError {
		t.Fatal("concept_patch nulling out 'type': expected isError=true")
	}
	if !strings.Contains(trPatch.Content[0].Text, "type field is required") {
		t.Errorf("concept_patch: expected 'type field is required' error: %s", trPatch.Content[0].Text)
	}
}

// --- concept_patch 'unset' array, concept_read parsed frontmatter (D309) ---

// unsetSeed writes id with a status and returns its content hash.
func unsetSeed(t *testing.T, s *Server, id string) string {
	t.Helper()
	tr := callTool(t, s, "concept_write", `{"id":"`+id+`","frontmatter":{"type":"Note","status":"imported"},"body":"# Corpo\n\n[[manutenzione/test-runbook]]\n"}`)
	if tr.IsError {
		t.Fatalf("concept_write: %v", tr.Content)
	}
	return conceptHash(t, tr)
}

// TestServer_ConceptPatch_UnsetViaArray: 'unset' removes a key as null does,
// for clients that strip null values — and needs no body edit.
func TestServer_ConceptPatch_UnsetViaArray(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{})
	hash := unsetSeed(t, s, "note/unset-array")
	tr := callTool(t, s, "concept_patch", fmt.Sprintf(`{"id":"note/unset-array","unset":["status"],"if_match":%q}`, hash))
	if tr.IsError {
		t.Fatalf("concept_patch: %v", tr.Content)
	}
	cd, err := k.ReadConcept("note/unset-array")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(cd.FrontmatterRaw, "status") || !strings.Contains(cd.FrontmatterRaw, "type: Note") {
		t.Fatalf("status not removed:\n%s", cd.FrontmatterRaw)
	}
}

// TestServer_ConceptPatch_UnsetProtectedKeyViaArray: 'type' cannot be removed.
func TestServer_ConceptPatch_UnsetProtectedKeyViaArray(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{})
	hash := unsetSeed(t, s, "note/unset-type")
	tr := callTool(t, s, "concept_patch", fmt.Sprintf(`{"id":"note/unset-type","unset":["type"],"if_match":%q}`, hash))
	if !tr.IsError || !strings.Contains(tr.Content[0].Text, "required") {
		t.Fatalf("expected a refusal, got: %v", tr.Content)
	}
	if cd, _ := k.ReadConcept("note/unset-type"); !strings.Contains(cd.FrontmatterRaw, "type: Note") {
		t.Fatalf("type removed:\n%s", cd.FrontmatterRaw)
	}
}

// TestServer_ConceptRead_ReturnsParsedFrontmatter: concept_read carries the
// parsed frontmatter and no frontmatter_raw, which only travels when the
// frontmatter does not parse (D1185).
func TestServer_ConceptRead_ReturnsParsedFrontmatter(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{})
	if tr := callTool(t, s, "concept_write", `{"id":"note/parsed","frontmatter":{"type":"Note","title":"L'operatore","tags":["a","b"]},"body":"# P\n\n[[manutenzione/test-runbook]]\n"}`); tr.IsError {
		t.Fatalf("concept_write: %v", tr.Content)
	}
	tr := callTool(t, s, "concept_read", `{"id":"note/parsed"}`)
	if tr.IsError {
		t.Fatalf("concept_read: %v", tr.Content)
	}
	var out struct {
		Frontmatter    map[string]any `json:"frontmatter"`
		FrontmatterRaw string         `json:"frontmatter_raw"`
	}
	if err := json.Unmarshal([]byte(tr.Content[0].Text), &out); err != nil {
		t.Fatal(err)
	}
	if out.FrontmatterRaw != "" {
		t.Fatalf("frontmatter_raw sent although the frontmatter parses: %q", out.FrontmatterRaw)
	}
	if out.Frontmatter["type"] != "Note" || out.Frontmatter["title"] != "L'operatore" {
		t.Fatalf("frontmatter = %v", out.Frontmatter)
	}
	tags, ok := out.Frontmatter["tags"].([]any)
	if !ok || len(tags) != 2 || tags[0] != "a" || tags[1] != "b" {
		t.Fatalf("tags = %#v", out.Frontmatter["tags"])
	}
}

// A page whose frontmatter does not parse has no parsed form: the raw text is
// then the only way to see and repair it, so it is sent (D1185).
func TestServer_ConceptRead_UnparseableFrontmatterSendsTheRawText(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{})
	writeKBFile(t, k, "note/broken.md", "---\ntype: Note\ntitle: [unclosed\n---\n# Broken\n\nbody\n")
	tr := callTool(t, s, "concept_read", `{"id":"note/broken"}`)
	if tr.IsError {
		t.Fatalf("concept_read: %v", tr.Content)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(tr.Content[0].Text), &out); err != nil {
		t.Fatal(err)
	}
	if _, ok := out["frontmatter"]; ok {
		t.Errorf("a parsed frontmatter for text that does not parse: %v", out)
	}
	if raw, _ := out["frontmatter_raw"].(string); !strings.Contains(raw, "[unclosed") {
		t.Errorf("frontmatter_raw missing for an unparseable page: %v", out)
	}
}

// --- search title/snippet (D70) ---

// TestServer_Search_TitleAndSnippet verifies that search results carry a
// title (from frontmatter) and a snippet (excerpt around the query term)
// without requiring a concept_read, across the in-memory keyword path.
func TestServer_Search_TitleAndSnippet(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{})

	uniqueKW := "flimwhistle4471"
	body := "# Introduzione\\n\\nTesto di riempimento prima del termine cercato: " + uniqueKW + " e testo dopo.\\n"

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_write","arguments":{"id":"notes/snippet-test","frontmatter":{"type":"Note","title":"Snippet Test Title"},"body":"` + body + `\n\n[[manutenzione/test-runbook]]\n"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"search","arguments":{"query":"` + uniqueKW + `"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)

	trWrite := decodeToolResult(t, resps[1])
	if trWrite.IsError {
		t.Fatalf("concept_write: unexpected error: %v", trWrite.Content)
	}

	trSearch := decodeToolResult(t, resps[2])
	if trSearch.IsError {
		t.Fatalf("search: unexpected error: %v", trSearch.Content)
	}

	var result struct {
		Results []struct {
			ID      string `json:"id"`
			Title   string `json:"title"`
			Snippet string `json:"snippet"`
		} `json:"results"`
	}
	if err := json.Unmarshal([]byte(trSearch.Content[0].Text), &result); err != nil {
		t.Fatalf("decode search result: %v", err)
	}

	var hit *struct {
		ID      string `json:"id"`
		Title   string `json:"title"`
		Snippet string `json:"snippet"`
	}
	for i := range result.Results {
		if result.Results[i].ID == "notes/snippet-test" {
			hit = &result.Results[i]
		}
	}
	if hit == nil {
		t.Fatalf("search: expected hit for notes/snippet-test, got %+v", result.Results)
	}
	if hit.Title != "Snippet Test Title" {
		t.Errorf("search: expected title 'Snippet Test Title', got %q", hit.Title)
	}
	if !strings.Contains(hit.Snippet, uniqueKW) {
		t.Errorf("search: expected snippet to contain query term %q, got %q", uniqueKW, hit.Snippet)
	}
	if len(hit.Snippet) > 260 {
		t.Errorf("search: snippet too long (%d chars), expected ~200: %q", len(hit.Snippet), hit.Snippet)
	}
}

// --- index_get with_hash / index_patch (D122 WP2) ---

// indexGetStructured decodes index_get(with_hash=true)'s {path, content,
// content_hash} response.
func indexGetStructured(t *testing.T, tr ToolResult) (content, hash string) {
	t.Helper()
	var result struct {
		Content     string `json:"content"`
		ContentHash string `json:"content_hash"`
	}
	if err := json.Unmarshal([]byte(tr.Content[0].Text), &result); err != nil {
		t.Fatalf("decode index_get(with_hash) result: %v", err)
	}
	if result.ContentHash == "" {
		t.Fatalf("empty content_hash in response: %s", tr.Content[0].Text)
	}
	return result.Content, result.ContentHash
}

func TestServer_IndexGet_DefaultRawCompat(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{})

	resps := runMCPSequence(t, s, []string{
		initMsg,
		artifactCallMsg(t, 2, "index_get", map[string]any{}),
	})
	tr := decodeToolResult(t, resps[1])
	if tr.IsError {
		t.Fatalf("index_get: unexpected error: %v", tr.Content)
	}
	raw, err := k.ReadRaw("index.md")
	if err != nil {
		t.Fatalf("ReadRaw: %v", err)
	}
	if tr.Content[0].Text != raw {
		t.Errorf("index_get default: expected byte-for-byte raw Markdown, got %q, want %q", tr.Content[0].Text, raw)
	}
}

// --- index_get: size guard and outline (D185) ---

// writeBigIndex overwrites the root index.md with a heading plus enough filler
// to cross the read guard, and returns the filler so a test can assert it is
// absent from a guarded response.
func writeBigIndex(t *testing.T, k *kb.KB) string {
	t.Helper()
	filler := strings.Repeat("a", conceptReadSizeGuard+1)
	content := "# Indice\n\n" + filler + "\n\n## Sezione\n\ncoda\n"
	if err := os.WriteFile(filepath.Join(k.DataRoot(), "index.md"), []byte(content), 0o644); err != nil {
		t.Fatalf("write big index: %v", err)
	}
	return filler
}

func TestServer_IndexGet_SizeGuard_OutlineThenFull(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	filler := writeBigIndex(t, k)
	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{})

	resps := runMCPSequence(t, s, []string{
		initMsg,
		artifactCallMsg(t, 2, "index_get", map[string]any{}),
		artifactCallMsg(t, 3, "index_get", map[string]any{"full": true}),
	})

	trGuarded := decodeToolResult(t, resps[1])
	if trGuarded.IsError {
		t.Fatalf("index_get (guarded): unexpected error: %v", trGuarded.Content)
	}
	guarded := trGuarded.Content[0].Text
	for _, want := range []string{`"outline"`, `"note"`, `"content_bytes"`, `"Indice"`, `"Sezione"`} {
		if !strings.Contains(guarded, want) {
			t.Errorf("index_get over the guard: expected %s in response: %s", want, guarded)
		}
	}
	if strings.Contains(guarded, filler[:100]) {
		t.Error("index_get over the guard: must not include the content")
	}

	trFull := decodeToolResult(t, resps[2])
	if trFull.IsError {
		t.Fatalf("index_get(full): unexpected error: %v", trFull.Content)
	}
	raw, err := k.ReadRaw("index.md")
	if err != nil {
		t.Fatalf("ReadRaw: %v", err)
	}
	if trFull.Content[0].Text != raw {
		t.Error("index_get(full): expected the whole index, byte-for-byte")
	}
}

func TestServer_IndexGet_Outline_AtAnySize(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{})

	// A small index: the guard does not fire, so this proves outline is an
	// explicit request and not a side effect of the size.
	resps := runMCPSequence(t, s, []string{
		initMsg,
		artifactCallMsg(t, 2, "index_get", map[string]any{"outline": true}),
	})
	tr := decodeToolResult(t, resps[1])
	if tr.IsError {
		t.Fatalf("index_get(outline): unexpected error: %v", tr.Content)
	}
	var result map[string]any
	if err := json.Unmarshal([]byte(tr.Content[0].Text), &result); err != nil {
		t.Fatalf("decode index_get(outline): %v", err)
	}
	if _, ok := result["content"]; ok {
		t.Errorf("index_get(outline): must not return content: %v", result)
	}
	for _, want := range []string{"outline", "content_hash", "content_bytes"} {
		if _, ok := result[want]; !ok {
			t.Errorf("index_get(outline): missing %q: %v", want, result)
		}
	}
	if _, ok := result["note"]; ok {
		t.Errorf("index_get(outline) under the guard: no note expected: %v", result)
	}
}

func TestServer_IndexGet_WithHash_Structured(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{})

	resps := runMCPSequence(t, s, []string{
		initMsg,
		artifactCallMsg(t, 2, "index_get", map[string]any{"with_hash": true}),
	})
	tr := decodeToolResult(t, resps[1])
	if tr.IsError {
		t.Fatalf("index_get(with_hash): unexpected error: %v", tr.Content)
	}
	content, hash := indexGetStructured(t, tr)
	raw, err := k.ReadRaw("index.md")
	if err != nil {
		t.Fatalf("ReadRaw: %v", err)
	}
	if content != raw {
		t.Errorf("index_get(with_hash): content mismatch: got %q, want %q", content, raw)
	}
	if hash != okf.ContentHash(raw) {
		t.Errorf("index_get(with_hash): content_hash mismatch: got %s, want %s", hash, okf.ContentHash(raw))
	}
}

func TestServer_IndexPatch_HappyPath_Root(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{})

	getResp := decodeToolResult(t, runMCPSequence(t, s, []string{initMsg,
		artifactCallMsg(t, 2, "index_get", map[string]any{"with_hash": true}),
	})[1])
	_, hash := indexGetStructured(t, getResp)

	patchResp := decodeToolResult(t, runMCPSequence(t, s, []string{initMsg,
		artifactCallMsg(t, 2, "index_patch", map[string]any{
			"if_match":   hash,
			"old_string": "KB initialized.",
			"new_string": "KB initialized. Curated by index_patch.",
		}),
	})[1])
	if patchResp.IsError {
		t.Fatalf("index_patch: unexpected error: %v", patchResp.Content)
	}
	var result struct {
		Path         string `json:"path"`
		ContentHash  string `json:"content_hash"`
		Replacements int    `json:"replacements"`
	}
	if err := json.Unmarshal([]byte(patchResp.Content[0].Text), &result); err != nil {
		t.Fatalf("decode index_patch result: %v", err)
	}
	if result.Path != "" {
		t.Errorf("index_patch(root): expected normalized path \"\", got %q", result.Path)
	}
	if result.Replacements != 1 {
		t.Errorf("index_patch: expected 1 replacement, got %d", result.Replacements)
	}

	raw, err := k.ReadRaw("index.md")
	if err != nil {
		t.Fatalf("ReadRaw: %v", err)
	}
	if !strings.Contains(raw, "Curated by index_patch.") {
		t.Errorf("index_patch: patched line not present: %q", raw)
	}
	if result.ContentHash != okf.ContentHash(raw) {
		t.Errorf("index_patch: returned hash mismatch: got %s, want %s", result.ContentHash, okf.ContentHash(raw))
	}
}

func TestServer_IndexPatch_HappyPath_Map(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{})

	createResp := decodeToolResult(t, runMCPSequence(t, s, []string{initMsg,
		artifactCallMsg(t, 2, "map_create", map[string]any{"name": "curated", "title": "Curated"}),
	})[1])
	if createResp.IsError {
		t.Fatalf("map_create: unexpected error: %v", createResp.Content)
	}

	getResp := decodeToolResult(t, runMCPSequence(t, s, []string{initMsg,
		artifactCallMsg(t, 2, "index_get", map[string]any{"path": "curated", "with_hash": true}),
	})[1])
	_, hash := indexGetStructured(t, getResp)

	patchResp := decodeToolResult(t, runMCPSequence(t, s, []string{initMsg,
		artifactCallMsg(t, 2, "index_patch", map[string]any{
			"path":        "curated",
			"if_match":    hash,
			"old_string":  "Curated",
			"new_string":  "Curated Map",
			"replace_all": true,
		}),
	})[1])
	if patchResp.IsError {
		t.Fatalf("index_patch(map): unexpected error: %v", patchResp.Content)
	}
	var result struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal([]byte(patchResp.Content[0].Text), &result); err != nil {
		t.Fatalf("decode index_patch result: %v", err)
	}
	if result.Path != "curated" {
		t.Errorf("index_patch(map): expected normalized path \"curated\", got %q", result.Path)
	}
	raw, err := k.ReadRaw("curated/index.md")
	if err != nil {
		t.Fatalf("ReadRaw: %v", err)
	}
	if !strings.Contains(raw, "Curated Map") {
		t.Errorf("index_patch(map): patched line not present: %q", raw)
	}
}

func TestServer_IndexPatch_StaleWrite(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{})

	resp := decodeToolResult(t, runMCPSequence(t, s, []string{initMsg,
		artifactCallMsg(t, 2, "index_patch", map[string]any{
			"if_match":   "hash-sbagliato",
			"old_string": "KB initialized.",
			"new_string": "x",
		}),
	})[1])
	if !resp.IsError {
		t.Fatal("index_patch with wrong if_match: expected isError=true")
	}
	if !strings.Contains(resp.Content[0].Text, "stale_write") {
		t.Errorf("index_patch: expected 'stale_write': %s", resp.Content[0].Text)
	}
}

func TestServer_IndexPatch_OldStringNotFound(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{})

	getResp := decodeToolResult(t, runMCPSequence(t, s, []string{initMsg,
		artifactCallMsg(t, 2, "index_get", map[string]any{"with_hash": true}),
	})[1])
	_, hash := indexGetStructured(t, getResp)

	resp := decodeToolResult(t, runMCPSequence(t, s, []string{initMsg,
		artifactCallMsg(t, 2, "index_patch", map[string]any{
			"if_match":   hash,
			"old_string": "no such text",
			"new_string": "x",
		}),
	})[1])
	if !resp.IsError {
		t.Fatal("index_patch with absent old_string: expected isError=true")
	}
	if !strings.Contains(resp.Content[0].Text, "old_string_not_found") {
		t.Errorf("index_patch: expected 'old_string_not_found': %s", resp.Content[0].Text)
	}
}

func TestServer_IndexPatch_OldStringAmbiguous(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{})

	getResp := decodeToolResult(t, runMCPSequence(t, s, []string{initMsg,
		artifactCallMsg(t, 2, "index_get", map[string]any{"with_hash": true}),
	})[1])
	_, hash := indexGetStructured(t, getResp)

	// The KB name matches twice in the root index written by Init (D144):
	// the "title:" frontmatter field and the H1.
	resp := decodeToolResult(t, runMCPSequence(t, s, []string{initMsg,
		artifactCallMsg(t, 2, "index_patch", map[string]any{
			"if_match":   hash,
			"old_string": filepath.Base(k.Root),
			"new_string": "Atlas",
		}),
	})[1])
	if !resp.IsError {
		t.Fatal("index_patch with ambiguous old_string: expected isError=true")
	}
	if !strings.Contains(resp.Content[0].Text, "old_string_ambiguous") {
		t.Errorf("index_patch: expected 'old_string_ambiguous': %s", resp.Content[0].Text)
	}
}

func TestServer_IndexPatch_BatchEdits(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{})

	getResp := decodeToolResult(t, runMCPSequence(t, s, []string{initMsg,
		artifactCallMsg(t, 2, "index_get", map[string]any{"with_hash": true}),
	})[1])
	_, hash := indexGetStructured(t, getResp)

	patchResp := decodeToolResult(t, runMCPSequence(t, s, []string{initMsg,
		artifactCallMsg(t, 2, "index_patch", map[string]any{
			"if_match": hash,
			"edits": []map[string]any{
				{"old_string": "# " + filepath.Base(k.Root), "new_string": "# Atlas"},
				{"old_string": "KB initialized.", "new_string": "KB initialized, curated."},
			},
		}),
	})[1])
	if patchResp.IsError {
		t.Fatalf("index_patch batch: unexpected error: %v", patchResp.Content)
	}

	raw, err := k.ReadRaw("index.md")
	if err != nil {
		t.Fatalf("ReadRaw: %v", err)
	}
	if !strings.Contains(raw, "# Atlas") || !strings.Contains(raw, "KB initialized, curated.") {
		t.Errorf("index_patch batch: expected both edits applied: %q", raw)
	}
}

// TestServer_IndexPatch_BatchEditsFailsMidway_NoWrite verifies a batch where
// the second edit fails leaves the index completely untouched (atomic
// failure — nothing is written until every edit in the batch succeeds).
func TestServer_IndexPatch_BatchEditsFailsMidway_NoWrite(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{})

	before, err := k.ReadRaw("index.md")
	if err != nil {
		t.Fatalf("ReadRaw: %v", err)
	}

	getResp := decodeToolResult(t, runMCPSequence(t, s, []string{initMsg,
		artifactCallMsg(t, 2, "index_get", map[string]any{"with_hash": true}),
	})[1])
	_, hash := indexGetStructured(t, getResp)

	patchResp := decodeToolResult(t, runMCPSequence(t, s, []string{initMsg,
		artifactCallMsg(t, 2, "index_patch", map[string]any{
			"if_match": hash,
			"edits": []map[string]any{
				{"old_string": "KB initialized.", "new_string": "KB initialized, curated."},
				{"old_string": "no such text anywhere", "new_string": "x"},
			},
		}),
	})[1])
	if !patchResp.IsError {
		t.Fatal("index_patch batch with a failing edit: expected isError=true")
	}
	if !strings.Contains(patchResp.Content[0].Text, "edit 2 of 2") {
		t.Errorf("index_patch batch: expected failing edit index in error: %s", patchResp.Content[0].Text)
	}

	after, err := k.ReadRaw("index.md")
	if err != nil {
		t.Fatalf("ReadRaw after failure: %v", err)
	}
	if before != after {
		t.Errorf("index_patch batch: index.md changed despite mid-batch failure: before=%q after=%q", before, after)
	}
}

func TestServer_IndexPatch_ExpandedOwnerRedirect(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{})

	resps := runMCPSequence(t, s, []string{
		initMsg,
		artifactCallMsg(t, 2, "concept_expand", map[string]any{"id": "manutenzione/test-runbook"}),
	})
	trExpand := decodeToolResult(t, resps[1])
	if trExpand.IsError {
		t.Fatalf("concept_expand: unexpected error: %v", trExpand.Content)
	}

	patchResp := decodeToolResult(t, runMCPSequence(t, s, []string{initMsg,
		artifactCallMsg(t, 2, "index_patch", map[string]any{
			"path":       "manutenzione/test-runbook",
			"if_match":   "any-hash",
			"old_string": "x",
			"new_string": "y",
		}),
	})[1])
	if !patchResp.IsError {
		t.Fatal("index_patch on an expanded concept's own index: expected isError=true")
	}
	if !strings.Contains(patchResp.Content[0].Text, "expanded_index") {
		t.Errorf("index_patch: expected 'expanded_index' redirect: %s", patchResp.Content[0].Text)
	}
	if !strings.Contains(patchResp.Content[0].Text, "concept_patch") {
		t.Errorf("index_patch: expected redirect to mention concept_patch: %s", patchResp.Content[0].Text)
	}
}

// TestServer_IndexPatch_NoSearchIndexMutation verifies a successful
// index_patch never adds the curated index to the live keyword index or the
// concept inventory: root/Map indexes are curated prose, not concepts.
func TestServer_IndexPatch_NoSearchIndexMutation(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{})

	getResp := decodeToolResult(t, runMCPSequence(t, s, []string{initMsg,
		artifactCallMsg(t, 2, "index_get", map[string]any{"with_hash": true}),
	})[1])
	_, hash := indexGetStructured(t, getResp)

	const needle = "zzyzxindexpatchneedle"
	patchResp := decodeToolResult(t, runMCPSequence(t, s, []string{initMsg,
		artifactCallMsg(t, 2, "index_patch", map[string]any{
			"if_match":   hash,
			"old_string": "KB initialized.",
			"new_string": "KB initialized. " + needle + ".",
		}),
	})[1])
	if patchResp.IsError {
		t.Fatalf("index_patch: unexpected error: %v", patchResp.Content)
	}

	searchResp := decodeToolResult(t, runMCPSequence(t, s, []string{initMsg,
		artifactCallMsg(t, 2, "search", map[string]any{"query": needle}),
	})[1])
	if searchResp.IsError {
		t.Fatalf("search: unexpected error: %v", searchResp.Content)
	}
	var searchResult struct {
		Results []struct {
			ID string `json:"id"`
		} `json:"results"`
	}
	if err := json.Unmarshal([]byte(searchResp.Content[0].Text), &searchResult); err == nil {
		if len(searchResult.Results) != 0 {
			t.Errorf("search: curated root index leaked into the search index: %+v", searchResult.Results)
		}
	}

	var concepts []okf.ConceptID
	if err := k.WalkConcepts(func(id okf.ConceptID, _ string) error { concepts = append(concepts, id); return nil }); err != nil {
		t.Fatalf("WalkConcepts: %v", err)
	}
	for _, id := range concepts {
		if string(id) == "" || string(id) == "index" {
			t.Errorf("index_patch: root index.md leaked into WalkConcepts: %v", concepts)
		}
	}
}

// --- client roster tests (WP1) ---

func TestServer_ClientStats_LegacyInitializeWithClientInfo(t *testing.T) {
	t.Parallel()
	s := New("1.0.0")
	RegisterKBTools(s, setupTestKB(t), Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","clientInfo":{"name":"test-client","version":"1.2.3"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)
	if len(resps) != 1 || resps[0].Error != nil {
		t.Fatalf("initialize: unexpected response: %+v", resps[0])
	}

	stats, overflow := s.ClientStats()
	if overflow != 0 {
		t.Fatalf("expected overflow 0, got %d", overflow)
	}
	if len(stats) != 1 {
		t.Fatalf("expected 1 stat row, got %d", len(stats))
	}
	row := stats[0]
	if row.ClientName != "test-client" || row.ClientVersion != "1.2.3" {
		t.Errorf("client name/version = %q/%q, want test-client/1.2.3", row.ClientName, row.ClientVersion)
	}
	if row.ProtocolVersion != "2024-11-05" {
		t.Errorf("protocol version = %q, want 2024-11-05", row.ProtocolVersion)
	}
	if row.Era != "handshake" {
		t.Errorf("era = %q, want handshake", row.Era)
	}
	if row.Count != 1 {
		t.Errorf("count = %d, want 1", row.Count)
	}
}

func TestServer_ClientStats_NewEraToolsCall(t *testing.T) {
	t.Parallel()
	s := New("1.0.0")
	RegisterKBTools(s, setupTestKB(t), Deps{})

	// A 2026-07-28 client carries its identity in _meta instead of a
	// handshake. Identity is per *session*, not per request: before the SDK
	// carried the protocol, each request could name a different client on one
	// stream, and the roster keyed on that. A session agrees its identity once,
	// so two clients are two sessions — which is what a roster of connected
	// clients meant in the first place.
	runMCPClient(t, s, "legacy-client", "1.0")

	h := auth.NewTokenStore(nil).Middleware(s.HTTPHandler())
	req := httptest.NewRequest(http.MethodPost, "/mcp",
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientInfo":{"name":"new-client","version":"3.0"},"io.modelcontextprotocol/clientCapabilities":{}},"name":"atlas_overview","arguments":{}}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", "2026-07-28")
	req.Header.Set("Mcp-Method", "tools/call")
	req.Header.Set("Mcp-Name", "atlas_overview")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("new-era tools/call: status %d, body %s", rr.Code, rr.Body.String())
	}

	stats, _ := s.ClientStats()
	if len(stats) != 2 {
		t.Fatalf("expected 2 stat rows, got %d: %+v", len(stats), stats)
	}
	var eraRow *ClientStat
	for i := range stats {
		if stats[i].Era == "2026-07-28" {
			eraRow = &stats[i]
			break
		}
	}
	if eraRow == nil {
		t.Fatalf("no 2026-07-28 row in %+v", stats)
	}
	if eraRow.ClientName != "new-client" || eraRow.ClientVersion != "3.0" {
		t.Errorf("new-era row = %q/%q, want new-client/3.0", eraRow.ClientName, eraRow.ClientVersion)
	}
}

func TestServer_ClientStats_LegacyPingUnknown(t *testing.T) {
	t.Parallel()
	s := New("1.0.0")
	RegisterKBTools(s, setupTestKB(t), Deps{})

	// A client that does not identify itself: the handshake carries no
	// clientInfo. It can no longer simply omit the handshake — a session has
	// to be opened before any method is served — but "connected and anonymous"
	// is still the case this row exists to show.
	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{}}}`,
	}
	runMCPSequence(t, s, msgs)

	stats, _ := s.ClientStats()
	if len(stats) != 1 {
		t.Fatalf("expected 1 stat row, got %d", len(stats))
	}
	if stats[0].ClientName != "unknown" {
		t.Errorf("client name = %q, want unknown", stats[0].ClientName)
	}
	if stats[0].Count != 1 {
		t.Errorf("count = %d, want 1", stats[0].Count)
	}
}

func TestServer_ClientStats_KeyCap(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{})

	// 70 distinct clients — one session each — against a 64-key cap.
	for i := 0; i < 70; i++ {
		runMCPClient(t, s, fmt.Sprintf("client-%02d", i), "1.0")
	}

	stats, overflow := s.ClientStats()
	if len(stats) != 64 {
		t.Fatalf("expected 64 stat rows, got %d", len(stats))
	}
	if overflow != 6 {
		t.Errorf("overflow = %d, want 6", overflow)
	}
}

func TestServer_ClientStats_Truncation(t *testing.T) {
	t.Parallel()
	s := New("1.0.0")
	RegisterKBTools(s, setupTestKB(t), Deps{})

	longName := strings.Repeat("x", 100)
	runMCPClient(t, s, longName, "1.0")

	stats, _ := s.ClientStats()
	if len(stats) != 1 {
		t.Fatalf("expected 1 row, got %d", len(stats))
	}
	got := stats[0].ClientName
	if len(got) != 64 {
		t.Errorf("client name byte length = %d, want 64", len(got))
	}
	if got != longName[:64] {
		t.Errorf("client name = %q, want first 64 bytes of %q", got, longName)
	}
}

func TestServer_ClientStats_AuthorizedOnly(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{})

	// Install an authorizer that always denies.
	s.SetAuthorizer(func(ctx context.Context, name string, args json.RawMessage) error {
		return fmt.Errorf("always forbidden")
	})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","clientInfo":{"name":"denied-client","version":"1.0"}}}`,
	}
	runMCPSequence(t, s, msgs)

	stats, _ := s.ClientStats()
	if len(stats) != 0 {
		t.Errorf("expected 0 rows for denied request, got %d", len(stats))
	}
}

func TestServer_ClientStats_Ordering(t *testing.T) {
	t.Parallel()
	s := New("1.0.0")
	RegisterKBTools(s, setupTestKB(t), Deps{})

	// Three separate sessions, connecting out of order, to verify the roster
	// sorts deterministically rather than by arrival.
	runMCPClient(t, s, "beta", "2.0")
	runMCPClient(t, s, "alpha", "1.0")
	runMCPClient(t, s, "alpha", "2.0")

	stats, _ := s.ClientStats()
	if len(stats) != 3 {
		t.Fatalf("expected 3 rows, got %d", len(stats))
	}
	// Expected order: (alpha,1.0), (alpha,2.0), (beta,2.0) — sorted by name, then version.
	want := [3]string{"alpha", "alpha", "beta"}
	for i, st := range stats {
		if st.ClientName != want[i] {
			t.Errorf("row[%d] name = %q, want %q", i, st.ClientName, want[i])
		}
	}
	if stats[0].ClientVersion != "1.0" || stats[1].ClientVersion != "2.0" {
		t.Errorf("alpha rows: versions = %q/%q, want 1.0/2.0", stats[0].ClientVersion, stats[1].ClientVersion)
	}
}

// --- D160 WP1/WP2: a move is complete ---

// concept_move rewrote inbound links only, so the moved concept's own relative
// links broke when the directory depth changed, and the two curated indexes were
// left inconsistent. The strongest available assertion is that a follow-up lint
// reports neither broken_link nor index_incomplete.
func TestConceptMove_IsCompleteAcrossMaps(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("test")
	RegisterKBTools(s, k, Deps{})

	write := func(rel, content string) {
		t.Helper()
		abs := filepath.Join(k.DataRoot(), rel)
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Two maps with a curated index. The moved concept links a
	// sibling relatively, which is what breaks on a depth change.
	write("src/_map.md", "---\ntype: Map\nkind: map\ntitle: Src\n---\n# Src\n")
	write("src/index.md", "---\ntype: Index\ntitle: Src\n---\n- [mover](mover.md)\n- [friend](friend.md)\n")
	write("src/friend.md", "---\ntype: Note\ntitle: Friend\n---\n# Friend\n")
	write("src/mover.md", "---\ntype: Note\ntitle: Mover\n---\nSee [friend](friend.md).\n")
	write("dst/_map.md", "---\ntype: Map\nkind: map\ntitle: Dst\n---\n# Dst\n")
	write("dst/index.md", "---\ntype: Index\ntitle: Dst\n---\n# Dst\n")

	move := s.Tools()["concept_move"]
	res, err := move.Handler(authLocalContext(), json.RawMessage(`{"source_id":"src/mover","target_id":"dst/mover"}`))
	if err != nil || res.IsError {
		t.Fatalf("concept_move: %+v err=%v", res, err)
	}

	// The moved body's own link now points back at the sibling it left behind.
	moved, err := k.ReadConcept("dst/mover")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(moved.Body, "../src/friend.md") {
		t.Errorf("the moved concept's own outbound link was not rebased:\n%s", moved.Body)
	}

	// Both curated indexes were maintained.
	srcIndex, err := k.ReadIndex("src")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(srcIndex, "mover.md") {
		t.Errorf("the source index still lists the moved concept:\n%s", srcIndex)
	}
	dstIndex, err := k.ReadIndex("dst")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(dstIndex, "mover.md") {
		t.Errorf("the destination index does not list the moved concept:\n%s", dstIndex)
	}

	// The end-to-end property, not just the text.
	findings, err := lint.Run(k, "", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range findings {
		if f.Check == "broken_link" || f.Check == "index_incomplete" {
			t.Errorf("lint after the move: %s %s — %s", f.Check, f.Path, f.Message)
		}
	}
}

// A line citing two concepts is prose the operator wrote: it is kept and
// reported, not silently edited.
func TestConceptMove_KeepsAMultiLinkIndexLine(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	write := func(rel, content string) {
		t.Helper()
		abs := filepath.Join(k.DataRoot(), rel)
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("src/_map.md", "---\ntype: Map\nkind: map\ntitle: Src\n---\n# Src\n")
	write("src/index.md", "---\ntype: Index\ntitle: Src\n---\n- see [mover](mover.md) and [friend](friend.md)\n")
	write("src/friend.md", "---\ntype: Note\ntitle: Friend\n---\n# Friend\n")
	write("src/mover.md", "---\ntype: Note\ntitle: Mover\n---\n# Mover\n")
	write("dst/_map.md", "---\ntype: Map\nkind: map\ntitle: Dst\n---\n# Dst\n")
	write("dst/index.md", "---\ntype: Index\ntitle: Dst\n---\n# Dst\n")

	res, err := s.Tools()["concept_move"].Handler(authLocalContext(), json.RawMessage(`{"source_id":"src/mover","target_id":"dst/mover"}`))
	if err != nil || res.IsError {
		t.Fatalf("concept_move: %+v err=%v", res, err)
	}
	srcIndex, err := k.ReadIndex("src")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(srcIndex, "friend.md") {
		t.Errorf("a line citing another concept must not be removed:\n%s", srcIndex)
	}
	if !strings.Contains(res.Content[0].Text, "edit it by hand") {
		t.Errorf("the result should say the line was kept: %s", res.Content[0].Text)
	}
}

// TestConceptMove_RewritesOtherIndexes: a third map's index and the root
// index citing the moved concept follow it. Indexes are not concepts, and
// before this they kept the old path (found on a real KB: a backlog index
// still linked a page moved to the archive).
func TestConceptMove_RewritesOtherIndexes(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	for rel, content := range map[string]string{
		"src/_map.md":    "---\ntype: Map\nkind: map\ntitle: Src\n---\n# Src\n",
		"src/mover.md":   "---\ntype: Note\ntitle: Mover\n---\n# Mover\n",
		"dst/_map.md":    "---\ntype: Map\nkind: map\ntitle: Dst\n---\n# Dst\n",
		"dst/index.md":   "---\ntype: Index\ntitle: Dst\n---\n# Dst\n",
		"third/_map.md":  "---\ntype: Map\nkind: map\ntitle: Third\n---\n# Third\n",
		"third/index.md": "---\ntype: Index\ntitle: Third\n---\n# Third\n\nThe old page [[src/mover]] is history now.\n",
		"index.md":       "---\ntype: Index\ntitle: Root\n---\n# Root\n\n- [Mover](src/mover.md)\n",
	} {
		abs := filepath.Join(k.DataRoot(), rel)
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	res, err := s.Tools()["concept_move"].Handler(authLocalContext(), json.RawMessage(`{"source_id":"src/mover","target_id":"dst/mover"}`))
	if err != nil || res.IsError {
		t.Fatalf("concept_move: %+v err=%v", res, err)
	}
	third, _ := k.ReadIndex("third")
	root, _ := k.ReadIndex("")
	if !strings.Contains(third, "dst/mover") || strings.Contains(third, "src/mover") {
		t.Errorf("third map index not redirected:\n%s", third)
	}
	if !strings.Contains(root, "dst/mover.md") || strings.Contains(root, "src/mover") {
		t.Errorf("root index not redirected:\n%s", root)
	}
	if !strings.Contains(res.Content[0].Text, "rewritten_indexes") {
		t.Errorf("result does not report the indexes: %s", res.Content[0].Text)
	}
}

// --- D160 WP3: concept_merge and concept_collapse ---

func d160Fixture(t *testing.T) (*kb.KB, *Server) {
	t.Helper()
	k := setupTestKB(t)
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	return k, s
}

func d160Write(t *testing.T, k *kb.KB, rel, content string) {
	t.Helper()
	abs := filepath.Join(k.DataRoot(), rel)
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Consolidating a dossier broke links three ways when done by hand: the merged
// body's own relative links, links TO the satellite, and links from sibling
// satellites. The strongest assertion is a clean lint afterwards.
func TestConceptMerge_FoldsASatelliteAndRepairsEveryLink(t *testing.T) {
	t.Parallel()
	k, s := d160Fixture(t)
	d160Write(t, k, "m/_map.md", "---\ntype: Map\nkind: map\ntitle: M\n---\n# M\n")
	d160Write(t, k, "m/index.md", "---\ntype: Index\ntitle: M\n---\n- [c](c.md)\n- [other](other.md)\n")
	d160Write(t, k, "m/other.md", "---\ntype: Note\ntitle: Other\n---\nSee [[m/c/child]] and [child](c/child.md).\n")
	d160Write(t, k, "m/c/index.md", "---\ntype: Note\ntitle: C\n---\n# C\n- [child](child.md)\n- [sib](sib.md)\n")
	d160Write(t, k, "m/c/child.md", "---\ntype: Note\ntitle: Child\n---\nBody. See [sib](sib.md).\n")
	d160Write(t, k, "m/c/sib.md", "---\ntype: Note\ntitle: Sib\n---\nSee [child](child.md).\n")

	child, err := k.ReadConcept("m/c/child")
	if err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(map[string]string{"satellite_id": "m/c/child", "if_match": child.ContentHash})
	res, err := s.Tools()["concept_merge"].Handler(authLocalContext(), args)
	if err != nil || res.IsError {
		t.Fatalf("concept_merge: %+v err=%v", res, err)
	}

	parent, err := k.ReadConcept("m/c")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(parent.Body, "## Child") || !strings.Contains(parent.Body, "Body.") {
		t.Errorf("the satellite's body was not folded in:\n%s", parent.Body)
	}
	// Its own link to a sibling moved up one level: from m/c/ the sibling is
	// still sib.md, so the merged text must keep resolving.
	if !strings.Contains(parent.Body, "sib.md") {
		t.Errorf("the merged body's own link was lost:\n%s", parent.Body)
	}
	if _, err := k.ReadConcept("m/c/child"); err == nil {
		t.Error("the satellite still exists after the merge")
	}
	// Inbound links, both syntaxes, including from a sibling satellite.
	other, err := k.ReadConcept("m/other")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(other.Body, "m/c/child") {
		t.Errorf("an inbound wiki-link was not redirected:\n%s", other.Body)
	}
	sib, err := k.ReadConcept("m/c/sib")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sib.Body, "child.md") {
		t.Errorf("a sibling satellite's link was not redirected:\n%s", sib.Body)
	}
	findings, err := lint.Run(k, "", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range findings {
		if f.Check == "broken_link" {
			t.Errorf("lint after the merge: %s — %s", f.Path, f.Message)
		}
	}
}

func TestConceptMerge_RefusesANonSatellite(t *testing.T) {
	t.Parallel()
	k, s := d160Fixture(t)
	d160Write(t, k, "m/_map.md", "---\ntype: Map\nkind: map\ntitle: M\n---\n# M\n")
	d160Write(t, k, "m/c.md", "---\ntype: Note\ntitle: C\n---\n# C\n")
	c, err := k.ReadConcept("m/c")
	if err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(map[string]string{"satellite_id": "m/c", "if_match": c.ContentHash})
	res, _ := s.Tools()["concept_merge"].Handler(authLocalContext(), args)
	if !res.IsError || !strings.Contains(res.Content[0].Text, "3 segments") {
		t.Errorf("concept_merge on a non-satellite = %+v, want a refusal", res.Content)
	}
}

// A dangling <id>.md link reads as absent to os.Stat; the collapse must refuse
// it instead of renaming index.md through the link (D1025).
func TestConceptCollapse_RefusesASymlinkedFlatPath(t *testing.T) {
	t.Parallel()
	k, s := d160Fixture(t)
	d160Write(t, k, "m/_map.md", "---\ntype: Map\nkind: map\ntitle: M\n---\n# M\n")
	d160Write(t, k, "m/c.md", "---\ntype: Note\ntitle: C\n---\n# C\n")
	if err := k.ExpandConcept("m/c"); err != nil {
		t.Fatal(err)
	}
	expanded, err := k.ReadConcept("m/c")
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "missing.md")
	if err := os.Symlink(target, filepath.Join(k.DataRoot(), "m", "c.md")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	args, _ := json.Marshal(map[string]string{"id": "m/c", "if_match": expanded.ContentHash})
	res, err := s.Tools()["concept_collapse"].Handler(authLocalContext(), args)
	if err != nil || !res.IsError {
		t.Fatalf("concept_collapse through a symlink: %+v err=%v, want a refusal", res, err)
	}
	if _, statErr := os.Lstat(target); !os.IsNotExist(statErr) {
		t.Errorf("the link target was written: %v", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(k.DataRoot(), "m", "c", "index.md")); statErr != nil {
		t.Errorf("index.md moved despite the refusal: %v", statErr)
	}
}

// Expansion never changes an ID, so its inverse must not either: the round trip
// is the strongest available assertion that this really is an inverse.
func TestConceptCollapse_RoundTripsExpand(t *testing.T) {
	t.Parallel()
	k, s := d160Fixture(t)
	d160Write(t, k, "m/_map.md", "---\ntype: Map\nkind: map\ntitle: M\n---\n# M\n")
	d160Write(t, k, "m/c.md", "---\ntype: Note\ntitle: C\n---\n# C\nBody stays.\n")

	before, err := k.ReadConcept("m/c")
	if err != nil {
		t.Fatal(err)
	}
	if err := k.ExpandConcept("m/c"); err != nil {
		t.Fatal(err)
	}
	expanded, err := k.ReadConcept("m/c")
	if err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(map[string]string{"id": "m/c", "if_match": expanded.ContentHash})
	res, err := s.Tools()["concept_collapse"].Handler(authLocalContext(), args)
	if err != nil || res.IsError {
		t.Fatalf("concept_collapse: %+v err=%v", res, err)
	}
	after, err := k.ReadConcept("m/c")
	if err != nil {
		t.Fatal(err)
	}
	if after.ContentHash != before.ContentHash {
		t.Errorf("the round trip changed the content:\nbefore=%q\nafter=%q", before.Content, after.Content)
	}
	if _, statErr := os.Stat(filepath.Join(k.DataRoot(), "m", "c")); statErr == nil {
		t.Error("the expansion directory survived the collapse")
	}
}

func TestConceptCollapse_RefusesSatellitesAndAssets(t *testing.T) {
	t.Parallel()
	t.Run("satellites", func(t *testing.T) {
		k, s := d160Fixture(t)
		d160Write(t, k, "m/_map.md", "---\ntype: Map\nkind: map\ntitle: M\n---\n# M\n")
		d160Write(t, k, "m/c/index.md", "---\ntype: Note\ntitle: C\n---\n# C\n")
		d160Write(t, k, "m/c/s.md", "---\ntype: Note\ntitle: S\n---\n# S\n")
		data, err := k.ReadConcept("m/c")
		if err != nil {
			t.Fatal(err)
		}
		args, _ := json.Marshal(map[string]string{"id": "m/c", "if_match": data.ContentHash})
		res, _ := s.Tools()["concept_collapse"].Handler(authLocalContext(), args)
		if !res.IsError || !strings.Contains(res.Content[0].Text, "m/c/s") {
			t.Errorf("collapse with a satellite = %+v, want a refusal naming it", res.Content)
		}
	})

	t.Run("assets", func(t *testing.T) {
		k, s := d160Fixture(t)
		d160Write(t, k, "m/_map.md", "---\ntype: Map\nkind: map\ntitle: M\n---\n# M\n")
		d160Write(t, k, "m/c/index.md", "---\ntype: Note\ntitle: C\n---\n# C\n")
		d160Write(t, k, "m/c/evidence.csv", "a,b\n")
		data, err := k.ReadConcept("m/c")
		if err != nil {
			t.Fatal(err)
		}
		args, _ := json.Marshal(map[string]string{"id": "m/c", "if_match": data.ContentHash})
		res, _ := s.Tools()["concept_collapse"].Handler(authLocalContext(), args)
		if !res.IsError || !strings.Contains(res.Content[0].Text, "evidence.csv") {
			t.Errorf("collapse with an asset = %+v, want a refusal naming it", res.Content)
		}
	})

	// A hidden file is not an asset, but it used to make the final directory
	// Remove fail after index.md had already moved (D270).
	t.Run("hidden file", func(t *testing.T) {
		k, s := d160Fixture(t)
		d160Write(t, k, "m/_map.md", "---\ntype: Map\nkind: map\ntitle: M\n---\n# M\n")
		d160Write(t, k, "m/c/index.md", "---\ntype: Note\ntitle: C\n---\n# C\n")
		d160Write(t, k, "m/c/.hidden", "x")
		data, err := k.ReadConcept("m/c")
		if err != nil {
			t.Fatal(err)
		}
		args, _ := json.Marshal(map[string]string{"id": "m/c", "if_match": data.ContentHash})
		res, _ := s.Tools()["concept_collapse"].Handler(authLocalContext(), args)
		if !res.IsError || !strings.Contains(res.Content[0].Text, ".hidden") {
			t.Errorf("collapse with a hidden file = %+v, want a refusal naming it", res.Content)
		}
		if _, statErr := os.Stat(filepath.Join(k.DataRoot(), "m", "c", "index.md")); statErr != nil {
			t.Errorf("index.md moved before the refusal: %v", statErr)
		}
	})

	// Editor junk is no content and no tool can delete it: it goes with the
	// directory instead of blocking the collapse (#1377).
	t.Run("editor junk", func(t *testing.T) {
		k, s := d160Fixture(t)
		d160Write(t, k, "m/_map.md", "---\ntype: Map\nkind: map\ntitle: M\n---\n# M\n")
		d160Write(t, k, "m/c/index.md", "---\ntype: Note\ntitle: C\n---\n# C\n")
		d160Write(t, k, "m/c/.DS_Store", "x")
		data, err := k.ReadConcept("m/c")
		if err != nil {
			t.Fatal(err)
		}
		args, _ := json.Marshal(map[string]string{"id": "m/c", "if_match": data.ContentHash})
		res, _ := s.Tools()["concept_collapse"].Handler(authLocalContext(), args)
		if res.IsError {
			t.Fatalf("collapse with .DS_Store = %+v, want success", res.Content)
		}
		if _, statErr := os.Stat(filepath.Join(k.DataRoot(), "m", "c")); !os.IsNotExist(statErr) {
			t.Errorf("the directory survived the collapse: %v", statErr)
		}
	})
}

func TestConceptMergeAndCollapse_AreAdvancedButCallable(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"concept_merge", "concept_collapse"} {
		if !advancedToolNames[name] {
			t.Errorf("%s must be classified as advanced", name)
		}
	}
	k, s := d160Fixture(t)
	_ = k
	for _, name := range []string{"concept_merge", "concept_collapse"} {
		if _, ok := s.Tools()[name]; !ok {
			t.Errorf("%s is not registered, so it is not callable by name", name)
		}
	}
}

// runStdioSession drives one stdio session through run, writing each message
// and awaiting its response, and returns the responses in order. It exists so
// a test can choose which entry point supplies the principal (Run, which
// installs the local admin, versus RunContext with a caller's context) while
// sharing the session bookkeeping the SDK transport requires.
func runStdioSession(t *testing.T, run func(io.Reader, io.Writer) error, messages []string) []Response {
	t.Helper()

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	runDone := make(chan error, 1)
	go func() { runDone <- run(inR, outW) }()

	dec := json.NewDecoder(outR)
	var responses []Response
	for _, m := range messages {
		if _, err := io.WriteString(inW, m+"\n"); err != nil {
			t.Fatalf("write: %v", err)
		}
		var probe struct {
			ID json.RawMessage `json:"id"`
		}
		if err := json.Unmarshal([]byte(m), &probe); err == nil && len(probe.ID) == 0 {
			continue
		}
		type decoded struct {
			resp Response
			err  error
		}
		ch := make(chan decoded, 1)
		go func() {
			var resp Response
			err := dec.Decode(&resp)
			ch <- decoded{resp, err}
		}()
		select {
		case d := <-ch:
			if d.err != nil {
				t.Fatalf("decode: %v", d.err)
			}
			responses = append(responses, d.resp)
		case <-time.After(gitxtest.Deadline(20 * time.Second)):
			t.Fatalf("timed out on %s", m)
		}
	}

	inW.Close()
	<-runDone
	outW.Close()
	outR.Close()
	inR.Close()
	return responses
}

// writeOutOfBand adds a concept file the way an editor would, bypassing MCP.
func writeOutOfBand(t *testing.T, k *kb.KB) string {
	t.Helper()
	p := filepath.Join(k.DataRoot(), "manutenzione", "out-of-band.md")
	if err := os.WriteFile(p, []byte("---\ntype: Note\n---\n# Out of band\nreconcileunique\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// D271: concept_delete refuses to break inbound links without force.
func deleteLinkFixture(t *testing.T) (*kb.KB, *Server) {
	t.Helper()
	k := setupTestKB(t)
	k.AuthName = "docs"
	fm, _ := okf.ParseFrontmatter("type: Note\ntitle: T")
	for id, body := range map[string]string{
		"manutenzione/target": "# Target\n",
		"manutenzione/linker": "# Linker\n[[manutenzione/target]]\n",
	} {
		if _, err := k.WriteConcept(okf.ConceptID(id), fm, body, ""); err != nil {
			t.Fatal(err)
		}
	}
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	return k, s
}

func TestConceptDeleteRefusesInboundLinksWithoutForce(t *testing.T) {
	t.Parallel()
	k, s := deleteLinkFixture(t)
	res := callTool(t, s, "concept_delete", `{"id":"manutenzione/target"}`)
	if !res.IsError || !strings.HasPrefix(res.Content[0].Text, "inbound_links:") ||
		!strings.Contains(res.Content[0].Text, "manutenzione/linker") ||
		!strings.Contains(res.Content[0].Text, "concept_batch") || strings.Contains(res.Content[0].Text, "leave these links broken") {
		t.Fatalf("want inbound_links refusal naming the linker and the batch route, got %+v", res)
	}
	if _, err := os.Stat(filepath.Join(k.DataRoot(), "manutenzione", "target.md")); err != nil {
		t.Fatalf("refused delete removed the file: %v", err)
	}
}

// force skips the inbound_links check, not the write gate (D907): a delete that
// leaves a visible page with a broken link is refused and nothing is removed.
func TestConceptDeleteForceStillMeetsTheWriteGate(t *testing.T) {
	t.Parallel()
	k, s := deleteLinkFixture(t)
	res := callTool(t, s, "concept_delete", `{"id":"manutenzione/target","force":true}`)
	if !res.IsError || !strings.Contains(res.Content[0].Text, "write_gate: refused") || !strings.Contains(res.Content[0].Text, `"path":"manutenzione/linker.md","check":"broken_link"`) {
		t.Fatalf("want the gate's refusal naming the linker, got %+v", res)
	}
	if _, err := os.Stat(filepath.Join(k.DataRoot(), "manutenzione", "target.md")); err != nil {
		t.Fatalf("refused delete removed the file: %v", err)
	}
}

func TestConceptDeleteHiddenLinkerNeitherBlocksNorLeaks(t *testing.T) {
	t.Parallel()
	k, s := deleteLinkFixture(t)
	fm, _ := okf.ParseFrontmatter("type: Note\ntitle: T")
	if _, err := k.WriteConcept("segreto/hidden-linker", fm, "# H\n[[manutenzione/target]]\n", ""); err != nil {
		t.Fatal(err)
	}
	// The visible linker is removed so only the hidden one remains.
	if _, err := k.DeleteConceptWithAssets("manutenzione/linker", false); err != nil {
		t.Fatal(err)
	}
	policy := auth.Policy{Permissions: []auth.Permission{{KB: "docs", Maps: []string{"manutenzione"}, Write: true}}}
	ctx := auth.ContextWithPrincipal(context.Background(), auth.Principal{ID: "narrow", Policy: policy})
	res := s.callTool(ctx, "concept_delete", json.RawMessage(`{"id":"manutenzione/target"}`))
	if res.IsError {
		t.Fatalf("hidden linker must not block: %+v", res)
	}
	if text := res.Content[0].Text; strings.Contains(text, "hidden-linker") || strings.Contains(text, "Warning") {
		t.Fatalf("hidden linker leaked: %s", text)
	}
}

func TestConceptDeleteNoLinkersNoWarning(t *testing.T) {
	t.Parallel()
	_, s := deleteLinkFixture(t)
	res := callTool(t, s, "concept_delete", `{"id":"manutenzione/linker"}`)
	if res.IsError || strings.Contains(res.Content[0].Text, "Warning") {
		t.Fatalf("want clean delete, got %+v", res)
	}
}

func TestConceptDeleteExpandedNotBlockedByOwnSatellites(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	fm, _ := okf.ParseFrontmatter("type: Note\ntitle: T")
	if _, err := k.WriteConcept("manutenzione/owner", fm, "# Owner\n", ""); err != nil {
		t.Fatal(err)
	}
	if err := k.ExpandConcept("manutenzione/owner"); err != nil {
		t.Fatal(err)
	}
	if _, err := k.WriteConcept("manutenzione/owner/child", fm, "# Child\n[[manutenzione/owner]]\n", ""); err != nil {
		t.Fatal(err)
	}
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	// The satellite is no inbound link (no inbound_links refusal), but it
	// stays behind with a link to the deleted dossier: the gate refuses (D907)
	// until the satellite stops linking it.
	res := callTool(t, s, "concept_delete", `{"id":"manutenzione/owner"}`)
	if !res.IsError || strings.HasPrefix(res.Content[0].Text, "inbound_links:") || !strings.Contains(res.Content[0].Text, "write_gate: refused") {
		t.Fatalf("own satellite must not count as an inbound link: %+v", res)
	}
	callOK(t, s, "concept_patch", `{"id":"manutenzione/owner/child","if_match":"`+readHash(t, k, "manutenzione/owner/child")+`","old_string":"[[manutenzione/owner]]","new_string":"the owner"}`)
	res = callTool(t, s, "concept_delete", `{"id":"manutenzione/owner"}`)
	if res.IsError || strings.Contains(res.Content[0].Text, "Warning") {
		t.Fatalf("own satellite must not count as an inbound link: %+v", res)
	}
}

func TestConceptDeleteMissingWithDanglingLinksIsNotFound(t *testing.T) {
	t.Parallel()
	k, s := deleteLinkFixture(t)
	// The target goes away behind the server's back, leaving the link dangling.
	if err := os.Remove(filepath.Join(k.DataRoot(), "manutenzione", "target.md")); err != nil {
		t.Fatal(err)
	}
	res := callTool(t, s, "concept_delete", `{"id":"manutenzione/target"}`)
	if !res.IsError || !strings.Contains(res.Content[0].Text, "not found") {
		t.Fatalf("want not found for a missing concept with dangling links, got %+v", res)
	}
}

// TestServer_Lint_ZeroFindingsIsJSON (D318): a clean scope answers with the
// same JSON shape as a dirty one, never a bare string.
func TestServer_Lint_ZeroFindingsIsJSON(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	if err := os.MkdirAll(filepath.Join(k.DataRoot(), "empty-scope"), 0o755); err != nil {
		t.Fatal(err)
	}
	tr := callTool(t, s, "lint", `{"scope":"empty-scope"}`)
	var out struct {
		Count    int              `json:"count"`
		Findings []map[string]any `json:"findings"`
		ByCheck  map[string]int   `json:"counts_by_check"`
	}
	if err := json.Unmarshal([]byte(tr.Content[0].Text), &out); err != nil {
		t.Fatalf("zero-finding lint is not JSON: %v: %q", err, tr.Content[0].Text)
	}
	if out.Count != 0 || out.Findings == nil || len(out.Findings) != 0 || out.ByCheck == nil {
		t.Fatalf("zero-finding shape = %+v (%s)", out, tr.Content[0].Text)
	}
	if strings.Contains(tr.Content[0].Text, "severity") || strings.Contains(tr.Content[0].Text, "findings_omitted") {
		t.Fatalf("lint answers a severity or a hidden count: %s", tr.Content[0].Text)
	}
}

// TestServer_GateCheck_EmptyChangedIDsIsWholeKBGate (D318): no changed_ids
// runs validate + lint on the whole KB and skips the commit gate.
func TestServer_GateCheck_EmptyChangedIDsIsWholeKBGate(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	makeCleanKB(t, k)
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	g := decodeGate(t, callTool(t, s, "gate_check", `{"changed_ids":[]}`))
	if !g.Pass {
		t.Fatalf("clean KB, empty changed_ids: pass = false")
	}
	var raw map[string]json.RawMessage
	tr := callTool(t, s, "gate_check", `{"changed_ids":[]}`)
	if err := json.Unmarshal([]byte(tr.Content[0].Text), &raw); err != nil {
		t.Fatal(err)
	}
	if string(raw["gate_blockers"]) != "null" && string(raw["gate_blockers"]) != "[]" {
		t.Fatalf("gate_blockers = %s", raw["gate_blockers"])
	}

	// A lint finding fails the whole-KB gate, whatever the check (D947).
	setupProblemsKB(t, k)
	g = decodeGate(t, callTool(t, s, "gate_check", `{"changed_ids":[]}`))
	if g.Pass || g.LintCount == 0 {
		t.Fatalf("whole-KB gate must fail on a finding: %+v", g)
	}
}

// lintPage is the subset of lint's payload the D324 tests assert on.
type lintPage struct {
	Count               int            `json:"count"`
	Findings            []lintFinding  `json:"findings"`
	FindingsInPage      int            `json:"findings_in_page"`
	FindingsAfterFilter int            `json:"findings_after_filter"`
	Offset              int            `json:"offset"`
	NextOffset          *int           `json:"next_offset"`
	Truncated           bool           `json:"truncated"`
	CountsByCheck       map[string]int `json:"counts_by_check"`
}

type lintFinding struct {
	Path    string `json:"path"`
	Check   string `json:"check"`
	Message string `json:"message"`
}

func callLintPages(t *testing.T, k *kb.KB, calls ...map[string]any) []lintPage {
	t.Helper()
	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{})
	msgs := []string{initMsg}
	for i, c := range calls {
		msgs = append(msgs, artifactCallMsg(t, i+2, "lint", c))
	}
	resps := runMCPSequence(t, s, msgs)
	out := make([]lintPage, 0, len(calls))
	for i := range calls {
		tr := decodeToolResult(t, resps[i+1])
		if tr.IsError {
			t.Fatalf("lint: isError=true: %v", tr.Content)
		}
		var p lintPage
		if err := json.Unmarshal([]byte(tr.Content[0].Text), &p); err != nil {
			t.Fatalf("decode lint: %v", err)
		}
		out = append(out, p)
	}
	return out
}

func TestServer_Lint_CheckFilter(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	setupProblemsKB(t, k)
	pages := callLintPages(t, k, map[string]any{}, map[string]any{"check": "broken_link"})
	all, only := pages[0], pages[1]
	if len(only.Findings) == 0 {
		t.Fatal("check=broken_link returned nothing")
	}
	for _, f := range only.Findings {
		if f.Check != "broken_link" {
			t.Errorf("check filter leaked %s", f.Check)
		}
	}
	// counts describe the KB, not the view.
	if only.Count != all.Count || len(only.CountsByCheck) != len(all.CountsByCheck) || len(all.CountsByCheck) < 2 {
		t.Errorf("counts must be computed before the check filter: %d/%v vs %d/%v",
			only.Count, only.CountsByCheck, all.Count, all.CountsByCheck)
	}
	if only.FindingsAfterFilter != len(only.Findings) {
		t.Errorf("after_filter=%d, %d findings listed", only.FindingsAfterFilter, len(only.Findings))
	}
}

func TestServer_Lint_CheckFilterArray(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	setupProblemsKB(t, k)
	pages := callLintPages(t, k,
		map[string]any{"check": []string{"broken_link", "open_marker"}})
	seen := map[string]bool{}
	for _, f := range pages[0].Findings {
		seen[f.Check] = true
	}
	if len(seen) != 2 || !seen["broken_link"] || !seen["open_marker"] {
		t.Errorf("want exactly broken_link and open_marker, got %v", seen)
	}
	// An unknown check is an error that lists the valid ones (#2184), not an
	// empty page that reads as "that check found nothing".
	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{})
	text, isErr := callJSON(t, s, adminCtx, "lint", `{"check":"no_such_check"}`)
	if !isErr || !strings.Contains(text, "valid checks are") || !strings.Contains(text, "broken_link") {
		t.Errorf("an unknown check must be an error naming the valid ones: %v %s", isErr, text)
	}
}

func TestServer_Lint_Pagination(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	setupProblemsKB(t, k)
	pages := callLintPages(t, k, map[string]any{},
		map[string]any{"limit": 2, "offset": 0},
		map[string]any{"limit": 2, "offset": 2},
		map[string]any{"limit": 2, "offset": 100})
	all, first, second, beyond := pages[0], pages[1], pages[2], pages[3]
	if len(all.Findings) < 3 {
		t.Fatalf("fixture too small to paginate: %d findings", len(all.Findings))
	}
	if first.FindingsInPage != 2 || first.NextOffset == nil || *first.NextOffset != 2 || !first.Truncated {
		t.Errorf("first page: %+v", first)
	}
	if second.Offset != 2 || second.Findings[0] != all.Findings[2] {
		t.Errorf("second page does not continue the first: %+v", second)
	}
	if beyond.FindingsInPage != 0 || beyond.NextOffset != nil || beyond.Truncated || len(beyond.Findings) != 0 {
		t.Errorf("past the end: %+v", beyond)
	}
	// Walking next_offset visits every finding once, in order.
	var walked []lintFinding
	for off := 0; ; {
		p := callLintPages(t, k, map[string]any{"limit": 2, "offset": off})[0]
		walked = append(walked, p.Findings...)
		if p.NextOffset == nil {
			break
		}
		off = *p.NextOffset
	}
	if len(walked) != len(all.Findings) {
		t.Fatalf("walk saw %d findings, want %d", len(walked), len(all.Findings))
	}
	for i := range walked {
		if walked[i] != all.Findings[i] {
			t.Errorf("walk[%d]=%+v want %+v", i, walked[i], all.Findings[i])
		}
	}
}

func TestServer_Lint_DeterministicOrder(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	setupProblemsKB(t, k)
	pages := callLintPages(t, k, map[string]any{}, map[string]any{}, map[string]any{})
	for i := 1; i < len(pages); i++ {
		if len(pages[i].Findings) != len(pages[0].Findings) {
			t.Fatalf("finding count changed between calls")
		}
		for j := range pages[0].Findings {
			if pages[i].Findings[j] != pages[0].Findings[j] {
				t.Fatalf("order differs at %d: %+v vs %+v", j, pages[i].Findings[j], pages[0].Findings[j])
			}
		}
	}
}

func TestServer_Lint_CheckAndPagination(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	setupProblemsKB(t, k)
	// every check has at most a couple of findings here, so page by 1.
	pages := callLintPages(t, k,
		map[string]any{"check": []string{"broken_link", "open_marker"}},
		map[string]any{"check": []string{"broken_link", "open_marker"}, "limit": 1, "offset": 1})
	full, p := pages[0], pages[1]
	if len(full.Findings) < 2 {
		t.Fatalf("fixture too small: %d", len(full.Findings))
	}
	if p.FindingsAfterFilter != len(full.Findings) || p.FindingsInPage != 1 || p.Findings[0] != full.Findings[1] {
		t.Errorf("check + limit + offset do not compose: %+v", p)
	}
}

// TestChangesSinceLastAuthor: a row of the Atlas timeline sits at the time of
// the newest content change, so changes_since names the author of that
// commit, not only every author of the window (#2700).
func TestChangesSinceLastAuthor(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	if !gitx.IsRepo(k.Root) {
		t.Skip("git not in PATH, skipping changes_since test")
	}
	base := time.Now().UTC().Truncate(time.Second).Add(5 * time.Minute)
	if err := gitx.Commit(k.Root, "test: fixture", "Fixture", "fixture@example.test"); err != nil {
		t.Fatalf("commit fixture: %v", err)
	}
	step := func(at time.Time, rel, content, subject, author string) {
		t.Helper()
		path := filepath.Join(k.Root, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := gitx.Commit(k.Root, subject, author, author+"@example.test",
			"GIT_AUTHOR_DATE="+at.Format(time.RFC3339), "GIT_COMMITTER_DATE="+at.Format(time.RFC3339)); err != nil {
			t.Fatalf("commit %q: %v", subject, err)
		}
	}
	// two people on one page: the newest edit is Bob's
	step(base.Add(time.Minute), "data/who/two.md", "a\n", "concept_write: who/two", "Alice")
	step(base.Add(2*time.Minute), "data/who/two.md", "b\n", "concept_patch: who/two", "Bob")
	// upkeep only: the newest commit's author
	step(base.Add(3*time.Minute), "data/who/upkept.md", "x\n", "auto-repair (background)", "Carol")
	step(base.Add(4*time.Minute), "data/who/upkept.md", "y\n", "auto-repair (background)", "Dave")
	// upkeep after an edit: the edit's author
	step(base.Add(5*time.Minute), "data/who/after.md", "x\n", "concept_write: who/after", "Erin")
	step(base.Add(6*time.Minute), "data/who/after.md", "y\n", "auto-repair (background)", "Frank")

	tr, err := toolChangesSince(k).Handler(authLocalContext(), json.RawMessage(fmt.Sprintf(`{"since":%q}`, base.Format(time.RFC3339))))
	if err != nil || tr.IsError {
		t.Fatalf("changes_since: %+v %v", tr, err)
	}
	var result changesSinceResult
	if err := json.Unmarshal([]byte(tr.Content[0].Text), &result); err != nil {
		t.Fatalf("decode: %v", err)
	}
	byID := map[string]changesSinceConcept{}
	for _, c := range result.Concepts {
		byID[c.ID] = c
	}
	for id, want := range map[string]string{"who/two": "Bob", "who/upkept": "Dave", "who/after": "Erin"} {
		if got := byID[id].LastAuthor; got != want {
			t.Errorf("%s last_author = %q, want %q (%+v)", id, got, want, byID[id])
		}
	}
	if got := byID["who/two"].Authors; len(got) != 2 {
		t.Errorf("authors stays the window's aggregate: %v", got)
	}
}

// TestChangesSinceTokens: a row names the token behind its newest content
// change and the tokens that wrote in the window, beside the commit's author.
func TestChangesSinceTokens(t *testing.T) {
	t.Parallel()
	rows := func(t *testing.T, k *kb.KB) (map[string]changesSinceConcept, string) {
		t.Helper()
		tr, err := toolChangesSince(k).Handler(authLocalContext(), json.RawMessage(`{"since":"1d"}`))
		if err != nil || tr.IsError {
			t.Fatalf("changes_since: %+v %v", tr, err)
		}
		var result changesSinceResult
		if err := json.Unmarshal([]byte(tr.Content[0].Text), &result); err != nil {
			t.Fatalf("decode: %v", err)
		}
		byID := map[string]changesSinceConcept{}
		for _, c := range result.Concepts {
			byID[c.ID] = c
		}
		return byID, tr.Content[0].Text
	}
	step := func(c *changesLinksKB, id, body, subject string, tokens ...string) {
		c.t.Helper()
		c.write(id, body)
		msg := subject
		if len(tokens) > 0 {
			msg += "\n\n"
			for _, tok := range tokens {
				msg += commitTokenKey + ": " + tok + "\n"
			}
		}
		c.commitMsg(msg)
	}

	// AC-K103-1
	t.Run("one identity", func(t *testing.T) {
		k, _ := setupGitKB(t)
		k.SetDefaultIdentity("Service Account", "service@example.com")
		k.SetIdentitiesOnly(true)
		for _, who := range []string{"user:ada", "user:bob"} {
			p := auth.Principal{ID: who, Policy: auth.Policy{Admin: true}}
			wrappedWriteCtx(t, k, authorHeaderCtx(p, ""), `{"by":"`+who+`"}`)
		}
		byID, _ := rows(t, k)
		got := byID["data/wrapped"]
		if !slices.Equal(got.Authors, []string{"Service Account"}) || got.LastToken != "user:bob" || !slices.Equal(got.Tokens, []string{"user:bob", "user:ada"}) {
			t.Errorf("row = %+v", got)
		}
	})

	// AC-K103-2
	t.Run("upkeep after an edit", func(t *testing.T) {
		c := newChangesLinksKB(t)
		step(c, "who/after", "a\n", "concept_write: who/after", "editor")
		step(c, "who/after", "b\n", "auto-repair (background)", "local-admin")
		byID, _ := rows(t, c.k)
		got := byID["who/after"]
		if got.LastToken != "editor" || !slices.Equal(got.Tokens, []string{"local-admin", "editor"}) {
			t.Errorf("row = %+v", got)
		}
	})

	// AC-K103-3
	t.Run("no trailer", func(t *testing.T) {
		c := newChangesLinksKB(t)
		step(c, "who/hand", "a\n", "concept_write: who/hand", "older")
		step(c, "who/hand", "b\n", "external changes")
		step(c, "who/hand", "c\n", "auto-repair (background)", "local-admin")
		byID, _ := rows(t, c.k)
		if got := byID["who/hand"]; got.LastToken != "" || !slices.Equal(got.Tokens, []string{"local-admin", "older"}) {
			t.Errorf("row = %+v", got)
		}

		none := newChangesLinksKB(t)
		step(none, "who/none", "a\n", "external changes")
		if _, text := rows(t, none.k); strings.Contains(text, `"last_token"`) || strings.Contains(text, `"tokens"`) {
			t.Errorf("keys present without a trailer: %s", text)
		}
	})

	// AC-K103-4
	t.Run("distinct and capped", func(t *testing.T) {
		c := newChangesLinksKB(t)
		for i, tok := range []string{"t0", "t1", "t2", "t3", "t4", "t5", "t6", "t7", "t8", "t9", "t8"} {
			step(c, "who/many", fmt.Sprintf("%d\n", i), "concept_write: who/many", tok)
		}
		step(c, "who/twice", "a\n", "concept_write: who/twice", "first", "last")
		byID, _ := rows(t, c.k)
		want := []string{"t8", "t9", "t7", "t6", "t5", "t4", "t3", "t2"}
		if got := byID["who/many"].Tokens; !slices.Equal(got, want) {
			t.Errorf("tokens = %v, want %v", got, want)
		}
		if got := byID["who/twice"]; got.LastToken != "last" || !slices.Equal(got.Tokens, []string{"last"}) {
			t.Errorf("two trailers: row = %+v", got)
		}
	})
}

// TestChangesSinceLastEditAt: the Atlas places a concept on the day its
// content last changed, not on the day the background auto-repair last
// touched it, so changes_since says when that was.
func TestChangesSinceLastEditAt(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	if !gitx.IsRepo(k.Root) {
		t.Skip("git not in PATH, skipping changes_since test")
	}
	base := time.Now().UTC().Truncate(time.Second).Add(5 * time.Minute)
	if err := gitx.Commit(k.Root, "test: fixture", "Fixture", "fixture@example.test"); err != nil {
		t.Fatalf("commit fixture: %v", err)
	}
	step := func(at time.Time, rel, content, subject string) {
		t.Helper()
		path := filepath.Join(k.Root, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := gitx.Commit(k.Root, subject, "Alice", "alice@example.test",
			"GIT_AUTHOR_DATE="+at.Format(time.RFC3339), "GIT_COMMITTER_DATE="+at.Format(time.RFC3339)); err != nil {
			t.Fatalf("commit %q: %v", subject, err)
		}
	}
	step(base.Add(time.Minute), "data/edits/edited.md", "first\n", "concept_write: edits/edited")
	step(base.Add(2*time.Minute), "data/edits/edited.md", "repaired\n", "auto-repair (background)")
	step(base.Add(3*time.Minute), "data/edits/upkept.md", "repaired\n", "auto-repair (background)")

	tr, err := toolChangesSince(k).Handler(authLocalContext(), json.RawMessage(fmt.Sprintf(`{"since":%q}`, base.Format(time.RFC3339))))
	if err != nil || tr.IsError {
		t.Fatalf("changes_since: %+v %v", tr, err)
	}
	var result changesSinceResult
	if err := json.Unmarshal([]byte(tr.Content[0].Text), &result); err != nil {
		t.Fatalf("decode: %v", err)
	}
	byID := map[string]changesSinceConcept{}
	for _, c := range result.Concepts {
		byID[c.ID] = c
	}
	edited, upkept := byID["edits/edited"], byID["edits/upkept"]
	if want := base.Add(2 * time.Minute).Format(time.RFC3339); edited.LastAt != want {
		t.Errorf("edited last_at = %q, want the auto-repair %q", edited.LastAt, want)
	}
	if want := base.Add(time.Minute).Format(time.RFC3339); edited.LastEditAt != want {
		t.Errorf("edited last_edit_at = %q, want the concept_write %q", edited.LastEditAt, want)
	}
	if !edited.Added || edited.Change != "modified" {
		t.Errorf("edited was created in the window and changed since: added=%v change=%q", edited.Added, edited.Change)
	}
	if upkept.ID == "" || upkept.LastEditAt != "" {
		t.Errorf("a concept only auto-repair touched has no last_edit_at: %+v", upkept)
	}
	// Every change of the window is counted by day, not only each concept's
	// newest one, with the upkeep apart (D1057).
	var work, upkeep int
	for _, d := range result.ChangesByDay {
		work, upkeep = work+d.Work, upkeep+d.Upkeep
	}
	if work != 1 || upkeep != 2 {
		t.Errorf("changes_by_day sums to work=%d upkeep=%d, want 1 and 2: %+v", work, upkeep, result.ChangesByDay)
	}
}

// A page moved away and back within the window (A→B, then B→A) made the
// rename chain a cycle, and changes_since spun forever at 100% CPU (#695).
func TestChangesSinceRenameBackAndForth(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	if !gitx.IsRepo(k.Root) {
		t.Skip("git not in PATH")
	}
	since := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	if err := gitx.Commit(k.Root, "test: fixture", "Fixture", "fixture@example.test"); err != nil {
		t.Fatalf("commit fixture: %v", err)
	}
	a, b := filepath.Join(k.Root, "data", "one", "page.md"), filepath.Join(k.Root, "data", "two", "page.md")
	for _, d := range []string{filepath.Dir(a), filepath.Dir(b)} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	content := "---\ntype: Note\ntitle: Page\n---\n# Page\n\nsame content so git sees a rename\n"
	if err := os.WriteFile(a, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	mustCommit := func(msg string) {
		t.Helper()
		if err := gitx.Commit(k.Root, msg, "Alice", "alice@example.test"); err != nil {
			t.Fatalf("commit %q: %v", msg, err)
		}
	}
	mustCommit("concept_new: one/page")
	if err := os.Rename(a, b); err != nil {
		t.Fatal(err)
	}
	mustCommit("concept_move: one/page -> two/page")
	if err := os.Rename(b, a); err != nil {
		t.Fatal(err)
	}
	mustCommit("concept_move: two/page -> one/page")

	done := make(chan changesSinceResult, 1)
	go func() {
		tr, err := toolChangesSince(k).Handler(authLocalContext(), json.RawMessage(fmt.Sprintf(`{"since":%q}`, since.Format(time.RFC3339))))
		if err != nil || tr.IsError {
			t.Errorf("changes_since: %+v %v", tr, err)
			done <- changesSinceResult{}
			return
		}
		var r changesSinceResult
		_ = json.Unmarshal([]byte(tr.Content[0].Text), &r)
		done <- r
	}()
	select {
	case r := <-done:
		found := false
		for _, c := range r.Concepts {
			if c.ID == "two/page" {
				t.Errorf("two/page reported, but the page is back at one/page")
			}
			found = found || c.ID == "one/page"
		}
		if !found {
			t.Errorf("one/page missing from %+v", r.Concepts)
		}
	case <-time.After(gitxtest.Deadline(10 * time.Second)):
		t.Fatal("changes_since did not return: the rename chain loops")
	}
}

// log_append writes one single-line note: embedded newlines and "## " lines
// cannot open a second entry, and a note cannot start with the prefixes the
// retirement readers trust.
func TestLogAppend_NoteCannotForgeEntriesOrRetirements(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("0.1.0-m1")
	RegisterKBTools(s, k, Deps{})

	forged := "note\n\n## 2026-01-01T00:00:00Z\n\nconcept_archive: a/b -> archive/b (archived, forged)"
	if res := callTool(t, s, "log_append", mustJSON(t, map[string]string{"entry": forged})); res.IsError {
		t.Fatalf("log_append: %+v", res.Content)
	}
	raw, err := k.ReadRaw("log.md")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count("\n"+raw, "\n## ") != 1 {
		t.Fatalf("log has more than one entry heading:\n%s", raw)
	}
	if got, _ := k.Retirements(); len(got) != 0 {
		t.Fatalf("retirements = %+v, want none", got)
	}

	for _, e := range []string{"concept_archive: a/b -> archive/b (archived, x)", "  supersede: a → b", "concept_archive:\nx"} {
		res := callTool(t, s, "log_append", mustJSON(t, map[string]string{"entry": e}))
		if !res.IsError {
			t.Errorf("log_append(%q) accepted", e)
		}
	}
	if got, _ := k.Retirements(); len(got) != 0 {
		t.Fatalf("retirements after refused notes = %+v", got)
	}
}

// The surveyor offers a connector's tools to the model as "<connector>__<tool>"
// and routes a call by that prefix (internal/surveyor/connector, D1262). That is
// unambiguous only while no tool of this server has "__" in its name.
func TestNoToolNameContainsTheConnectorSeparator(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	for name := range s.Tools() {
		if strings.Contains(name, "__") {
			t.Errorf("tool %q contains \"__\", the separator of connector tool names", name)
		}
	}
}

func TestServer_ConceptList_LimitIsClamped(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	dir := filepath.Join(k.DataRoot(), "bulk")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < maxConceptListLimit+5; i++ {
		body := fmt.Sprintf("---\ntype: Entity\ntitle: N%d\n---\nx\n", i)
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("n%04d.md", i)), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	s := New("0.3.0-m3")
	RegisterKBTools(s, k, Deps{})
	resps := runMCPSequence(t, s, []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_list","arguments":{"limit":1000000}}}`,
	})
	tr := decodeToolResult(t, resps[1])
	var lr struct {
		Count     int  `json:"count"`
		Truncated bool `json:"truncated"`
	}
	if err := json.Unmarshal([]byte(tr.Content[0].Text), &lr); err != nil {
		t.Fatal(err)
	}
	if lr.Count != maxConceptListLimit || !lr.Truncated {
		t.Fatalf("count=%d truncated=%v, want %d truncated", lr.Count, lr.Truncated, maxConceptListLimit)
	}
}
