package tray

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/service"
)

func writeExe(t *testing.T, path, body string, mtime time.Time) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

func TestExeWatchChanged(t *testing.T) {
	t0 := time.Unix(1_700_000_000, 0)
	cases := []struct {
		name string
		// mutate changes the world after the tray started; dir holds exe.
		mutate   func(t *testing.T, dir, exe string)
		want     bool
		relaunch bool // the launch path still resolves
	}{
		{"same file", func(*testing.T, string, string) {}, false, false},
		{"target replaced", func(t *testing.T, _, exe string) { writeExe(t, exe, "new build", t0.Add(time.Hour)) }, true, true},
		{"target gone", func(t *testing.T, _, exe string) {
			if err := os.Remove(exe); err != nil {
				t.Fatal(err)
			}
		}, true, false}, // the path is gone: a relaunch would find nothing
		{"symlink retargeted", func(t *testing.T, dir, exe string) {
			other := filepath.Join(dir, "other")
			writeExe(t, other, "x", t0) // same size and mtime as the first: only the target differs
			if err := os.Remove(exe); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(other, exe); err != nil {
				t.Skipf("no symlinks: %v", err)
			}
		}, true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			exe := filepath.Join(dir, "cartographer")
			writeExe(t, exe, "x", t0)
			var logged []string
			w, err := NewExeWatch(exe, func(f string, a ...any) { logged = append(logged, f) })
			if err != nil {
				t.Fatal(err)
			}
			tc.mutate(t, dir, exe)
			if first, _ := w.Changed(); first {
				t.Fatal("one check must not decide (debounce)")
			}
			got, relaunch := w.Changed()
			if got != tc.want || (tc.want && relaunch != tc.relaunch) {
				t.Fatalf("second check = %v relaunch %v, want %v %v", got, relaunch, tc.want, tc.relaunch)
			}
			if tc.want && (len(logged) != 1 || !strings.Contains(logged[0], "executable changed")) {
				t.Errorf("log = %q", logged)
			}
		})
	}
}

func TestExeWatchMidReplacementRecovers(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "cartographer")
	writeExe(t, exe, "x", time.Unix(1_700_000_000, 0))
	w, _ := NewExeWatch(exe, nil)
	hold, _ := os.ReadFile(exe)
	_ = os.Remove(exe)
	if c, _ := w.Changed(); c {
		t.Fatal("first miss decided")
	}
	writeExe(t, exe, string(hold), time.Unix(1_700_000_000, 0))
	for range 2 {
		if c, _ := w.Changed(); c {
			t.Fatal("a file back as it was must not trigger")
		}
	}
}

func TestRelaunchesOnFailure(t *testing.T) {
	for goos, want := range map[string]bool{"darwin": true, "windows": false, "linux": false} {
		if RelaunchesOnFailure(goos) != want {
			t.Errorf("%s: want %v", goos, want)
		}
	}
}

func upgradeEnv() *fakeEnv {
	return &fakeEnv{
		status: service.Status{Installed: true, HTTPAddr: "127.0.0.1:1111"},
		health: &client.Health{Version: "1", Ready: boolp(true)},
		ticks:  make(chan time.Time),
	}
}

func TestRunUpgradeRowWhenNoExit(t *testing.T) {
	f := upgradeEnv()
	d := f.deps()
	var changed atomic.Bool
	d.ExeChanged = func() (bool, bool) { return changed.Load(), true }
	ctx, cancel := context.WithCancel(context.Background())
	out := make(chan Snapshot, 16)
	done := make(chan struct{})
	go func() { Run(ctx, d, 0, func(s Snapshot) { out <- s }); close(done) }()
	if s := <-out; s.Upgraded {
		t.Fatal("upgraded at start")
	}
	changed.Store(true)
	f.ticks <- time.Now()
	s := <-out
	if !s.Upgraded {
		t.Fatalf("no Upgraded: %+v", s)
	}
	found := false
	for _, it := range InfoItems(s) {
		found = found || it.Text == UpgradedText
	}
	if !found {
		t.Error("no menu row")
	}
	cancel()
	<-done
}

func TestRunReturnsWhenOnUpgradeExits(t *testing.T) {
	f := upgradeEnv()
	d := f.deps()
	d.ExeChanged = func() (bool, bool) { return true, true }
	d.OnUpgrade = func() bool { return true }
	var lg logCapture
	d.Logf = lg.logf
	done := make(chan struct{})
	go func() { Run(context.Background(), d, 0, func(Snapshot) {}); close(done) }()
	f.ticks <- time.Now()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return")
	}
	if got := lg.joined(); !strings.Contains(got, "restarting") {
		t.Errorf("exit for a relaunch must log restarting: %q", got)
	}
}

type logCapture struct {
	mu    sync.Mutex
	lines []string
}

func (c *logCapture) logf(f string, a ...any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lines = append(c.lines, fmt.Sprintf(f, a...))
}

func (c *logCapture) joined() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.Join(c.lines, "\n")
}

