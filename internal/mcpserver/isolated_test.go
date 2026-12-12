package mcpserver

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

// The isolated routed session (?isolated=1): the server confirms it, puts the
// session set on the request context and hides every KB outside it.

func statusBody() string {
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "kb_status", "arguments": map[string]any{"kb": "kb-a"}}})
	return string(b)
}

// AC-kb-reach-23: the header is on an isolated session and only there; any
// value but 1 is refused.
func TestIsolated_HeaderAndInvalidValue(t *testing.T) {
	t.Parallel()
	f := newViewFixture(t, nil, "kb-a", "kb-b")
	for _, path := range []string{RoutedMountPath + "?isolated=1&kbs=kb-a", RoutedMountPath + "?isolated=1"} {
		for _, body := range []string{toolsListBody, initializeBody, statusBody()} {
			rr := f.post(t, tokAdmin, path, body)
			if rr.Code != http.StatusOK || rr.Header().Get(IsolatedHeader) != IsolatedValue {
				t.Errorf("%s: code %d header %q", path, rr.Code, rr.Header().Get(IsolatedHeader))
			}
		}
	}
	if h := f.post(t, tokAdmin, RoutedMountPath+"?kbs=kb-a", toolsListBody).Header().Get(IsolatedHeader); h != "" {
		t.Errorf("a session that did not ask carries the header %q", h)
	}
	for _, v := range []string{"2", "true", "0"} {
		rr := f.post(t, tokAdmin, RoutedMountPath+"?isolated="+v, toolsListBody)
		if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "invalid isolated") {
			t.Errorf("isolated=%s: %d %q", v, rr.Code, rr.Body.String())
		}
	}
}

// AC-kb-reach-36: an isolated request that resolves to no mounted KB names no
// KB the token reads; the plain request keeps its message.
func TestIsolated_UnknownKBsNamesNoOtherKB(t *testing.T) {
	t.Parallel()
	f := newViewFixture(t, nil, "kb-a", "kb-b", "kb-c")
	iso := f.post(t, tokAdmin, RoutedMountPath+"?isolated=1&kbs=kb-gone", toolsListBody)
	if iso.Code != http.StatusBadRequest || !strings.Contains(iso.Body.String(), "kb-gone") {
		t.Fatalf("isolated: %d %q", iso.Code, iso.Body.String())
	}
	for _, other := range []string{"kb-a", "kb-b", "kb-c", "which mounts"} {
		if strings.Contains(iso.Body.String(), other) {
			t.Errorf("isolated 400 names %q: %q", other, iso.Body.String())
		}
	}
	plain := f.post(t, tokAdmin, RoutedMountPath+"?kbs=kb-gone", toolsListBody)
	if want := "unknown kb in kbs: \"kb-gone\" not mounted on this server, which mounts kb-a, kb-b, kb-c\n"; plain.Body.String() != want {
		t.Errorf("plain 400 = %q, want %q", plain.Body.String(), want)
	}
}

// AC-kb-reach-37: kb_status.connection of an isolated session is the set alone.
func TestIsolated_ConnectionIsTheSet(t *testing.T) {
	t.Parallel()
	h := newRoutedTestHandler(t, "kb-a", "kb-b", "kb-c")
	_, conn := routedKBStatusConnection(t, h, RoutedMountPath+"?isolated=1&kbs=kb-a", "kb-a")
	if want := []any{"kb-a"}; !reflect.DeepEqual(conn["mounted"], want) || !reflect.DeepEqual(conn["kbs"], want) {
		t.Errorf("connection = %v, want kbs and mounted %v", conn, want)
	}
	if _, ok := conn["unbound"]; ok {
		t.Errorf("unbound present: %v", conn["unbound"])
	}
	if hint, _ := conn["hint"].(string); hint != "" {
		t.Errorf("hint = %q, want none", hint)
	}
	// An unknown name is the client's own and stays reported, naming no other KB.
	_, conn = routedKBStatusConnection(t, h, RoutedMountPath+"?isolated=1&kbs=kb-a,kb-gone", "kb-a")
	if hint, _ := conn["hint"].(string); !strings.Contains(hint, "unknown") || strings.Contains(hint, "kb-b") || strings.Contains(hint, "kb-c") {
		t.Errorf("hint = %q", hint)
	}
	// Not isolated: unchanged.
	_, conn = routedKBStatusConnection(t, h, RoutedMountPath+"?kbs=kb-a", "kb-a")
	if want := []any{"kb-b", "kb-c"}; !reflect.DeepEqual(conn["unbound"], want) {
		t.Errorf("unbound = %v, want %v", conn["unbound"], want)
	}
}

// An isolated context whose set is missing names nothing (fail closed), and a
// context that is not isolated is untouched.
func TestIsolated_PredicateFailsClosed(t *testing.T) {
	t.Parallel()
	admin := adminCtx
	if !kbRosterVisible(admin, "kb-a") {
		t.Fatal("not isolated: the admin reads kb-a")
	}
	if kbRosterVisible(withIsolated(admin), "kb-a") {
		t.Error("isolated with no set must name nothing")
	}
	ctx := withRoutedSet(withIsolated(admin), []string{"kb-a"})
	if !kbRosterVisible(ctx, "kb-a") || kbRosterVisible(ctx, "kb-b") {
		t.Error("isolated set not honoured")
	}
	if got := readableKBs(ctx, []string{"kb-a", "kb-b"}); !reflect.DeepEqual(got, []string{"kb-a"}) {
		t.Errorf("readableKBs = %v", got)
	}
}

// AC-kb-reach-38: a Moved-To trailer outside the isolated set is redacted like
// one the caller cannot read, and kept when the session is not isolated.
func TestIsolated_HistoryTrailersOutsideTheSetAreRedacted(t *testing.T) {
	t.Parallel()
	c := newChangesLinksKB(t)
	c.write("ops/page", "x\n")
	c.commitMsg("concept_transfer: ops/page to kb-other\n\nMoved-To: kb-other")
	args := json.RawMessage(`{"id":"ops/page"}`)
	if text := rawResult(c.s.callTool(adminCtx, "concept_history", args)); !strings.Contains(text, "kb-other") {
		t.Fatalf("not isolated: the admin loses the trailer: %s", text)
	}
	in := withRoutedSet(withIsolated(adminCtx), []string{"docs", "kb-other"})
	if text := rawResult(c.s.callTool(in, "concept_history", args)); !strings.Contains(text, "kb-other") {
		t.Errorf("a KB inside the set is redacted: %s", text)
	}
	out := withRoutedSet(withIsolated(adminCtx), []string{"docs"})
	for _, tool := range []string{"concept_history", "changes_since"} {
		a := args
		if tool == "changes_since" {
			a = json.RawMessage(`{"since":"7d"}`)
		}
		if text := rawResult(c.s.callTool(out, tool, a)); strings.Contains(text, "kb-other") {
			t.Errorf("%s names a KB outside the isolated set: %s", tool, text)
		}
	}
}
