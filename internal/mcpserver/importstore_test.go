package mcpserver

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/execbit"
	"github.com/BeppeTemp/cartographer/internal/kb"
)

var (
	ownerA = importOwner{ID: "token-a"}
	ownerB = importOwner{ID: "token-b"}
)

// importFixture is a git KB with a store whose clock the test moves.
type importFixture struct {
	k   *kb.KB
	st  *importStore
	now *time.Time
	mu  sync.Mutex
}

func newImportFixture(t *testing.T) *importFixture {
	t.Helper()
	k, _ := setupGitKB(t)
	f := &importFixture{k: k}
	start := time.Now()
	f.now = &start
	f.st = f.store()
	return f
}

// store is a second "process": its own value on the same directory.
func (f *importFixture) store() *importStore {
	st := newImportStore(f.k)
	st.now = func() time.Time { f.mu.Lock(); defer f.mu.Unlock(); return *f.now }
	st.sleep = func(time.Duration) {}
	return st
}

func (f *importFixture) advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	*f.now = f.now.Add(d)
}

func staged(id string, ops, bytes int) []importStaged {
	return []importStaged{{ID: id, Kinds: []string{"write"}, Created: true, Hash: "absent", Ops: ops, Bytes: bytes}}
}

func importDirOf(k *kb.KB) string { return filepath.Join(k.Root, ".cartographer", importDirName) }

func TestImportStoreRoundTrip(t *testing.T) {
	t.Parallel()
	f := newImportFixture(t)
	meta, err := f.st.begin(ownerA)
	if err != nil {
		t.Fatal(err)
	}
	ops := json.RawMessage(`[{"op":"write","id":"a/b"}]`)
	if _, err := f.st.addChunk(ownerA, meta.Session, ops, staged("a/b", 1, 10), nil); err != nil {
		t.Fatal(err)
	}
	// Re-staging a/b replaces the earlier entry; the derived counters follow.
	state, err := f.st.addChunk(ownerA, meta.Session, ops, staged("a/b", 2, 30), []string{"a/b"})
	if err != nil {
		t.Fatal(err)
	}
	// The first chunk held only the superseded id: it is gone.
	if len(state.Chunks) != 1 || state.Chunks[0].N != 2 || state.Ops != 2 || state.Bytes != 30 || len(state.Staged) != 1 {
		t.Fatalf("state = %+v", state)
	}
	if string(state.Chunks[0].Ops) != string(ops) { // the surviving chunk
		t.Fatalf("operations not kept as received: %s", state.Chunks[0].Ops)
	}
	if ok, err := f.st.abort(ownerA, meta.Session, false); err != nil || !ok {
		t.Fatalf("abort = %v, %v", ok, err)
	}
	if _, err := os.Lstat(filepath.Join(importDirOf(f.k), meta.Session)); !os.IsNotExist(err) {
		t.Fatalf("session directory remains: %v", err)
	}
	if _, err := f.st.begin(ownerB); err != nil {
		t.Fatalf("a new session after the abort: %v", err)
	}
}

// AC-import-session-11
func TestImportStoreOneSessionPerKBAcrossStores(t *testing.T) {
	t.Parallel()
	f := newImportFixture(t)
	meta, err := f.st.begin(ownerA)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.store().begin(ownerB)
	var ie *importError
	if !errors.As(err, &ie) || ie.Code != "import_session_open" {
		t.Fatalf("second begin = %v", err)
	}
	for _, leak := range []string{ownerA.ID, ownerB.ID, meta.Session} {
		if strings.Contains(err.Error(), leak) {
			t.Fatalf("refusal names %q: %v", leak, err)
		}
	}
	// After the hour the marker is no obstacle.
	f.advance(importSessionTTL + time.Second)
	if _, err := f.store().begin(ownerB); err != nil {
		t.Fatalf("begin after expiry: %v", err)
	}
}

// AC-import-session-12
func TestImportStoreExpiryIsSweptAtMountInGitWrapAndByTimer(t *testing.T) {
	t.Parallel()
	open := func(t *testing.T) (*importFixture, string) {
		f := newImportFixture(t)
		meta, err := f.st.begin(ownerA)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.st.addChunk(ownerA, meta.Session, json.RawMessage(`[]`), staged("a", 1, 1), nil); err != nil {
			t.Fatal(err)
		}
		return f, meta.Session
	}
	gone := func(t *testing.T, k *kb.KB) {
		t.Helper()
		entries, err := os.ReadDir(importDirOf(k))
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Fatalf("files remain: %v", entries)
		}
	}
	t.Run("mount", func(t *testing.T) {
		f, _ := open(t)
		// The process-wide store has the real clock: age the files instead.
		expireOnDisk(t, f.k)
		RegisterKBTools(New("0.1.0-test"), f.k, Deps{})
		gone(t, f.k)
	})
	t.Run("gitwrap", func(t *testing.T) {
		f, _ := open(t)
		expireOnDisk(t, f.k)
		writeWrappedTool(t, f.k, "concept_write", nil)
		gone(t, f.k)
	})
	t.Run("timer", func(t *testing.T) {
		k, _ := setupGitKB(t)
		st := newImportStore(k)
		st.ttl = 150 * time.Millisecond
		meta, err := st.begin(ownerA)
		if err != nil {
			t.Fatal(err)
		}
		_ = meta
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if entries, _ := os.ReadDir(importDirOf(k)); len(entries) == 0 {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal("the timer did not remove the session")
	})
}

