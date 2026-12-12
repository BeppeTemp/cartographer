package audit

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

var useT0 = time.Date(2030, 3, 1, 8, 0, 0, 0, time.UTC)

// useEntry is one audited call as the fold sees it.
func useEntry(id, via, tool string, at time.Duration) Entry {
	return Entry{PrincipalID: id, Via: via, Tool: tool, Timestamp: useT0.Add(at), Phase: PhaseAttempt}
}

// AC-auth-hardening-27: the last use of an id is the latest timestamp (not the
// last entry), a person behind a proxy credits the proxy token, and
// unauthenticated completions and lockout lines credit nobody.
func TestFoldLastUse(t *testing.T) {
	uses := map[string]Use{}
	oldest := FoldLastUse([]Entry{
		useEntry("ci", "", "concept_read", 5*time.Hour),
		useEntry("ci", "", "concept_write", 2*time.Hour), // later in the chain, earlier in time
		useEntry("user:alice", "ci", "search", 7*time.Hour),
		useEntry("user:bob", "", "search", time.Hour),
		useEntry("", "", "concept_read", 30*time.Minute), // names nobody
		{PrincipalID: "ghost", Tool: "concept_read", Phase: PhaseCompletion, Outcome: OutcomeUnauthenticated, Timestamp: useT0.Add(9 * time.Hour)},
		{PrincipalID: "ghost2", Tool: ToolAuthLockout, Phase: PhaseAttempt, Timestamp: useT0.Add(9 * time.Hour)},
	}, uses)
	if got := uses["ci"]; !got.Last.Equal(useT0.Add(7*time.Hour)) || got.Tool != "search" {
		t.Errorf("ci = %+v, want the person's call at +7h credited to it via", got)
	}
	if _, ok := uses["user:alice"]; ok {
		t.Error("a person behind a proxy was credited, not the proxy token")
	}
	if got := uses["user:bob"]; !got.Last.Equal(useT0.Add(time.Hour)) {
		t.Errorf("bob = %+v", got)
	}
	for _, id := range []string{"", "ghost", "ghost2"} {
		if _, ok := uses[id]; ok {
			t.Errorf("%q was credited", id)
		}
	}
	if !oldest.Equal(useT0.Add(30 * time.Minute)) {
		t.Errorf("oldest = %v", oldest)
	}
}

func appendUse(t *testing.T, l *Log, id string, at time.Duration) {
	t.Helper()
	if _, err := l.AppendEvent(Entry{RequestID: newID(), PrincipalID: id, Tool: "concept_read", Phase: PhaseAttempt, Timestamp: useT0.Add(at)}); err != nil {
		t.Fatal(err)
	}
}

// AC-auth-hardening-27 and AC-auth-hardening-29: the offline reader over the active file, rotated
// segments and a segment only the checkpoint remembers, with a torn last line.
func TestLastUseFilesSegmentsRetentionAndTornLine(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.jsonl")
	archive := filepath.Join(dir, "archive")
	l, err := OpenWithOptions(path, Options{MaxBytes: 1, ArchiveDir: archive})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	appendUse(t, l, "tok-a", time.Hour)
	appendUse(t, l, "tok-b", 2*time.Hour)
	appendUse(t, l, "tok-a", 3*time.Hour)
	appendUse(t, l, "tok-c", 4*time.Hour)

	uses, since, err := LastUseFiles(path, archive)
	if err != nil {
		t.Fatal(err)
	}
	if !since.Equal(useT0.Add(time.Hour)) || !uses["tok-a"].Last.Equal(useT0.Add(3*time.Hour)) || !uses["tok-c"].Last.Equal(useT0.Add(4*time.Hour)) || len(uses) != 3 {
		t.Fatalf("uses = %+v since %v", uses, since)
	}

	// Retention removed the oldest segment: it contributes nothing, since moves.
	idx, err := loadCheckpointIndex(checkpointPath(path, archive))
	if err != nil || len(idx.Segments) < 2 {
		t.Fatalf("index: %+v %v", idx, err)
	}
	if err := os.Remove(filepath.Join(archive, idx.Segments[0].Name)); err != nil {
		t.Fatal(err)
	}
	uses, since, err = LastUseFiles(path, archive)
	if err != nil {
		t.Fatal(err)
	}
	if !since.Equal(useT0.Add(2*time.Hour)) || len(uses) != 3 || !uses["tok-a"].Last.Equal(useT0.Add(3*time.Hour)) {
		t.Fatalf("after retention: uses = %+v since %v", uses, since)
	}

	// A torn last line (a write cut short, no newline) is skipped, not an error.
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"timestamp":"2030-03-01T20:00:00Z","principal_id":"tok-d","to`); err != nil {
		t.Fatal(err)
	}
	f.Close()
	uses, _, err = LastUseFiles(path, archive)
	if err != nil {
		t.Fatalf("a torn last line: %v", err)
	}
	if _, ok := uses["tok-d"]; ok || len(uses) != 3 {
		t.Fatalf("the torn line was folded: %+v", uses)
	}

	// A broken line in the middle is an error, not skipped.
	bad := filepath.Join(dir, "bad.jsonl")
	if err := os.WriteFile(bad, []byte("{not json}\n{\"timestamp\":\"2030-03-01T20:00:00Z\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LastUseFiles(bad, filepath.Join(dir, "none")); err == nil {
		t.Fatal("a corrupt middle line was accepted")
	}
	if _, _, err := LastUseFiles(filepath.Join(dir, "missing.jsonl"), filepath.Join(dir, "none")); err == nil {
		t.Fatal("a missing log was not an error")
	}
	if _, err := os.Stat(filepath.Join(dir, "missing.jsonl")); err == nil {
		t.Fatal("the reader created the log")
	}
}

