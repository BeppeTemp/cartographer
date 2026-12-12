//go:build unix

package hooks

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestReadBoundedFileRefusesAFIFOWithoutBlocking(t *testing.T) {
	p := filepath.Join(t.TempDir(), "pipe")
	if err := syscall.Mkfifo(p, 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	done := make(chan error, 1)
	go func() { _, err := ReadBoundedFile(p, 10); done <- err }()
	select {
	case err := <-done:
		if fe, ok := err.(*FileError); !ok || fe.Class != FileNotRegular {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("blocked on a FIFO")
	}
}

// AC-token-files-15
func TestReloadCredentialsWithAFIFODoesNotBlock(t *testing.T) {
	r, _, _ := reg(t, nil, Options{})
	cred := filepath.Join(r.dir, "acme.token")
	if err := os.Remove(cred); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(cred, 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- r.ReloadCredentials() }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a FIFO credential must be reported")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ReloadCredentials blocked on a FIFO")
	}
}
