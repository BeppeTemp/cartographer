package audit

// Last use of each principal, derived on demand from the retained segments of
// the log (D2786). Nothing is written on a request path and
// nothing runs in the background: a call folds what changed since the last one.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Use is the latest audited request of a principal.
type Use struct {
	Last time.Time
	Tool string
}

// FoldLastUse folds entries into the last use of each principal and returns the
// oldest timestamp it saw (the zero time for none). The principal credited is
// the token behind a person a trusted proxy named (Via) when set, else
// PrincipalID, so a person behind a proxy credits the proxy token. The latest
// timestamp wins, not the last entry in the chain. An unauthenticated
// completion and a lockout line are not a use, and an entry naming nobody
// credits nobody; all of them still count towards the oldest timestamp.
func FoldLastUse(es []Entry, into map[string]Use) (oldest time.Time) {
	for _, e := range es {
		if !e.Timestamp.IsZero() && (oldest.IsZero() || e.Timestamp.Before(oldest)) {
			oldest = e.Timestamp
		}
		if e.Tool == ToolAuthLockout || (e.Phase == PhaseCompletion && e.Outcome == OutcomeUnauthenticated) {
			continue
		}
		id := e.Via
		if id == "" {
			id = e.PrincipalID
		}
		if id == "" {
			continue
		}
		if cur, ok := into[id]; !ok || e.Timestamp.After(cur.Last) {
			into[id] = Use{Last: e.Timestamp, Tool: e.Tool}
		}
	}
	return oldest
}

func mergeUses(dst, src map[string]Use) {
	for id, u := range src {
		if cur, ok := dst[id]; !ok || u.Last.After(cur.Last) {
			dst[id] = u
		}
	}
}

func earlier(a, b time.Time) time.Time {
	if a.IsZero() || (!b.IsZero() && b.Before(a)) {
		return b
	}
	return a
}

// readEntriesLenient reads a file that may be written to while it is read: a
// final line without its newline that does not parse is a torn write and is
// skipped, any other line that does not parse is an error. A missing file is
// no entries.
func readEntriesLenient(path string) ([]Entry, error) {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("audit: open %s: %w", path, err)
	}
	defer f.Close()
	unterminated := false
	s := bufio.NewScanner(f)
	s.Split(func(data []byte, atEOF bool) (int, []byte, error) {
		adv, tok, err := scanLF(data, atEOF)
		unterminated = tok != nil && adv == len(tok) && bytes.IndexByte(data[:adv], '\n') < 0
		return adv, tok, err
	})
	s.Buffer(make([]byte, 64*1024), maxEntryLine)
	var out []Entry
	for line := 1; s.Scan(); line++ {
		if len(bytes.TrimSpace(s.Bytes())) == 0 {
			continue
		}
		var e Entry
		if err := json.Unmarshal(s.Bytes(), &e); err != nil {
			if unterminated {
				continue
			}
			return nil, fmt.Errorf("audit: parse %s line %d: %w", path, line, err)
		}
		out = append(out, e)
	}
	if err := s.Err(); err != nil {
		return nil, fmt.Errorf("audit: scan %s: %w", path, err)
	}
	return out, nil
}

// LastUseFiles is the offline reader: the last use of each principal over the
// active file and every segment the checkpoint index names that is still
// retained, one resident at a time, and since, the oldest timestamp retained.
// It writes nothing and does not verify the chain. A segment retention removed
// is skipped, a torn final line is skipped. It fails when neither the active
// file nor a segment exists.
func LastUseFiles(path, configuredArchive string) (uses map[string]Use, since time.Time, err error) {
	idx, err := loadCheckpointIndex(checkpointPath(path, configuredArchive))
	if err != nil {
		return nil, time.Time{}, err
	}
	uses = map[string]Use{}
	found := false
	fold := func(file string) error {
		es, err := readEntriesLenient(file)
		if err != nil {
			return err
		}
		if es != nil {
			found = true
		}
		since = earlier(since, FoldLastUse(es, uses))
		return nil
	}
	dir := archiveDir(path, configuredArchive)
	for _, cp := range idx.Segments {
		if err := fold(filepath.Join(dir, cp.Name)); err != nil {
			return nil, time.Time{}, err
		}
	}
	if _, statErr := os.Stat(path); statErr == nil {
		found = true
	}
	if err := fold(path); err != nil {
		return nil, time.Time{}, err
	}
	if !found {
		return nil, time.Time{}, fmt.Errorf("audit: no log at %s", path)
	}
	return uses, since, nil
}

