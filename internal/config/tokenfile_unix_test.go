//go:build !windows

package config

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// AC-token-files-15: a FIFO as token_file is refused as not_regular without
// being opened (an open for reading would block for ever, no writer).
func TestReadTokenFileNeverOpensAFIFO(t *testing.T) {
	p := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(p, 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	done := make(chan string, 1)
	go func() { _, class := ReadTokenFile(p); done <- class }()
	select {
	case class := <-done:
		if class != "not_regular" {
			t.Errorf("class = %q", class)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ReadTokenFile blocked on a FIFO")
	}
}