// readCounter wraps the segment reader of a log and counts reads by path.
type readCounter struct {
	mu    sync.Mutex
	reads map[string]int
}

func (c *readCounter) install(l *Log) {
	c.reads = map[string]int{}
	l.useRead = func(path string, size int64, cp *Checkpoint) ([]Entry, error) {
		c.mu.Lock()
		c.reads[path]++
		c.mu.Unlock()
		return defaultUseReader(path, size, cp)
	}
}

func (c *readCounter) take() map[string]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.reads
	c.reads = map[string]int{}
	return out
}

// AC-auth-hardening-28: the cache reads each closed segment once, the active
// file only when it changed, and drops a segment retention removed.
func TestLogLastUseCache(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.jsonl")
	archive := filepath.Join(dir, "archive")
	l, err := OpenWithOptions(path, Options{ArchiveDir: archive})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	var rc readCounter
	rc.install(l)

	appendUse(t, l, "tok-a", time.Hour)
	uses, since, err := l.LastUse()
	if err != nil || !uses["tok-a"].Last.Equal(useT0.Add(time.Hour)) || !since.Equal(useT0.Add(time.Hour)) {
		t.Fatalf("first call: %+v %v %v", uses, since, err)
	}
	if got := rc.take(); len(got) != 1 || got[path] != 1 {
		t.Fatalf("first call reads = %v, want the active file once", got)
	}
	if _, _, err := l.LastUse(); err != nil {
		t.Fatal(err)
	}
	if got := rc.take(); len(got) != 0 {
		t.Fatalf("a call with nothing new read %v", got)
	}
	appendUse(t, l, "tok-b", 2*time.Hour)
	uses, _, _ = l.LastUse()
	if got := rc.take(); len(got) != 1 || got[path] != 1 || len(uses) != 2 {
		t.Fatalf("after one append: reads %v uses %v, want only the active file", got, uses)
	}

	// A rotation: the new closed segment and the new active file are read.
	l.opts.MaxBytes = 1
	appendUse(t, l, "tok-c", 3*time.Hour)
	appendUse(t, l, "tok-d", 4*time.Hour)
	uses, _, err = l.LastUse()
	if err != nil || len(uses) != 4 {
		t.Fatalf("after rotation: %+v %v", uses, err)
	}
	idx, _ := loadCheckpointIndex(checkpointPath(path, archive))
	got := rc.take()
	for p, n := range got {
		if n != 1 {
			t.Errorf("%s read %d times in one call", p, n)
		}
	}
	for _, cp := range idx.Segments {
		if got[filepath.Join(archive, cp.Name)] != 1 {
			t.Errorf("segment %s was not read exactly once: %v", cp.Name, got)
		}
	}
	// Every closed segment is now cached: nothing new, nothing read.
	if _, _, err := l.LastUse(); err != nil {
		t.Fatal(err)
	}
	if got := rc.take(); len(got) != 0 {
		t.Fatalf("closed segments were read again: %v", got)
	}

	// Retention removes a segment: it leaves the cache and since moves.
	first := filepath.Join(archive, idx.Segments[0].Name)
	if err := os.Remove(first); err != nil {
		t.Fatal(err)
	}
	_, since, err = l.LastUse()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := l.useCache[first]; ok || !since.After(useT0.Add(time.Hour)) {
		t.Fatalf("removed segment still cached (%v) or since = %v", ok, since)
	}
	if got := rc.take(); len(got) != 0 {
		t.Fatalf("a removal read %v", got)
	}
}

// AC-auth-hardening-28: (race) LastUse while appends and rotations run.
func TestLogLastUseConcurrentWithAppendsAndRotation(t *testing.T) {
	dir := t.TempDir()
	l, err := OpenWithOptions(filepath.Join(dir, "audit.jsonl"), Options{MaxBytes: 2000, ArchiveDir: filepath.Join(dir, "archive")})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 60; i++ {
			appendUse(t, l, fmt.Sprintf("tok-%d", i%5), time.Duration(i)*time.Minute)
		}
	}()
	for i := 0; i < 40; i++ {
		if _, _, err := l.LastUse(); err != nil {
			t.Fatal(err)
		}
	}
	wg.Wait()
	uses, _, err := l.LastUse()
	if err != nil || len(uses) != 5 {
		t.Fatalf("final: %+v %v", uses, err)
	}
	if want := useT0.Add(59 * time.Minute); !uses["tok-4"].Last.Equal(want) {
		t.Fatalf("tok-4 = %v, want %v", uses["tok-4"].Last, want)
	}
}
