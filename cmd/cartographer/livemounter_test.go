package main

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/kbtest"
	"github.com/BeppeTemp/cartographer/internal/mcpserver"
	"github.com/BeppeTemp/cartographer/internal/sqlindex"
)

type liveFixture struct {
	lm        *liveMounter
	published atomic.Pointer[[]*kb.KB]
}

func newLiveFixture(t *testing.T) *liveFixture {
	t.Helper()
	if !hasGit() {
		t.Skip("git not in PATH")
	}
	captureLog(t)
	ctx, cancel := context.WithCancel(context.Background())
	f := &liveFixture{}
	multi := mcpserver.NewMultiKBServer("test")
	f.lm = newLiveMounter(ctx, &f.published, liveDeps{cfg: config.Default(), multi: multi, store: auth.NewTokenStore(nil)})
	t.Cleanup(func() {
		for _, name := range slices.Clone(f.lm.order) {
			f.lm.Unmount(name)
		}
		cancel()
		multi.WaitBackground(10 * time.Second)
	})
	return f
}

// startMount mounts the KB at root the way bootstrapKBs and serveHTTP do.
func (f *liveFixture) startMount(t *testing.T, name, root string, named bool) *kb.KB {
	t.Helper()
	k, err := openMountedKB(root)
	if err != nil {
		t.Fatal(err)
	}
	indexes := map[string]*sqlindex.Index{filepath.Clean(k.Root): openMountIndex(k)}
	f.lm.start([]*kb.KB{k}, []string{name}, make([]ed25519.PrivateKey, 1), indexes, named)
	f.lm.publish()
	return k
}

func (f *liveFixture) call(t *testing.T, kbName, tool string, args map[string]any) mcpserver.ToolResult {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	ctx := auth.ContextWithPrincipal(context.Background(), auth.LocalAdminPrincipal())
	return f.lm.multi.CallKB(ctx, kbName, tool, raw)
}

func (f *liveFixture) flushed(k *kb.KB) bool { return slices.Contains(*f.published.Load(), k) }

// AC-kb-registry-12
func TestLiveMounterMountsAndWires(t *testing.T) {
	f := newLiveFixture(t)
	a := f.startMount(t, "kb-a", kbtest.New(t).Root, false)
	if err := f.lm.Mount(kbMount{Name: "kb-b", Path: kbtest.New(t).Root}); err != nil {
		t.Fatal(err)
	}
	b, ok := a.Mounts().Lookup("kb-b")
	if !ok || !f.flushed(b) || !f.flushed(a) {
		t.Fatalf("kb-b: found=%v published=%v", ok, *f.published.Load())
	}
	if b.SiblingRoots["kb-a"] != a.Root {
		t.Errorf("SiblingRoots of the new KB = %v", b.SiblingRoots)
	}
	if err := f.lm.Mount(kbMount{Name: "kb-b", Path: kbtest.New(t).Root}); err == nil {
		t.Error("a mounted name was mounted twice")
	}
	if err := f.lm.Mount(kbMount{Name: "kb-c", Path: a.Root}); err == nil {
		t.Error("a served directory was mounted twice")
	}

	write := f.call(t, "kb-a", "concept_write", map[string]any{"id": "notes/one", "frontmatter": map[string]any{"type": "note", "title": "One"}, "body": "Body.\n"})
	if write.IsError {
		t.Fatalf("concept_write: %+v", write.Content)
	}
	move := map[string]any{"target_kb": "kb-b", "moves": []map[string]string{{"source_id": "notes/one", "target_id": "notes/one"}}}
	if res := f.call(t, "kb-a", "concept_transfer", move); res.IsError {
		t.Fatalf("concept_transfer: %+v", res.Content)
	}

	f.lm.Unmount("kb-b")
	// What stays is a stand-in: the KB itself, with its caches, is let go.
	if got, ok := a.Mounts().Retired("kb-b"); !ok || got == b || got.Root != b.Root || got.AuthName != "kb-b" {
		t.Errorf("after the unmount: retired = %+v, %v", got, ok)
	}
	if _, ok := a.Mounts().Lookup("kb-b"); ok || f.flushed(b) {
		t.Errorf("after the unmount: found=%v published=%v", ok, f.flushed(b))
	}
	back := map[string]any{"target_kb": "kb-b", "moves": []map[string]string{{"source_id": "notes/one", "target_id": "notes/two"}}}
	if res := f.call(t, "kb-a", "concept_transfer", back); !res.IsError {
		t.Errorf("concept_transfer reached an unmounted KB: %+v", res.Content)
	}
}

