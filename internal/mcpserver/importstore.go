package mcpserver

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/kb"
)

// The store of pending import sessions: operations staged in chunks under
// <root>/.cartographer/import/ (local state, never committed), until one commit
// applies them. It knows nothing of tools or of the KB lock. import/open is the
// O_EXCL marker of the KB's one session; import/<session>/session.json is
// written once; import/<session>/chunk-<n>.json is one `add`, whole or absent.
// Processes can share a clone (D155), so the marker and the chunk numbers are
// claimed on the filesystem and the staged index and counters are derived by
// reading the chunks, never kept in a file two processes would race on. The
// directories are 0700 and the files 0600; every time is the server's clock.

const (
	// importSessionTTL runs from `begin`; an `add` does not extend it.
	importSessionTTL = time.Hour
	// What a session holds: live operations, content bytes, chunk files.
	importSessionMaxOps    = 5000
	importSessionMaxBytes  = 64 << 20
	importSessionMaxChunks = 1000

	importDirName    = "import"
	importMarkerName = "open"
	importMetaName   = "session.json"
	// importStrayAge: a directory without session.json younger than this may
	// belong to a writer still at work.
	importStrayAge = time.Minute
	// A chunk number taken by another process is temporary: the claim waits a
	// little longer each try, then answers a retryable error.
	importChunkTries   = 8
	importChunkBackoff = 5 * time.Millisecond
)

// errUnknownImportSession is the answer for a missing, expired or foreign
// session alike: an id is no oracle.
var errUnknownImportSession = errors.New("unknown import session")

// importError is a refusal `<code>: <message>`; RetryAfter is set on a
// condition that can be temporary.
type importError struct {
	Code, Msg  string
	RetryAfter time.Duration
}

func (e *importError) Error() string {
	if e.RetryAfter > 0 {
		return fmt.Sprintf("%s: %s (retry in %ds)", e.Code, e.Msg, int(e.RetryAfter.Seconds()+0.5))
	}
	return e.Code + ": " + e.Msg
}

// importOwner is the principal a session is bound to.
type importOwner struct {
	ID  string `json:"id"`
	Via string `json:"via,omitempty"`
}

type importMeta struct {
	Session   string      `json:"session"`
	Owner     importOwner `json:"owner"`
	OpenedAt  time.Time   `json:"opened_at"`
	ExpiresAt time.Time   `json:"expires_at"`
}

// importMarker is import/open.
type importMarker struct {
	Session   string    `json:"session"`
	ExpiresAt time.Time `json:"expires_at"`
}

// importStaged is what one `add` staged for one id: Hash is the live page's
// content hash then, or "absent"; Ops and Bytes what the id carries.
type importStaged struct {
	ID       string   `json:"id"`
	Kinds    []string `json:"kinds"`
	Created  bool     `json:"created,omitempty"`
	Expanded bool     `json:"expanded,omitempty"`
	Hash     string   `json:"hash"`
	Ops      int      `json:"ops"`
	Bytes    int      `json:"bytes"`
}

// importChunk is one `add`: the operations as received, what they staged, the
// ids whose earlier staging they replace.
type importChunk struct {
	N          int             `json:"n"`
	Ops        json.RawMessage `json:"ops"`
	Staged     []importStaged  `json:"staged"`
	Supersedes []string        `json:"supersedes,omitempty"`
}

// importState is a session as the chunks derive it.
type importState struct {
	Meta   importMeta
	Chunks []importChunk
	// Staged is the live index after the supersessions; Ops and Bytes its sums.
	Staged map[string]importStaged
	Ops    int
	Bytes  int
}

type importStore struct {
	k     *kb.KB
	now   func() time.Time
	ttl   time.Duration
	sleep func(time.Duration) // between chunk claims; a test replaces it
	mu    sync.Mutex          // orders this process only, no guard across processes
	timer *time.Timer
}

