// Package audit implements Cartographer's local, tamper-evident audit trail.
//
// Version 0 (legacy) entries are deliberately kept readable: installations
// that already have an audit log can upgrade without breaking the hash chain
// they have accumulated so far. New writes (D119) use version 2, whose hash
// is computed over a canonical JSON encoding of the redacted, versioned event
// rather than the legacy concatenated-string formula.
//
// This package is local, tamper-evident storage: an append-only hash chain
// with optional Ed25519 signatures, checkpointed rotation, and best-effort or
// fail-closed retry semantics. It is not an external immutable/WORM store and
// makes no legal compliance claim — see docs/deployment.md.
package audit

import (
	"bufio"
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	// VersionV2 marks a redacted, versioned event (D119). Version 0 (the zero
	// value, omitted from JSON) marks a legacy pre-D119 entry.
	VersionV2 = 2

	PhaseAttempt    = "attempt"
	PhaseCompletion = "completion"

	OutcomeSuccess          = "success"
	OutcomeApplicationErr   = "application_error"
	OutcomeInternalErr      = "internal_error"
	OutcomeUnauthenticated  = "unauthenticated"
	OutcomeUnauthorized     = "unauthorized"
	OutcomeCancelled        = "cancelled"
	OutcomeAuditUnavailable = "audit_unavailable"
	OutcomeUnknownTool      = "unknown_tool"
	// OutcomeInterrupted closes an attempt the server never completed: it
	// stopped during the call. Only Open writes it, at the next start.
	OutcomeInterrupted = "interrupted"
)

// ToolAuthLockout is the Tool of the pair written when the failed-authentication
// brake locks a peer address: it is not a tool, there is no caller to name, and
// the pair is told apart from a call by it.
const ToolAuthLockout = "auth_lockout"

// Entry is both the legacy (pre-D119) schema and the versioned D119 audit
// event. Args and AgentID are legacy-only: new server code must use
// AppendEvent, never the deprecated Append.
type Entry struct {
	Version      int       `json:"version,omitempty"`
	ID           string    `json:"id,omitempty"`
	Timestamp    time.Time `json:"timestamp"`
	Phase        string    `json:"phase,omitempty"`
	RequestID    string    `json:"request_id,omitempty"`
	PrincipalID  string    `json:"principal_id,omitempty"`
	Transport    string    `json:"transport,omitempty"`
	KB           string    `json:"kb,omitempty"`
	Tool         string    `json:"tool"`
	ExternalTool string    `json:"external_tool,omitempty"`
	ReadOnly     bool      `json:"read_only,omitempty"`
	// Resources holds only allow-listed identifiers (concept ID, map/journal,
	// artifact kind/name, asset path, ...) — never frontmatter/body, patch
	// values, secret names/values, or raw request JSON. See
	// internal/mcpserver/audit.go's auditResourceFields.
	Resources map[string]string `json:"resources,omitempty"`
	// Args and AgentID are populated only by legacy (pre-D119) entries. They remain exported so offline consumers of old logs still see
	// them; a D119 event always leaves both empty.
	Args       string `json:"args,omitempty"`
	AgentID    string `json:"agent_id,omitempty"`
	Outcome    string `json:"outcome"`
	DurationMs int64  `json:"duration_ms,omitempty"`
	CommitSHA  string `json:"commit_sha,omitempty"`
	// ResultBytes is the size of a completion's result text (D301): what the
	// call cost the agent to read. Never the content itself.
	ResultBytes int64  `json:"result_bytes,omitempty"`
	PrevHash    string `json:"prev_hash"`
	Hash        string `json:"hash"`
	Sig         string `json:"sig,omitempty"` // hex-encoded Ed25519 signature of Hash (omitempty = unsigned entries)
	// PrincipalKind is the kind of token behind the call (human, client,
	// surveyor) and Via the id of the token behind a person a trusted proxy
	// named (D1894, Attribution). Both are last and omitempty, and appended to
	// canonicalEntry the same way, so a record written before hashes as it did.
	PrincipalKind string `json:"principal_kind,omitempty"`
	Via           string `json:"via,omitempty"`
}

// KeyPair holds an Ed25519 key pair for signing audit entries.
type KeyPair struct {
	Private ed25519.PrivateKey
	Public  ed25519.PublicKey
}

// GenerateKeyPair generates a new Ed25519 key pair.
func GenerateKeyPair() (KeyPair, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return KeyPair{}, fmt.Errorf("audit: generate key pair: %w", err)
	}
	return KeyPair{Private: priv, Public: pub}, nil
}

// KeyPairFromSeed creates a KeyPair from a 32-byte seed (hex-encoded, 64 hex chars).
func KeyPairFromSeed(hexSeed string) (KeyPair, error) {
	seed, err := hex.DecodeString(hexSeed)
	if err != nil {
		return KeyPair{}, fmt.Errorf("audit: decode seed: %w", err)
	}
	if len(seed) != ed25519.SeedSize {
		return KeyPair{}, fmt.Errorf("audit: seed must be %d bytes, got %d", ed25519.SeedSize, len(seed))
	}
	priv := ed25519.NewKeyFromSeed(seed)
	return KeyPair{Private: priv, Public: priv.Public().(ed25519.PublicKey)}, nil
}

// SeedToHex returns the hex-encoded seed (32 bytes = 64 hex chars) for backup/restore.
func (kp KeyPair) SeedToHex() string { return hex.EncodeToString(kp.Private.Seed()) }

// Options controls rotation, retention, and failure handling. Zero values
// retain the pre-D119 behaviour: one file, no rotation, best-effort mode.
type Options struct {
	// Mode is "best_effort" (default) or "required". In required mode a
	// failed attempt-phase append rejects the MCP call before dispatch
	// (fail closed); in best_effort mode a failed append is dropped and
	// counted, but the call proceeds (backward compatible).
	Mode string
	// MaxBytes/MaxAge, if either is positive, trigger rotation of the active
	// segment to the archive directory once crossed.
	MaxBytes int64
	MaxAge   time.Duration
	// RetentionDays, if positive, deletes a rotated segment once it is older
	// than this many days AND its checkpoint has already been durably
	// written — never before, and never the active segment.
	RetentionDays int
	// ArchiveDir overrides the default "<log-dir>/audit-archive" directory
	// that holds rotated segments and the checkpoint index.
	ArchiveDir string
	// RetryAttempts/RetryBackoff bound the bounded retry-with-backoff loop
	// around each durable append, absorbing a transient write failure
	// (e.g. a momentary EBUSY/EINTR) without reordering queued events.
	RetryAttempts int
	RetryBackoff  time.Duration
	// SingleWriter makes the Log the only writer of its file across processes:
	// the hash chain lives in the writer's memory, so a second writer would
	// fork it. Open takes an advisory lock on <path>.lock, waits up to LockWait
	// for a holder that is exiting and then fails with ErrLocked; Close
	// releases it.
	SingleWriter bool
}

