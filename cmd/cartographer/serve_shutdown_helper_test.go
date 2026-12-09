package main

import (
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/gitx/gitxtest"
)

// serveShutdownWait is how long a test waits for serveHTTP to return after
// SIGTERM. A graceful shutdown may legitimately spend every budget serve
// declares, one after the other (the health listener, the public drain, the
// bootstrap and background wait, the push flush), so a wait shorter than their
// sum fails a slow runner with no bug (#2671); a margin on top absorbs the
// scheduling of a loaded host. The wait is still finite: a real hang fails.
func serveShutdownWait() time.Duration {
	budgets := healthShutdownTimeout + shutdownHTTPTimeout + shutdownBackgroundTimeout + shutdownPushFlushTimeout
	return gitxtest.Deadline(budgets + 15*time.Second)
}

// waitServeDone waits for done (closed when serveHTTP returned) and reports a
// hang, naming the budgets it waited past, as a test error or a fatal one.
func waitServeDone(t *testing.T, done <-chan struct{}, fatal bool) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(serveShutdownWait()):
		msg := "serveHTTP did not return after SIGTERM within " + serveShutdownWait().String() +
			", longer than the sum of its shutdown budgets (health, drain, background, push flush): a hang, not a slow host"
		if fatal {
			t.Fatal(msg)
		}
		t.Error(msg)
	}
}
