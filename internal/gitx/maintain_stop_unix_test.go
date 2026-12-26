//go:build !windows

package gitx

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/gitx/gitxtest"
)

// A git script stands for a maintenance with a repack under it: the second
// case ignores SIGTERM, and is killed.
func TestMaintainEndsItsProcessGroupWithItsContext(t *testing.T) {
	for name, trap := range map[string]string{"obeys": "", "ignores TERM": "trap '' TERM\n"} {
		t.Run(name, func(t *testing.T) {
			bin := t.TempDir()
			beat := filepath.Join(bin, "beat")
			script := "#!/bin/sh\ncase \"$*\" in *\"maintenance run\"*) ;; *) exit 0 ;; esac\n" + trap +
				"n=0\n(while [ $n -lt 1200 ]; do echo . >> '" + beat + "'; sleep 0.05; n=$((n+1)); done) &\nwait\n"
			if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			result := make(chan error, 1)
			go func() { result <- Maintain(ctx, t.TempDir()) }()

			size := func() int64 {
				fi, err := os.Stat(beat)
				if err != nil {
					return 0
				}
				return fi.Size()
			}
			for end := time.Now().Add(gitxtest.Deadline(30 * time.Second)); size() == 0; time.Sleep(10 * time.Millisecond) {
				if time.Now().After(end) {
					t.Fatal("the maintenance did not start")
				}
			}
			cancel()
			select {
			case err := <-result:
				if !errors.Is(err, context.Canceled) {
					t.Errorf("Maintain = %v, want context.Canceled", err)
				}
			case <-time.After(gitxtest.Deadline(30 * time.Second)):
				t.Fatal("Maintain did not return")
			}
			before := size()
			time.Sleep(500 * time.Millisecond)
			if size() != before {
				t.Error("the child of the maintenance is still running")
			}
		})
	}
}
