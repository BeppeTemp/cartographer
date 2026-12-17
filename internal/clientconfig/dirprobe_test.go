package clientconfig

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"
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
		if !strings.Contains(u.Reason, "cannot be read") || !strings.Contains(u.Reason, "no answer after") || !strings.Contains(u.Reason, GrantAccessHint) {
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