// ErrLocked is the error of an Open with SingleWriter on a log that another
// process already writes.
var ErrLocked = errors.New("audit: the log is written by another process")

// State reports the sink's current operational health, exposed via /health,
// /ready, and `cartographer status`.
type State struct {
	Mode    string `json:"mode"`
	Healthy bool   `json:"healthy"`
	Ready   bool   `json:"ready"` // false only when Mode=="required" and unhealthy
	Dropped uint64 `json:"dropped_events"`
	Error   string `json:"error,omitempty"`
}

// Checkpoint is durable evidence of one closed (rotated) segment, written
// before the segment can ever be deleted by retention. PrevHash is the chain
// boundary immediately before the segment's first record, so a later-deleted
// segment's place in the hash chain remains provable from the checkpoint
// alone (first_hash/last_hash/count), even once its raw entries are gone.
//
// Start and End are the earliest and the latest entry timestamp of the
// segment, not those of its first and last entry: the clock can step back
// between two appends, and the hash chain, not the timestamps, orders the
// entries. They are informational (retention goes by file mtime); the
// verifier only requires Start <= End.
type Checkpoint struct {
	Name            string    `json:"name"`
	Start           time.Time `json:"start"`
	End             time.Time `json:"end"`
	Count           int       `json:"count"`
	PrevHash        string    `json:"prev_hash"`
	FirstHash       string    `json:"first_hash"`
	LastHash        string    `json:"last_hash"`
	SigningRequired bool      `json:"signing_required,omitempty"`
}

type checkpointIndex struct {
	Version  int          `json:"version"`
	Segments []Checkpoint `json:"segments"`
	// Sig signs the checkpointBytes encoding (Version+Segments only), so the
	// whole index — including deleted-segment evidence — is tamper-evident
	// even after the segments themselves are gone.
	Sig string `json:"sig,omitempty"`
}

func archiveDir(path, configured string) string {
	if configured != "" {
		return configured
	}
	return filepath.Join(filepath.Dir(path), "audit-archive")
}

func checkpointPath(path, configured string) string {
	return filepath.Join(archiveDir(path, configured), "checkpoints.json")
}

func checkpointBytes(index checkpointIndex) []byte {
	b, _ := json.Marshal(struct {
		Version  int          `json:"version"`
		Segments []Checkpoint `json:"segments"`
	}{index.Version, index.Segments})
	return b
}

func loadCheckpointIndex(path string) (checkpointIndex, error) {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return checkpointIndex{Version: 1}, nil
	}
	if err != nil {
		return checkpointIndex{}, fmt.Errorf("audit: read checkpoint index: %w", err)
	}
	var idx checkpointIndex
	if err := json.Unmarshal(b, &idx); err != nil {
		return checkpointIndex{}, fmt.Errorf("audit: parse checkpoint index: %w", err)
	}
	if idx.Version != 1 {
		return checkpointIndex{}, fmt.Errorf("audit: unknown checkpoint index version %d", idx.Version)
	}
	return idx, nil
}

// writeAllFunc performs the actual write(2) loop for a durable append. It is
// a package-level variable so tests can inject a write failure partway
// through a multi-chunk write (fault injection for the append-rollback path)
// without needing a real full disk.
var writeAllFunc = writeAll

func writeAll(f *os.File, b []byte) error {
	for len(b) > 0 {
		n, err := f.Write(b)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		b = b[n:]
	}
	return nil
}

