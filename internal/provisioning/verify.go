package provisioning

// On-disk verification of managed artifacts (D139). Drift detection used to
// compare the manifest against the lockfile only: once the lockfile said an
// artifact was applied, its files were never looked at again, so a skill
// edited by hand stayed edited forever and a deleted file was never restored
// — while `cartographer status` reported in-sync. This is the mechanical half
// of what D138's provenance stamp promises editorially.
//
// Existence and content are verified separately, because they need different
// evidence: a recorded hash is required to tell whether bytes changed, but not
// to tell whether a path is still there. Collapsing the two behind one gate is
// what let entries predating D138 keep reporting in-sync after their files had
// been deleted.

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/BeppeTemp/cartographer/internal/blocktext"
	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/execbit"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// Drift reasons reported by VerifyManaged.
const (
	// DriftMissing: the managed path is gone from disk.
	DriftMissing = "missing"
	// DriftModified: the content on disk no longer hashes to what was written.
	DriftModified = "modified"
	// DriftUnregistered: a managed key or marker block inside a file shared
	// with the user (mcp, instructions) is no longer there — or, for a Codex
	// hook, its registration is still in config.toml, where it fires beside
	// the hooks.json entry until a rewrite migrates it (D230, #338).
	DriftUnregistered = "unregistered"
	// DriftUnrunnable: a Claude Code hook whose files are intact but whose
	// settings.json command cannot run — a backslash path on Windows, which
	// Git Bash deletes (the registration written before D267), or a command
	// file that is not there. Healed by re-registering it.
	DriftUnrunnable = "unrunnable"
	// DriftUnknown: the artifact is on disk but no materialized hash was
	// recorded — a lockfile written before D138 — so its content cannot be
	// compared. Reported but never healed: treating it as drift would rewrite
	// every artifact on every client at once on the first upgrade. Scoped to
	// content: whether the path exists is checked without any hash, so a
	// pre-D138 entry that vanished is DriftMissing, not unknown.
	DriftUnknown = "unknown"
	// DriftForeign: a file the lockfile does not own sits inside a managed skill
	// or hook directory (a Finder .DS_Store, a __pycache__ the skill itself
	// creates). Information only: neither healable (the heal rewrites the
	// artifact's own files and rightly leaves the foreign one, so it could never
	// converge) nor drift for `status`; `doctor` lists it (#1502).
	DriftForeign = "foreign"
	// DriftError: the artifact could not be verified (permissions, a path
	// that became a directory). Reported, never fatal: one unreadable
	// artifact must not abort the verification of the others.
	DriftError = "error"
)

// DriftFinding is one artifact whose on-disk state no longer matches the
// lockfile.
type DriftFinding struct {
	Kind   string
	Name   string
	Path   string // the managed path the finding is about, relative to base dir
	Reason string
	Detail string // free text for DriftError, empty otherwise
}

// Healable reports whether this finding is one Apply restores. DriftUnknown and
// DriftForeign are not, by design (see the constants).
func (f DriftFinding) Healable() bool {
	return f.Reason == DriftMissing || f.Reason == DriftModified || f.Reason == DriftUnregistered || f.Reason == DriftUnrunnable
}

