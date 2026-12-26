package main

import (
	"strings"
	"sync"
	"testing"
	"time"
)

// barrierFlusher returns only once every flusher of the set is in flight, so a
// sequential loop deadlocks (the test then fails by timeout, no timing assert).
type barrierFlusher struct {
	wg      *sync.WaitGroup
	timeout chan time.Duration
}

func (b barrierFlusher) StopMaintenance() {}

func (b barrierFlusher) FlushPush(timeout time.Duration) error {
	b.timeout <- timeout
	b.wg.Done()
	b.wg.Wait()
	return nil
}

func TestFlushPushes_ParallelUnderOneBudget(t *testing.T) {
	const n = 4
	budget := 10 * time.Second
	var wg sync.WaitGroup
	wg.Add(n)
	timeouts := make(chan time.Duration, n)
	flushers := make([]namedFlusher, n)
	for i := range flushers {
		flushers[i] = namedFlusher{name: "kb", f: barrierFlusher{wg: &wg, timeout: timeouts}}
	}
	done := make(chan struct{})
	go func() { flushPushes(flushers, budget); close(done) }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("flushPushes did not return: the flushers ran one after the other")
	}
	close(timeouts)
	for got := range timeouts {
		if got > budget {
			t.Errorf("a flusher received %s, more than the overall budget %s", got, budget)
		}
	}
}

type orderFlusher struct{ calls *[]string }

func (o orderFlusher) StopMaintenance() { *o.calls = append(*o.calls, "stop") }

func (o orderFlusher) FlushPush(time.Duration) error {
	*o.calls = append(*o.calls, "flush")
	return nil
}

// The shutdown and the unmount both flush through flushPushes.
func TestFlushPushes_StopsMaintenanceBeforeTheFlush(t *testing.T) {
	var calls []string
	flushPushes([]namedFlusher{{name: "kb-a", f: orderFlusher{&calls}}}, time.Second)
	if got := strings.Join(calls, " "); got != "stop flush" {
		t.Errorf("calls = %q, want \"stop flush\"", got)
	}
}
