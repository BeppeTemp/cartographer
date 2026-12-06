package main

import (
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Sample is one reading of the server process.
type Sample struct {
	At    time.Duration // since the sampler started
	RSSKB int64         // resident set size, KiB
	CPU   time.Duration // CPU time consumed so far
}

// Sampler reads the RSS and CPU time of one process every Interval.
type Sampler struct {
	PID      int
	Interval time.Duration // default 1 s

	mu      sync.Mutex
	samples []Sample
	cancel  context.CancelFunc
	done    chan struct{}
}

// Start begins sampling in the background, until Stop or ctx ends.
func (s *Sampler) Start(ctx context.Context) {
	if s.Interval <= 0 {
		s.Interval = time.Second
	}
	ctx, s.cancel = context.WithCancel(ctx)
	s.done = make(chan struct{})
	t0 := time.Now()
	go func() {
		defer close(s.done)
		tick := time.NewTicker(s.Interval)
		defer tick.Stop()
		for {
			if rss, cpu, err := readProc(s.PID); err == nil {
				s.mu.Lock()
				s.samples = append(s.samples, Sample{At: time.Since(t0), RSSKB: rss, CPU: cpu})
				s.mu.Unlock()
			}
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
}

// Stop ends the sampling and returns every sample taken.
func (s *Sampler) Stop() []Sample {
	if s.cancel != nil {
		s.cancel()
		<-s.done
	}
	return s.Samples()
}

// Samples returns a copy of the samples so far.
func (s *Sampler) Samples() []Sample {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Sample(nil), s.samples...)
}

// Peak returns the largest RSS seen, in KiB, and the last CPU time.
func Peak(samples []Sample) (rssKB int64, cpu time.Duration) {
	for _, x := range samples {
		if x.RSSKB > rssKB {
			rssKB = x.RSSKB
		}
		cpu = x.CPU
	}
	return rssKB, cpu
}

// readProc asks ps (portable to macOS and Linux) for the RSS and CPU time.
func readProc(pid int) (int64, time.Duration, error) {
	out, err := exec.Command("ps", "-o", "rss=", "-o", "time=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return 0, 0, err
	}
	return parsePS(string(out))
}

// parsePS parses "<rss KiB> <[[dd-]hh:]mm:ss[.cc]>", the output of ps above.
func parsePS(out string) (int64, time.Duration, error) {
	f := strings.Fields(out)
	if len(f) != 2 {
		return 0, 0, fmt.Errorf("unexpected ps output %q", out)
	}
	rss, err := strconv.ParseInt(f[0], 10, 64)
	if err != nil {
		return 0, 0, err
	}
	cpu, err := parseCPUTime(f[1])
	return rss, cpu, err
}

func parseCPUTime(s string) (time.Duration, error) {
	var total float64
	if d, rest, ok := strings.Cut(s, "-"); ok {
		v, err := strconv.ParseFloat(d, 64)
		if err != nil {
			return 0, fmt.Errorf("bad cpu time %q", s)
		}
		total, s = v*24*3600, rest
	}
	var clock float64
	for _, part := range strings.Split(s, ":") {
		v, err := strconv.ParseFloat(part, 64)
		if err != nil {
			return 0, fmt.Errorf("bad cpu time %q", s)
		}
		clock = clock*60 + v
	}
	return time.Duration((total + clock) * float64(time.Second)), nil
}
