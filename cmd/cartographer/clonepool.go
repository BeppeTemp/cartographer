package main

import (
	"log"
	"sync"
	"time"
)

// maxParallelClones caps the clones in flight at start: one remote host sees at
// most this many connections at once, and git index-pack's memory on a small pod
// grows with each. A variable only so a test sets it: a setting is a contract.
var maxParallelClones = 4

// cloneOutcome is the result of one clone job; ran is false for a job that
// failFast never started.
type cloneOutcome struct {
	dest string
	err  error
	ran  bool
}

// runCloneJobs runs run(i) for every keys[i], at most limit at a time, and
// returns the outcomes index-aligned with keys once every started job is over.
//
// Jobs with one key run one after the other, in index order, in one worker: the
// key is the KB name, and two clones of one name share the destination and the
// temporary .<name>.cloning directory, so in parallel they would delete each
// other's.
//
// failFast (stdio) runs the jobs one by one in index order and starts none after
// the first error: the caller exits there, so no other clone may be in flight.
func runCloneJobs(limit int, failFast bool, keys []string, run func(i int) cloneOutcome) []cloneOutcome {
	out := make([]cloneOutcome, len(keys))
	do := func(i int) {
		out[i] = run(i)
		out[i].ran = true
	}
	if failFast || limit <= 1 {
		for i := range keys {
			do(i)
			if failFast && out[i].err != nil {
				break
			}
		}
		return out
	}

	var order []string // the keys, by their first index
	groups := make(map[string][]int, len(keys))
	for i, key := range keys {
		if _, ok := groups[key]; !ok {
			order = append(order, key)
		}
		groups[key] = append(groups[key], i)
	}
	queue := make(chan []int, len(order))
	for _, key := range order {
		queue <- groups[key]
	}
	close(queue)

	var wg sync.WaitGroup
	for range min(limit, len(order)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for group := range queue {
				for _, i := range group {
					do(i)
				}
			}
		}()
	}
	wg.Wait()
	return out
}

// timedPhases wraps the bootstrap's phase report so that the log says how long
// each phase took; done logs the last one and the total.
func timedPhases(phase func(string), now func() time.Time) (wrapped func(string), done func(kbs int)) {
	start := now()
	var current string
	var since time.Time
	end := func(at time.Time) {
		if current != "" {
			log.Printf("bootstrap: phase %q took %s", current, at.Sub(since).Round(time.Millisecond))
		}
	}
	wrapped = func(next string) {
		at := now()
		end(at)
		current, since = next, at
		phase(next)
	}
	done = func(kbs int) {
		at := now()
		end(at)
		log.Printf("bootstrap: %d KB(s) ready in %s", kbs, at.Sub(start).Round(time.Millisecond))
	}
	return wrapped, done
}