// VerifyManaged checks every artifact in lock against the filesystem under
// baseDir and returns one finding per diverging artifact (never one per file:
// a skill's several managed paths share one hash and one finding).
//
// Per-kind scope, decided by what is actually verifiable:
//   - skill, hook — a dedicated directory: the files the lockfile owns are
//     re-hashed (content and mode); a file it does not own is reported apart, as
//     DriftForeign, and is not modified (#1502). A lockfile entry that lists no
//     file of the directory (written by a dry run) hashes the whole directory;
//   - agent — a single file: its bytes are hashed;
//   - mcp, instructions — a key or marker block inside a file shared with the
//     user: presence only. Content comparison would be meaningless there and
//     the surrounding file is never rewritten on a content difference.
//
// Nothing outside lock.Managed is ever read.
// RepairManagedHashes re-records the content hash of every managed entry that has
// none, computing it from the bytes already on disk (D157).
//
// The gap it closes is narrow: entries written before materialized hashes existed
// are DriftUnknown, deliberately not healable, and ComputeDiff sees no change
// either — so `sync` leaves them alone and the only remedy on offer was
// `reconnect`, which prunes and rewrites **every** managed artifact on every
// client. In the field that was ~150 file operations to backfill six hashes, with
// a partial failure leaving both clients without skills.
//
// Backfilling is **not healing**: it records what is on disk as the baseline, and
// does not claim the file matches the server. An adopted entry is marked with
// AdoptedAt so a later genuine drift is still detectable from the next
// server-side change onward, and so an operator can tell a verified entry from an
// adopted one.
//
// Entries whose file is missing are left alone: that is DriftMissing, a real
// finding for `sync` to fix, not something to paper over.
//
// The function writes no file: it updates lock.Managed in place (the slice is
// shared with the caller) and returns the entries, and the caller decides
// whether to persist the lock.
func RepairManagedHashes(lock Lock, provider configurator.Provider, baseDir string) (repaired []ManagedFile, skipped []DriftFinding, err error) {
	now := time.Now().UTC().Format(time.RFC3339)
	for i := range lock.Managed {
		mf := lock.Managed[i]
		// MaterializedHash is the field verifyArtifact needs for the content
		// comparison; ContentHash is what ComputeDiff compares against the
		// manifest and is not this function's business.
		if mf.MaterializedHash != "" {
			continue
		}
		rel, full, ok := managedDest(mf, provider, baseDir, lock.ScopeOf())
		if !ok {
			// The provider does not support this kind: nothing to hash, and not
			// an error.
			continue
		}
		if isUnsafeDestination(full) {
			skipped = append(skipped, DriftFinding{Kind: mf.Kind, Name: mf.Name, Path: rel, Reason: "destination is not a plain file or directory"})
			continue
		}
		files, readErr := readManagedFiles(mf, full)
		switch {
		case errors.Is(readErr, fs.ErrNotExist):
			skipped = append(skipped, DriftFinding{Kind: mf.Kind, Name: mf.Name, Path: rel, Reason: DriftMissing})
			continue
		case readErr != nil:
			skipped = append(skipped, DriftFinding{Kind: mf.Kind, Name: mf.Name, Path: rel, Reason: readErr.Error()})
			continue
		}
		// Hashed exactly the way Apply records materializedHash, over the same
		// ordered set of files: a value computed any other way would never match
		// a future Apply, turning an unverifiable entry into a permanently
		// drifted one — worse than the gap.
		lock.Managed[i].MaterializedHash = contract.HashArtifactFiles(files)
		lock.Managed[i].AdoptedAt = now
		repaired = append(repaired, lock.Managed[i])
	}
	return repaired, skipped, nil
}

// execBitSupported is execbit.Supported behind a test seam. The Windows
// read-back branch in executableOnDisk cannot otherwise be exercised from a
// unix host, and it is the branch a wrong answer makes *permanently* wrong:
// a hash that never matches again reports drift no repair can clear.
// internal/execbit stays the one place that decides the value; this only lets a
// test pretend to be on the other platform, the way internal/agents indirects
// runtime.GOOS.
var execBitSupported = execbit.Supported

// executableOnDisk reports the Executable flag the on-disk re-hash must record
// for one artifact-relative file of this managed artifact. onDisk is what the
// filesystem said (execbit.IsExecutable over the file's mode).
//
// This is where the hash's two sides are deliberately asymmetric, and the
// asymmetry is the non-obvious part. The writer records MaterializedHash from
// its *declared intent* — EffectiveExecutable over the flag the KB shipped
// (copyArtifactFiles) — while this side observes the filesystem. On unix the two
// agree and the filesystem stays the authority, because there an external chmod
// is real drift and reporting it is the point. Where the filesystem carries no
// execute bit (internal/execbit) the mode is not evidence of anything: reading
// it back yields false for a file the writer hashed as executable, so a skill
// shipping an executable helper would report drift on every check forever. There
// the intent is reconstructed from the lockfile instead — ExecutablePaths, with
// EffectiveExecutable(kind, path, false) as the fallback, which is exact for a
// hook and is what a lockfile written before that field already meant.
func (mf ManagedFile) executableOnDisk(rel string, onDisk bool) bool {
	if execBitSupported {
		return contract.EffectiveExecutable(mf.Kind, rel, onDisk)
	}
	for _, p := range mf.ExecutablePaths {
		if p == rel {
			return true
		}
	}
	return contract.EffectiveExecutable(mf.Kind, rel, false)
}

