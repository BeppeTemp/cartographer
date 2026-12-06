package main

import (
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
)

// heldFolderEnv is a follower provider (no KB list of its own) with a folder
// bound to kb-w by hand, the server mounting kb-w and kb-o.
func heldFolderEnv(t *testing.T) (*lineageEnv, string) {
	t.Helper()
	srv := newLineageServer(t, "kb-w", "kb-o")
	srv.relations["kb-w"], srv.relations["kb-o"] = closureOf(), closureOf()
	e := newLineageEnv(t, srv, map[string]clientconfig.ClientBinding{"claude": {}})
	folder := t.TempDir()
	if err := e.cfg.SetWorkspaceScope("claude", clientconfig.ScopeWorkspace); err != nil {
		t.Fatal(err)
	}
	if err := e.cfg.BindWorkspace("claude", folder, []string{"kb-w"}); err != nil {
		t.Fatal(err)
	}
	if err := clientconfig.Save(e.dir, e.cfg); err != nil {
		t.Fatal(err)
	}
	return e, folder
}

// folderLockSources counts the lock entries by source of every workspace
// projection: a folder's state is under LockFile.Workspaces, not Providers (the
// user-level lock lockSources reads).
func folderLockSources(t *testing.T, dir string) map[string]int {
	t.Helper()
	lf, err := provisioning.ReadLockFile(lockFilePath(dir))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]int{}
	for _, ws := range lf.Workspaces {
		for _, l := range ws.Providers {
			for _, mf := range l.Managed {
				out[mf.Source]++
			}
		}
	}
	return out
}

// #2583: a workspace list naming a KB the server lists in skipped_kbs is not a
// stale selection: the sync goes on, the folder keeps the KB's skill and lock
// entries, and the KB reconciles again when it is served.
func TestWorkspaceListNamingAHeldKBIsNotStale(t *testing.T) {
	e, folder := heldFolderEnv(t)
	if _, _, err := e.syncOut(t, syncOptions{}); err != nil {
		t.Fatal(err)
	}
	locked := folderLockSources(t, e.dir)["kb:kb-w"]
	if repoSkillText(folder, "skill-kb-w") == "" || locked == 0 {
		t.Fatalf("setup: the folder has the skill (%q) and %d lock entries", repoSkillText(folder, "skill-kb-w"), locked)
	}
	e.srv.set(func(s *lineageServer) { s.mounted, s.skipped = []string{"kb-o"}, []string{"kb-w"} })
	stdout, stderr, err := e.syncOut(t, syncOptions{})
	if err != nil {
		t.Fatalf("a held KB of a workspace list stopped the sync: %v\n%s", err, stderr)
	}
	if !strings.Contains(stdout+stderr, "held kb-w") {
		t.Errorf("the held KB is not reported:\n%s%s", stdout, stderr)
	}
	if repoSkillText(folder, "skill-kb-w") == "" || folderLockSources(t, e.dir)["kb:kb-w"] != locked {
		t.Errorf("the held KB's skill or lock entries left the folder (entries %d, was %d)", folderLockSources(t, e.dir)["kb:kb-w"], locked)
	}
	e.srv.set(func(s *lineageServer) { s.mounted, s.skipped = []string{"kb-w", "kb-o"}, nil })
	if _, _, err := e.syncOut(t, syncOptions{}); err != nil {
		t.Fatalf("the sync after the KB came back: %v", err)
	}
	if repoSkillText(folder, "skill-kb-w") == "" || folderLockSources(t, e.dir)["kb:kb-w"] != locked {
		t.Error("the folder lost the skill when the KB came back")
	}
}

// An explicit provider list naming the held KB is still a stale selection.
func TestExplicitListNamingAHeldKBStaysStale(t *testing.T) {
	srv := newLineageServer(t, "kb-w", "kb-o")
	srv.relations["kb-w"], srv.relations["kb-o"] = closureOf(), closureOf()
	e := newLineageEnv(t, srv, claudeBound("kb-w"))
	if _, _, err := e.syncOut(t, syncOptions{}); err != nil {
		t.Fatal(err)
	}
	srv.set(func(s *lineageServer) { s.mounted, s.skipped = []string{"kb-o"}, []string{"kb-w"} })
	_, _, err := e.syncOut(t, syncOptions{})
	if err == nil || !strings.Contains(err.Error(), "stale selection") {
		t.Fatalf("an explicit list naming a held KB must stay a stale selection, got %v", err)
	}
}
