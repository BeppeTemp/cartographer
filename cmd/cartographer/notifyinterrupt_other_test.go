//go:build !windows

package main

import (
	"bufio"
	"errors"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

// The first Ctrl-C cancels the context of a command that runs a plugin script
// in this process; the default action is back after it, so a second one ends
// the process even when the script has not yielded to look at the context.
func TestNotifyInterruptSecondSignalEndsTheProcess(t *testing.T) {
	if os.Getenv("NOTIFY_INTERRUPT_CHILD") == "1" {
		ctx, stop := notifyInterrupt(os.Interrupt)
		defer stop()
		os.Stdout.WriteString("ready\n")
		<-ctx.Done()
		os.Stdout.WriteString("cancelled\n")
		select {} // a script deaf to the context
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestNotifyInterruptSecondSignalEndsTheProcess$")
	cmd.Env = append(os.Environ(), "NOTIFY_INTERRUPT_CHILD=1")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	sc := bufio.NewScanner(out)
	want := func(line string) {
		t.Helper()
		for sc.Scan() {
			if sc.Text() == line {
				return
			}
		}
		t.Fatalf("the child never wrote %q", line)
	}
	want("ready")
	_ = cmd.Process.Signal(syscall.SIGINT)
	want("cancelled") // the first one only cancelled the context
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	deadline := time.After(20 * time.Second)
	for {
		select {
		case err := <-done:
			var ee *exec.ExitError
			if !errors.As(err, &ee) {
				t.Fatalf("the child ended with %v, want a signal death", err)
			}
			return
		case <-time.After(100 * time.Millisecond):
			_ = cmd.Process.Signal(syscall.SIGINT) // resent: one that lands before the default is back is swallowed
		case <-deadline:
			t.Fatal("a second Ctrl-C did not end the process")
		}
	}
}
