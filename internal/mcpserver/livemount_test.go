package mcpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/lint"
)

func mountLive(t *testing.T, m *MultiKBServer, name string, k *kb.KB) *Server {
	t.Helper()
	var srv *Server
	if err := m.MountKBLive(name, func(s *Server) {
		srv = s
		RegisterKBTools(s, k, Deps{})
		s.StartAutoRepair(context.Background())
	}); err != nil {
		t.Fatalf("MountKBLive(%s): %v", name, err)
	}
	t.Cleanup(func() { m.UnmountKB(name) })
	return srv
}

const liveInit = `{"jsonrpc":"2.0","id":1,"method":"ping"}`

// AC-kb-registry-7: a KB mounted live is served to who reads it, and named to
// nobody else.
func TestMountKBLiveRoutedToolList(t *testing.T) {
	t.Parallel()
	f := newViewFixture(t, nil, "kb-a", "kb-b")
	skipped := NewSkippedKBs()
	skipped.Set(SkippedKB{Name: "kb-c", Reason: "the clone failed", Retrying: true, LiveRetry: true})
	f.multi.SetSkippedKBs(skipped)
	if rr := f.post(t, tokAdmin, "/mcp/kb-c", liveInit); !strings.Contains(rr.Body.String(), "mounts the KB when it succeeds") {
		t.Errorf("skipped live retry = %q", rr.Body.String())
	}

	mountLive(t, f.multi, "kb-c", setupNamedTestKB(t, "kb-c"))

	if _, ok := skipped.Lookup("kb-c"); ok {
		t.Error("the skipped row of a mounted KB is still there")
	}
	for bearer, want := range map[string]bool{tokAdmin: true, tokTransfer: true, tokRO: false, tokNone: false} {
		if raw, _ := healthAs(t, f.handler, bearer); strings.Contains(raw, "kb-c") != want {
			t.Errorf("%s /health names kb-c = %v, want %v: %s", bearer, !want, want, raw)
		}
		res := f.call(t, bearer, RoutedMountPath, "kb_status", map[string]any{"kb": "kb-c"})
		if res.IsError == want {
			t.Errorf("%s routed kb_status(kb-c) error = %v: %+v", bearer, res.IsError, res.Content)
		}
	}
	if rr := f.post(t, tokTransfer, "/mcp/kb-c", liveInit); rr.Code != http.StatusOK {
		t.Errorf("/mcp/kb-c = %d %q", rr.Code, rr.Body.String())
	}
	if rr := f.post(t, tokRO, "/mcp/kb-c", liveInit); rr.Code != http.StatusNotFound {
		t.Errorf("/mcp/kb-c for a token without a grant = %d", rr.Code)
	}
}

// A server that mounts KBs live does not promise that only a restart does, and
// a reader that started before an unmount stores nothing for the KB.
func TestLiveMountTexts(t *testing.T) {
	t.Parallel()
	f := newViewFixture(t, nil, "kb-a")
	ask := func() string {
		return f.call(t, tokAdmin, RoutedMountPath+"?provisioned=1", "kb_status", map[string]any{"kb": "kb-z"}).Content[0].Text
	}
	if text := ask(); !strings.Contains(text, "server restart") {
		t.Errorf("without live mounts: %q", text)
	}
	f.multi.EnableLiveMounts()
	if text := ask(); strings.Contains(text, "restart") || !strings.Contains(text, "not available") {
		t.Errorf("with live mounts: %q", text)
	}
	f.multi.pushHealth.refresh("kb-gone", f.kbs["kb-a"], time.Now(), func() bool { return false })
	if _, ok := f.multi.pushHealth.entries["kb-gone"]; ok {
		t.Error("push health stored a KB that left the set")
	}
}

