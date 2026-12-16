package kb

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/okf"
)

func syncTestOps(t *testing.T, n int) []BatchWriteOp {
	t.Helper()
	fm, _ := okf.ParseFrontmatter("type: Note\ntitle: P")
	ops := make([]BatchWriteOp, n)
	for i := range ops {
		ops[i] = BatchWriteOp{ID: okf.ConceptID(fmt.Sprintf("m/p-%d", i)), FM: fm, Body: "# P\n"}
	}
	return ops
}

// A batch syncs all its temp files together, then renames them, then syncs the
// directory once, then appends the log: the data is still synced before its
// rename (a crash leaves no empty file), but one disk round trip per file made a max-size import commit hold the KB lock
// for tens of seconds on a slow filesystem (#2799). The order is asserted
// through the seams, as in the single-file test.
func TestWriteConceptBatch_SyncsTheTempFilesTogetherBeforeTheRenames(t *testing.T) {
	const n = 12
	k := newTestKB(t)
	if err := k.CreateMap("m", "M", "map", nil); err != nil {
		t.Fatal(err)
	}
	var (
		mu  sync.Mutex
		seq []string
	)
	note := func(s string) { mu.Lock(); seq = append(seq, s); mu.Unlock() }
	oldSync, oldRename, oldDir := syncTempFile, renameTemp, syncParent
	t.Cleanup(func() { syncTempFile, renameTemp, syncParent = oldSync, oldRename, oldDir })
	syncTempFile = func(f *os.File) error { note("sync-file"); return f.Sync() }
	renameTemp = func(a, b string) error { note("rename"); return renameReplacing(a, b) }
	syncParent = func(d string) error { note("sync-dir"); return syncDir(d) }

	if _, err := k.WriteConceptBatch(syncTestOps(t, n), "batch", nil); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(seq, " ")
	want := strings.TrimSpace(strings.Repeat("sync-file ", n)) + " " + strings.TrimSpace(strings.Repeat("rename ", n)) + " sync-dir"
	if !strings.HasPrefix(got, want) {
		t.Fatalf("sequence = %s\nwant it to start with %s", got, want)
	}
}

// A file that cannot be synced fails the batch, which rolls back.
func TestWriteConceptBatch_FailedSyncRollsBack(t *testing.T) {
	k := newTestKB(t)
	if err := k.CreateMap("m", "M", "map", nil); err != nil {
		t.Fatal(err)
	}
	oldSync := syncTempFile
	t.Cleanup(func() { syncTempFile = oldSync })
	var calls atomic.Int32 // the first sync fails; the rollback's own writes sync fine
	syncTempFile = func(f *os.File) error {
		if calls.Add(1) == 1 {
			return errors.New("disk gone")
		}
		return f.Sync()
	}

	_, err := k.WriteConceptBatch(syncTestOps(t, 3), "batch", nil)
	if err == nil || !strings.Contains(err.Error(), "disk gone") || strings.Contains(err.Error(), RollbackFailedMarker) {
		t.Fatalf("err = %v, want the sync failure with a clean rollback", err)
	}
	if _, statErr := os.Stat(filepath.Join(k.DataRoot(), "m", "p-0.md")); !os.IsNotExist(statErr) {
		t.Fatalf("p-0.md survived the rollback: %v", statErr)
	}
	if left, _ := filepath.Glob(filepath.Join(k.DataRoot(), "m", tempFilePattern)); len(left) > 0 {
		t.Fatalf("temp files left behind: %v", left)
	}
}