func atomicWrite(path string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".audit-*")
	if err != nil {
		return fmt.Errorf("audit: create temp file: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op once the rename below succeeds
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return fmt.Errorf("audit: chmod temp file: %w", err)
	}
	if err := writeAll(tmp, data); err != nil {
		tmp.Close()
		return fmt.Errorf("audit: write temp file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("audit: fsync temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("audit: close temp file: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("audit: rename temp file: %w", err)
	}
	if dir, err := os.Open(filepath.Dir(path)); err == nil {
		defer dir.Close()
		_ = dir.Sync() // best-effort directory-entry durability; POSIX-portable failure is not fatal
	}
	return nil
}

// Log is an append-only audit log backed by a JSONL file, with optional
// rotation, checkpointed retention, and Ed25519 signing. All methods
// serialize through mu, so concurrent dispatches always produce one valid
// chain with correctly paired request IDs.
type Log struct {
	mu             sync.Mutex
	path, lastHash string
	kp             *KeyPair // optional key pair for Ed25519 signing; nil = signing disabled
	opts           Options
	opened         time.Time // start time of the active segment (for MaxAge rotation)
	healthy        bool
	dropped        uint64
	lastErr        error
	sequence       uint64
	index          checkpointIndex
	lock           *os.File        // the SingleWriter lock, held for the life of the Log
	wake           []chan struct{} // readers woken after an append (Wake)

	// useMu serialises LastUse and guards useCache, the fold of each retained
	// file by path, size and modification time. It is never taken by an append.
	useMu    sync.Mutex
	useCache map[string]segmentUse
	useRead  useReader // nil: defaultUseReader; a test counts reads through it
}

// writerLockPath is the lock file of a log opened with SingleWriter.
func writerLockPath(path string) string { return path + ".lock" }

// LockWait is how long an Open with SingleWriter waits for a lock another
// process holds before it gives up with ErrLocked. A server started while its
// predecessor is still exiting (a rolling or service restart) finds the lock
// held for a moment; a holder that stays past the wait is a live second writer.
// A variable so tests do not wait the full time.
var LockWait = 10 * time.Second

// lockPoll is the interval between attempts while waiting for the lock.
var lockPoll = 100 * time.Millisecond

// lockWriter takes the SingleWriter lock, retrying for LockWait while it is held
// elsewhere, then returns ErrLocked.
func lockWriter(path string) (*os.File, error) {
	lp := writerLockPath(path)
	f, err := os.OpenFile(lp, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("audit: open lock %s: %w", lp, err)
	}
	deadline := time.Now().Add(LockWait)
	announced := false
	for {
		err := tryLockFile(f)
		if err == nil {
			return f, nil
		}
		if !isLockBusy(err) {
			f.Close()
			return nil, fmt.Errorf("audit: lock %s: %w", lp, err)
		}
		if !announced {
			// A second serve on a data directory would otherwise sit silent for
			// the whole wait (#2716). The lock records no pid, so none is named.
			announced = true
			log.Printf("audit log: another process holds %s (the audit log of %s); this one waits up to %s for it", lp, filepath.Dir(path), LockWait)
		}
		if !time.Now().Before(deadline) {
			f.Close()
			return nil, fmt.Errorf("%w (lock %s)", ErrLocked, lp)
		}
		time.Sleep(lockPoll)
	}
}

func releaseWriter(f *os.File) {
	if f != nil {
		_ = unlockFile(f)
		_ = f.Close()
	}
}

// IsRequired says whether a configured mode is required once normalized: an
// unrecognized one is, as the log itself treats it, so a caller deciding
// before the log exists fails closed in the same cases.
func IsRequired(mode string) bool {
	return normalizeOptions(Options{Mode: mode}).Mode == "required"
}

func normalizeOptions(o Options) Options {
	o.Mode = strings.ToLower(strings.TrimSpace(o.Mode))
	if o.Mode == "" {
		o.Mode = "best_effort"
	}
	if o.Mode != "best_effort" && o.Mode != "required" {
		o.Mode = "required" // fail closed on an unrecognized mode rather than silently degrading
	}
	if o.RetryAttempts <= 0 {
		o.RetryAttempts = 3
	}
	if o.RetryBackoff <= 0 {
		o.RetryBackoff = 20 * time.Millisecond
	}
	return o
}

// OpenWithOptions opens (or creates) an audit log with explicit rotation/
// retention/retry Options and no signing.
func OpenWithOptions(path string, opts Options) (*Log, error) { return open(path, nil, opts) }

// OpenWithKeyAndOptions opens (or creates) a signed audit log with explicit
// Options.
func OpenWithKeyAndOptions(path string, kp KeyPair, opts Options) (*Log, error) {
	return open(path, &kp, opts)
}

func open(path string, kp *KeyPair, opts Options) (*Log, error) {
	if path == "" {
		return nil, errors.New("audit: empty log path")
	}
	var lock *os.File
	if opts.SingleWriter {
		var err error
		if lock, err = lockWriter(path); err != nil {
			return nil, err
		}
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o640)
	if err != nil {
		releaseWriter(lock)
		return nil, fmt.Errorf("audit: open %s: %w", path, err)
	}
	f.Close()

	entries, err := readEntries(path)
	if err != nil {
		releaseWriter(lock)
		return nil, err
	}

	opts = normalizeOptions(opts)
	l := &Log{path: path, lastHash: "genesis", kp: kp, opts: opts, opened: time.Now().UTC(), healthy: true, lock: lock}

	cpPath := checkpointPath(path, opts.ArchiveDir)
	idx, err := loadCheckpointIndex(cpPath)
	if err != nil {
		releaseWriter(lock)
		return nil, err
	}
	// Only the holder of the writer lock may repair: another process could be
	// in the middle of a rotation.
	if lock != nil {
		if idx, entries, err = reconcileIndex(idx, entries, path, cpPath, archiveDir(path, opts.ArchiveDir), kp); err != nil {
			releaseWriter(lock)
			return nil, err
		}
	}
	l.index = idx
	l.sequence = uint64(len(idx.Segments))

	if len(entries) > 0 {
		l.lastHash = entries[len(entries)-1].Hash
		l.opened = entries[0].Timestamp
	} else if len(idx.Segments) > 0 {
		l.lastHash = idx.Segments[len(idx.Segments)-1].LastHash
	}
	// Only the writer-lock holder may append: no other process can be in the
	// middle of a call on this log, so every attempt still open is a crash.
	if lock != nil {
		if err := l.closeInterruptedLocked(entries); err != nil {
			releaseWriter(lock)
			return nil, err
		}
	}
	return l, nil
}

// openAttempts returns the v2 attempts of es with no completion after them, in
// log order.
func openAttempts(es []Entry) []Entry {
	var out []Entry
	idx := map[string]int{}
	for _, e := range es {
		if e.Version != VersionV2 {
			continue
		}
		switch e.Phase {
		case PhaseAttempt:
			idx[e.RequestID] = len(out)
			out = append(out, e)
		case PhaseCompletion:
			if i, ok := idx[e.RequestID]; ok {
				out[i].RequestID = "" // closed
				delete(idx, e.RequestID)
			}
		}
	}
	kept := out[:0]
	for _, e := range out {
		if e.RequestID != "" {
			kept = append(kept, e)
		}
	}
	return kept
}

// closeInterruptedLocked appends, for each attempt of the active segment that
// never got a completion, a signed completion with outcome "interrupted"
// (D2210). The chain stays append-only: the gap
// is not erased, it is closed by a record that says when and why. An attempt in
// a rotated segment is not closed here: the segment is sealed.
func (l *Log) closeInterruptedLocked(active []Entry) error {
	for _, a := range openAttempts(active) {
		c := Entry{
			Version: VersionV2, ID: newID(), Timestamp: time.Now().UTC(),
			Phase: PhaseCompletion, RequestID: a.RequestID, PrincipalID: a.PrincipalID,
			PrincipalKind: a.PrincipalKind, Via: a.Via, Transport: a.Transport, KB: a.KB,
			Tool: a.Tool, ExternalTool: a.ExternalTool, ReadOnly: a.ReadOnly,
			Outcome: OutcomeInterrupted,
		}
		if err := l.appendNoRotateLocked(&c); err != nil {
			return err
		}
	}
	return nil
}

// legacyHash reproduces the pre-D119 (version 0) hash formula exactly, so
// existing installations keep a verifiable chain across the upgrade.
func legacyHash(e Entry) string {
	s := e.Timestamp.UTC().Format(time.RFC3339Nano) + "|" +
		e.Tool + "|" +
		e.Args + "|" +
		e.AgentID + "|" +
		e.Outcome + "|" +
		e.PrevHash
	h := sha256.Sum256([]byte(s))
	return fmt.Sprintf("%x", h)
}

// canonicalEntry is the exact, field-ordered JSON encoding hashed for a
// version-2 event — deliberately explicit (not a direct json.Marshal of
// Entry) so a future field addition to Entry cannot silently change the hash
// of every existing v2 record.
type canonicalEntry struct {
	Version      int               `json:"version"`
	ID           string            `json:"id"`
	Timestamp    string            `json:"timestamp"`
	Phase        string            `json:"phase"`
	RequestID    string            `json:"request_id"`
	PrincipalID  string            `json:"principal_id"`
	Transport    string            `json:"transport"`
	KB           string            `json:"kb"`
	Tool         string            `json:"tool"`
	ExternalTool string            `json:"external_tool,omitempty"`
	ReadOnly     bool              `json:"read_only"`
	Resources    map[string]string `json:"resources,omitempty"`
	Outcome      string            `json:"outcome"`
	DurationMs   int64             `json:"duration_ms"`
	CommitSHA    string            `json:"commit_sha,omitempty"`
	PrevHash     string            `json:"prev_hash"`
	// ResultBytes (D301) is last and omitempty, so every event written
	// before it existed hashes to the same bytes as it did then.
	ResultBytes int64 `json:"result_bytes,omitempty"`
	// PrincipalKind and Via (D1894) follow ResultBytes on the same terms:
	// trailing and omitempty, never reordered.
	PrincipalKind string `json:"principal_kind,omitempty"`
	Via           string `json:"via,omitempty"`
}

func computeHash(e Entry) string {
	if e.Version == 0 {
		return legacyHash(e)
	}
	b, _ := json.Marshal(canonicalEntry{
		e.Version, e.ID, e.Timestamp.UTC().Format(time.RFC3339Nano), e.Phase, e.RequestID,
		e.PrincipalID, e.Transport, e.KB, e.Tool, e.ExternalTool, e.ReadOnly, e.Resources,
		e.Outcome, e.DurationMs, e.CommitSHA, e.PrevHash, e.ResultBytes, e.PrincipalKind, e.Via,
	})
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func validPhase(v string) bool { return v == PhaseAttempt || v == PhaseCompletion }

func validOutcome(v string) bool {
	switch v {
	case OutcomeSuccess, OutcomeApplicationErr, OutcomeInternalErr, OutcomeUnauthenticated,
		OutcomeUnauthorized, OutcomeCancelled, OutcomeAuditUnavailable, OutcomeUnknownTool, OutcomeInterrupted:
		return true
	}
	return false
}

// AppendEvent appends a D119 versioned, redacted event: an attempt or
// completion phase of one tool call, correlated by RequestID. It validates
// the event shape (phase/outcome/tool/request ID) before ever touching disk,
// stamps Version/ID/Timestamp, and strips the legacy free-form fields so a
// D119 event never carries unredacted arguments.
func (l *Log) AppendEvent(e Entry) (Entry, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e.Version = VersionV2
	if e.ID == "" {
		e.ID = newID()
	}
	if e.Timestamp.IsZero() {
		e.Timestamp = time.Now().UTC()
	}
	if e.RequestID == "" {
		return Entry{}, errors.New("audit: request ID is required")
	}
	if !validPhase(e.Phase) {
		return Entry{}, fmt.Errorf("audit: invalid phase %q", e.Phase)
	}
	// The outcome of a call is only known once it completes: an attempt
	// phase must not carry one, and a completion phase must carry a valid
	// one from the fixed taxonomy.
	if e.Phase == PhaseCompletion {
		if !validOutcome(e.Outcome) {
			return Entry{}, fmt.Errorf("audit: invalid outcome %q", e.Outcome)
		}
	} else if e.Outcome != "" {
		return Entry{}, errors.New("audit: attempt phase must not set an outcome")
	}
	if e.Tool == "" {
		return Entry{}, errors.New("audit: tool is required")
	}
	e.Args, e.AgentID = "", "" // never permit the legacy free-form fields in a D119 event
	err := l.appendLocked(&e)
	return e, err
}

func (l *Log) appendLocked(e *Entry) error {
	if err := l.rotateLocked(); err != nil {
		return l.failedLocked(err)
	}
	return l.appendNoRotateLocked(e)
}

// appendNoRotateLocked is appendLocked without the rotation step. Open uses it
// to close interrupted attempts: it must not seal a segment (or re-sign the
// index) before anything has verified what it found on disk.
func (l *Log) appendNoRotateLocked(e *Entry) error {

	e.Timestamp = e.Timestamp.UTC()
	e.PrevHash = l.lastHash
	e.Hash = computeHash(*e)
	if l.kp != nil {
		e.Sig = hex.EncodeToString(ed25519.Sign(l.kp.Private, []byte(e.Hash)))
	}

	b, err := json.Marshal(e)
	if err != nil {
		return l.failedLocked(fmt.Errorf("audit: marshal entry: %w", err))
	}

	var appendErr error
	for attempt := 0; attempt < l.opts.RetryAttempts; attempt++ {
		appendErr = appendDurable(l.path, append(b, '\n'))
		if appendErr == nil {
			break
		}
		if attempt+1 < l.opts.RetryAttempts {
			time.Sleep(l.opts.RetryBackoff)
		}
	}
	if appendErr != nil {
		return l.failedLocked(fmt.Errorf("audit: append %s: %w", l.path, appendErr))
	}

	l.lastHash = e.Hash
	l.healthy = true
	l.lastErr = nil
	l.signalLocked()
	return nil
}

// appendDurable appends data to path with fsync, and rolls back (truncates)
// to the pre-write offset on a partial write so a failed append never leaves
// a truncated, unparseable trailing line for the next reader/writer.
func appendDurable(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_APPEND|os.O_CREATE, 0o640)
	if err != nil {
		return err
	}
	defer f.Close()

	offset, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	if err := writeAllFunc(f, data); err != nil {
		// Roll back a partial write: never leave a truncated, unparseable
		// trailing line for the next Append/read to trip over. The truncate
		// goes through the path rather than this handle: an O_APPEND handle on
		// Windows carries FILE_APPEND_DATA without FILE_WRITE_DATA, and
		// SetEndOfFile on it is refused — which, with the error dropped, left
		// behind exactly the broken tail this rollback exists to prevent. The
		// rollback's own failure is now part of the error for the same reason.
		_ = f.Sync()
		if truncErr := os.Truncate(path, offset); truncErr != nil {
			return fmt.Errorf("%w (rolling the partial write back failed: %v)", err, truncErr)
		}
		return err
	}
	return f.Sync()
}

func (l *Log) failedLocked(err error) error {
	l.healthy = false
	l.lastErr = err
	if l.opts.Mode == "best_effort" {
		l.dropped++
	}
	return err
}

// rotateLocked closes the active segment once MaxBytes/MaxAge is crossed,
// writes a signed checkpoint entry for it, and opens a fresh empty active
// segment.
//
// Ordering is deliberate and is what makes retention safe: the checkpoint
// index is written — durably, atomically — BEFORE the active segment is
// renamed into the archive or truncated. If the checkpoint write fails (disk
// full, permission loss, ...), rotateLocked returns an error and the active
// file is never touched: no data is renamed, truncated, or lost, and the
// index gains no entry for a segment that doesn't durably exist yet. Only
// once the checkpoint has landed does the segment get renamed out of the
// active path and the active path get truncated for reuse. Retention
// (retainLocked) only ever considers files that are both present in the
// archive directory AND listed in this already-durable index, so a segment
// can never be deleted before its checkpoint is durable.
func (l *Log) rotateLocked() error {
	if l.opts.MaxBytes <= 0 && l.opts.MaxAge <= 0 {
		return nil
	}
	fi, err := os.Stat(l.path)
	if err != nil {
		return fmt.Errorf("audit: stat active segment: %w", err)
	}
	if fi.Size() == 0 {
		return nil
	}
	crossed := (l.opts.MaxBytes > 0 && fi.Size() >= l.opts.MaxBytes) ||
		(l.opts.MaxAge > 0 && time.Since(l.opened) >= l.opts.MaxAge)
	if !crossed {
		return nil
	}

	dir := archiveDir(l.path, l.opts.ArchiveDir)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("audit: create archive dir: %w", err)
	}
	entries, err := readEntries(l.path)
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		return nil
	}

	nextSeq := l.sequence + 1
	name := fmt.Sprintf("%s.%06d.jsonl", time.Now().UTC().Format("20060102T150405.000000000Z"), nextSeq)
	segmentPath := filepath.Join(dir, name)

	// Timestamps are wall clock, so a step back (NTP, a resumed VM) can leave
	// them out of order inside one segment: take the range, not first/last, or
	// the writer produces a checkpoint its own verifier refuses (#1878).
	start, end := entries[0].Timestamp.UTC(), entries[0].Timestamp.UTC()
	for _, e := range entries[1:] {
		if ts := e.Timestamp.UTC(); ts.Before(start) {
			start = ts
		} else if ts.After(end) {
			end = ts
		}
	}
	cp := Checkpoint{
		Name: name, Start: start, End: end,
		Count: len(entries), PrevHash: entries[0].PrevHash, FirstHash: entries[0].Hash,
		LastHash: entries[len(entries)-1].Hash, SigningRequired: l.kp != nil,
	}
	candidateIndex := checkpointIndex{Version: 1, Segments: append(append([]Checkpoint{}, l.index.Segments...), cp)}
	if l.kp != nil {
		candidateIndex.Sig = hex.EncodeToString(ed25519.Sign(l.kp.Private, checkpointBytes(candidateIndex)))
	}
	idxData, err := json.Marshal(candidateIndex)
	if err != nil {
		return fmt.Errorf("audit: marshal checkpoint index: %w", err)
	}
	// Durable, atomic checkpoint write BEFORE the segment is renamed out of
	// the active path: see the rotateLocked doc comment above. The in-memory
	// index and sequence change only once the segment is at its archive path,
	// and a failure restores the previous index file, so a failed rotation
	// leaves no phantom checkpoint (#1500).
	cpPath := checkpointPath(l.path, l.opts.ArchiveDir)
	_, statErr := os.Stat(cpPath)
	hadIndex := statErr == nil
	if err := atomicWrite(cpPath, idxData, 0o640); err != nil {
		return fmt.Errorf("audit: checkpoint: %w", err)
	}
	rollback := func() error {
		if !hadIndex {
			if err := os.Remove(cpPath); err != nil && !os.IsNotExist(err) {
				return err
			}
			return nil
		}
		prev, err := json.Marshal(l.index)
		if err != nil {
			return err
		}
		return atomicWrite(cpPath, prev, 0o640)
	}

	if err := renameFunc(l.path, segmentPath); err != nil {
		if errors.Is(err, syscall.EXDEV) {
			err = copySegment(l.path, segmentPath)
		}
		if err != nil {
			if rbErr := rollback(); rbErr != nil {
				err = fmt.Errorf("%w (restoring the previous checkpoint index also failed: %v)", err, rbErr)
			}
			return fmt.Errorf("audit: rotate segment: %w", err)
		}
		// Copied, not moved: the active log still holds the data. Truncate
		// it; if that fails, undo the whole rotation so a retry does not
		// archive the same entries twice.
		if err := os.Truncate(l.path, 0); err != nil {
			_ = os.Remove(segmentPath)
			if rbErr := rollback(); rbErr != nil {
				err = fmt.Errorf("%w (restoring the previous checkpoint index also failed: %v)", err, rbErr)
			}
			return fmt.Errorf("audit: truncate active log after copy: %w", err)
		}
	}
	l.index = candidateIndex
	l.sequence = nextSeq

	active, err := os.OpenFile(l.path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o640)
	if err != nil {
		return fmt.Errorf("audit: create rotated active log: %w", err)
	}
	if err := active.Sync(); err != nil {
		active.Close()
		return fmt.Errorf("audit: fsync rotated active log: %w", err)
	}
	if err := active.Close(); err != nil {
		return fmt.Errorf("audit: close rotated active log: %w", err)
	}
	l.opened = time.Now().UTC()

	l.retainLocked(dir)
	return nil
}