// readManagedFiles reads the on-disk bytes of one managed artifact in the shape
// HashArtifactFiles expects: one entry for a single-file kind, every file under
// the directory for a skill or hook.
func readManagedFiles(mf ManagedFile, full string) ([]contract.ArtifactFile, error) {
	info, err := os.Lstat(full)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		data, readErr := os.ReadFile(full)
		if readErr != nil {
			return nil, readErr
		}
		base := filepath.Base(full)
		if mf.Kind == "agent" {
			// The name the hash is taken under at Apply and in verify, not the
			// client's file name (reviewer.toml, .json, .agent.md).
			base = contract.AgentHashPath(mf.Name)
		}
		return []contract.ArtifactFile{{Path: base, Content: data, Executable: mf.executableOnDisk(base, execbit.IsExecutable(info.Mode()))}}, nil
	}
	var files []contract.ArtifactFile
	walkErr := filepath.WalkDir(full, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, relErr := filepath.Rel(full, p)
		if relErr != nil {
			return relErr
		}
		data, readErr := os.ReadFile(p)
		if readErr != nil {
			return readErr
		}
		fi, infoErr := d.Info()
		if infoErr != nil {
			return infoErr
		}
		// The same floor contentHashDirOS applies when the hash is *verified*:
		// a hook's files are executable by definition, so reading the bit off
		// the disk here would record a different hash from the one the check
		// recomputes — permanently, where the filesystem has no such bit. See
		// executableOnDisk for the rest of that asymmetry.
		slashRel := filepath.ToSlash(rel)
		files = append(files, contract.ArtifactFile{Path: slashRel, Content: data, Executable: mf.executableOnDisk(slashRel, execbit.IsExecutable(fi.Mode()))})
		return nil
	})
	if walkErr != nil {
		return nil, walkErr
	}
	return files, nil
}

func VerifyManaged(lock Lock, provider configurator.Provider, baseDir string) []DriftFinding {
	var findings []DriftFinding
	seen := make(map[string]bool, len(lock.Managed))

	for _, mf := range lock.Managed {
		key := mf.Kind + "\x00" + mf.Name
		if seen[key] {
			continue
		}
		seen[key] = true
		if f, ok := verifyArtifact(mf, provider, baseDir, lock.ScopeOf(), lock.Managed); ok {
			findings = append(findings, f)
		}
	}
	return findings
}