// expireOnDisk rewrites the expiry of the session and marker to the past.
func expireOnDisk(t *testing.T, k *kb.KB) {
	t.Helper()
	past := time.Now().Add(-time.Minute).UTC()
	entries, _ := os.ReadDir(importDirOf(k))
	for _, e := range entries {
		p := filepath.Join(importDirOf(k), e.Name())
		if e.IsDir() {
			var m importMeta
			if err := readJSONFile(filepath.Join(p, importMetaName), 1<<16, &m); err != nil {
				t.Fatal(err)
			}
			m.ExpiresAt = past
			data, _ := json.Marshal(m)
			if err := writeLocalStateFileMode(filepath.Join(p, importMetaName), data, 0o600); err != nil {
				t.Fatal(err)
			}
		} else if e.Name() == importMarkerName {
			var m importMarker
			if err := readJSONFile(p, 4096, &m); err != nil {
				t.Fatal(err)
			}
			m.ExpiresAt = past
			data, _ := json.Marshal(m)
			if err := writeLocalStateFileMode(p, data, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// AC-import-session-13
func TestImportStoreForeignPrincipalSeesAnUnknownSession(t *testing.T) {
	t.Parallel()
	f := newImportFixture(t)
	meta, err := f.st.begin(ownerA)
	if err != nil {
		t.Fatal(err)
	}
	via := importOwner{ID: ownerA.ID, Via: "proxy-token"}
	_, foreign := f.st.load(via, meta.Session)
	_, missing := f.st.load(ownerA, "imp-00000000000000000000000000000000")
	_, junk := f.st.load(ownerA, "../x")
	for _, err := range []error{foreign, missing, junk} {
		if !errors.Is(err, errUnknownImportSession) {
			t.Fatalf("err = %v", err)
		}
	}
	if foreign.Error() != missing.Error() {
		t.Fatalf("answers differ: %q vs %q", foreign, missing)
	}
	if _, err := f.st.addChunk(ownerB, meta.Session, json.RawMessage(`[]`), nil, nil); !errors.Is(err, errUnknownImportSession) {
		t.Fatalf("add by a foreign principal = %v", err)
	}
	if _, err := f.st.abort(ownerB, meta.Session, false); !errors.Is(err, errUnknownImportSession) {
		t.Fatalf("abort by a foreign principal = %v", err)
	}
	// Only an admin may abort without the id, and only one the caller names so.
	if _, err := f.st.abort(ownerB, "", false); !errors.Is(err, errUnknownImportSession) {
		t.Fatalf("abort without id by a non-admin = %v", err)
	}
	if ok, err := f.st.abort(ownerB, "", true); err != nil || !ok {
		t.Fatalf("admin abort = %v, %v", ok, err)
	}
}

// AC-import-session-14
func TestImportStoreFilesArePrivate(t *testing.T) {
	t.Parallel()
	if !execbit.Supported || runtime.GOOS == "windows" {
		t.Skip("no POSIX modes on this filesystem")
	}
	f := newImportFixture(t)
	meta, err := f.st.begin(ownerA)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.addChunk(ownerA, meta.Session, json.RawMessage(`[]`), staged("a", 1, 1), nil); err != nil {
		t.Fatal(err)
	}
	check := func(path string, want os.FileMode) {
		t.Helper()
		fi, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := fi.Mode().Perm(); got != want {
			t.Errorf("%s mode = %o, want %o", path, got, want)
		}
	}
	dir := importDirOf(f.k)
	check(dir, 0o700)
	check(filepath.Join(dir, importMarkerName), 0o600)
	check(filepath.Join(dir, meta.Session), 0o700)
	check(filepath.Join(dir, meta.Session, importMetaName), 0o600)
	check(filepath.Join(dir, meta.Session, "chunk-1.json"), 0o600)
}

// AC-import-session-15
func TestImportStoreRefusedWhenLocalStateIsNotIgnored(t *testing.T) {
	t.Parallel()
	f := newImportFixture(t)
	// The state a linked worktree has: nothing excluded .cartographer/.
	exclude := filepath.Join(f.k.Root, ".git", "info", "exclude")
	if err := os.WriteFile(exclude, []byte("# nothing\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := f.st.begin(ownerA)
	var ie *importError
	if !errors.As(err, &ie) || ie.Code != "import_session_unavailable" {
		t.Fatalf("begin = %v", err)
	}
	if _, err := os.Lstat(importDirOf(f.k)); !os.IsNotExist(err) {
		t.Fatalf("a refused begin left %v", err)
	}
}

func TestImportStoreChunksAreNeverCommitted(t *testing.T) {
	t.Parallel()
	f := newImportFixture(t)
	meta, err := f.st.begin(ownerA)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.addChunk(ownerA, meta.Session, json.RawMessage(`[]`), staged("a", 1, 1), nil); err != nil {
		t.Fatal(err)
	}
	if out := gitOut(t, f.k, "status", "--porcelain", "--untracked-files=all"); out != "" {
		t.Fatalf("git sees the staged files: %q", out)
	}
	// A write that follows commits none of them.
	if err := os.WriteFile(filepath.Join(f.k.DataRoot(), "other.md"), []byte("---\ntype: Note\ntitle: Other\n---\n# Other\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeWrappedTool(t, f.k, "concept_write", nil)
	if out := gitOut(t, f.k, "ls-files", ".cartographer"); out != "" {
		t.Fatalf("committed: %q", out)
	}
	if _, err := f.st.load(ownerA, meta.Session); err != nil {
		t.Fatalf("the write removed the session: %v", err)
	}
}

func TestImportStoreRefusesALinkedDirectory(t *testing.T) {
	t.Parallel()
	f := newImportFixture(t)
	target := t.TempDir()
	if err := os.MkdirAll(filepath.Join(f.k.Root, ".cartographer"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, importDirOf(f.k)); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	if _, err := f.st.begin(ownerA); err == nil {
		t.Fatal("begin through a symlinked import/")
	}
	if entries, _ := os.ReadDir(target); len(entries) != 0 {
		t.Fatalf("wrote through the link: %v", entries)
	}
}

// AC-import-session-16
func TestImportStoreConcurrentChunksAddUp(t *testing.T) {
	t.Parallel()
	f := newImportFixture(t)
	meta, err := f.st.begin(ownerA)
	if err != nil {
		t.Fatal(err)
	}
	// Two stores on one directory: no mutex orders them, the chunk numbers do.
	stores := []*importStore{f.store(), f.store()}
	var wg sync.WaitGroup
	errs := make(chan error, 40)
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id := "p/" + string(rune('a'+i%26)) + string(rune('a'+i/26))
			_, err := stores[i%2].addChunk(ownerA, meta.Session, json.RawMessage(`[]`), staged(id, 1, 7), nil)
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	state, err := f.st.load(ownerA, meta.Session)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Chunks) != 40 || state.Ops != 40 || state.Bytes != 280 {
		t.Fatalf("chunks %d ops %d bytes %d", len(state.Chunks), state.Ops, state.Bytes)
	}
	for i, c := range state.Chunks {
		if c.N != i+1 {
			t.Fatalf("chunk numbers are not 1..40: %d at %d", c.N, i)
		}
	}
}

func TestImportStoreLimitsRefuseAWholeChunk(t *testing.T) {
	t.Parallel()
	f := newImportFixture(t)
	meta, _ := f.st.begin(ownerA)
	if _, err := f.st.addChunk(ownerA, meta.Session, json.RawMessage(`[]`), staged("a", 1, importSessionMaxBytes), nil); err != nil {
		t.Fatal(err)
	}
	_, err := f.st.addChunk(ownerA, meta.Session, json.RawMessage(`[]`), staged("b", 1, 1), nil)
	var ie *importError
	if !errors.As(err, &ie) || ie.Code != "import_session_full" {
		t.Fatalf("add past the byte limit = %v", err)
	}
	state, _ := f.st.load(ownerA, meta.Session)
	if len(state.Chunks) != 1 || state.Bytes != importSessionMaxBytes {
		t.Fatalf("a refused chunk was kept: %+v", state)
	}
	// A re-staging that shrinks the page fits again.
	if _, err := f.st.addChunk(ownerA, meta.Session, json.RawMessage(`[]`), staged("a", 1, 5), []string{"a"}); err != nil {
		t.Fatal(err)
	}
}

func TestImportStoreSweepRemovesStraysAndOrphans(t *testing.T) {
	t.Parallel()
	f := newImportFixture(t)
	meta, _ := f.st.begin(ownerA)
	dir := importDirOf(f.k)
	orphan := filepath.Join(dir, "imp-"+strings.Repeat("0", 32))
	if err := os.MkdirAll(orphan, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(orphan, "chunk-1.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.st.sweep() // too young: a writer may be at work
	if _, err := os.Lstat(orphan); err != nil {
		t.Fatalf("a young orphan was removed: %v", err)
	}
	f.advance(2 * importStrayAge)
	f.st.sweep()
	for _, p := range []string{orphan} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Fatalf("%s remains: %v", p, err)
		}
	}
	if _, err := f.st.load(ownerA, meta.Session); err != nil {
		t.Fatalf("the live session went with the strays: %v", err)
	}
}

// The add, change, add loop: each add supersedes the id and the chunk that held
// only that id goes, so the session directory does not grow with the loop.
func TestImportStoreRemovesAChunkEverySupersessionEmpties(t *testing.T) {
	t.Parallel()
	f := newImportFixture(t)
	meta, err := f.st.begin(ownerA)
	if err != nil {
		t.Fatal(err)
	}
	op := json.RawMessage(`[{"op":"write","id":"imp/x"}]`)
	var supersedes []string
	for i := 0; i < 40; i++ {
		s := staged("imp/x", 1, 30)
		s[0].Hash = "h" + strings.Repeat("x", i)
		if _, err := f.st.addChunk(ownerA, meta.Session, op, s, supersedes); err != nil {
			t.Fatalf("add %d: %v", i, err)
		}
		supersedes = []string{"imp/x"}
	}
	chunks, _ := filepath.Glob(filepath.Join(importDirOf(f.k), meta.Session, "chunk-*.json"))
	if len(chunks) != 1 {
		t.Fatalf("%d chunk files after 40 re-stagings of one id", len(chunks))
	}
	state, err := f.st.load(ownerA, meta.Session)
	if err != nil || state.Ops != 1 || len(state.Chunks) != 1 {
		t.Fatalf("state = %+v, %v", state, err)
	}
}

// A chunk a later add only partly supersedes stays, and the files on disk are
// bounded by importSessionMaxDisk whatever the supersessions.
func TestImportStoreBoundsTheChunkFilesOnDisk(t *testing.T) {
	t.Parallel()
	f := newImportFixture(t)
	meta, _ := f.st.begin(ownerA)
	// Two ids per chunk; each later add supersedes one of them, so no chunk empties.
	pad := strings.Repeat("a", 1<<20)
	op := json.RawMessage(`[{"op":"write","id":"imp/p","body":"` + pad + `"},{"op":"write","id":"imp/q"}]`)
	var failed error
	for i := 0; i < 40 && failed == nil; i++ {
		id := "imp/p" + strings.Repeat("0", i%2)
		s := []importStaged{{ID: id, Kinds: []string{"write"}, Hash: "absent", Ops: 1, Bytes: 10}, {ID: "imp/q" + strings.Repeat("0", i), Kinds: []string{"write"}, Hash: "absent", Ops: 1, Bytes: 10}}
		_, failed = f.st.addChunk(ownerA, meta.Session, op, s, nil)
	}
	var ie *importError
	if !errors.As(failed, &ie) || ie.Code != "import_session_full" {
		t.Fatalf("40 chunks of 1 MiB stayed under the disk bound: %v", failed)
	}
	state, _ := f.st.load(ownerA, meta.Session)
	if state.Disk > importSessionMaxDisk {
		t.Fatalf("disk = %d, bound %d", state.Disk, importSessionMaxDisk)
	}
}

// An entry that extends a live one (an expand joining an earlier create) is
// counted once against the limits.
func TestImportStoreCountsAnExtendedEntryOnce(t *testing.T) {
	t.Parallel()
	f := newImportFixture(t)
	meta, _ := f.st.begin(ownerA)
	op := json.RawMessage(`[{"op":"write","id":"imp/x"}]`)
	if _, err := f.st.addChunk(ownerA, meta.Session, op, staged("imp/x", 1, 100), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.addChunk(ownerA, meta.Session, op, staged("imp/y", importSessionMaxOps-2, 100), nil); err != nil {
		t.Fatal(err)
	}
	joined := staged("imp/x", 2, 150) // the earlier operation plus its expand
	after, err := f.st.addChunk(ownerA, meta.Session, json.RawMessage(`[{"op":"expand","id":"imp/x"}]`), joined, nil)
	if err != nil {
		t.Fatalf("a session at %d of %d operations was refused: %v", importSessionMaxOps, importSessionMaxOps, err)
	}
	if after.Ops != importSessionMaxOps || after.Bytes != 250 {
		t.Fatalf("ops %d bytes %d", after.Ops, after.Bytes)
	}
}