// AC-kb-registry-12: the pending push goes out before the KB is let go, after
// the calls in flight, which still have the search index.
func TestLiveMounterUnmountFlushesPush(t *testing.T) {
	f := newLiveFixture(t)
	f.startMount(t, "kb-a", kbtest.New(t).Root, false)
	tmp := t.TempDir()
	remote := bareRemoteWithKB(t, tmp)
	clone := filepath.Join(tmp, "kb-b")
	mustRunGit(t, "", "clone", remote, clone)
	if err := f.lm.Mount(kbMount{Name: "kb-b", Path: clone}); err != nil {
		t.Fatal(err)
	}
	e := f.lm.byName["kb-b"]
	e.kb.SyncOutDebounce = time.Hour
	e.kb.SetDefaultIdentity("user", "user@example.com")
	write := f.call(t, "kb-b", "concept_write", map[string]any{"id": "notes/pushed", "frontmatter": map[string]any{"type": "note", "title": "Pushed"}, "body": "needle\n"})
	if write.IsError {
		t.Fatalf("concept_write: %+v", write.Content)
	}
	onRemote := func() bool {
		out, err := exec.Command("git", "-C", filepath.Join(tmp, "wiki-kb.git"), "ls-tree", "-r", "--name-only", "HEAD").Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.Contains(string(out), "notes/pushed.md")
	}
	if onRemote() {
		t.Fatal("the push is not pending: the test proves nothing")
	}

	// Hold a search open across the unmount.
	search := e.server.Tools()["search"]
	handler := search.Handler
	entered, release := make(chan struct{}), make(chan struct{})
	search.Handler = func(ctx context.Context, args json.RawMessage) (mcpserver.ToolResult, error) {
		close(entered)
		<-release
		return handler(ctx, args)
	}
	e.server.RegisterTool(search)
	found := make(chan mcpserver.ToolResult, 1)
	go func() { found <- f.call(t, "kb-b", "search", map[string]any{"query": "needle"}) }()
	<-entered
	unmounted := make(chan struct{})
	go func() { f.lm.Unmount("kb-b"); close(unmounted) }()
	select {
	case <-unmounted:
		t.Fatal("Unmount did not wait for the call in flight")
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	<-unmounted
	if res := <-found; res.IsError || !strings.Contains(res.Content[0].Text, "notes/pushed") {
		t.Errorf("search held open: %+v", res.Content)
	}
	if !onRemote() {
		t.Error("the pending push was not flushed")
	}
}

// A call served by another KB uses the target: its unmount waits for it too.
func TestLiveMounterUnmountWaitsForCrossKBUse(t *testing.T) {
	f := newLiveFixture(t)
	f.startMount(t, "kb-a", kbtest.New(t).Root, false)
	if err := f.lm.Mount(kbMount{Name: "kb-b", Path: kbtest.New(t).Root}); err != nil {
		t.Fatal(err)
	}
	write := f.call(t, "kb-a", "concept_write", map[string]any{"id": "notes/one", "frontmatter": map[string]any{"type": "note", "title": "One"}, "body": "Body.\n"})
	if write.IsError {
		t.Fatalf("concept_write: %+v", write.Content)
	}
	link := f.call(t, "kb-a", "concept_write", map[string]any{"id": "notes/two", "frontmatter": map[string]any{"type": "note", "title": "Two"}, "body": "See [one](one.md).\n"})
	if link.IsError {
		t.Fatalf("concept_write: %+v", link.Content)
	}
	a, _ := f.lm.kbByName("kb-a")
	b := f.lm.byName["kb-b"].kb

	// Hold the transfer on the target's lock, past its lookup of the target.
	locked, release := make(chan struct{}), make(chan struct{})
	go func() {
		_ = b.WithGitLock(func() error { close(locked); <-release; return nil })
	}()
	<-locked
	moved := make(chan mcpserver.ToolResult, 1)
	go func() {
		moved <- f.call(t, "kb-a", "concept_transfer", map[string]any{"target_kb": "kb-b", "moves": []map[string]string{{"source_id": "notes/one", "target_id": "notes/one"}}})
	}()
	for deadline := time.Now().Add(5 * time.Second); !b.InUse(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			close(release)
			t.Fatal("the transfer does not hold its target")
		}
	}
	unmounted := make(chan struct{})
	go func() { f.lm.Unmount("kb-b"); close(unmounted) }()
	select {
	case <-unmounted:
		t.Error("Unmount did not wait for the transfer into the KB")
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	<-unmounted
	if res := <-moved; res.IsError {
		t.Errorf("concept_transfer: %+v", res.Content)
	}
	// The source's link follows the page: the unmount did not take the target
	// out of the running transfer's sight.
	if got, err := a.ReadConcept("notes/two"); err != nil || !strings.Contains(got.Body, "kb-b") {
		t.Errorf("the link to the moved page was not retargeted: %+v, %v", got, err)
	}
	if _, ok := b.Use(); ok {
		t.Error("an unmounted KB can still be taken into use")
	}
}

// The other KBs learn of a live KB from within its setup, never before it: a
// mount that stops short of the setup publishes nothing.
func TestLiveMounterPublishesAfterSetup(t *testing.T) {
	f := newLiveFixture(t)
	a := f.startMount(t, "kb-a", kbtest.New(t).Root, false)
	f.lm.multi.MountKB("kb-b", func(*mcpserver.Server) {})
	before := a.Mounts()
	if err := f.lm.Mount(kbMount{Name: "kb-b", Path: kbtest.New(t).Root}); err == nil {
		t.Fatal("a name the server already serves was mounted")
	}
	if a.Mounts() != before {
		t.Error("the other KBs were rewired for a KB that was never set up")
	}
}

// AC-kb-registry-13
func TestLiveMounterSameSetupBothWays(t *testing.T) {
	root := kbtest.New(t).Root
	tools := func(live bool) []string {
		f := newLiveFixture(t)
		if live {
			if err := f.lm.Mount(kbMount{Name: "kb-a", Path: root}); err != nil {
				t.Fatal(err)
			}
		} else {
			f.startMount(t, "kb-a", root, true)
		}
		var out []string
		for name, tool := range f.lm.byName["kb-a"].server.Tools() {
			out = append(out, name+" "+tool.Description+" "+string(tool.InputSchema))
		}
		sort.Strings(out)
		return out
	}
	started, live := tools(false), tools(true)
	if len(started) == 0 || !slices.Equal(started, live) {
		for i := range started {
			if i >= len(live) || started[i] != live[i] {
				j := 0
				for j < len(started[i]) && j < len(live[i]) && started[i][j] == live[i][j] {
					j++
				}
				t.Fatalf("tools differ at %d: started %q, live %q", j, started[i][max(j-40, 0):], live[i][max(j-40, 0):])
			}
		}
		t.Errorf("tools differ: started %d, live %d", len(started), len(live))
	}
}