func verifyArtifact(mf ManagedFile, provider configurator.Provider, baseDir string, scope contract.Scope, managed []ManagedFile) (DriftFinding, bool) {
	finding := DriftFinding{Kind: mf.Kind, Name: mf.Name, Path: mf.Path}

	switch mf.Kind {
	case "mcp", "instructions":
		present, err := managedEntryPresent(mf, provider, baseDir)
		switch {
		case err != nil:
			finding.Reason, finding.Detail = DriftError, err.Error()
		case !present:
			finding.Reason = DriftUnregistered
		default:
			return DriftFinding{}, false
		}
		return finding, true
	}

	destRel, full, ok := managedDest(mf, provider, baseDir, scope)
	if !ok {
		return DriftFinding{}, false
	}
	finding.Path = destRel

	// Existence before content. Whether the path is on disk needs no recorded
	// hash, so it is checked ahead of the MaterializedHash gate below: an
	// artifact that is gone is missing whatever the lockfile knows about its
	// bytes. Stat also comes first because the walk helper wraps a missing
	// directory in a formatted error, and "gone" must not be reported as
	// "unreadable".
	if _, statErr := os.Stat(full); statErr != nil {
		if os.IsNotExist(statErr) {
			finding.Reason = DriftMissing
		} else {
			finding.Reason, finding.Detail = DriftError, statErr.Error()
		}
		return finding, true
	}

	// A held hook.json (old hashes) has no registration by design. A
	// registration drift would read as safe to prune: the hash reports it.
	heldSpec := mf.Kind == "hook" && slices.ContainsFunc(managed, func(o ManagedFile) bool {
		return o.Kind == mf.Kind && o.Name == mf.Name && o.ContentHash != mf.ContentHash &&
			filepath.Clean(o.Path) == filepath.Join(destRel, "hook.json")
	})

	// A Codex hook whose files are intact but whose registration is still in
	// config.toml is unchanged content with a stale registration: without this
	// the migration ran only when the hook's content changed, so after an
	// upgrade an unchanged KB hook stayed in config.toml, and doctor's
	// suggested `sync` changed nothing (#338). Checked ahead of the hash gate
	// for the same reason as existence: it needs no recorded hash.
	if mf.Kind == "hook" && !heldSpec && provider == configurator.ProviderCodex {
		_, stray, err := HookRegistrations(baseDir, provider, mf.Name)
		switch {
		case err != nil:
			finding.Reason, finding.Detail = DriftError, err.Error()
			return finding, true
		case stray > 0:
			finding.Reason = DriftUnregistered
			return finding, true
		}
	}

	// A Claude Code hook that is registered with a command that cannot run is
	// on disk and unchanged, and still never fires: before D267 that was every
	// hook on Windows, reported in-sync (#412). Re-registering it heals it — a
	// sync does so for the bootstrap hook on every run (EnsureBootstrapHook).
	if mf.Kind == "hook" && !heldSpec && provider == configurator.ProviderClaudeCode {
		problem, err := claudeHookCommandProblem(baseDir, mf.Name)
		switch {
		case err != nil:
			finding.Reason, finding.Detail = DriftError, err.Error()
			return finding, true
		case problem != "":
			finding.Reason, finding.Detail = DriftUnrunnable, problem
			return finding, true
		}
	}

	// A hook whose files are intact but whose registration was deleted never
	// fires, and nothing else reports it (#2101). Drift only when the registrar
	// would have registered it: a hook.json that does not load, or an event the
	// client never fires, leaves no registration by design and must not read as
	// drift forever.
	if mf.Kind == "hook" && !heldSpec && hookRegistrationExpected(provider, full) {
		managedN, _, err := HookRegistrationsScoped(baseDir, provider, scope, mf.Name)
		switch {
		case err != nil:
			finding.Reason, finding.Detail = DriftError, err.Error()
			return finding, true
		case managedN == 0:
			finding.Reason = DriftUnregistered
			return finding, true
		}
	}

	// Only the content comparison needs a hash: a pre-D138 entry whose files
	// are present stays unknown and is never rewritten.
	if mf.MaterializedHash == "" {
		finding.Reason = DriftUnknown
		return finding, true
	}

	onDisk, exists, err := onDiskHash(mf, provider, baseDir, scope, managed)
	var owned map[string]bool
	if mf.Kind != "agent" {
		owned = ownedPaths(managed, mf, destRel)
	}

	switch {
	case err != nil:
		finding.Reason, finding.Detail = DriftError, err.Error()
		return finding, true
	case !exists:
		finding.Reason = DriftMissing
		return finding, true
	case onDisk != mf.MaterializedHash:
		// Kiro 3.x upgraded our own bytes in place: not drift (#1717).
		if mf.Kind == "agent" && provider == configurator.ProviderKiro {
			if data, rerr := os.ReadFile(full); rerr == nil && kiroUpgradeAccepted(mf, full, data) {
				return DriftFinding{}, false
			}
		}
		finding.Reason = DriftModified
		return finding, true
	}
	if len(owned) > 0 {
		if extra := foreignFiles(full, owned); len(extra) > 0 {
			finding.Reason, finding.Detail = DriftForeign, "not in the lockfile: "+strings.Join(extra, ", ")
			return finding, true
		}
	}
	return DriftFinding{}, false
}

