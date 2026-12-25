package mcpserver

import "time"

// calls.go counts the calls a KB's server is running, so whoever unmounts the
// KB knows when nothing uses what it opened for it (the SQL index).

// beginCall counts one call in; the func returned counts it out.
func (s *Server) beginCall() (end func()) {
	s.calls.Add(1)
	return func() { s.calls.Add(-1) }
}

// WaitCalls waits until no call runs on s and no call of another KB uses its KB
// (kb.KB.Use), at most timeout, and reports whether it got there. Either way no
// later call of another KB can use it: what was opened for it may be closed. It is meant for a Server already unmounted: on a mounted one new
// calls keep coming. A request that resolved s and has not reached the call yet
// is not counted.
func (s *Server) WaitCalls(timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	// The seal comes last: the KB's own calls may still take it into use.
	for s.calls.Load() > 0 || (s.kbRef != nil && !s.kbRef.Seal(false)) {
		if time.Now().After(deadline) {
			if s.kbRef != nil {
				s.kbRef.Seal(true)
			}
			return false
		}
		time.Sleep(5 * time.Millisecond)
	}
	return true
}
