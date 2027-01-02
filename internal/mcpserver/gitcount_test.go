package mcpserver

import (
	"context"
	"encoding/json"
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/kbtest"
)

// These tests count git processes (gitx.RunCount, one per test process) or take
// the process's places for read syncs: none is parallel.

// countedRemote gives k a bare remote behind its origin address, and syncs it,
// so that it is within its window.
func countedRemote(t *testing.T, k *kb.KB, address string) {
	t.Helper()
	bare := filepath.ToSlash(t.TempDir())
	relGit(t, k, "clone", "-q", "--bare", k.Root, bare)
	if _, ok, _ := gitx.RemoteURLIfConfigured(k.Root, "origin"); !ok {
		relGit(t, k, "remote", "add", "origin", address)
	}
	relGit(t, k, "config", "url."+bare+".insteadOf", address)
	k.SyncInWindow = time.Hour
	syncInForTest(t, k)
}

func settle(kbs ...*kb.KB) {
	for _, k := range kbs {
		waitReadRefresh(k)
		_ = k.FlushPush(time.Minute)
		k.WaitRelationsRefresh()
	}
}

// AC-git-answers-remembered-8
func TestRepeatedCallsStartNoGit(t *testing.T) {
	names := []string{"kb-a", "kb-b", "kb-c", "kb-d", "kb-e", "kb-f", "kb-g", "kb-h", "kb-i", "kb-j"}
	deps := map[string][][2]string{"kb-a": {{"kb-b", "kb-b"}}, "kb-b": {{"kb-c", "kb-c"}}, "kb-d": {{"kb-a", "kb-a"}}}
	f := newRelFixture(t, names, deps)
	multi := NewMultiKBServer("test")
	var kbs []*kb.KB
	for _, n := range names {
		k := f.byName[n]
		kbs = append(kbs, k)
		countedRemote(t, k, "https://git.example.com/org/"+n+".git")
		multi.MountKB(n, func(s *Server) { RegisterKBTools(s, k, Deps{BundleFS: fstest.MapFS{}}) })
	}
	if err := multi.EnableRoutedMount("test", func(*Server) {}); err != nil {
		t.Fatal(err)
	}
	// The memory of the relations has expired at every call: git's answers only
	// are what is left to spare the processes.
	t.Cleanup(kb.SetRelationsMaxAge(0))
	handler := multi.Handler()
	post := func(path, body string) {
		t.Helper()
		req := httptest.NewRequest("POST", path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		if rr.Code != 200 {
			t.Fatalf("%s: %d %s", path, rr.Code, rr.Body.String())
		}
	}
	round := func() {
		init := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`
		post("/mcp/kb-a", init)
		post(RoutedMountPath+"?kbs="+strings.Join(names, ","), init)
		post("/mcp/kb-a", `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_read","arguments":{"id":"index"}}}`)
		settle(kbs...)
	}
	round()
	before := gitx.RunCount()
	round()
	if n := gitx.RunCount() - before; n != 0 {
		t.Errorf("%d git runs the second time, want 0", n)
	}
}

// AC-git-answers-remembered-9
func TestRelationFollowsAChangedRemote(t *testing.T) {
	f := newRelFixture(t, []string{"kb-a", "kb-b"}, map[string][][2]string{"kb-a": {{"kb-b", "kb-b"}}})
	t.Cleanup(kb.SetRelationsMaxAge(0))
	if o, _ := f.byName["kb-b"].NormalizedOrigin(); o != "git.example.com/org/kb-b" {
		t.Fatalf("origin = %q", o)
	}
	relGit(t, f.byName["kb-b"], "remote", "set-url", "origin", "https://git.example.com/org/elsewhere.git")
	text, _, isErr := f.pullRelations(t, readsOnly("kb-a", "kb-b"), "kb-a")
	if isErr != false || !strings.Contains(string(text), "mismatch") {
		t.Errorf("relations = %s, want a remote mismatch", text)
	}
}

// AC-git-answers-remembered-14, AC-git-answers-remembered-15
func TestPushHealthPassAtRest(t *testing.T) {
	upToDate, alone, refused := kbtest.New(t), kbtest.New(t), kbtest.New(t)
	countedRemote(t, upToDate, "https://git.example.com/org/up.git")

	countedRemote(t, refused, "https://git.example.com/org/refused.git")
	bare, err := gitx.RemoteURL(refused.Root, "origin")
	if err != nil {
		t.Fatal(err)
	}
	hook := filepath.Join(bare, "hooks", "pre-receive")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\necho 'protected branch' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	relGit(t, refused, "commit", "-q", "--allow-empty", "-m", "waiting")
	if err := refused.SyncOut(); err == nil {
		t.Fatal("the push was not refused")
	}

	pass := func(kbs ...*kb.KB) int64 {
		multi := NewMultiKBServer("test")
		for i, k := range kbs {
			multi.MountKB([]string{"kb-a", "kb-b", "kb-c"}[i], func(s *Server) { RegisterKBTools(s, k, Deps{}) })
		}
		multi.refreshPushHealth(context.Background())
		settle(kbs...)
		before := gitx.RunCount()
		multi.refreshPushHealth(context.Background())
		settle(kbs...)
		return gitx.RunCount() - before
	}
	if n := pass(upToDate, alone, refused); n != 0 {
		t.Errorf("a second pass ran git %d times, want 0", n)
	}
	relGit(t, upToDate, "config", "include.path", "extra")
	if n := pass(upToDate); n > 5 {
		t.Errorf("a pass on a clone with an include ran git %d times, want at most 5", n)
	}
}

// silentRemote accepts connections and never answers; drop ends one of them.
func silentRemote(t *testing.T) (url string, dials *atomic.Int32, drop func(all bool)) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var (
		mu    sync.Mutex
		conns []net.Conn
		all   bool
	)
	dials = &atomic.Int32{}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			if all {
				c.Close()
			} else {
				conns = append(conns, c)
			}
			mu.Unlock()
			dials.Add(1)
		}
	}()
	drop = func(everything bool) {
		mu.Lock()
		defer mu.Unlock()
		n := min(1, len(conns))
		if everything {
			all, n = true, len(conns)
		}
		for _, c := range conns[:n] {
			c.Close()
		}
		conns = slices.Delete(conns, 0, n)
	}
	t.Cleanup(func() { drop(true); ln.Close() })
	return "http://" + ln.Addr().String() + "/kb.git", dials, drop
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(time.Minute); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("timed out: " + what)
		}
	}
}