// renameFunc moves the active segment into the archive. A variable so tests
// can inject a failure or EXDEV (an archive_dir on another volume).
var renameFunc = os.Rename

// copySegment is the cross-device fallback of the rotation rename: copy into
// a temp file in the destination directory, fsync, rename it into place and
// fsync the directory. The source is left in place for the caller to truncate.
func copySegment(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".audit-seg-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op once renamed
	if _, err := io.Copy(tmp, in); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o640); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return err
	}
	if d, err := os.Open(filepath.Dir(dst)); err == nil {
		defer d.Close()
		_ = d.Sync()
	}
	return nil
}

// reconcileIndex repairs the two crash windows of a rotation, only on an index
// it can trust: with a key the index signature must verify (an unverified
// index is never re-signed, it is left for `audit verify` to report), and
// without a key an index that carries a signature is left alone because it
// cannot be re-signed. The last checkpoint must also continue the chain of the
// one before it.
//
//   - the checkpoint is durable but its segment never reached the archive and
//     the active log still starts with its FirstHash: the entry is dropped
//     (re-signed when a key is set);
//   - the segment is archived (EXDEV copy) but the active log was not
//     truncated: the active log holds the same entries (first hash, last hash,
//     count) and is truncated, finishing the rotation.
//
// It returns the index and the entries the active log holds afterwards.
func reconcileIndex(idx checkpointIndex, entries []Entry, path, cpPath, dir string, kp *KeyPair) (checkpointIndex, []Entry, error) {
	n := len(idx.Segments)
	if n == 0 || len(entries) == 0 {
		return idx, entries, nil
	}
	if kp != nil {
		sig, err := hex.DecodeString(idx.Sig)
		if idx.Sig == "" || err != nil || !ed25519.Verify(kp.Public, checkpointBytes(idx), sig) {
			return idx, entries, nil
		}
	} else if idx.Sig != "" {
		return idx, entries, nil
	}
	last := idx.Segments[n-1]
	if n > 1 && idx.Segments[n-2].LastHash != last.PrevHash {
		return idx, entries, nil
	}
	if entries[0].Hash != last.FirstHash {
		return idx, entries, nil
	}
	_, statErr := os.Stat(filepath.Join(dir, last.Name))
	if statErr == nil {
		if entries[len(entries)-1].Hash == last.LastHash && len(entries) == last.Count && sameFile(path, filepath.Join(dir, last.Name)) {
			if err := os.Truncate(path, 0); err != nil {
				return idx, entries, fmt.Errorf("audit: finish an interrupted rotation: %w", err)
			}
			return idx, nil, nil
		}
		return idx, entries, nil
	}
	if !os.IsNotExist(statErr) {
		return idx, entries, nil
	}
	out := checkpointIndex{Version: idx.Version, Segments: append([]Checkpoint{}, idx.Segments[:n-1]...)}
	if kp != nil {
		out.Sig = hex.EncodeToString(ed25519.Sign(kp.Private, checkpointBytes(out)))
	}
	data, err := json.Marshal(out)
	if err != nil {
		return idx, entries, fmt.Errorf("audit: marshal reconciled checkpoint index: %w", err)
	}
	if err := atomicWrite(cpPath, data, 0o640); err != nil {
		return idx, entries, fmt.Errorf("audit: reconcile checkpoint index: %w", err)
	}
	return out, entries, nil
}

