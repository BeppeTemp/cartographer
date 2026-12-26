package mcpserver

import "time"

// calls.go counts the calls a KB's server is running, so whoever unmounts the
// KB knows when nothing uses what it opened for it (the SQL index).

// beginCall counts one call in; the func returned counts it out.
func (s *Server) beginCall() (end func()) {
	s.calls.Add(1)
	return func() { s.calls.Add(-1) }
}

// WaitCalls waits until no call runs on s and nothing else uses its KB
// (kb.KB.Use: a call of another KB, a background read sync), at most timeout, and reports whether it got there. Either way no
// later call of another KB can use it: what was opened for it may be closed. It is meant for a Server already unmounted: on a mounted one new
// calls keep coming. A request that resolved s and has not reached the call yet
// is not counted.
func (s *Server) WaitCalls(timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	// The seal comes last: the KB's own calls may still take it into use.
	for s.calls.Load() > 0 || (s.kbRef != nil && !s.kbRef.Seal(false)) {
		if time.Now().After(deadline) {
			s.sealKB()
			return false
		}
		time.Sleep(5 * time.Millisecond)
	}
	s.sealKB()
	return true
}

// WaitIdle blocks, with no bound, until what made WaitCalls give up has ended:
// the calls on s, and the git work on its KB (a background read sync runs under
// the git lock, and WaitCalls has sealed the KB against a new one).
func (s *Server) WaitIdle() {
	for s.calls.Load() > 0 {
		time.Sleep(100 * time.Millisecond)
	}
	if s.kbRef != nil {
		_ = s.kbRef.WithGitLock(func() error { return nil })
	}
}

// sealKB seals the KB of s and drops its read-refresh entry, which a call
// still running after UnmountKB may have put back. No later one can be made.
func (s *Server) sealKB() {
	if s.kbRef != nil {
		s.kbRef.Seal(true)
		readRefreshes.Delete(s.kbRef)
	}
}
