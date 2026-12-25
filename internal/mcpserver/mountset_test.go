package mcpserver

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/kb"
)

// AC-kb-registry-6
func TestMountSetSnapshotStable(t *testing.T) {
	m := NewMultiKBServer("test")
	m.MountKB("kb-a", func(*Server) {})
	held := m.set()
	first := held.servers["kb-a"]

	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range 50 {
			m.MountKB(fmt.Sprintf("kb-%d", i), func(*Server) {})
		}
	}()
	for writing := true; writing; {
		select {
		case <-done:
			writing = false
		default:
		}
		if len(held.servers) != 1 || len(held.kbs) != 1 || held.servers["kb-a"] != first {
			t.Fatalf("held snapshot changed: %d servers, %d kbs", len(held.servers), len(held.kbs))
		}
		now := m.set()
		if len(now.servers) != len(now.kbs) {
			t.Fatalf("torn snapshot: %d servers, %d kbs", len(now.servers), len(now.kbs))
		}
	}
	if got := len(m.set().servers); got != 51 {
		t.Fatalf("current snapshot mounts %d KBs, want 51", got)
	}
}

// A view copied from the previous snapshot would keep dispatching to the
// replaced Server.
func TestMountKBRebuildsRoutedView(t *testing.T) {
	m := NewMultiKBServer("test")
	mount := func(k *kb.KB) {
		m.MountKB("kb-a", func(s *Server) { RegisterKBTools(s, k, Deps{}) })
	}
	mount(uiFixtureKB(t, "kb-a"))
	if err := m.EnableRoutedMount("test", nil); err != nil {
		t.Fatal(err)
	}
	replacement := uiFixtureKB(t, "kb-a")
	mount(replacement)
	ms := m.set()
	if ms.routed.connKB("kb-a") != replacement {
		t.Fatal("default routed view reads the replaced KB")
	}
	if m.routedViewIn(ms, ms.routedNames, routedNormal) != ms.routed {
		t.Fatal("default routed view is not the cached one")
	}
}

// A KB replaced while a request runs is still recognised as itself.
func TestRequestKeepsItsSnapshot(t *testing.T) {
	m := NewMultiKBServer("test")
	mount := func(def string) *Server {
		k := uiFixtureKB(t, "kb-a")
		reg := "paths:\n  notes: {default: " + def + ", description: Notes}\n"
		if err := os.WriteFile(filepath.Join(k.Root, kb.PathRegistryFile), []byte(reg), 0o644); err != nil {
			t.Fatal(err)
		}
		m.MountKB("kb-a", func(s *Server) { RegisterKBTools(s, k, Deps{}) })
		return m.set().servers["kb-a"]
	}
	self := mount("~/one")
	r := httptest.NewRequest("GET", "/", nil)
	r = r.WithContext(context.WithValue(auth.ContextWithPrincipal(r.Context(), auth.LocalAdminPrincipal()), mountSetKey{}, m.set()))
	mount("~/two")

	st, err := self.kbRef.ReadPathRegistry()
	if err != nil || len(st.Registry.IDs()) != 1 {
		t.Fatalf("registry: %+v err=%v", st, err)
	}
	keys := map[string]*uiPlaceholderKey{}
	for _, id := range st.Registry.IDs() {
		keys[id] = &uiPlaceholderKey{Default: "~/one"}
		keys[id].Kind, keys[id].Key = "path", "notes"
	}
	m.attachPlaceholderConflicts(r, self, st.Registry, keys)
	for _, e := range keys {
		if len(e.Conflicts) != 0 {
			t.Fatalf("a KB conflicts with itself: %+v", e.Conflicts)
		}
	}
}