// onDiskHash hashes what an agent, skill or hook has on disk, the way
// MaterializedHash was recorded. exists is false when nothing is there (or the
// provider has no destination for it). Verification and the copy of an edited
// artifact (backup.go) both ask it, so they cannot disagree.
func onDiskHash(mf ManagedFile, provider configurator.Provider, baseDir string, scope contract.Scope, managed []ManagedFile) (hash string, exists bool, err error) {
	destRel, full, ok := managedDest(mf, provider, baseDir, scope)
	if !ok {
		return "", false, nil
	}
	if mf.Kind == "agent" {
		var data []byte
		data, err = os.ReadFile(full)
		if err == nil {
			hash = contract.HashArtifactFiles([]contract.ArtifactFile{{Path: contract.AgentHashPath(mf.Name), Content: data}})
		}
	} else {
		// skill/hook: a directory of its own. Hashed through the lockfile
		// entry, not through the kind alone: where the filesystem has no
		// execute bit, only ManagedFile.ExecutablePaths can tell an executable
		// skill helper from a plain one, and getting it wrong reports drift no
		// repair clears (see executableOnDisk).
		hash, err = contentHashDirManaged(mf, full, ownedPaths(managed, mf, destRel))
	}
	switch {
	case os.IsNotExist(err):
		return "", false, nil
	case err != nil:
		return "", false, err
	}
	return hash, true, nil
}

// ownedPaths is the set of files, relative to the artifact directory destRel
// and slash-separated, that the lockfile records for the artifact mf names. Nil
// when the lock records none inside the directory.
func ownedPaths(managed []ManagedFile, mf ManagedFile, destRel string) map[string]bool {
	var owned map[string]bool
	for _, o := range managed {
		if o.Kind != mf.Kind || o.Name != mf.Name {
			continue
		}
		rel, err := filepath.Rel(destRel, o.Path)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue // outside the directory: a generated plugin, a registration
		}
		if owned == nil {
			owned = map[string]bool{}
		}
		owned[filepath.ToSlash(rel)] = true
	}
	return owned
}

// foreignFiles lists, sorted and capped, the files under dir that owned does
// not name.
func foreignFiles(dir string, owned map[string]bool) []string {
	var extra []string
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if rel, relErr := filepath.Rel(dir, p); relErr == nil && !owned[filepath.ToSlash(rel)] {
			extra = append(extra, filepath.ToSlash(rel))
		}
		return nil
	})
	sort.Strings(extra)
	if len(extra) > 3 {
		extra = append(extra[:3], fmt.Sprintf("and %d more", len(extra)-3))
	}
	return extra
}

// managedDest resolves where an artifact of this kind lives on disk, returning
// the path relative to baseDir and the absolute one. ok is false when the
// artifact has no destination for this provider: an unsupported kind is not
// drift, it simply does not concern it.
func managedDest(mf ManagedFile, provider configurator.Provider, baseDir string, scope contract.Scope) (rel, full string, ok bool) {
	rel = mf.Path
	if mf.Kind == "agent" && !lockPathLocal(rel) {
		return "", "", false
	}
	if mf.Kind != "agent" {
		// skill/hook: a directory of its own.
		if rel = contract.DestDirScoped(mf.Kind, mf.Name, provider, scope); rel == "" {
			return "", "", false
		}
	}
	return rel, filepath.Join(baseDir, rel), true
}