// segmentUse is the fold of one file, valid while the file keeps its size and
// modification time.
type segmentUse struct {
	size   int64
	mtime  time.Time
	uses   map[string]Use
	oldest time.Time
}

// useReader reads one file for the fold: a retained segment (cp set, checked
// against its checkpoint) or the active file's first size bytes. It is a field
// so a test can count the reads.
type useReader func(path string, size int64, cp *Checkpoint) ([]Entry, error)

func defaultUseReader(path string, size int64, cp *Checkpoint) ([]Entry, error) {
	if cp != nil {
		return readSegment(path, *cp)
	}
	return readPrefix(path, size)
}

// LastUse returns the last use of each principal over the retained segments and
// the active file, and since, the oldest timestamp retained. The fold of a
// file is cached by name, size and modification time, so a closed segment is
// read once and the active file only when it grew: a call with nothing new
// reads no file. The append mutex is held only for the snapshot, never while a
// file is read, and nothing is written.
func (l *Log) LastUse() (map[string]Use, time.Time, error) {
	l.useMu.Lock()
	defer l.useMu.Unlock()
	read := l.useRead
	if read == nil {
		read = defaultUseReader
	}
	var lastErr error = errRotating
	for attempt := 0; attempt < 3; attempt++ {
		snap, mtime, err := l.snapshotUse()
		if err != nil {
			return nil, time.Time{}, err
		}
		uses := map[string]Use{}
		var since time.Time
		next := map[string]segmentUse{}
		fold := func(path string, size int64, mtime time.Time, cp *Checkpoint) error {
			if c, ok := l.useCache[path]; ok && c.size == size && c.mtime.Equal(mtime) {
				next[path] = c
			} else {
				es, err := read(path, size, cp)
				if err != nil {
					return err
				}
				if cp == nil && len(es) > 0 && es[len(es)-1].Hash != snap.lastHash {
					return errRotating // the active file was replaced since the snapshot
				}
				c = segmentUse{size: size, mtime: mtime, uses: map[string]Use{}}
				c.oldest = FoldLastUse(es, c.uses)
				next[path] = c
			}
			c := next[path]
			mergeUses(uses, c.uses)
			since = earlier(since, c.oldest)
			return nil
		}
		var err2 error
		for i := range snap.segments {
			cp := snap.segments[i]
			path := filepath.Join(snap.dir, cp.Name)
			fi, err := os.Stat(path)
			if os.IsNotExist(err) {
				continue // retention removed it: only the checkpoint remains
			}
			if err != nil {
				return nil, time.Time{}, fmt.Errorf("audit: stat %s: %w", path, err)
			}
			if err2 = fold(path, fi.Size(), fi.ModTime(), &cp); err2 != nil {
				break
			}
		}
		if err2 == nil && snap.size > 0 {
			err2 = fold(l.path, snap.size, mtime, nil)
		}
		if errors.Is(err2, errSegmentChanged) || errors.Is(err2, errRotating) {
			lastErr = err2 // a rotation ran while we read: start over
			continue
		}
		if err2 != nil {
			return nil, time.Time{}, err2
		}
		l.useCache = next // only the files in the timeline stay cached
		return uses, since, nil
	}
	return nil, time.Time{}, lastErr
}

// snapshotUse is snapshotAfter with the active file's modification time, taken
// under the same mutex as its size.
func (l *Log) snapshotUse() (afterSnapshot, time.Time, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var mtime time.Time
	fi, err := os.Stat(l.path)
	if err != nil && !os.IsNotExist(err) {
		return afterSnapshot{}, time.Time{}, fmt.Errorf("audit: stat active segment: %w", err)
	}
	var size int64
	if fi != nil {
		size, mtime = fi.Size(), fi.ModTime()
	}
	return afterSnapshot{
		segments: append([]Checkpoint(nil), l.index.Segments...),
		dir:      archiveDir(l.path, l.opts.ArchiveDir),
		size:     size,
		lastHash: l.lastHash,
	}, mtime, nil
}
