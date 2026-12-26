package mcpserver

import (
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/kbtest"
)

// At mount the settings realignment may have started the push worker, which
// reads OnSyncIn under the git lock: both assignments wait for that lock. TRAP:
// -race does not report the unlocked write here (file I/O synchronises the two
// goroutines for it), so the lock itself is what is pinned.
func TestOnSyncIn_AssignedUnderTheGitLock(t *testing.T) {
	t.Parallel()
	k := kbtest.New(t)
	s := New("test")
	held := func(assign func()) {
		t.Helper()
		done := make(chan struct{})
		_ = k.WithGitLock(func() error {
			go func() {
				defer close(done)
				assign()
			}()
			select {
			case <-done:
				t.Error("OnSyncIn was assigned while the git lock was held")
			case <-time.After(time.Second):
			}
			return nil
		})
		<-done
	}
	held(func() { RegisterKBTools(s, k, Deps{}) })
	held(func() { s.StartAutoRepair(t.Context()) })
	s.autoRepairCancel()
	<-s.autoRepairDone
}