// sameFile reports whether two files hold the same bytes: the archived segment
// is the proof that truncating the active log loses nothing.
func sameFile(a, b string) bool {
	x, err := os.ReadFile(a)
	if err != nil {
		return false
	}
	y, err := os.ReadFile(b)
	return err == nil && bytes.Equal(x, y)
}

// retainLocked deletes rotated segments older than RetentionDays, but only
// those that already have a checkpoint entry recorded (checkpointed) — a
// segment can never be deleted before its checkpoint is durable, and the
// active segment is never a candidate (it never lives in dir under its
// rotated name).
func (l *Log) retainLocked(dir string) {
	if l.opts.RetentionDays <= 0 {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := time.Now().AddDate(0, 0, -l.opts.RetentionDays)
	checkpointed := make(map[string]bool, len(l.index.Segments))
	for _, cp := range l.index.Segments {
		checkpointed[cp.Name] = true
	}
	for _, e := range entries {
		if !e.Type().IsRegular() || !checkpointed[e.Name()] {
			continue
		}
		if info, err := e.Info(); err == nil && info.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

func newID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

func readEntries(path string) ([]Entry, error) { return readEntriesMode(path, false) }

// readVerifiedEntries is readEntries for the verification paths: every line
// must be exactly the bytes the writer produced (see canonicalLine).
func readVerifiedEntries(path string) ([]Entry, error) { return readEntriesMode(path, true) }

// legacyV0Entry is the line layout of the first release (before D119): no
// omitempty on args, agent_id and duration_ms. Lines it wrote still verify.
type legacyV0Entry struct {
	Timestamp  time.Time `json:"timestamp"`
	Tool       string    `json:"tool"`
	Args       string    `json:"args"`
	AgentID    string    `json:"agent_id"`
	Outcome    string    `json:"outcome"`
	DurationMs int64     `json:"duration_ms"`
	CommitSHA  string    `json:"commit_sha,omitempty"`
	PrevHash   string    `json:"prev_hash"`
	Hash       string    `json:"hash"`
	Sig        string    `json:"sig,omitempty"`
}

// canonicalLine reports whether raw is byte-identical to what a writer
// produces for e. The hash covers a fixed subset of the fields, so parsing a
// line and hashing the parsed values would accept a line carrying unhashed
// fields, case-variant or duplicate keys, or any other spelling that decodes
// to the same values: the line on disk must be the line the writer wrote.
// A legacy (version 0) line may be in the layout of either era.
func canonicalLine(e Entry, raw []byte) bool {
	if _, off := e.Timestamp.Zone(); off != 0 || bytes.IndexByte(raw, '\r') >= 0 {
		return false // writers stamp UTC and end a line with a bare \n
	}
	if e.Version != 0 {
		b, err := json.Marshal(e)
		return err == nil && bytes.Equal(b, raw)
	}
	// A legacy line: the hash covers only timestamp, tool, args, agent_id,
	// outcome and prev_hash, so no field of the later eras may ride along.
	if e.ID != "" || e.Phase != "" || e.RequestID != "" || e.PrincipalID != "" || e.Transport != "" ||
		e.KB != "" || e.ExternalTool != "" || e.ReadOnly || e.Resources != nil || e.ResultBytes != 0 || e.PrincipalKind != "" || e.Via != "" {
		return false
	}
	if b, err := json.Marshal(e); err == nil && bytes.Equal(b, raw) {
		return true
	}
	b, err := json.Marshal(legacyV0Entry{e.Timestamp, e.Tool, e.Args, e.AgentID, e.Outcome, e.DurationMs, e.CommitSHA, e.PrevHash, e.Hash, e.Sig})
	return err == nil && bytes.Equal(b, raw)
}

// scanLF splits on '\n' only: bufio.ScanLines also drops a trailing '\r',
// which would hide a byte of the line from the canonical comparison.
func scanLF(data []byte, atEOF bool) (int, []byte, error) {
	if atEOF && len(data) == 0 {
		return 0, nil, nil
	}
	if i := bytes.IndexByte(data, '\n'); i >= 0 {
		return i + 1, data[:i], nil
	}
	if atEOF {
		return len(data), data, nil
	}
	return 0, nil, nil
}

// maxEntryLine is the longest line the reader accepts. Writers bound every
// recorded value, but a log written by an earlier version may hold a line as
// long as a request body; a line is never skipped, because verification
// recomputes the chain over every entry and a gap would read as corruption.
const maxEntryLine = 64 * 1024 * 1024

func readEntriesMode(path string, canonical bool) ([]Entry, error) {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("audit: open %s: %w", path, err)
	}
	defer f.Close()

	s := bufio.NewScanner(f)
	s.Split(scanLF)
	s.Buffer(make([]byte, 64*1024), maxEntryLine)
	var out []Entry
	for line := 1; s.Scan(); line++ {
		if len(strings.TrimSpace(s.Text())) == 0 {
			continue
		}
		var e Entry
		if err := json.Unmarshal(s.Bytes(), &e); err != nil {
			return nil, fmt.Errorf("audit: parse %s line %d: %w", path, line, err)
		}
		if canonical && !canonicalLine(e, s.Bytes()) {
			return nil, fmt.Errorf("audit: %s line %d is not in the form the writer produces", path, line)
		}
		out = append(out, e)
	}
	if err := s.Err(); err != nil {
		return nil, fmt.Errorf("audit: scan %s: %w", path, err)
	}
	return out, nil
}

// TailFunc returns, newest first, the last n entries of the active segment
// that keep accepts (every one with a nil keep). It reads the file backwards
// from its end and stops once it has n: the cost is the page asked for, not
// the whole segment, which grows without bound when rotation is off, and a
// filter on a shared sink (one KB's entries) still fills the page.
func (l *Log) TailFunc(n int, keep func(Entry) bool) ([]Entry, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return tailEntries(l.path, n, keep)
}

// tailChunk is how much of the segment one backward read takes.
const tailChunk = 64 * 1024

func tailEntries(path string, n int, keep func(Entry) bool) ([]Entry, error) {
	out := []Entry{}
	if n <= 0 {
		return out, nil
	}
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return out, nil
	}
	if err != nil {
		return nil, fmt.Errorf("audit: open %s: %w", path, err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("audit: stat %s: %w", path, err)
	}
	// carry is the start of a line whose beginning lies before the chunk
	// just read: it is completed by the next (earlier) one.
	var carry []byte
	for end := st.Size(); end > 0; {
		start := max(0, end-tailChunk)
		buf := make([]byte, end-start, int(end-start)+len(carry))
		if _, err := f.ReadAt(buf, start); err != nil {
			return nil, fmt.Errorf("audit: read %s: %w", path, err)
		}
		lines := bytes.Split(append(buf, carry...), []byte{'\n'})
		first := 0
		carry = nil
		if start > 0 {
			carry, first = lines[0], 1
		}
		for i := len(lines) - 1; i >= first; i-- {
			line := bytes.TrimSpace(lines[i])
			if len(line) == 0 {
				continue
			}
			var e Entry
			if err := json.Unmarshal(line, &e); err != nil {
				return nil, fmt.Errorf("audit: parse %s before byte %d: %w", path, end, err)
			}
			if keep == nil || keep(e) {
				if out = append(out, e); len(out) == n {
					return out, nil
				}
			}
		}
		end = start
	}
	return out, nil
}

// Summary is the result of an offline chain/signature verification pass.
type Summary struct {
	Valid          int // entries whose hash chain (and signature, if checked) validated
	Unsigned       int // entries with no Sig field
	Incomplete     int // v2 attempt phases with no matching completion (an error: see IncompleteError)
	Interrupted    int // attempts closed at a later start with outcome "interrupted": a crash, acknowledged
	Retained       int // rotated segments whose file was present and verified
	CheckpointOnly int // rotated segments known only via the checkpoint index (file deleted by retention)
	Corrupt        int // entries/segments that failed validation
	Events         []Entry
}

// IncompleteError is the outcome of a verification whose chain is intact but
// holds attempts that never completed: the server stopped during a write, and
// no later start closed them. It is not corruption; `audit verify` exits 3.
type IncompleteError struct {
	Attempts []Entry
}

// maxListedAttempts bounds how many records the message names.
const maxListedAttempts = 10

func (e *IncompleteError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "audit: %d incomplete attempt(s): the chain is intact, but the server stopped during a write, so these calls have no completion", len(e.Attempts))
	for i, a := range e.Attempts {
		if i == maxListedAttempts {
			fmt.Fprintf(&b, "\n  ... and %d more", len(e.Attempts)-i)
			break
		}
		fmt.Fprintf(&b, "\n  %s  %s  request %s  id %s", a.Timestamp.UTC().Format(time.RFC3339), a.Tool, a.RequestID, a.ID)
	}
	b.WriteString("\nStarting the server again closes them with a signed \"interrupted\" completion; the gap stays in the log.")
	return b.String()
}

// validV2Outcome mirrors the phase-aware rule enforced at append time: an
// attempt phase must carry no outcome, a completion phase must carry a valid
// one.
func validV2Outcome(e Entry) bool {
	if e.Args != "" || e.AgentID != "" {
		return false // legacy-only fields, outside the v2 hash
	}
	if e.Phase == PhaseCompletion {
		return validOutcome(e.Outcome)
	}
	return e.Outcome == ""
}

// checkpointFault names the first condition a checkpoint fails, or "" when it
// is well formed and continues the chain from previous (the last hash of the
// checkpoint before it, "genesis" for the first). It is the whole shape check
// of VerifyAudit, split out so the error says which condition failed instead
// of leaving a flake to be reproduced to find out.
func checkpointFault(cp Checkpoint, previous string) string {
	switch {
	case cp.Name == "":
		return "no segment name"
	case cp.Count <= 0:
		return fmt.Sprintf("count %d is not positive", cp.Count)
	case cp.PrevHash != previous:
		return fmt.Sprintf("chain broken: prev_hash %q does not continue the previous checkpoint's last hash %q", cp.PrevHash, previous)
	case cp.FirstHash == "":
		return "no first hash"
	case cp.LastHash == "":
		return "no last hash"
	case cp.End.Before(cp.Start):
		return fmt.Sprintf("end %s before start %s", cp.End.Format(time.RFC3339Nano), cp.Start.Format(time.RFC3339Nano))
	}
	return ""
}

// VerifyOptions tunes VerifyAudit.
type VerifyOptions struct {
	// SignedSince, when non-zero, declares that every entry with a timestamp
	// at or after it must be signed, even if no signed entry precedes it.
	SignedSince time.Time
}

// VerifyAudit validates the durable checkpoint index, retained (still
// present) rotated segments, checkpoint-only (already deleted by retention)
// segments, and the active file — all as one continuous chain. It is the
// offline operator entry point (`cartographer audit verify`/`export`) and
// never modifies anything on disk.
//
// With a public key the log must have a signing start: opts.SignedSince, else
// the first SigningRequired checkpoint, else the first signed entry. A log
// with entries and none of the three carries no signature at all and is
// refused, since nothing would authenticate it.
func VerifyAudit(path, configuredArchive string, public ed25519.PublicKey, opts VerifyOptions) (Summary, error) {
	if _, err := os.Stat(path); err != nil {
		return Summary{}, fmt.Errorf("audit: active log: %w", err)
	}
	idx, err := loadCheckpointIndex(checkpointPath(path, configuredArchive))
	if err != nil {
		return Summary{}, err
	}
	needsSignature := false
	for _, cp := range idx.Segments {
		needsSignature = needsSignature || cp.SigningRequired
	}
	if needsSignature && (idx.Sig == "" || public == nil) {
		return Summary{}, errors.New("audit: signing-required checkpoint cannot be verified without a public key")
	}
	if idx.Sig != "" && public != nil {
		sig, err := hex.DecodeString(idx.Sig)
		if err != nil || !ed25519.Verify(public, checkpointBytes(idx), sig) {
			return Summary{}, errors.New("audit: invalid checkpoint index signature")
		}
	}

	active, err := readVerifiedEntries(path)
	if err != nil {
		return Summary{}, err
	}

	// checkpointEntry is a synthetic chain-boundary marker for a
	// checkpoint-only (deleted) segment: its own entries can no longer be
	// re-verified, but the checkpoint still proves the chain continued
	// correctly across the gap.
	type boundary struct {
		isBoundary bool
		prevHash   string
		hash       string
	}
	var timeline []Entry
	var boundaries = map[int]boundary{} // index in timeline -> boundary info

	// Signatures are mandatory from the first signed entry on, whatever its
	// version and whether or not a checkpoint exists, and in any case right
	// after a checkpoint written with a key loaded (signedFrom). Unsigned
	// entries before both are the log kept before the key existed: the hash
	// chain the first signature covers still authenticates them.
	signedFrom := -1
	checkpointOnly, retained := 0, 0
	previousCheckpoint := "genesis"
	for _, cp := range idx.Segments {
		if fault := checkpointFault(cp, previousCheckpoint); fault != "" {
			return Summary{Corrupt: 1}, fmt.Errorf("audit: invalid checkpoint %q: %s", cp.Name, fault)
		}
		segmentPath := filepath.Join(archiveDir(path, configuredArchive), cp.Name)
		if _, statErr := os.Stat(segmentPath); statErr == nil {
			es, readErr := readVerifiedEntries(segmentPath)
			if readErr != nil {
				return Summary{}, readErr
			}
			if len(es) != cp.Count || es[0].PrevHash != cp.PrevHash || es[0].Hash != cp.FirstHash || es[len(es)-1].Hash != cp.LastHash {
				return Summary{Corrupt: 1}, fmt.Errorf("audit: checkpoint mismatch for retained segment %q", cp.Name)
			}
			timeline = append(timeline, es...)
			retained++
		} else if os.IsNotExist(statErr) {
			boundaries[len(timeline)] = boundary{isBoundary: true, prevHash: cp.PrevHash, hash: cp.LastHash}
			timeline = append(timeline, Entry{}) // placeholder consumed via boundaries[i]
			checkpointOnly++
		} else {
			return Summary{}, statErr
		}
		if cp.SigningRequired && signedFrom < 0 {
			signedFrom = len(timeline)
		}
		previousCheckpoint = cp.LastHash
	}
	activeStart := len(timeline)
	timeline = append(timeline, active...)
	if !opts.SignedSince.IsZero() {
		for i, e := range timeline {
			if _, isBoundary := boundaries[i]; isBoundary {
				continue
			}
			if !e.Timestamp.Before(opts.SignedSince) {
				if signedFrom < 0 || i < signedFrom {
					signedFrom = i
				}
				break
			}
		}
	}

	sum := Summary{Retained: retained, CheckpointOnly: checkpointOnly}
	ids := map[string]bool{}
	attempts := map[string]Entry{}
	prev := "genesis"
	signing := false
	sawSig := false
	for i, e := range timeline {
		if i == signedFrom {
			signing = true
		}
		if b, ok := boundaries[i]; ok {
			if b.prevHash != prev {
				sum.Corrupt++
				return sum, fmt.Errorf("audit: checkpoint boundary mismatch at segment %d", i)
			}
			prev = b.hash
			sum.Valid++
			continue
		}
		if e.Timestamp.IsZero() || e.PrevHash != prev || e.Hash != computeHash(e) {
			sum.Corrupt++
			return sum, fmt.Errorf("audit: chain broken at entry %d", i)
		}
		if e.Version != 0 && e.Version != VersionV2 {
			sum.Corrupt++
			return sum, fmt.Errorf("audit: unknown version %d at entry %d", e.Version, i)
		}
		if e.Version == VersionV2 {
			if e.ID == "" || ids[e.ID] || !validPhase(e.Phase) || !validV2Outcome(e) {
				sum.Corrupt++
				return sum, fmt.Errorf("audit: malformed v2 event at entry %d", i)
			}
			ids[e.ID] = true
			if e.Phase == PhaseAttempt {
				if _, dup := attempts[e.RequestID]; dup {
					sum.Corrupt++
					return sum, fmt.Errorf("audit: duplicate attempt at entry %d", i)
				}
				attempts[e.RequestID] = e
			} else if _, ok := attempts[e.RequestID]; ok {
				delete(attempts, e.RequestID)
				if e.Outcome == OutcomeInterrupted {
					sum.Interrupted++
				}
			} else if i >= activeStart || checkpointOnly == 0 {
				// A completion with no matching attempt is only tolerated
				// when it might legitimately belong to a checkpoint-only
				// (deleted) segment whose paired attempt is no longer
				// readable; inside the active/retained timeline it is
				// always an error.
				sum.Corrupt++
				return sum, fmt.Errorf("audit: completion without attempt at entry %d", i)
			}
		}
		if signing && e.Sig == "" {
			sum.Corrupt++
			return sum, fmt.Errorf("audit: unsigned event after the first signature at entry %d", i)
		}
		if e.Sig != "" {
			signing = true
			sawSig = true
		}
		if e.Sig == "" {
			sum.Unsigned++
		} else if public != nil {
			b, err := hex.DecodeString(e.Sig)
			if err != nil || !ed25519.Verify(public, []byte(e.Hash), b) {
				sum.Corrupt++
				return sum, fmt.Errorf("audit: invalid signature at entry %d", i)
			}
		}
		sum.Valid++
		sum.Events = append(sum.Events, e)
		prev = e.Hash
	}
	sum.Incomplete = len(attempts)
	if sum.Incomplete > 0 {
		open := make([]Entry, 0, len(attempts))
		for _, a := range attempts {
			open = append(open, a)
		}
		sort.Slice(open, func(i, j int) bool {
			if !open[i].Timestamp.Equal(open[j].Timestamp) {
				return open[i].Timestamp.Before(open[j].Timestamp)
			}
			return open[i].ID < open[j].ID
		})
		return sum, &IncompleteError{Attempts: open}
	}
	// Only with a key: without one the caller asked for the chain alone and
	// the unsigned count tells the story. With a key, a log in which nothing
	// is signed and no start was declared could be a rewrite that recomputed
	// the chain and dropped every signature, so it is refused.
	if public != nil && len(sum.Events) > 0 && signedFrom < 0 && !sawSig && opts.SignedSince.IsZero() {
		sum.Corrupt++
		return sum, errors.New("audit: no signed entry: the log cannot be authenticated with this key (pass --signed-since <RFC3339> if it predates signing)")
	}
	return sum, nil
}

// State returns the sink's current operational health.
func (l *Log) State() State {
	l.mu.Lock()
	defer l.mu.Unlock()
	ready := l.opts.Mode != "required" || l.healthy
	st := State{Mode: l.opts.Mode, Healthy: l.healthy, Ready: ready, Dropped: l.dropped}
	if l.lastErr != nil {
		st.Error = l.lastErr.Error()
	}
	return st
}

// Required reports whether the log is configured in fail-closed mode.
func (l *Log) Required() bool { l.mu.Lock(); defer l.mu.Unlock(); return l.opts.Mode == "required" }

// Close is the graceful-shutdown flush point. Every append is already
// synchronously durable (fsync'd before returning), so there is never a
// pending write to flush; Close only releases the single-writer lock.
func (l *Log) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	releaseWriter(l.lock)
	l.lock = nil
	return nil
}

// ModeName reports the configured failure mode ("best_effort" or "required"),
// so startup logs can state which one is active instead of leaving an operator
// to infer it from configuration.
func (l *Log) ModeName() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.opts.Mode == "" {
		return "best_effort"
	}
	return l.opts.Mode
}

// FailAppendsForTest makes every subsequent durable append fail, and returns a
// function restoring the real writer. It exists so callers outside this package
// (the MCP audit layer, whose whole contract is what happens when auditing
// fails) can exercise the failure path without reimplementing the sink.
func FailAppendsForTest() func() {
	orig := writeAllFunc
	writeAllFunc = func(*os.File, []byte) error { return errors.New("audit: injected write failure") }
	return func() { writeAllFunc = orig }
}