func newImportStore(k *kb.KB) *importStore {
	return &importStore{k: k, now: time.Now, ttl: importSessionTTL, sleep: time.Sleep}
}

var importStores sync.Map // KB root -> *importStore

// importStoreFor is the KB's store for this process: one mutex and one timer.
func importStoreFor(k *kb.KB) *importStore {
	if v, ok := importStores.Load(k.Root); ok {
		return v.(*importStore)
	}
	v, _ := importStores.LoadOrStore(k.Root, newImportStore(k))
	return v.(*importStore)
}

// sweepImports removes what expired (one ReadDir): at mount, before every write
// handler and on every session call.
func sweepImports(k *kb.KB) { importStoreFor(k).sweep() }

func (st *importStore) dir() string { return filepath.Join(st.k.Root, ".cartographer", importDirName) }

func (st *importStore) sessionDir(id string) string { return filepath.Join(st.dir(), id) }

// checkDir refuses a link on the import directory or its parent.
func (st *importStore) checkDir() error {
	for _, p := range []string{filepath.Join(st.k.Root, ".cartographer"), st.dir()} {
		if fi, err := os.Lstat(p); err == nil && fi.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("%s is a symlink, refusing to use it", p)
		}
	}
	return nil
}

// mkdirPrivate creates dir (and its parents) 0700 and refuses a link.
func mkdirPrivate(dir string) error {
	err := os.MkdirAll(dir, 0o700)
	if fi, serr := os.Lstat(dir); err == nil && (serr != nil || !fi.IsDir() || fi.Mode()&fs.ModeSymlink != 0) {
		err = fmt.Errorf("%s is not a plain directory, refusing to use it", dir)
	}
	return err
}

// readJSONFile reads a regular file of at most max bytes into v.
func readJSONFile(path string, max int64, v interface{}) error {
	fi, err := os.Lstat(path)
	if err == nil && (!fi.Mode().IsRegular() || fi.Size() > max) {
		err = fmt.Errorf("%s is not a plain file of a size this store wrote", path)
	}
	if err != nil {
		return err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}

func newImportSessionID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "imp-" + hex.EncodeToString(b), nil
}

// validImportSessionID guards the one id that becomes a path segment.
func validImportSessionID(id string) bool {
	if !strings.HasPrefix(id, "imp-") || len(id) != 4+32 {
		return false
	}
	_, err := hex.DecodeString(id[4:])
	return err == nil
}

// begin opens the KB's one session for owner. It refuses a KB whose local state
// git would commit: with .git a file (a linked worktree) nothing excluded
// .cartographer/, and the next external-changes commit would take the chunks
// in. A KB that is not a git repository commits nothing and skips the check.
func (st *importStore) begin(owner importOwner) (importMeta, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.sweepLocked()
	if err := st.checkDir(); err != nil {
		return importMeta{}, &importError{Code: "import_session_unavailable", Msg: err.Error()}
	}
	if gitx.IsRepo(st.k.Root) {
		ignored, err := gitx.IgnoredPaths(st.k.Root, []string{".cartographer/" + importDirName + "/" + importMarkerName})
		if err != nil {
			// git did not answer: that can pass.
			return importMeta{}, &importError{Code: "import_session_busy", Msg: "could not check the KB's ignore rules", RetryAfter: 5 * time.Second}
		}
		if len(ignored) == 0 {
			return importMeta{}, &importError{Code: "import_session_unavailable", Msg: "the KB's local state is not git-ignored here"}
		}
	}
	if err := mkdirPrivate(st.dir()); err != nil {
		return importMeta{}, &importError{Code: "import_session_unavailable", Msg: err.Error()}
	}
	id, err := newImportSessionID()
	if err != nil {
		return importMeta{}, err
	}
	now := st.now()
	meta := importMeta{Session: id, Owner: owner, OpenedAt: now.UTC(), ExpiresAt: now.Add(st.ttl).UTC()}
	marker, _ := json.Marshal(importMarker{Session: id, ExpiresAt: meta.ExpiresAt})
	mp := filepath.Join(st.dir(), importMarkerName)
	f, err := os.OpenFile(mp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			var cur importMarker
			_ = readJSONFile(mp, 4096, &cur)
			return importMeta{}, &importError{Code: "import_session_open", Msg: "an import session is already open on this KB (expires " + cur.ExpiresAt.Format(time.RFC3339) + ")"}
		}
		return importMeta{}, err
	}
	_, err = f.Write(marker)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = mkdirPrivate(st.sessionDir(id))
	}
	if err == nil {
		data, _ := json.Marshal(meta)
		err = writeLocalStateFileMode(filepath.Join(st.sessionDir(id), importMetaName), data, 0o600)
	}
	if err != nil {
		os.Remove(mp)
		os.RemoveAll(st.sessionDir(id))
		return importMeta{}, err
	}
	st.armLocked(meta.ExpiresAt)
	return meta, nil
}