// AC-git-answers-remembered-11
func TestAtMostFourReadSyncs(t *testing.T) {
	url, dials, drop := silentRemote(t)
	old := gitx.FetchTimeout
	gitx.FetchTimeout = 5 * time.Minute
	t.Cleanup(func() { gitx.FetchTimeout = old })
	var kbs []*kb.KB
	for range 6 {
		k, _ := setupGitKBWithRemote(t)
		if out, err := exec.Command("git", "-C", k.Root, "remote", "set-url", "origin", url).CombinedOutput(); err != nil {
			t.Fatalf("set-url: %v\n%s", err, out)
		}
		kbs = append(kbs, k)
		read := readSyncWrap(k, Tool{Handler: func(requestContext, json.RawMessage) (ToolResult, error) { return ToolResult{}, nil }})
		if _, err := read.Handler(context.Background(), nil); err != nil {
			t.Fatal(err)
		}
	}
	eventually(t, "four remotes contacted", func() bool { return dials.Load() >= 4 })
	time.Sleep(500 * time.Millisecond)
	if n := dials.Load(); n != 4 {
		t.Fatalf("%d remotes contacted, want 4", n)
	}
	drop(false)
	eventually(t, "the fifth contacted", func() bool { return dials.Load() >= 5 })
	drop(true)
	settle(kbs...)
}

// takePlaces takes every place for read syncs and returns what frees one.
func takePlaces(t *testing.T) (free func()) {
	t.Helper()
	for range maxReadRefreshes {
		readRefreshLimit <- struct{}{}
	}
	held := maxReadRefreshes
	free = func() { held--; <-readRefreshLimit }
	t.Cleanup(func() {
		for held > 0 {
			free()
		}
	})
	return free
}

// AC-git-answers-remembered-12
func TestWriteDoesNotWaitForAQueuedSync(t *testing.T) {
	k, _ := setupGitKBWithRemote(t)
	free := takePlaces(t)
	startReadRefresh(k, "test")
	done := make(chan error, 1)
	go func() { done <- k.WithGitLock(func() error { _, err := k.SyncIn(); return err }) }()
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(time.Minute):
		t.Fatal("the write waited for the queued sync")
	}
	free()
	settle(k)
}

// AC-git-answers-remembered-13
func TestQueuedSyncOfAGoneKB(t *testing.T) {
	unmounted, _ := setupGitKBWithRemote(t)
	sealed, _ := setupGitKBWithRemote(t)
	next, _ := setupGitKBWithRemote(t)
	free := takePlaces(t)
	startReadRefresh(unmounted, "test")
	startReadRefresh(sealed, "test")
	gone := readRefreshFor(unmounted)
	readRefreshes.Delete(unmounted) // what detachKB does
	if !unmounted.Seal(false) || !sealed.Seal(true) {
		t.Fatal("a queued sync holds its KB")
	}
	before := gitx.RunCount()
	free()
	gone.wg.Wait()
	waitReadRefresh(sealed)
	if n := gitx.RunCount() - before; n != 0 {
		t.Errorf("a KB gone while it waited ran git %d times", n)
	}
	startReadRefresh(next, "test")
	settle(next)
	if gitx.RunCount() == before {
		t.Error("the next in the queue got no place")
	}
}