// A request past dispatch still searches a KB unmounted under it; a later one
// does not find it.
func TestUnmountKBLiveInFlightSearch(t *testing.T) {
	t.Parallel()
	f := newViewFixture(t, nil, "kb-a", "kb-b")
	byName := map[string]*kb.KB{"kb-a": f.kbs["kb-a"], "kb-b": f.kbs["kb-b"]}
	mounts := kb.NewMounts(byName, []string{"kb-a", "kb-b"}, nil)
	for _, k := range byName {
		k.SetMounts(mounts)
	}
	writeKBFile(t, byName["kb-b"], "manutenzione/zebra.md", noteHead+"quokka\n")
	pinned := func() context.Context {
		return context.WithValue(lineageAdmin(), mountSetKey{}, f.multi.set())
	}
	before := pinned()
	if _, ok := f.multi.UnmountKB("kb-b"); !ok {
		t.Fatal("UnmountKB(kb-b) = false")
	}
	plan := lineagePlan{Searched: []string{"kb-a", "kb-b"}}
	for _, tc := range []struct {
		name string
		ctx  context.Context
		want int
	}{{"in flight", before, 1}, {"after", pinned(), 0}, {"unpinned", lineageAdmin(), 0}} {
		ans, err := searchLineage(tc.ctx, byName["kb-a"], plan, searchQuery{Query: "quokka", Limit: 5})
		if err != nil || len(ans.Kept["kb-b"]) != tc.want {
			t.Errorf("%s: hits = %+v, err %v, want %d", tc.name, ans.Hits, err, tc.want)
		}
	}
}

// AC-kb-registry-10
func TestMountKBLiveAlreadyMounted(t *testing.T) {
	t.Parallel()
	f := newViewFixture(t, nil, "kb-a")
	before := f.multi.set()
	err := f.multi.MountKBLive("kb-a", func(*Server) { t.Error("setup ran") })
	if err == nil || err.Error() != `KB "kb-a" is already mounted` {
		t.Errorf("err = %v", err)
	}
	if f.multi.set() != before {
		t.Error("the set changed")
	}
}

// AC-kb-registry-8
func TestUnmountKBLive(t *testing.T) {
	t.Parallel()
	f := newViewFixture(t, nil, "kb-a")
	k := setupNamedTestKB(t, "kb-b")
	srv := mountLive(t, f.multi, "kb-b", k)
	inFlight := context.WithValue(f.ctx(t, tokAdmin), mountSetKey{}, f.multi.set())

	got, ok := f.multi.UnmountKB("kb-b")
	if !ok || got != k {
		t.Fatalf("UnmountKB = %p, %v", got, ok)
	}
	if _, ok := f.multi.UnmountKB("kb-b"); ok {
		t.Error("a second unmount succeeded")
	}
	select {
	case <-srv.autoRepairDone:
	default:
		t.Error("the auto-repair loop is still running")
	}
	// A request past dispatch keeps its set, also in a follow-up (CallKB).
	if res := f.multi.CallKB(inFlight, "kb-b", "kb_status", nil); res.IsError {
		t.Errorf("follow-up of an in-flight request: %+v", res.Content)
	}
	if res := f.multi.CallKB(f.ctx(t, tokAdmin), "kb-b", "kb_status", nil); !res.IsError {
		t.Error("a new request still reaches kb-b")
	}
	if rr := f.post(t, tokAdmin, "/mcp/kb-b", liveInit); rr.Code != http.StatusNotFound || !strings.Contains(rr.Body.String(), "unknown kb") {
		t.Errorf("/mcp/kb-b = %d %q", rr.Code, rr.Body.String())
	}
	res := f.call(t, tokAdmin, RoutedMountPath, "kb_status", map[string]any{"kb": "kb-b"})
	if !res.IsError || !strings.Contains(res.Content[0].Text, "not available") {
		t.Errorf("routed kb_status(kb-b) = %+v", res.Content)
	}
	if raw, _ := healthAs(t, f.handler, tokAdmin); strings.Contains(raw, "kb-b") {
		t.Errorf("/health still names kb-b: %s", raw)
	}

	// The last KB leaves the routed mount with the denied view, and it returns.
	f.multi.UnmountKB("kb-a")
	if rr := f.post(t, tokAdmin, RoutedMountPath, liveInit); rr.Code == http.StatusNotFound {
		t.Errorf("routed mount with no KB = %d %q", rr.Code, rr.Body.String())
	}
	again, err := kb.Open(k.Root)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	mountLive(t, f.multi, "kb-b", again)
	if res := f.call(t, tokAdmin, RoutedMountPath, "kb_status", map[string]any{"kb": "kb-b"}); res.IsError {
		t.Errorf("kb-b mounted again: %+v", res.Content)
	}
}

