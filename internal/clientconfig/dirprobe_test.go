package clientconfig

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/repoindex"
)

// blockedDir is a fake directory whose open never answers until released.
type blockedDir struct{ closed *atomic.Int32 }

func (blockedDir) Readdirnames(int) ([]string, error) { return nil, nil }
func (b blockedDir) Close() error                     { b.closed.Add(1); return nil }

// #2866: an open(2) that never answers (a macOS consent prompt nobody sees)
// must not hold sync, and the clone is reported unreadable with the hint.
func TestDeriveBindings_BlockedProbeIsBoundedAndSharesTheDeadline(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	withFakeRemote(t, map[string]string{a: "example.com/org/a", b: "example.com/org/b"})

	release := make(chan struct{})
	var closed, ended atomic.Int32
	prevOpen, prevTO, prevWait := openDirFn, dirProbeTimeout, dirProbeStalledWait
	openDirFn = func(string) (interface {
		Readdirnames(int) ([]string, error)
		Close() error
	}, error) {
		defer ended.Add(1)
		<-release
		return blockedDir{&closed}, nil
	}
	dirProbeTimeout, dirProbeStalledWait = 400*time.Millisecond, 20*time.Millisecond
	dirProbeStalled.Store(false)
	t.Cleanup(func() {
		openDirFn, dirProbeTimeout, dirProbeStalledWait = prevOpen, prevTO, prevWait
		dirProbeStalled.Store(false)
	})

	decls := []DeclaredRepo{
		{KB: "kb-a", Key: "a", Remote: "example.com/org/a"},
		{KB: "kb-a", Key: "b", Remote: "example.com/org/b"},
	}
	out, bad := DeriveBindings(decls, func(d DeclaredRepo) (string, error) {
		if d.Key == "a" {
			return a, nil
		}
		return b, nil
	})
	if len(out) != 0 || len(bad) != 2 {
		t.Fatalf("out=%+v bad=%+v", out, bad)
	}
	for _, u := range bad {
		if !strings.Contains(u.Reason, "cannot be read") || !strings.Contains(u.Reason, "no answer after") || !strings.Contains(u.Reason, timeoutMessage(runtime.GOOS, 0)[len("no answer after 0s"):]) {
			t.Fatalf("reason = %q", u.Reason)
		}
	}
	// The shared deadline, structurally: the first probe waited the full
	// timeout, the second only the stalled wait (no wall-clock bound).
	if !strings.Contains(bad[0].Reason, "no answer after "+dirProbeTimeout.String()) {
		t.Fatalf("first reason = %q, want the full timeout", bad[0].Reason)
	}
	if !strings.Contains(bad[1].Reason, "no answer after "+dirProbeStalledWait.String()) {
		t.Fatalf("second reason = %q, want the stalled wait", bad[1].Reason)
	}
	if !dirProbeStalled.Load() {
		t.Fatal("the stalled flag is not set after a timeout")
	}

	close(release)
	deadline := time.Now().Add(5 * time.Second)
	for closed.Load() != 2 || ended.Load() != 2 {
		if time.Now().After(deadline) {
			t.Fatalf("goroutines did not end: closed=%d ended=%d", closed.Load(), ended.Load())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// #2874: the privacy prompt and the macOS settings are named on macOS only.
func TestAccessWording_PerOS(t *testing.T) {
	d := 10 * time.Second
	for _, tc := range []struct {
		goos        string
		mac         bool
		hint, tmout string
	}{
		{"darwin", true, accessHint("darwin"), timeoutMessage("darwin", d)},
		{"linux", false, accessHint("linux"), timeoutMessage("linux", d)},
		{"windows", false, accessHint("windows"), timeoutMessage("windows", d)},
	} {
		for _, m := range []string{tc.hint, tc.tmout} {
			for _, w := range []string{"macOS", "Files and Folders", "Full Disk Access"} {
				if strings.Contains(m, w) != tc.mac {
					t.Errorf("%s: %q contains %q = %v, want %v", tc.goos, m, w, !tc.mac, tc.mac)
				}
			}
		}
		if strings.Contains(tc.tmout, "privacy prompt") != tc.mac {
			t.Errorf("%s: timeout %q", tc.goos, tc.tmout)
		}
		if !tc.mac {
			if !strings.Contains(tc.hint, "permissions") || !strings.Contains(tc.tmout, "unreachable network or removable mount") {
				t.Errorf("%s: hint %q, timeout %q", tc.goos, tc.hint, tc.tmout)
			}
		}
	}
}

// #2883: a search root whose open never answers is skipped with the probe's
// warning, the next root is still scanned.
func TestScan_BlockedSearchRootIsSkippedWithWarning(t *testing.T) {
	blocked, ok := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(ok, "r", ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	prevOpen, prevTO, prevWait := openDirFn, dirProbeTimeout, dirProbeStalledWait
	openDirFn = func(dir string) (interface {
		Readdirnames(int) ([]string, error)
		Close() error
	}, error) {
		if dir == blocked {
			<-release
		}
		return blockedDir{&atomic.Int32{}}, nil
	}
	dirProbeTimeout, dirProbeStalledWait = 200*time.Millisecond, 20*time.Millisecond
	dirProbeStalled.Store(false)
	t.Cleanup(func() {
		close(release)
		openDirFn, dirProbeTimeout, dirProbeStalledWait = prevOpen, prevTO, prevWait
		dirProbeStalled.Store(false)
	})
	start := time.Now()
	_, warnings, err := repoindex.Scan([]string{blocked, ok}, 2)
	if err != nil || time.Since(start) > 5*time.Second {
		t.Fatalf("err=%v after %v", err, time.Since(start))
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], blocked) || !strings.Contains(warnings[0], "no answer after "+dirProbeTimeout.String()) {
		t.Fatalf("warnings = %q", warnings)
	}
}
