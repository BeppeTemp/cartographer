package mcpserver

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/sqlindex"
)

func openRebuildIndex(t *testing.T) *sqlindex.Index {
	t.Helper()
	ix, err := sqlindex.Open(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Skipf("sqlindex.Open: %v", err)
	}
	t.Cleanup(func() { ix.Close() })
	return ix
}

// The rebuild deletes a row only when its file is gone: a file that is still
// there but unreadable keeps its row.
func TestRebuildSQLIndex_UnreadableFileKeepsRow(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("chmod does not make a file unreadable here")
	}
	k := setupTestKB(t)
	ix := openRebuildIndex(t)
	p := writeOutOfBand(t, k)
	if _, failed := rebuildSQLIndex(k, ix); failed != 0 {
		t.Fatalf("first rebuild failed %d", failed)
	}
	const id = "manutenzione/out-of-band"
	if hs, _ := ix.AllHashes(); hs[id] == "" {
		t.Fatal("row not indexed")
	}
	if err := os.Chmod(p, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(p, 0o644) })
	rebuildSQLIndex(k, ix)
	if hs, _ := ix.AllHashes(); hs[id] == "" {
		t.Fatal("the row of a present but unreadable file was deleted")
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	rebuildSQLIndex(k, ix)
	if hs, _ := ix.AllHashes(); hs[id] != "" {
		t.Fatal("the row of a deleted file was kept")
	}
}

// A walk that fails deletes nothing and leaves the index stale.
func TestRebuildSQLIndex_WalkFailureDeletesNothing(t *testing.T) {
	k := setupTestKB(t)
	ix := openRebuildIndex(t)
	if _, failed := rebuildSQLIndex(k, ix); failed != 0 {
		t.Fatalf("first rebuild failed %d", failed)
	}
	before, _ := ix.AllHashes()
	if len(before) == 0 {
		t.Fatal("nothing indexed")
	}
	moved := k.DataRoot() + ".moved"
	if err := os.Rename(k.DataRoot(), moved); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Rename(moved, k.DataRoot()) })
	_, failed := rebuildSQLIndex(k, ix)
	after, _ := ix.AllHashes()
	if len(after) != len(before) {
		t.Fatalf("a failed walk deleted rows: %d -> %d", len(before), len(after))
	}
	if failed == 0 {
		t.Fatal("a failed walk reported no failure, so sqlStale would be cleared")
	}
}