// A repair run queued behind a client's write does not make UnmountKB wait for
// that write.
func TestUnmountKBLiveRepairQueuedOnLock(t *testing.T) {
	t.Parallel()
	f := newViewFixture(t, nil, "kb-a")
	k := setupNamedTestKB(t, "kb-b")
	srv := mountLive(t, f.multi, "kb-b", k)
	held, release := make(chan struct{}), make(chan struct{})
	go k.WithGitLock(func() error { close(held); <-release; return nil }) //nolint:errcheck
	<-held
	defer close(release)
	srv.triggerAutoRepair()
	time.Sleep(200 * time.Millisecond) // let the run reach the lock
	done := make(chan struct{})
	go func() { f.multi.UnmountKB("kb-b"); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("UnmountKB waited for the write that holds the KB lock")
	}
}

// A new subscriber of a name mounted again does not join the watcher of the KB
// that left.
func TestStreamWatcherFollowsTheMountedKB(t *testing.T) {
	t.Parallel()
	var h streamHub
	first, again := setupNamedTestKB(t, "kb-b"), setupNamedTestKB(t, "kb-b")
	_, unsubFirst, _ := h.subscribe(context.Background(), "kb-b", first)
	_, unsubAgain, _ := h.subscribe(context.Background(), "kb-b", again)
	if h.watchers["kb-b"].k != again {
		t.Error("the watcher still polls the KB that left")
	}
	unsubFirst()
	if h.watchers["kb-b"] == nil {
		t.Error("an old stream removed the new watcher")
	}
	unsubAgain()
	h.wait()
}