// load reads a session for owner. A missing, expired or foreign session is
// the same answer.
func (st *importStore) load(owner importOwner, id string) (*importState, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.sweepLocked()
	return st.loadLocked(owner, id)
}

func (st *importStore) loadLocked(owner importOwner, id string) (*importState, error) {
	dir := st.sessionDir(id)
	var meta importMeta
	if !validImportSessionID(id) || st.checkDir() != nil || readJSONFile(filepath.Join(dir, importMetaName), 64<<10, &meta) != nil ||
		meta.Owner != owner || meta.Session != id || !st.now().Before(meta.ExpiresAt) {
		return nil, errUnknownImportSession
	}
	chunks, err := readImportChunks(dir)
	if err != nil {
		return nil, err
	}
	state := &importState{Meta: meta, Chunks: chunks, Staged: map[string]importStaged{}}
	for _, c := range chunks {
		for _, sid := range c.Supersedes {
			delete(state.Staged, sid)
		}
		for _, e := range c.Staged {
			state.Staged[e.ID] = e
		}
	}
	for _, e := range state.Staged {
		state.Ops += e.Ops
		state.Bytes += e.Bytes
	}
	return state, nil
}

func readImportChunks(dir string) ([]importChunk, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var chunks []importChunk
	for _, e := range entries {
		if ok, _ := filepath.Match("chunk-*.json", e.Name()); !ok {
			continue
		}
		var c importChunk
		if err := readJSONFile(filepath.Join(dir, e.Name()), 2*importSessionMaxBytes+(1<<20), &c); err != nil {
			return nil, fmt.Errorf("import_session_corrupt: %s", e.Name())
		}
		chunks = append(chunks, c)
	}
	sort.Slice(chunks, func(i, j int) bool { return chunks[i].N < chunks[j].N })
	return chunks, nil
}

// addChunk stages one `add`; a chunk past the limits is refused whole. Two
// processes adding at once may pass the limits together: the commit's whole-set
// preflight is the authority.
func (st *importStore) addChunk(owner importOwner, id string, ops json.RawMessage, staged []importStaged, supersedes []string) (*importState, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.sweepLocked()
	state, err := st.loadLocked(owner, id)
	if err != nil {
		return nil, err
	}
	liveOps, liveBytes := state.Ops, state.Bytes
	for _, s := range supersedes {
		if e, ok := state.Staged[s]; ok {
			liveOps -= e.Ops
			liveBytes -= e.Bytes
		}
	}
	for _, e := range staged {
		liveOps += e.Ops
		liveBytes += e.Bytes
	}
	if liveOps > importSessionMaxOps || liveBytes > importSessionMaxBytes || len(state.Chunks) >= importSessionMaxChunks {
		return nil, &importError{Code: "import_session_full", Msg: fmt.Sprintf("the session holds at most %d operations, %d bytes and %d chunks", importSessionMaxOps, importSessionMaxBytes, importSessionMaxChunks)}
	}
	dir := st.sessionDir(id)
	next := 1
	if n := len(state.Chunks); n > 0 {
		next = state.Chunks[n-1].N + 1
	}
	wait := importChunkBackoff
	for try := 0; try < importChunkTries; try++ {
		chunk := importChunk{N: next, Ops: ops, Staged: staged, Supersedes: supersedes}
		data, err := json.Marshal(chunk)
		if err != nil {
			return nil, err
		}
		err = createExclusive(filepath.Join(dir, "chunk-"+strconv.Itoa(next)+".json"), data)
		if err == nil {
			return st.loadLocked(owner, id)
		}
		if !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
		// Another process took this number: look at the next one, a little later.
		next++
		st.sleep(wait)
		wait *= 2
	}
	return nil, &importError{Code: "import_session_busy", Msg: "another writer is adding to the session", RetryAfter: time.Second}
}