// A tray that does not exit (Windows: the hook is nil or false) never logs
// "restarting", and says once what the user must do.
func TestRunNoExitLogsNoRestarting(t *testing.T) {
	for name, hook := range map[string]func() bool{"nil": nil, "false": func() bool { return false }} {
		t.Run(name, func(t *testing.T) {
			f := upgradeEnv()
			d := f.deps()
			d.ExeChanged = func() (bool, bool) { return true, true }
			d.OnUpgrade = hook
			var lg logCapture
			d.Logf = lg.logf
			ctx, cancel := context.WithCancel(context.Background())
			out := make(chan Snapshot, 16)
			done := make(chan struct{})
			go func() { Run(ctx, d, 0, func(s Snapshot) { out <- s }); close(done) }()
			<-out
			f.ticks <- time.Now()
			<-out
			cancel()
			<-done
			got := lg.joined()
			if strings.Contains(got, "restarting") || strings.Count(got, "restart the tray to use it") != 1 {
				t.Errorf("log = %q", got)
			}
		})
	}
}

// No relaunch from the launch path (it is gone): Run stays up and shows the row
// even though the caller would exit.
func TestRunNoRelaunchShowsRowAndStays(t *testing.T) {
	f := upgradeEnv()
	d := f.deps()
	d.ExeChanged = func() (bool, bool) { return true, false }
	d.OnUpgrade = func() bool { t.Error("OnUpgrade called without a relaunch"); return true }
	ctx, cancel := context.WithCancel(context.Background())
	out := make(chan Snapshot, 16)
	done := make(chan struct{})
	go func() { Run(ctx, d, 0, func(s Snapshot) { out <- s }); close(done) }()
	<-out
	f.ticks <- time.Now()
	if s := <-out; !s.Upgraded {
		t.Fatalf("no row: %+v", s)
	}
	select {
	case <-done:
		t.Fatal("Run returned")
	default:
	}
	cancel()
	<-done
}

// Opening the menu must not ask ExeChanged: a tick and a menu open together
// would be two strikes of the debounce.
func TestRunMenuOpenDoesNotCheckExe(t *testing.T) {
	f := upgradeEnv()
	d := f.deps()
	var calls atomic.Int32
	d.ExeChanged = func() (bool, bool) { calls.Add(1); return false, false }
	req := make(chan struct{}, 1)
	d.AgentRequests = req
	d.Agents = func() Agents { return Agents{} }
	ctx, cancel := context.WithCancel(context.Background())
	out := make(chan Snapshot, 16)
	done := make(chan struct{})
	go func() { Run(ctx, d, 0, func(s Snapshot) { out <- s }); close(done) }()
	<-out
	req <- struct{}{}
	f.ticks <- time.Now() // a later tick proves the request was handled before it
	if n := calls.Load(); n != 1 {
		t.Fatalf("ExeChanged called %d times for one tick and one menu open, want 1", n)
	}
	cancel()
	<-done
}

// The launch path is removed, then a new build appears there: the watch turns
// from gone to relaunch after two consecutive checks, logging each verdict once.
func TestExeWatchGoneThenRelaunch(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "cartographer")
	t0 := time.Unix(1_700_000_000, 0)
	writeExe(t, exe, "x", t0)
	var logged []string
	w, _ := NewExeWatch(exe, func(f string, a ...any) { logged = append(logged, f) })
	if err := os.Remove(exe); err != nil {
		t.Fatal(err)
	}
	w.Changed()
	for range 3 {
		if c, r := w.Changed(); !c || r {
			t.Fatalf("gone: changed %v relaunch %v", c, r)
		}
	}
	writeExe(t, exe, "new build", t0.Add(time.Hour))
	if c, _ := w.Changed(); c {
		t.Fatal("one check of the new build must not decide")
	}
	if c, r := w.Changed(); !c || !r {
		t.Fatalf("new build: changed %v relaunch %v", c, r)
	}
	w.Changed()
	if len(logged) != 2 {
		t.Fatalf("logged %d lines, want one per verdict: %q", len(logged), logged)
	}
}

// Run keeps checking after a verdict without relaunch: the row stays, and a
// later relaunch verdict makes it return.
func TestRunRelaunchAfterGone(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "cartographer")
	t0 := time.Unix(1_700_000_000, 0)
	writeExe(t, exe, "x", t0)
	w, err := NewExeWatch(exe, nil)
	if err != nil {
		t.Fatal(err)
	}
	f := upgradeEnv()
	d := f.deps()
	d.ExeChanged = w.Changed
	d.OnUpgrade = func() bool { return true }
	out := make(chan Snapshot, 16)
	done := make(chan struct{})
	go func() { Run(context.Background(), d, 0, func(s Snapshot) { out <- s }); close(done) }()
	<-out
	if err := os.Remove(exe); err != nil {
		t.Fatal(err)
	}
	f.ticks <- time.Now()
	f.ticks <- time.Now()
	if s := <-out; !s.Upgraded {
		t.Fatalf("no row: %+v", s)
	}
	select {
	case <-done:
		t.Fatal("Run returned while the path is gone")
	default:
	}
	writeExe(t, exe, "new build", t0.Add(time.Hour))
	f.ticks <- time.Now()
	f.ticks <- time.Now()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after the build came back")
	}
}
