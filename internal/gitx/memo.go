package gitx

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/BeppeTemp/cartographer/internal/safewrite"
)

// The answers of git that depend only on files of a clone are remembered for as
// long as those files hold the same bytes (D-new-git-answers-remembered, which
// extends D736): starting a process costs far more than reading them. Contents
// are compared, never dates; dates only refuse to keep an answer when a file
// moved while git was running. Only the folders given to Remember are cached,
// so a temporary clone leaves nothing behind.
//
// A new question lists in its query every file its answer depends on, or is not
// remembered. What git reads outside the clone (the global and system
// configuration, the owner of the folder) is not seen.

// memoFileMax bounds a compared file: over it git is asked.
const memoFileMax = 64 << 10

var (
	memosMu sync.Mutex
	memos   = map[string]*dirMemo{}
	// memoAfterRun is a test seam, called after git answered and before the
	// files are read again.
	memoAfterRun = func() {}
)

type dirMemo struct {
	mu      sync.Mutex
	entries map[string]memoEntry
}

type memoEntry struct {
	sum [sha256.Size]byte
	out string
	err error
}

// Remember starts caching git's answers about the clone at dir.
func Remember(dir string) {
	memosMu.Lock()
	defer memosMu.Unlock()
	if dir = filepath.Clean(dir); memos[dir] == nil {
		memos[dir] = &dirMemo{entries: map[string]memoEntry{}}
	}
}

// Forget undoes Remember and drops the answers.
func Forget(dir string) {
	memosMu.Lock()
	defer memosMu.Unlock()
	delete(memos, filepath.Clean(dir))
}

// query describes one question: its key and what its answer depends on, on top
// of .git/HEAD and .git/config.
type query struct {
	key string
	// no is the exit code that is git's own "no", an answer like a success; 0
	// when the command has none.
	no int
	// remote is set for a question on a remote.
	remote string
	// ref is the full name of the ref asked about, "" for none. Its file and
	// packed-refs are compared.
	ref string
	// symbolicRef says the text of ref, itself a symbolic ref, is the answer.
	symbolicRef bool
	// commit compares the file of the branch HEAD names and packed-refs.
	commit bool
	// counts compares what changes a walk of the history.
	counts bool
}

type fileState struct {
	sum   [sha256.Size]byte
	infos []os.FileInfo // one per file, nil for a missing one
}

// ask returns the remembered answer to q about dir, or runs git. Only a success
// or git's own "no" is kept, and only when no compared file moved meanwhile.
func ask(dir string, q query, run func() (string, error)) (string, error) {
	memosMu.Lock()
	m := memos[filepath.Clean(dir)]
	memosMu.Unlock()
	if m == nil {
		return run()
	}
	before, ok := readState(dir, q)
	if !ok {
		return run()
	}
	m.mu.Lock()
	e, hit := m.entries[q.key]
	m.mu.Unlock()
	if hit && e.sum == before.sum {
		return e.out, e.err
	}
	out, err := run()
	memoAfterRun()
	var exit *exec.ExitError
	if err != nil && (q.no == 0 || !errors.As(err, &exit) || exit.ExitCode() != q.no) {
		return out, err
	}
	after, ok := readState(dir, q)
	if ok && after.sum == before.sum && sameFiles(before.infos, after.infos) {
		m.mu.Lock()
		m.entries[q.key] = memoEntry{sum: before.sum, out: out, err: err}
		m.mu.Unlock()
	}
	return out, err
}

func sameFiles(a, b []os.FileInfo) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] == nil || b[i] == nil {
			if a[i] != nil || b[i] != nil {
				return false
			}
			continue
		}
		if !os.SameFile(a[i], b[i]) || !a[i].ModTime().Equal(b[i].ModTime()) {
			return false
		}
	}
	return true
}

// plainRefName reports whether name is a full ref name with no revision syntax,
// safe to join to .git.
func plainRefName(name string) bool {
	return strings.HasPrefix(name, "refs/") && filepath.IsLocal(name) &&
		!strings.ContainsAny(name, "~^:?*[\\ ") && !strings.Contains(name, "..") &&
		!strings.Contains(name, "@{") && !strings.Contains(name, "//") &&
		!strings.HasSuffix(name, "/") && !strings.HasSuffix(name, ".")
}