// managedEntryPresent reports whether the managed key (mcp) or marker block
// (instructions) is still in the shared file it was merged into.
func managedEntryPresent(mf ManagedFile, provider configurator.Provider, baseDir string) (bool, error) {
	if !lockPathLocal(mf.Path) {
		return false, fmt.Errorf("%q: %w", mf.Path, ErrUnsafeManagedPath)
	}
	full := filepath.Join(baseDir, mf.Path)
	data, err := os.ReadFile(full)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read %s: %w", mf.Path, err)
	}

	if mf.Kind == "instructions" {
		// A corrupted block is not "unregistered": the heal would append a second
		// one. It is reported as an error that points to doctor (#1502).
		_, outcome := replaceBetweenMarkers(string(data), "")
		if outcome == blocktext.Corrupted {
			return false, fmt.Errorf("%s: %w; fix the markers by hand (`cartographer doctor` lists the file)", mf.Path, ErrCorruptedBlock)
		}
		return outcome == blocktext.Found, nil
	}

	// mcp: a TOML managed block, or a key in the provider's server map.
	if filepath.Ext(full) == ".toml" {
		begin, end := mcpServerMarkers(mf.Name)
		_, outcome := blocktext.ReplaceBlock(string(data), begin, end, "")
		if outcome == blocktext.Corrupted {
			return false, fmt.Errorf("%s: %w; fix the markers by hand (`cartographer doctor` lists the file)", mf.Path, ErrCorruptedBlock)
		}
		return outcome == blocktext.Found, nil
	}
	settings, err := loadJSONObject(full)
	if err != nil {
		return false, fmt.Errorf("parse %s: %w", mf.Path, err)
	}
	if _, present := configurator.MCPServerEntry(settings, provider, mf.Name); !present {
		return false, nil
	}
	return true, nil
}

// hookRegistrationExpected reports whether the registrar of provider would
// register the materialized hook in hookDir: only for the providers
// HookRegistrationsScoped counts reliably, and only when hook.json loads and
// its event is one the client fires.
//
// It must mirror the skip rules of the registrars, or a hook the registrar
// leaves out is drift forever (or a registered one is never noticed):
// registerHookSettings (claude-code), registerCodexHook, registerKiroHook, and
// the Antigravity registrar with antigravityHookEvents. A change to one of
// them changes this function.
func hookRegistrationExpected(provider configurator.Provider, hookDir string) bool {
	switch provider {
	case configurator.ProviderClaudeCode, configurator.ProviderCodex, configurator.ProviderKiro:
	case configurator.ProviderAntigravity:
		spec, err := loadHookSpec(hookDir)
		return err == nil && antigravityHookEvents[spec.Event]
	default:
		return false
	}
	spec, err := loadHookSpec(hookDir)
	if err != nil {
		return false
	}
	_, skip := hookEventWarning("", provider, spec.Event)
	return !skip
}

// LockAfterPartialPrune is lock without the files a refused prune did remove
// (removed). An artifact directory left partly standing gets its
// MaterializedHash recomputed over the files that remain: they were verified
// before the pass and are untouched, so the retry must not read the files sync
// itself removed as a change (#2218). Nothing is rebased when no file of the
// artifact was removed, or none remains.
func LockAfterPartialPrune(lock Lock, removed []ManagedFile, provider configurator.Provider, baseDir string) Lock {
	gone := make(map[string]bool, len(removed))
	touched := map[string]bool{}
	for _, mf := range removed {
		gone[mf.Kind+"\x00"+mf.Name+"\x00"+filepath.ToSlash(mf.Path)] = true
		touched[mf.Kind+"\x00"+mf.Name] = true
	}
	left := make([]ManagedFile, 0, len(lock.Managed))
	for _, mf := range lock.Managed {
		if !gone[mf.Kind+"\x00"+mf.Name+"\x00"+filepath.ToSlash(mf.Path)] {
			left = append(left, mf)
		}
	}
	rebased := map[string]string{}
	for _, mf := range left {
		key := mf.Kind + "\x00" + mf.Name
		if !touched[key] || (mf.Kind != "skill" && mf.Kind != "hook") || mf.MaterializedHash == "" {
			continue
		}
		if _, done := rebased[key]; done {
			continue
		}
		rebased[key] = ""
		destRel, full, ok := managedDest(mf, provider, baseDir, lock.ScopeOf())
		if !ok {
			continue
		}
		if h, err := contentHashDirManaged(mf, full, ownedPaths(left, mf, destRel)); err == nil {
			rebased[key] = h
		}
	}
	for i, mf := range left {
		if h := rebased[mf.Kind+"\x00"+mf.Name]; h != "" {
			left[i].MaterializedHash = h
		}
	}
	lock.Managed = left
	return lock
}
