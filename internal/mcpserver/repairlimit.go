package mcpserver

import (
	"context"
	"hash/fnv"
	"runtime"
	"time"
)

// autoRepairStartWindow is the span the first background run of each KB is
// spread over, on top of autoRepairStartupDelay (D2596).
const autoRepairStartWindow = 10 * time.Minute

// repairLimiter bounds how many background repair runs go at once in the
// process: a buffered channel of slots. The zero value (nil) is no limit.
type repairLimiter chan struct{}

// newRepairLimiter makes a limiter of max(1, NumCPU/2) slots.
func newRepairLimiter() repairLimiter {
	return make(repairLimiter, max(1, runtime.NumCPU()/2))
}

// acquire waits for a slot and reports whether it got one: false only when ctx
// ended first, and then nothing is held. A nil limiter always succeeds.
func (l repairLimiter) acquire(ctx context.Context) bool {
	if l == nil {
		return true
	}
	select {
	case l <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

// release gives back a slot taken by acquire.
func (l repairLimiter) release() {
	if l != nil {
		<-l
	}
}

// autoRepairStartOffset is a stable offset in [0, autoRepairStartWindow)
// derived from the KB's name, so the first runs of many KBs do not start at
// the same minute.
func autoRepairStartOffset(name string) time.Duration {
	h := fnv.New64a()
	h.Write([]byte(name))
	return time.Duration(h.Sum64() % uint64(autoRepairStartWindow))
}

// SetRepairLimiter installs the process-wide limit every background repair run
// of this KB (the startup run, the heartbeat, the run after a pull) takes a
// slot of, and spreads its first run by a name-derived offset. Without one
// (stdio, tests) the runs are unbounded. Call it before StartAutoRepair.
func (s *Server) SetRepairLimiter(l repairLimiter) { s.repairLimit = l }

// runAutoRepairLimited is runAutoRepairQuota under the limiter. A run waiting
// for a slot gives up when ctx ends.
func (s *Server) runAutoRepairLimited(ctx context.Context) {
	if !s.repairLimit.acquire(ctx) {
		return
	}
	defer s.repairLimit.release()
	s.runAutoRepairQuota(ctx)
}

// RepairLimiter is the one limiter of the background repairs of every KB this
// server mounts, made on first use.
func (m *MultiKBServer) RepairLimiter() repairLimiter {
	m.repairLimitOnce.Do(func() { m.repairLimit = newRepairLimiter() })
	return m.repairLimit
}
