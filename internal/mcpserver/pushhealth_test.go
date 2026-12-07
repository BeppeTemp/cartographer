package mcpserver

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/kb"
)

// /health carries a KB's push state to the humans' surfaces once the push
// failed, and only for the KBs the caller reads.
func TestHealth_CarriesPushStateScopedToTheCaller(t *testing.T) {
	t.Parallel()
	ka, bare := setupGitKBWithRemote(t)
	kw := setupTestKB(t)
	ka.SetDefaultIdentity("Ada Example", "ada@example.test")
	if err := ka.SyncOut(); err != nil {
		t.Fatalf("seed SyncOut: %v", err)
	}
	// The remote now refuses every push.
	hook := "#!/bin/sh\necho 'remote: push declined by policy' >&2\nexit 1\n"
	if err := os.MkdirAll(filepath.Join(bare, "hooks"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bare, "hooks", "pre-receive"), []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := ka.WriteFileAtomic("data/a.md", []byte("a\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := ka.CommitOpAs("write a", "", ""); err != nil {
		t.Fatal(err)
	}

	multi := NewMultiKBServer("test")
	for name, k := range map[string]*kb.KB{"kb-a": ka, "work-kb": kw} {
		k := k
		multi.MountKB(name, func(s *Server) { RegisterKBTools(s, k, Deps{}) })
	}
	store := auth.NewScopedTokenStore([]auth.ScopedToken{
		{Token: tokAdmin, Policy: auth.Policy{Admin: true}},
		{Token: tokRO, Scopes: []auth.KBScope{{KB: "kb-a"}}},
		{Token: tokNone, Scopes: []auth.KBScope{{KB: "work-kb"}}},
		{Token: tokMapRule, Policy: auth.Policy{Permissions: []auth.Permission{{KB: "kb-a", Maps: []string{"manutenzione"}}}}},
	})
	h := store.Middleware(multi.Handler())
	// The refresher is not running: each reading below is one synchronous pass.
	health := func(h http.Handler, tok string) (string, map[string]any) {
		multi.refreshPushHealth(context.Background())
		return healthAs(t, h, tok)
	}

	pushOf := func(body map[string]any, name string) map[string]any {
		for _, e := range body["kbs"].([]any) {
			m := e.(map[string]any)
			if m["name"] == name {
				p, _ := m["push"].(map[string]any)
				return p
			}
		}
		t.Fatalf("kb %q not in /health: %v", name, body)
		return nil
	}

	// Committed and not yet pushed, young: quiet.
	if _, body := health(h, tokAdmin); pushOf(body, "kb-a") != nil {
		t.Errorf("a fresh unpushed commit is reported: %v", pushOf(body, "kb-a"))
	}

	if err := ka.SyncOut(); err == nil {
		t.Fatal("the refusing remote accepted the push")
	}
	_, admin := health(h, tokAdmin)
	p := pushOf(admin, "kb-a")
	if p == nil || p["push_state"] != "failed" || p["unpushed_commits"] != float64(1) || p["remedy"] == "" {
		t.Fatalf("kb-a push = %v, want failed, 1 unpushed, a remedy", p)
	}
	if pushOf(admin, "work-kb") != nil {
		t.Errorf("a KB without a remote reports a push state: %v", pushOf(admin, "work-kb"))
	}

	// A principal that reads work-kb only learns nothing about kb-a.
	raw, other := health(h, tokNone)
	if pushOf(other, "work-kb") != nil {
		t.Error("work-kb has no push state to show")
	}
	if got := healthKBNames(t, other); len(got) != 1 || got[0] != "work-kb" {
		t.Errorf("kbs = %v, want [work-kb]", got)
	}
	if containsAny(raw, "kb-a", "push_state", "declined") {
		t.Errorf("/health leaks another KB's push state: %s", raw)
	}
	// An anonymous probe sees no KB at all.
	if raw, _ := health(h, ""); containsAny(raw, "push_state", "kb-a") {
		t.Errorf("anonymous /health carries push state: %s", raw)
	}
	// A token narrowed to a map reads kb-a on /health but not its replication
	// (sync_status needs the whole KB).
	rawSel, sel := health(h, tokMapRule)
	if got := healthKBNames(t, sel); len(got) != 1 || got[0] != "kb-a" {
		t.Fatalf("selector token kbs = %v, want [kb-a]", got)
	}
	if pushOf(sel, "kb-a") != nil || strings.Contains(rawSel, "push") {
		t.Errorf("a selector-restricted token sees the push state: %s", rawSel)
	}
	_, ro := health(h, tokRO)
	if pushOf(ro, "kb-a") == nil {
		t.Error("a token that reads kb-a does not get its push state")
	}
}

func containsAny(s string, subs ...string) bool {
	for _, x := range subs {
		if strings.Contains(s, x) {
			return true
		}
	}
	return false
}

// /health never reaches git (D-new-health-never-forks): it reports what the
// refresher stored, a KB not filled yet has no push state, and a KB mounted
// after a pass is served without a reading.
func TestPushHealth_HealthRunsNoGit(t *testing.T) {
	t.Parallel()
	k, bare := setupGitKBWithRemote(t)
	k.SetDefaultIdentity("Ada Example", "ada@example.test")
	if err := k.SyncOut(); err != nil {
		t.Fatalf("seed SyncOut: %v", err)
	}
	hook := "#!/bin/sh\necho 'remote: push declined by policy' >&2\nexit 1\n"
	if err := os.MkdirAll(filepath.Join(bare, "hooks"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bare, "hooks", "pre-receive"), []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := k.WriteFileAtomic("data/a.md", []byte("a\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := k.CommitOpAs("write a", "", ""); err != nil {
		t.Fatal(err)
	}
	if err := k.SyncOut(); err == nil {
		t.Fatal("the refusing remote accepted the push")
	}
	multi := NewMultiKBServer("test")
	multi.MountKB("kb-a", func(s *Server) { RegisterKBTools(s, k, Deps{}) })
	store := auth.NewScopedTokenStore([]auth.ScopedToken{{Token: tokAdmin, Policy: auth.Policy{Admin: true}}})
	h := store.Middleware(multi.Handler())
	hasPush := func() bool {
		_, body := healthAs(t, h, tokAdmin)
		for _, e := range body["kbs"].([]any) {
			if _, ok := e.(map[string]any)["push"]; ok {
				return true
			}
		}
		return false
	}
	for i := 0; i < 3; i++ {
		if hasPush() {
			t.Fatal("push reported before the first fill")
		}
	}
	if multi.pushHealth.reads != 0 {
		t.Fatalf("/health reached git %d times", multi.pushHealth.reads)
	}
	multi.refreshPushHealth(context.Background())
	if multi.pushHealth.reads != 1 {
		t.Fatalf("one pass over one KB = %d readings, want 1", multi.pushHealth.reads)
	}
	if !hasPush() {
		t.Fatal("push absent after a refresher pass")
	}
	k2 := setupTestKB(t)
	multi.MountKB("kb-b", func(s *Server) { RegisterKBTools(s, k2, Deps{}) })
	hasPush()
	if multi.pushHealth.reads != 1 {
		t.Fatalf("a KB mounted after the pass was read on the request: %d", multi.pushHealth.reads)
	}
}

// The refresher fills the cache at once, again after each period, and stops
// with its context (the -race run proves no reading outlives the test).
func TestPushHealth_RefresherRunsAndStopsWithItsContext(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	multi := NewMultiKBServer("test")
	multi.MountKB("kb-a", func(s *Server) { RegisterKBTools(s, k, Deps{}) })
	multi.pushHealth.ttl = 5 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := multi.startPushHealthRefresher(ctx)
	reads := func() int {
		multi.pushHealth.mu.Lock()
		defer multi.pushHealth.mu.Unlock()
		return multi.pushHealth.reads
	}
	deadline := time.Now().Add(5 * time.Second)
	for reads() < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if reads() < 2 {
		t.Fatalf("the refresher did not run twice: %d", reads())
	}
	cancel()
	select { // the pass in flight ends with the goroutine
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("the refresher did not exit after its context ended")
	}
	n := reads()
	time.Sleep(60 * time.Millisecond)
	if reads() != n {
		t.Fatalf("the refresher kept reading after its context ended")
	}
}
