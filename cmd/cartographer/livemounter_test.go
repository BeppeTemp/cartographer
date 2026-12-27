package main

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/gitx/gitxtest"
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
	endPushWorker(t, k)
	indexes := map[string]*sqlindex.Index{filepath.Clean(k.Root): openMountIndex(k)}
	f.lm.start([]*kb.KB{k}, []string{name}, make([]ed25519.PrivateKey, 1), indexes, named)
	f.lm.publish()
	return k
}

// mount is lm.Mount for a mount that must succeed: the KB's push worker ends
// with the test.
func (f *liveFixture) mount(t *testing.T, name, path string) error {
	t.Helper()
	if err := f.lm.Mount(kbMount{Name: name, Path: path}); err != nil {
		return err
	}
	endPushWorker(t, f.lm.byName[name].kb)
	return nil
}

// endPushWorker ends k's push worker and its maintenance when the test is over,
// so no git of the KB still works in a folder being removed. Call it after that
// folder exists: cleanups run last registered first (the fixture's own unmount
// runs too late, after the removal).
func endPushWorker(t *testing.T, k *kb.KB) {
	t.Helper()
	t.Cleanup(func() {
		k.StopMaintenance()
		k.StopPushWorker()
		for deadline := time.Now().Add(gitxtest.Deadline(10 * time.Second)); k.PushWorkerRunning(); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Errorf("the push worker of %s did not end", k.Root)
				return
			}
		}
	})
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
	if err := f.mount(t, "kb-b", kbtest.New(t).Root); err != nil {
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
	if err := f.mount(t, "kb-b", clone); err != nil {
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
	logged := captureLog(t)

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
	if strings.Contains(logged.String(), "not on its remote") {
		t.Errorf("warning with everything pushed: %s", logged)
	}
}

// A call served by another KB uses the target: its unmount waits for it too.
func TestLiveMounterUnmountWaitsForCrossKBUse(t *testing.T) {
	f := newLiveFixture(t)
	f.startMount(t, "kb-a", kbtest.New(t).Root, false)
	if err := f.mount(t, "kb-b", kbtest.New(t).Root); err != nil {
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
			if err := f.mount(t, "kb-a", root); err != nil {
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

// A sync_pull of a descendant that began before the unmount of its ancestor,
// and runs while it drains, gets the ancestor's artifacts signed.
func TestLiveMounterSignsWhileDraining(t *testing.T) {
	f := newLiveFixture(t)
	const host = "kb.invalid/org/" // never resolves
	write := func(root, rel, content string) {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mount := func(name, settings string, files map[string]string) *kb.KB {
		root := kbtest.New(t).Root
		write(root, kb.SettingsFile, settings)
		for rel, content := range files {
			write(root, rel, content)
		}
		mustRunGit(t, root, "add", "-A")
		mustRunGit(t, root, "-c", "user.name=user", "-c", "user.email=user@example.com", "commit", "-q", "-m", "setup")
		mustRunGit(t, root, "remote", "add", "origin", "https://"+host+name+".git")
		mustRunGit(t, root, "update-ref", "refs/remotes/origin/main", "HEAD")
		mustRunGit(t, root, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
		return f.startMount(t, name, root, false)
	}
	a := mount("kb-a", "descent: projected\n", map[string]string{"skills/shared/SKILL.md": "---\nname: shared\ndescription: Handed down.\ninherit: true\n---\nBody.\n"})
	_, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	f.lm.byName["kb-a"].signer = key
	b := mount("kb-b", "depends_on:\n  - {name: kb-a, remote: "+host+"kb-a}\n", nil)
	a.WarmRelations()
	b.WarmRelations()

	server := f.lm.byName["kb-b"].server
	pull := server.Tools()["sync_pull"]
	handler := pull.Handler
	entered, release := make(chan struct{}), make(chan struct{})
	pull.Handler = func(ctx context.Context, args json.RawMessage) (mcpserver.ToolResult, error) {
		close(entered)
		<-release
		return handler(ctx, args)
	}
	server.RegisterTool(pull)
	pulled := make(chan string, 1)
	// Over HTTP: dispatch is what pins the request's mount set.
	go func() {
		req := httptest.NewRequest(http.MethodPost, "/mcp/kb-b", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"sync_pull","arguments":{}}}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		rr := httptest.NewRecorder()
		f.lm.multi.Handler().ServeHTTP(rr, req.WithContext(auth.ContextWithPrincipal(req.Context(), auth.Principal{ID: "u", Policy: auth.Policy{Permissions: []auth.Permission{{KB: "kb-b"}}}})))
		pulled <- rr.Body.String()
	}()
	<-entered

	done, ok := a.Use() // holds the drain open
	if !ok {
		t.Fatal("kb-a is sealed")
	}
	unmounted := make(chan struct{})
	go func() { f.lm.Unmount("kb-a"); close(unmounted) }()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		if _, ok := f.lm.kbByName("kb-a"); !ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the unmount did not start")
		}
	}
	close(release)
	res := <-pulled
	done()
	<-unmounted
	// The pull's text is JSON inside the JSON-RPC answer.
	if !strings.Contains(res, `\"source\":\"kb:kb-a\"`) || !strings.Contains(res, `\"signature\":{`) {
		t.Errorf("sync_pull during the drain: %s", res)
	}
	if f.lm.signerFor("kb-a") != nil {
		t.Error("signerFor still answers for an unmounted KB")
	}
}

// An unmount that gave up on a background sync still lets the KB go once the
// sync ends.
func TestLiveMounterReleasesAfterSlowSync(t *testing.T) {
	f := newLiveFixture(t)
	a := f.startMount(t, "kb-a", kbtest.New(t).Root, false)
	if err := f.mount(t, "kb-b", kbtest.New(t).Root); err != nil {
		t.Fatal(err)
	}
	b := f.lm.byName["kb-b"].kb
	bound := unmountCallTimeout
	unmountCallTimeout = 50 * time.Millisecond
	t.Cleanup(func() { unmountCallTimeout = bound })

	// What a read sync holds: the KB in use and its git lock.
	done, ok := b.Use()
	if !ok {
		t.Fatal("kb-b is sealed")
	}
	locked, release := make(chan struct{}), make(chan struct{})
	go func() {
		defer done()
		_ = b.WithGitLock(func() error { close(locked); <-release; return nil })
	}()
	<-locked
	f.lm.Unmount("kb-b")
	if got, ok := a.Mounts().Retired("kb-b"); !ok || got != b {
		t.Errorf("while the sync runs: retired = %+v, %v", got, ok)
	}
	close(release)
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		if got, ok := a.Mounts().Retired("kb-b"); ok && got != b {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the KB was not let go after the sync ended")
		}
	}
}

// The old KB of an unmount that timed out loses its push worker also when the
// name was mounted again before its last call ended.
func TestLiveMounterStopsOldWorkerAfterRemount(t *testing.T) {
	f := newLiveFixture(t)
	f.startMount(t, "kb-a", kbtest.New(t).Root, false)
	root := kbtest.New(t).Root
	if err := f.mount(t, "kb-b", root); err != nil {
		t.Fatal(err)
	}
	e := f.lm.byName["kb-b"]
	old := e.kb
	bound := unmountCallTimeout
	unmountCallTimeout = 50 * time.Millisecond
	t.Cleanup(func() { unmountCallTimeout = bound })

	search := e.server.Tools()["search"]
	entered, release, answered := make(chan struct{}), make(chan struct{}), make(chan struct{})
	search.Handler = func(context.Context, json.RawMessage) (mcpserver.ToolResult, error) {
		close(entered)
		<-release
		return mcpserver.ToolResult{}, nil
	}
	e.server.RegisterTool(search)
	go func() { f.call(t, "kb-b", "search", map[string]any{"query": "needle"}); close(answered) }()
	<-entered
	old.SchedulePush()
	f.lm.Unmount("kb-b")
	if err := f.mount(t, "kb-b", root); err != nil {
		close(release)
		t.Fatal(err)
	}
	fresh := f.lm.byName["kb-b"].kb
	fresh.SchedulePush()
	if !old.PushWorkerRunning() {
		t.Error("the old KB has no worker while its call runs: the test proves nothing")
	}
	close(release)
	<-answered
	for deadline := time.Now().Add(5 * time.Second); old.PushWorkerRunning(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the old push worker did not end")
		}
	}
	f.lm.op.Lock() // the goroutine of the unmount may still hold it
	defer f.lm.op.Unlock()
	if got, ok := f.lm.kbByName("kb-b"); !ok || got != fresh || !fresh.PushWorkerRunning() {
		t.Error("the KB mounted again was touched")
	}
	if _, ok := f.lm.retired["kb-b"]; ok {
		t.Error("the KB mounted again is listed as retired")
	}
}

// A final push the remote refuses is said, with the commits left in the clone.
func TestLiveMounterUnmountSaysWhatWasNotPushed(t *testing.T) {
	t.Run("branch on the remote", func(t *testing.T) { testUnmountSaysWhatWasNotPushed(t, false) })
	// No tracking ref to compare with: every commit is only in the clone.
	t.Run("empty remote", func(t *testing.T) { testUnmountSaysWhatWasNotPushed(t, true) })
}

func testUnmountSaysWhatWasNotPushed(t *testing.T, emptyRemote bool) {
	f := newLiveFixture(t)
	f.startMount(t, "kb-a", kbtest.New(t).Root, false)
	tmp := t.TempDir()
	bare, clone := filepath.Join(tmp, "wiki-kb.git"), filepath.Join(tmp, "kb-b")
	if emptyRemote {
		clone = kbtest.New(t).Root
		mustRunGit(t, "", "init", "--bare", bare)
		mustRunGit(t, clone, "remote", "add", "origin", bare)
	} else {
		mustRunGit(t, "", "clone", bareRemoteWithKB(t, tmp), clone)
	}
	if err := f.mount(t, "kb-b", clone); err != nil {
		t.Fatal(err)
	}
	k := f.lm.byName["kb-b"].kb
	k.SyncOutDebounce = time.Hour
	k.SetDefaultIdentity("user", "user@example.com")
	hook := filepath.Join(bare, "hooks", "pre-receive")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	write := f.call(t, "kb-b", "concept_write", map[string]any{"id": "notes/kept", "frontmatter": map[string]any{"type": "note", "title": "Kept"}, "body": "Body.\n"})
	if write.IsError {
		t.Fatalf("concept_write: %+v", write.Content)
	}
	logged := captureLog(t)
	stderr, err := os.Create(filepath.Join(tmp, "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	defer stderr.Close()
	saved := os.Stderr
	os.Stderr = stderr
	f.lm.Unmount("kb-b")
	os.Stderr = saved

	unsent := "1"
	if emptyRemote {
		n, err := gitx.LocalOnlyCount(clone, "origin") // the empty remote has no ref: all of HEAD
		if err != nil {
			t.Fatal(err)
		}
		unsent = strconv.Itoa(n)
	}
	want := `warning: KB "kb-b": unmounted with ` + unsent + ` commits not on its remote: they stay in ` + k.Root
	if !strings.Contains(logged.String(), want) {
		t.Errorf("log = %s", logged)
	}
	out, err := os.ReadFile(stderr.Name())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `KB "kb-b": async git push failed`) {
		t.Errorf("stderr = %s", out)
	}
}
