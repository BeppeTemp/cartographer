package gitx

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// traced is one git process of a GIT_TRACE2_EVENT directory.
type traced struct {
	argv   []string
	exited bool
}

// readTrace lists the processes git traced into dir, children included.
func readTrace(t *testing.T, dir string) []traced {
	t.Helper()
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var all []traced
	for _, f := range files {
		fh, err := os.Open(filepath.Join(dir, f.Name()))
		if err != nil {
			t.Fatal(err)
		}
		var p traced
		sc := bufio.NewScanner(fh)
		sc.Buffer(nil, 1<<20)
		for sc.Scan() {
			var ev struct {
				Event string   `json:"event"`
				Argv  []string `json:"argv"`
			}
			if json.Unmarshal(sc.Bytes(), &ev) != nil {
				continue
			}
			switch ev.Event {
			case "start":
				p.argv = ev.Argv
			case "child_start":
				all = append(all, traced{argv: ev.Argv, exited: true})
			case "atexit":
				p.exited = true
			}
		}
		fh.Close()
		all = append(all, p)
	}
	return all
}

func startsMaintenance(p traced) bool {
	return slices.Contains(p.argv, "maintenance")
}

func writeAndCommit(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Commit(dir, name, "user", "user@example.com"); err != nil {
		t.Fatal(err)
	}
}

// AC-rebase-left-open-1
func TestServerGitStartsNoMaintenance(t *testing.T) {
	// Not parallel: QuietGit's settings would hide the defect.
	t.Setenv("GIT_CONFIG_COUNT", "0")
	base := t.TempDir()
	bare, dir := filepath.Join(base, "bare.git"), filepath.Join(base, "work")
	mustGit(t, base, "init", "--bare", "-b", "main", bare)
	mustGit(t, base, "clone", bare, dir)
	writeAndCommit(t, dir, "a")
	mustGit(t, dir, "push", "origin", "HEAD:main")
	other := filepath.Join(base, "other")
	mustGit(t, base, "clone", bare, other)
	writeAndCommit(t, other, "b")
	mustGit(t, other, "push", "origin", "HEAD:main")

	trace := t.TempDir()
	t.Setenv("GIT_TRACE2_EVENT", trace)
	writeAndCommit(t, dir, "c")
	if err := Fetch(dir, "origin"); err != nil {
		t.Fatal(err)
	}
	if err := RebaseOntoAutostash(dir, "origin", "main"); err != nil {
		t.Fatal(err)
	}
	procs := readTrace(t, trace)
	if len(procs) == 0 {
		t.Fatal("no git process traced")
	}
	for _, p := range procs {
		if startsMaintenance(p) {
			t.Errorf("maintenance started: %s", strings.Join(p.argv, " "))
		}
	}
}

// AC-rebase-left-open-2
func TestMaintainPacksInTheForeground(t *testing.T) {
	t.Setenv("GIT_CONFIG_COUNT", "0")
	dir := t.TempDir()
	mustGit(t, dir, "init", "-b", "main")
	mustGit(t, dir, "config", "gc.auto", "1")
	mustGit(t, dir, "config", "maintenance.geometric-repack.auto", "1")
	// gc --auto estimates the loose objects from one folder, objects/17: enough
	// of them must land there.
	for i := range 1500 {
		name := filepath.Join(dir, "f"+strconv.Itoa(i))
		if err := os.WriteFile(name, []byte(strconv.Itoa(i)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeAndCommit(t, dir, "a")
	before := mustGit(t, dir, "count-objects", "-v")

	trace := t.TempDir()
	t.Setenv("GIT_TRACE2_EVENT", trace)
	if err := Maintain(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
	// Read before the next git command adds to the trace.
	procs := readTrace(t, trace)
	for _, p := range procs {
		if !p.exited {
			t.Errorf("still running after Maintain: %s", strings.Join(p.argv, " "))
		}
	}
	t.Setenv("GIT_TRACE2_EVENT", "")
	after := mustGit(t, dir, "count-objects", "-v")
	if !strings.Contains(after, "count: 0\n") {
		t.Errorf("loose objects not packed:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

func TestMaintainClearsAnOldMaintenanceLock(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		age  time.Duration
		stay bool
	}{{25 * time.Hour, false}, {time.Minute, true}} {
		dir := t.TempDir()
		mustGit(t, dir, "init", "-b", "main")
		lock := filepath.Join(dir, ".git", "objects", "maintenance.lock")
		if err := os.WriteFile(lock, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		at := time.Now().Add(-tc.age)
		if err := os.Chtimes(lock, at, at); err != nil {
			t.Fatal(err)
		}
		if err := Maintain(context.Background(), dir); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(lock); (err == nil) != tc.stay {
			t.Errorf("lock aged %s: stays=%v, want %v", tc.age, err == nil, tc.stay)
		}
	}
}
