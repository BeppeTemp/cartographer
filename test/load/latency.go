package main

import (
	"math"
	"sort"
	"sync"
	"time"
)

// Summary is the figures of one named series of call latencies.
type Summary struct {
	N                  int
	P50, P95, P99, Max time.Duration
}

// Summarize computes the nearest-rank percentiles of a series.
func Summarize(series []time.Duration) Summary {
	if len(series) == 0 {
		return Summary{}
	}
	s := append([]time.Duration(nil), series...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	rank := func(p float64) time.Duration {
		return s[int(math.Ceil(p/100*float64(len(s))))-1]
	}
	return Summary{N: len(s), P50: rank(50), P95: rank(95), P99: rank(99), Max: s[len(s)-1]}
}

// Report collects named latency series. A scenario writes into it; phase B
// adds scenarios without touching the driver or this type.
type Report struct {
	mu     sync.Mutex
	series map[string][]time.Duration
}

// Observe records one call of the named series.
func (r *Report) Observe(name string, d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.series == nil {
		r.series = map[string][]time.Duration{}
	}
	r.series[name] = append(r.series[name], d)
}

// Summary returns the figures of a series (zero when it has no sample).
func (r *Report) Summary(name string) Summary {
	r.mu.Lock()
	defer r.mu.Unlock()
	return Summarize(r.series[name])
}

// Names lists the recorded series, sorted.
func (r *Report) Names() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, len(r.series))
	for n := range r.series {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}