// createExclusive writes path whole or not at all, never over a file: a private
// temporary is hard-linked to it, which fails with ErrExist when it is taken.
func createExclusive(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(name, 0o600); err != nil {
		return err
	}
	return os.Link(name, path)
}

// abort removes owner's session. An admin may name none: it removes the KB's
// open one, whoever opened it, so a lost id cannot lock the KB for the hour.
func (st *importStore) abort(owner importOwner, id string, admin bool) (bool, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.sweepLocked()
	if id == "" {
		if !admin {
			return false, errUnknownImportSession
		}
		var m importMarker
		if readJSONFile(filepath.Join(st.dir(), importMarkerName), 4096, &m) != nil || !validImportSessionID(m.Session) {
			return false, nil
		}
		return true, st.removeLocked(m.Session)
	}
	if _, err := st.loadLocked(owner, id); err != nil {
		return false, err
	}
	return true, st.removeLocked(id)
}

func (st *importStore) removeLocked(id string) error {
	if st.checkDir() != nil {
		return nil
	}
	err := os.RemoveAll(st.sessionDir(id))
	// The marker goes last: no second session opens over a directory still
	// being removed.
	var m importMarker
	if readJSONFile(filepath.Join(st.dir(), importMarkerName), 4096, &m) == nil && m.Session == id {
		os.Remove(filepath.Join(st.dir(), importMarkerName))
	}
	return err
}

func (st *importStore) sweep() {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.sweepLocked()
}

// sweepLocked removes expired sessions, an expired marker and strays old enough
// to belong to no live writer, and re-arms the timer for the survivor.
func (st *importStore) sweepLocked() {
	if st.checkDir() != nil {
		return
	}
	entries, err := os.ReadDir(st.dir())
	if err != nil {
		return
	}
	now := st.now()
	var m importMarker
	haveMarker := readJSONFile(filepath.Join(st.dir(), importMarkerName), 4096, &m) == nil
	var survivor time.Time
	for _, e := range entries {
		path := filepath.Join(st.dir(), e.Name())
		if e.Name() == importMarkerName {
			continue
		}
		var meta importMeta
		if !e.IsDir() || readJSONFile(filepath.Join(path, importMetaName), 64<<10, &meta) != nil {
			if fi, err := e.Info(); err == nil && now.Sub(fi.ModTime()) > importStrayAge {
				os.RemoveAll(path)
			}
		} else if !now.Before(meta.ExpiresAt) || !haveMarker || m.Session != e.Name() {
			os.RemoveAll(path)
		} else {
			survivor = meta.ExpiresAt
		}
	}
	if haveMarker && !now.Before(m.ExpiresAt) {
		os.Remove(filepath.Join(st.dir(), importMarkerName))
	}
	if !survivor.IsZero() {
		st.armLocked(survivor)
	}
}

// armLocked (re)arms the timer that sweeps at expiry, so an idle server drops
// the session too.
func (st *importStore) armLocked(at time.Time) {
	if st.timer != nil {
		st.timer.Stop()
	}
	st.timer = time.AfterFunc(max(at.Sub(st.now()), 0)+10*time.Millisecond, st.sweep)
}