// readState reads the files q's answer depends on. ok is false when git must be
// asked: a layout or a file the comparison cannot vouch for.
func readState(dir string, q query) (st fileState, ok bool) {
	gitDir := filepath.Join(dir, ".git")
	for _, d := range []string{gitDir, filepath.Join(gitDir, "objects"), filepath.Join(gitDir, "refs")} {
		if fi, err := os.Lstat(d); err != nil || !fi.IsDir() {
			return st, false
		}
	}
	absent := []string{"reftable", "commondir"}
	if q.remote != "" {
		if !filepath.IsLocal(q.remote) {
			return st, false
		}
		absent = append(absent, "remotes/"+q.remote, "branches/"+q.remote)
	}
	if q.counts {
		absent = append(absent, "refs/replace")
	}
	for _, name := range absent {
		if _, err := os.Lstat(filepath.Join(gitDir, filepath.FromSlash(name))); !errors.Is(err, fs.ErrNotExist) {
			return st, false
		}
	}

	h := sha256.New()
	// read adds a file to the state; a missing one is not an empty one.
	read := func(name string) ([]byte, bool) {
		path := filepath.Join(gitDir, filepath.FromSlash(name))
		info, err := os.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			st.infos = append(st.infos, nil)
			fmt.Fprintf(h, "%s\x00-\x00", name)
			return nil, true
		}
		if err != nil {
			return nil, false
		}
		// On Windows the file's identity is loaded at the first SameFile: load
		// it now, not when the path may name another file.
		os.SameFile(info, info)
		// The reader lets git rename over the file meanwhile (Windows).
		data, _, err := safewrite.ReadRegularNoFollow(gitDir, path, memoFileMax)
		if err != nil {
			return nil, false
		}
		st.infos = append(st.infos, info)
		fmt.Fprintf(h, "%s\x00+%d\x00", name, len(data))
		h.Write(data)
		return data, true
	}
	symbolic := func(data []byte) bool { return bytes.HasPrefix(data, []byte("ref:")) }

	head, ok := read("HEAD")
	if !ok || head == nil {
		return st, false
	}
	config, ok := read("config")
	if !ok {
		return st, false
	}
	lower := bytes.ToLower(config)
	for _, word := range []string{"[include", "worktreeconfig", "refstorage"} {
		if bytes.Contains(lower, []byte(word)) {
			return st, false
		}
	}
	if rest, isRef := strings.CutPrefix(string(head), "ref:"); isRef {
		branch := strings.TrimSpace(rest)
		if !plainRefName(branch) {
			return st, false
		}
		if q.commit {
			data, ok := read(branch)
			if !ok || symbolic(data) {
				return st, false
			}
		} else {
			// Only whether it is a symbolic ref matters: not part of the state.
			data, _, err := safewrite.ReadRegularNoFollow(gitDir, filepath.Join(gitDir, filepath.FromSlash(branch)), memoFileMax)
			if err != nil && !errors.Is(err, fs.ErrNotExist) || symbolic(data) {
				return st, false
			}
		}
	}
	if q.ref != "" {
		if !plainRefName(q.ref) {
			return st, false
		}
		data, ok := read(q.ref)
		if !ok || symbolic(data) && !q.symbolicRef {
			return st, false
		}
	}
	if q.commit || q.ref != "" {
		packed, ok := read("packed-refs")
		if !ok || q.counts && bytes.Contains(packed, []byte("refs/replace/")) {
			return st, false
		}
	}
	if q.counts {
		for _, name := range []string{"shallow", "info/grafts"} {
			if _, ok := read(name); !ok {
				return st, false
			}
		}
	}
	h.Sum(st.sum[:0])
	return st, true
}

// verifyRef is `rev-parse --verify --quiet` of a full ref name: its commit, or
// an exit 1 when there is no such ref.
func verifyRef(dir, ref string) (string, error) {
	return ask(dir, query{key: "verify " + ref, no: 1, ref: ref, commit: true}, func() (string, error) {
		return runGit(dir, "rev-parse", "--verify", "--quiet", ref)
	})
}