// The follow-ups of one request reach the set it started on, also when the set
// is swapped between two of them.
func TestUnmountKBLiveBetweenFollowUps(t *testing.T) {
	t.Parallel()
	var r moveRig
	r = newMoveRig(t, moveRigOpts{withC: true, callKB: func(next MultiCall) MultiCall {
		return func(ctx context.Context, name, tool string, args json.RawMessage) ToolResult {
			res := next(ctx, name, tool, args)
			if name == "kb-b" && tool == "cross_link_rewrite" {
				r.multi.UnmountKB("kb-c")
			}
			return res
		}
	}})
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"concept_move","arguments":` + moveArgs("") + `}}`
	req := httptest.NewRequest(http.MethodPost, "/mcp/kb-a", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req = req.WithContext(perms(map[string]bool{"kb-a": true, "kb-b": true, "kb-c": true}))
	rr := httptest.NewRecorder()
	r.multi.Handler().ServeHTTP(rr, req)
	var resp Response
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v; %s", err, rr.Body.String())
	}
	if _, ok := r.multi.set().servers["kb-c"]; ok {
		t.Fatal("kb-c was not unmounted between the follow-ups")
	}
	res := decodeToolResult(t, resp)
	ck := crossKB(t, res)
	if res.IsError || ck["failed"] != nil || !strings.Contains(string(ck["rewritten"]), `"kb-c"`) {
		t.Errorf("result = %s", resultText(res))
	}
}

// A store keyed by the KB's root must not outlive an unmount: the same folder
// mounted again is another *kb.KB.
func TestMountKBLiveSameFolderTwice(t *testing.T) {
	t.Parallel()
	f := newViewFixture(t, nil, "kb-a")
	first := setupNamedTestKB(t, "kb-b")
	mountLive(t, f.multi, "kb-b", first)
	old := importStoreFor(first)
	f.multi.UnmountKB("kb-b")
	if _, ok := importStores.Load(first.Root); ok {
		t.Error("the import store outlived the unmount")
	}
	importStoreFor(first) // a late request of the old set
	again, err := kb.Open(first.Root)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	mountLive(t, f.multi, "kb-b", again)
	if st := importStoreFor(again); st == old || st.k != again {
		t.Error("the KB mounted again got the store of the closed one")
	}
}

// AC-kb-registry-9
func TestLiveMountRace(t *testing.T) {
	t.Parallel()
	f := newViewFixture(t, nil, "kb-a")
	root := setupNamedTestKB(t, "kb-c").Root
	stop := make(chan struct{})
	var wg sync.WaitGroup
	loop := func(check func()) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					check()
				}
			}
		}()
	}
	status := func(name string) ToolResult {
		return f.call(t, tokAdmin, RoutedMountPath, "kb_status", map[string]any{"kb": name})
	}
	loop(func() {
		if res := status("kb-a"); res.IsError {
			t.Errorf("kb-a: %+v", res.Content)
		}
	})
	loop(func() {
		if res := status("kb-c"); res.IsError && !strings.Contains(res.Content[0].Text, "not available") {
			t.Errorf("routed kb-c: %+v", res.Content)
		}
	})
	loop(func() {
		if rr := f.post(t, tokAdmin, "/mcp/kb-c", liveInit); rr.Code != http.StatusOK && rr.Code != http.StatusNotFound {
			t.Errorf("/mcp/kb-c = %d %q", rr.Code, rr.Body.String())
		}
		healthAs(t, f.handler, tokAdmin)
		f.multi.refreshPushHealth(context.Background())
	})
	for i := 0; i < 20; i++ {
		// A fresh *kb.KB each time: an unmounted one is closed, not reused.
		k, err := kb.Open(root)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		mountLive(t, f.multi, "kb-c", k)
		f.multi.UnmountKB("kb-c")
	}
	close(stop)
	wg.Wait()
}

// AC-kb-registry-8: the other KBs' Mounts still hold an unmounted KB, and no
// cross-KB feature of a later request reaches it.
func TestUnmountKBLiveCrossLookups(t *testing.T) {
	t.Parallel()
	f := newViewFixture(t, nil, "kb-z")
	a, b := setupNamedTestKB(t, "kb-a"), setupNamedTestKB(t, "kb-b")
	// Before the KBs are served: their first graph view holds the pages.
	writeKBFile(t, a, "manutenzione/zebra.md", noteHead+"target\n")
	writeKBFile(t, b, "manutenzione/quokka.md", noteHead+"[[kb:kb-a/manutenzione/zebra]]\n")
	mounts := kb.NewMounts(map[string]*kb.KB{"kb-a": a, "kb-b": b}, []string{"kb-a", "kb-b"}, nil)
	a.SetMounts(mounts)
	b.SetMounts(mounts)
	mountLive(t, f.multi, "kb-a", a)
	mountLive(t, f.multi, "kb-b", b)
	pinned := func() context.Context {
		return context.WithValue(lineageAdmin(), mountSetKey{}, f.multi.set())
	}
	before := pinned()
	if got := crossDeleteBlockers(before, a, "manutenzione/zebra"); len(got) != 1 {
		t.Fatalf("blockers before the unmount = %v", got)
	}
	if _, ok := f.multi.UnmountKB("kb-b"); !ok {
		t.Fatal("UnmountKB(kb-b) = false")
	}
	for _, tc := range []struct {
		name string
		ctx  context.Context
		want bool
	}{{"in flight", before, true}, {"after", pinned(), false}} {
		if got := len(crossDeleteBlockers(tc.ctx, a, "manutenzione/zebra")) == 1; got != tc.want {
			t.Errorf("%s: delete blocked = %v", tc.name, got)
		}
		if got := crossWritable(tc.ctx, a, "kb-b"); got != tc.want {
			t.Errorf("%s: crossWritable = %v", tc.name, got)
		}
		if got := slices.Contains(mountsSeenBy(tc.ctx, a).Names(), "kb-b"); got != tc.want {
			t.Errorf("%s: kb-b in the mounts = %v", tc.name, got)
		}
	}
}

// What the shared lint says of an unmounted KB is told to nobody, a partial
// reader of it included; a relation finding reads as for a KB never mounted.
func TestUnmountKBLiveFindings(t *testing.T) {
	t.Parallel()
	f := newViewFixture(t, nil, "kb-z")
	a, b := setupNamedTestKB(t, "kb-a"), setupNamedTestKB(t, "kb-b")
	mounts := kb.NewMounts(map[string]*kb.KB{"kb-a": a, "kb-b": b}, []string{"kb-a", "kb-b"}, nil)
	a.SetMounts(mounts)
	b.SetMounts(mounts)
	mountLive(t, f.multi, "kb-a", a)
	mountLive(t, f.multi, "kb-b", b)
	if _, ok := f.multi.UnmountKB("kb-b"); !ok {
		t.Fatal("UnmountKB(kb-b) = false")
	}
	partial := context.WithValue(principal(auth.Permission{KB: "kb-a"}, auth.Permission{KB: "kb-b", Maps: []string{"manutenzione"}}),
		mountSetKey{}, f.multi.set())
	admin := context.WithValue(lineageAdmin(), mountSetKey{}, f.multi.set())
	for who, ctx := range map[string]context.Context{"partial": partial, "admin": admin} {
		link := lint.Finding{Check: "broken_cross_kb_link", OtherKBs: []string{"kb-b"}}
		if crossFindingVisible(ctx, a, link) {
			t.Errorf("%s: told of a page of the unmounted KB", who)
		}
		orphan := lint.Finding{Check: "orphan", ClearedBy: []string{"kb-b"}}
		if !crossFindingVisible(ctx, a, orphan) {
			t.Errorf("%s: the unmounted KB still clears an orphan", who)
		}
		rel := lint.Finding{Check: "kb_relation_unresolved", OtherKBs: []string{"kb-b"}}
		if !crossFindingVisible(ctx, a, rel) {
			t.Errorf("%s: relation finding hidden", who)
		}
	}
}

// The server takes an unmounted KB out of the other KBs' Mounts while requests
// are still running: what the shared lint said of its pages stays filtered by
// the caller's rights on them.
func TestUnmountKBLiveFindingsAfterRewire(t *testing.T) {
	t.Parallel()
	f := newViewFixture(t, nil, "kb-z")
	a, b := setupNamedTestKB(t, "kb-a"), setupNamedTestKB(t, "kb-b")
	aliases := map[string]string{"old-b": "kb-b"}
	mounts := kb.NewMounts(map[string]*kb.KB{"kb-a": a, "kb-b": b}, []string{"kb-a", "kb-b"}, aliases)
	a.SetMounts(mounts)
	b.SetMounts(mounts)
	mountLive(t, f.multi, "kb-a", a)
	mountLive(t, f.multi, "kb-b", b)
	partial := principal(auth.Permission{KB: "kb-a"}, auth.Permission{KB: "kb-b", Maps: []string{"manutenzione"}})
	before := context.WithValue(partial, mountSetKey{}, f.multi.set())
	if _, ok := f.multi.UnmountKB("kb-b"); !ok {
		t.Fatal("UnmountKB(kb-b) = false")
	}
	a.SetMounts(kb.NewMountsRetiring(map[string]*kb.KB{"kb-a": a}, []string{"kb-a"}, aliases, map[string]*kb.KB{"kb-b": b}))
	after := context.WithValue(partial, mountSetKey{}, f.multi.set())
	for who, ctx := range map[string]context.Context{"in flight": before, "after": after} {
		for _, name := range []string{"kb-b", "old-b"} {
			if crossFindingVisible(ctx, a, lint.Finding{Check: "broken_cross_kb_link", OtherKBs: []string{name}}) {
				t.Errorf("%s: told of a page of %s", who, name)
			}
		}
	}
}

// An unmounted KB whose folder is removed does not make the inbound links of
// the KBs still mounted unknown.
func TestUnmountKBLiveRemovedFolder(t *testing.T) {
	t.Parallel()
	f := newViewFixture(t, nil, "kb-z")
	a, b, c := setupNamedTestKB(t, "kb-a"), setupNamedTestKB(t, "kb-b"), setupNamedTestKB(t, "kb-c")
	writeKBFile(t, a, "manutenzione/zebra.md", noteHead+"target\n")
	writeKBFile(t, c, "manutenzione/quokka.md", noteHead+"[[kb:kb-a/manutenzione/zebra]]\n")
	mounts := kb.NewMounts(map[string]*kb.KB{"kb-a": a, "kb-b": b, "kb-c": c}, []string{"kb-a", "kb-b", "kb-c"}, nil)
	for name, k := range map[string]*kb.KB{"kb-a": a, "kb-b": b, "kb-c": c} {
		k.SetMounts(mounts)
		mountLive(t, f.multi, name, k)
	}
	if _, ok := f.multi.UnmountKB("kb-b"); !ok {
		t.Fatal("UnmountKB(kb-b) = false")
	}
	if err := os.RemoveAll(b.Root); err != nil {
		t.Fatal(err)
	}
	// A write lock marks the cached graph view stale.
	_ = b.WithGitLock(func() error { return nil })
	in, err := a.CrossIncomingAll()
	if err != nil || len(in) != 1 || in[0].KB != "kb-c" {
		t.Fatalf("CrossIncomingAll = %v, %v", in, err)
	}
	for range 2 { // built, then memoized
		if d := a.CrossInboundDigest(); d == "" || strings.HasPrefix(d, "unknown:") {
			t.Fatalf("CrossInboundDigest = %q", d)
		}
	}
}

// An unmounted dependency whose folder is removed does not make the relations
// of a KB that declares it unreadable: callers with different rights on it
// still get different cache keys.
func TestUnmountKBLiveRemovedDependency(t *testing.T) {
	t.Parallel()
	// With its origin still memoized, the walk fails one read later.
	for name, originRead := range map[string]bool{"origin unread": false, "origin memoized": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testRemovedDependency(t, originRead)
		})
	}
}

func testRemovedDependency(t *testing.T, originRead bool) {
	f := newViewFixture(t, nil, "kb-z")
	rel := newRelFixture(t, []string{"kb-a", "kb-b"}, map[string][][2]string{"kb-a": {{"kb-b", "kb-b"}}})
	a, b := rel.byName["kb-a"], rel.byName["kb-b"]
	mountLive(t, f.multi, "kb-a", a)
	mountLive(t, f.multi, "kb-b", b)
	if _, ok := f.multi.UnmountKB("kb-b"); !ok {
		t.Fatal("UnmountKB(kb-b) = false")
	}
	if originRead {
		if _, ok := b.NormalizedOrigin(); !ok {
			t.Fatal("kb-b has no origin")
		}
	}
	if err := os.RemoveAll(b.Root); err != nil {
		t.Fatal(err)
	}
	names, err := relationNames(a)
	if err != nil || !slices.Contains(names, "kb-b") {
		t.Fatalf("relationNames = %v, %v", names, err)
	}
	if st := relationStamp(a); st == relationStampUnavailable {
		t.Errorf("relationStamp = %q", st)
	}
	key := func(perms ...auth.Permission) string {
		return crossFingerprint(context.WithValue(principal(perms...), mountSetKey{}, f.multi.set()), a)
	}
	if one, two := key(auth.Permission{KB: "kb-a"}), key(auth.Permission{KB: "kb-a"}, auth.Permission{KB: "kb-b"}); one == two {
		t.Errorf("callers with different rights share the key %q", one)
	}
}

// heldContext blocks the first read of a value until release is closed.
type heldContext struct {
	context.Context
	once             sync.Once
	entered, release chan struct{}
}

func (c *heldContext) Value(key any) any {
	c.once.Do(func() { close(c.entered); <-c.release })
	return c.Context.Value(key)
}

// The Atlas search calls its own closure, not the registered tool: an unmount
// waits for it all the same, since it reads the same index.
func TestWaitCallsCountsTheUISearch(t *testing.T) {
	t.Parallel()
	s := New("test")
	RegisterKBTools(s, setupNamedTestKB(t, "kb-a"), Deps{})
	ctx := &heldContext{Context: authLocalContext(), entered: make(chan struct{}), release: make(chan struct{})}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = s.uiSearch(ctx, json.RawMessage(`{"query":"needle"}`))
	}()
	<-ctx.entered
	if s.WaitCalls(50 * time.Millisecond) {
		t.Error("WaitCalls did not see the search in flight")
	}
	close(ctx.release)
	<-done
}

// The background sync of a read holds its KB: WaitCalls waits for it, within
// its bound.
func TestWaitCallsCountsTheReadRefresh(t *testing.T) {
	t.Parallel()
	for _, ends := range []bool{false, true} {
		k := setupNamedTestKB(t, "kb-a")
		s := New("test")
		RegisterKBTools(s, k, Deps{})
		locked, release, held := make(chan struct{}), make(chan struct{}), make(chan struct{})
		go func() {
			defer close(held)
			_ = k.WithGitLock(func() error { close(locked); <-release; return nil })
		}()
		<-locked
		startReadRefresh(k, "test") // blocked on the lock
		r := readRefreshFor(k)
		if ends {
			close(release)
			if !s.WaitCalls(10 * time.Second) {
				t.Error("WaitCalls did not return after the refresh ended")
			}
		} else if s.WaitCalls(50 * time.Millisecond) {
			t.Error("WaitCalls did not see the refresh in flight")
		}
		if !ends {
			close(release)
		}
		r.wg.Wait()
		<-held
	}
}

func TestStartReadRefreshOnSealedKB(t *testing.T) {
	t.Parallel()
	k := setupNamedTestKB(t, "kb-a")
	k.Seal(true)
	startReadRefresh(k, "test")
	if _, ok := readRefreshes.Load(k); ok {
		t.Error("a sealed KB has a read refresh")
	}
}

// A KB of the lineage that could not be searched is not told as searched, in
// the answer or in the audit record.
func TestSearchLineageLeavesOutSealedKB(t *testing.T) {
	t.Parallel()
	lsBackends(t, func(t *testing.T, mk func(*testing.T) Deps) {
		f := newLSRig(t, mk, lsChain, lsWith(map[string][]lsPage{"kb-b": {{"ops/b-one", "quokka wombat beta"}}}))
		f.byName["kb-b"].Seal(true)
		tr := lsSearch(t, f, lineageAdmin(), `{"query":"quokka","lineage":true}`)
		res := lsDecode(t, lsText(t, tr))
		if slices.Contains(res.Lineage.Searched, "kb-b") || !slices.Contains(res.Lineage.Searched, "kb-a") || res.Count == 0 {
			t.Errorf("searched = %v, hits = %+v", res.Lineage.Searched, res.Results)
		}
		if got := tr.AuditResources["lineage"]; strings.Contains(got, "kb-b") || !strings.Contains(got, "kb-a") {
			t.Errorf("audit resources = %v", tr.AuditResources)
		}
	})
}

// An empty lineage answer that left a KB out is no gap: no miss is recorded.
func TestSearchLineageSkippedRecordsNoMiss(t *testing.T) {
	t.Parallel()
	lsBackends(t, func(t *testing.T, mk func(*testing.T) Deps) {
		for _, sealed := range []bool{false, true} {
			f := newLSRig(t, mk, lsChain, lsWith(nil))
			if sealed {
				f.byName["kb-b"].Seal(true)
			}
			res := lsDecode(t, lsText(t, lsSearch(t, f, lineageAdmin(), `{"query":"nothing-matches-xyzzy","lineage":true}`)))
			_, err := os.Stat(searchStateFor(f.byName["kb-c"]).misses.path)
			if res.Count != 0 || (err == nil) == sealed {
				t.Errorf("sealed %v: count = %d, miss recorded = %v", sealed, res.Count, err == nil)
			}
		}
	})
}

// A search in flight past the unmount of a KB of its lineage starts no sync on it.
func TestStampLineageSurfacedStartsNoRefreshOnUnmounted(t *testing.T) {
	t.Parallel()
	k, other := setupNamedTestKB(t, "kb-a"), setupNamedTestKB(t, "kb-b")
	RegisterKBTools(New("test"), other, Deps{})
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=user", "-c", "user.email=user@example.com", "commit", "-q", "--allow-empty", "-m", "init"}, {"remote", "add", "origin", "https://127.0.0.1:1/kb-b.git"}} {
		if args[0] == "init" && gitx.IsRepo(other.Root) {
			continue
		}
		if out, err := exec.Command("git", append([]string{"-C", other.Root}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	if !other.SyncInDue() {
		t.Fatal("no sync is due: the test proves nothing")
	}
	k.SetMounts(kb.NewMounts(map[string]*kb.KB{"kb-a": k, "kb-b": other}, []string{"kb-a", "kb-b"}, nil))
	searchStateFor(other).retiredAt.Store(1)
	lin := &lineageAnswer{Lineage: lineageBlock{Searched: []string{"kb-a", "kb-b"}}}
	stampLineageSurfaced(context.Background(), k, &readAccessLog{}, lin)
	if _, ok := readRefreshes.Load(other); ok {
		t.Error("an unmounted KB has a read refresh")
	}
}
