//go:build unix

package main

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/hooks"
)

// AC-token-files-15: a FIFO as a token file or a hook credential never blocks
// the reloader's tick.
func TestPollReturnsPromptlyOnFIFOs(t *testing.T) {
	r, _, _, tok := fileFixture(t, "")
	reloadLog(t)
	reg, dir, _ := hookFixture(t)
	r.hooks = reg
	r.rebase()
	cred := filepath.Join(dir, "acme.token")
	for _, p := range []string{tok, cred} {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
		if err := syscall.Mkfifo(p, 0o600); err != nil {
			t.Skipf("mkfifo: %v", err)
		}
	}
	done := make(chan struct{})
	go func() { r.poll(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("poll blocked on a FIFO")
	}
	if _, err := hooks.ReadBoundedFile(tok, 4096); err == nil {
		t.Error("a FIFO must be refused")
	}
}
