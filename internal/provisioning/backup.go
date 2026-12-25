package provisioning

// The copy of a hand-edited skill, agent or hook, taken before it is rewritten
// (D-new-backup-before-restore). Nothing reads it back: a restore stays a
// rewrite and the server the source of truth.

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/execbit"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
	"github.com/BeppeTemp/cartographer/internal/safewrite"
)

// BackupDirName is the folder of the copies, in the client directory.
const BackupDirName = ".cartographer-backups"

// Limits of one artifact's copy. A file past them is named, not copied.
const (
	backupMaxFile  = 1 << 20
	backupMaxTotal = 8 << 20
	backupMaxFiles = 200
)

// Siblings of an artifact's folder while it is replaced. backupSegment escapes
// "~", so no artifact name can collide with them.
const (
	backupNewSuffix = "~new"
	backupOldSuffix = "~old"
)

// Metadata of a copy, beside ORIGIN.txt. backupWritten lists the digests of
// the bytes the rewrite after the copy was about to write; backupPending is
// there from a copy that precedes a rewrite or a removal, and from a rewrite of
// an unedited artifact that has a copy, until Apply records the artifact as
// written.
const (
	backupWritten = "WRITTEN"
	backupPending = "PENDING"
)

// ErrBackupFailed is the refusal of a rewrite whose copy of the edited files
// could not be written: the files stay as they are and the next sync retries.
var ErrBackupFailed = errors.New("could not keep a copy of the edited files")

// writeBackupFile is a test seam: a failure part-way through building a copy.
var writeBackupFile = safewrite.WriteFileAtomicNoFollow

// EditedCopy describes the copy of one edited artifact.
type EditedCopy struct {
	Kind, Name string
	Dir        string // empty when no file could be copied
	Reason     string // "heal", "update", "reconnect"
	Files      int
	Skipped    []string // files not copied: links and files over the limits
	Planned    bool     // a dry run: nothing was written, Dir is empty
}

// backupDirFor is the folder of one artifact's copy under root. scope is
// "global" (or empty) or the workspace's canonical path, which is hashed: a
// path is not a safe folder name.
func backupDirFor(root string, provider configurator.Provider, scope, kind, name string) string {
	return filepath.Join(root, backupSegment(string(provider)), backupScopeKey(scope), backupSegment(kind), backupSegment(name))
}

func backupScopeKey(scope string) string {
	if scope == "" || scope == "global" {
		return "global"
	}
	sum := sha256.Sum256([]byte(scope))
	return fmt.Sprintf("ws-%x", sum[:6])
}

// backupSegment escapes s as one path component: bytes outside [A-Za-z0-9._-]
// as %XX, and the dots of "." and "..".
func backupSegment(s string) string {
	var sb strings.Builder
	for i := range len(s) {
		c := s[i]
		plain := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			c == '_' || c == '-' || c == '.' && s != "." && s != ".."
		if plain {
			sb.WriteByte(c)
		} else {
			fmt.Fprintf(&sb, "%%%02X", c)
		}
	}
	return sb.String()
}

type backupFile struct {
	rel  string // relative to the artifact directory, slash-separated
	data []byte
	exec bool // of a file read from the artifact directory
}

// keepEditedCopy copies the files the lock owns of the agent, skill or hook mf
// into root (the client directory's BackupDirName) when they differ from what
// was recorded. It replaces the artifact's previous copy as a whole. ok is
// false when there is nothing to keep; on error the previous copy stands and
// the caller must not rewrite the artifact. An empty root keeps nothing, and a
// dry run only reads: the result is Planned.
//
// incoming is what the caller is about to write, nil when it only removes. A
// removal can fail after it deleted files, so its copy is pending too. A
// rewrite can fail after it changed files, and the lock then keeps the old
// hash: the retry finds Cartographer's own bytes, which must not replace the
// only copy of the edit (see keepOverPrevious).
func keepEditedCopy(opts ApplyOptions, mf ManagedFile, root, scope, reason string, incoming []contract.ArtifactFile) (EditedCopy, bool, error) {
	none := EditedCopy{}
	if root == "" || mf.MaterializedHash == "" || mf.Kind != "agent" && mf.Kind != "skill" && mf.Kind != "hook" {
		return none, false, nil
	}
	destRel, full, ok := managedDest(mf, opts.Provider, opts.BaseDir, opts.Lock.ScopeOf())
	if !ok {
		return none, false, nil
	}

	// The artifact directory and the owned files in it.
	dirRel, owned := destRel, []string(nil)
	if mf.Kind == "agent" {
		dirRel, owned = filepath.Dir(destRel), []string{filepath.Base(full)}
	} else {
		for rel := range ownedPaths(opts.Lock.Managed, mf, destRel) {
			owned = append(owned, rel)
		}
		slices.Sort(owned)
	}
	artifactDir := filepath.Join(opts.BaseDir, dirRel)
	dir := backupDirFor(root, opts.Provider, scope, mf.Kind, mf.Name)
	// An unedited artifact has nothing to copy, but a rewrite of it that stops
	// part-way leaves a mix the next run reads as an edit: an earlier copy is
	// told what is Cartographer's own.
	unedited := false
	recordOnly := func() bool {
		if opts.DryRun {
			return false
		}
		_, err := os.Lstat(dir)
		return !errors.Is(err, fs.ErrNotExist)
	}

	// A link or special file where we wrote a file is an edit, and hashing it
	// would follow it (or wait on a FIFO): hash only plain files.
	plain := true
	for _, rel := range owned {
		info, err := os.Lstat(filepath.Join(artifactDir, filepath.FromSlash(rel)))
		if err == nil && !info.Mode().IsRegular() {
			plain = false
		}
	}
	if plain {
		// A hash that cannot be computed counts as a difference: the reads
		// below decide whether there is something to copy, or fail.
		hash, exists, err := onDiskHash(mf, opts.Provider, opts.BaseDir, opts.Lock.ScopeOf(), opts.Lock.Managed)
		unedited = err == nil && (!exists || hash == mf.MaterializedHash)
		if !unedited && err == nil && mf.Kind == "agent" && opts.Provider == configurator.ProviderKiro {
			data, rerr := os.ReadFile(full)
			unedited = rerr == nil && kiroUpgradeAccepted(mf, full, data)
		}
		if unedited && !recordOnly() {
			return none, false, nil
		}
	}

	cp := EditedCopy{Kind: mf.Kind, Name: mf.Name, Reason: reason}
	var files []backupFile
	total := 0
	for _, rel := range owned {
		// SOURCE.env is generated: the next write brings it back byte for byte.
		if mf.Kind == "skill" && rel == skillSourceEnvFile {
			continue
		}
		path := filepath.Join(artifactDir, filepath.FromSlash(rel))
		info, err := os.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return none, false, fmt.Errorf("copy %s: %w", rel, err)
		}
		if !info.Mode().IsRegular() {
			cp.Skipped = append(cp.Skipped, rel+" (not a plain file)")
			continue
		}
		if len(files) == backupMaxFiles {
			cp.Skipped = append(cp.Skipped, rel+" (too many files)")
			continue
		}
		data, _, err := safewrite.ReadRegularNoFollow(opts.BaseDir, path, int64(min(backupMaxFile, backupMaxTotal-total)))
		if errors.Is(err, safewrite.ErrTooLarge) {
			cp.Skipped = append(cp.Skipped, rel+" (too large)")
			continue
		}
		if err != nil {
			return none, false, fmt.Errorf("copy %s: %w", rel, err)
		}
		total += len(data)
		files = append(files, backupFile{rel: rel, data: data, exec: execbit.IsExecutable(info.Mode())})
	}
	// Providers that share a destination (.agents/skills) write the same bytes:
	// after the first one, the next finds them there with its own old hash. A
	// rewrite that changes nothing loses nothing, so no first copy is made.
	if !unedited && len(cp.Skipped) == 0 && len(files) > 0 && holdsIncoming(mf.Kind, files, owned, incoming) {
		if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
			return none, false, nil
		}
	}
	if len(files) == 0 && !unedited {
		// Nothing to write: the previous copy is worth more than an empty one.
		cp.Planned = opts.DryRun
		return cp, len(cp.Skipped) > 0, nil
	}
	written := map[string][]string{}
	for _, f := range incoming {
		rel := f.Path
		if mf.Kind == "agent" {
			rel = owned[0]
		}
		written[rel] = append(written[rel], backupDigest(f.Content))
	}
	if unedited {
		for _, f := range files {
			written[f.rel] = append(written[f.rel], backupDigest(f.data))
		}
	}
	files, written, stands, err := keepOverPrevious(filepath.Dir(root), dir, files, written)
	if err != nil {
		return none, false, err
	}
	if unedited || stands && len(cp.Skipped) == 0 {
		// The rewrite or removal after this one is pending too.
		if !opts.DryRun {
			if err := markPending(filepath.Dir(root), dir, written); err != nil {
				return none, false, err
			}
		}
		return none, false, nil
	}
	if opts.DryRun {
		cp.Planned, cp.Files = true, len(files)
		return cp, true, nil
	}

	// Never inside the client's destination tree, where a copy would be an
	// unowned file or a second skill the client loads.
	if rel, err := filepath.Rel(filepath.Dir(full), dir); err == nil && filepath.IsLocal(rel) {
		return none, false, fmt.Errorf("backup folder %s is inside %s", dir, filepath.Dir(full))
	}
	origin := fmt.Sprintf("directory: %s\ndate: %s\nreason: %s\n", filepath.ToSlash(dirRel), time.Now().UTC().Format(time.RFC3339), reason)
	if opts.Lock.ScopeOf() != contract.ScopeGlobal {
		origin += "workspace: " + opts.BaseDir + "\n"
	}
	meta := []backupFile{{rel: "ORIGIN.txt", data: []byte(origin)}, {rel: backupPending}}
	if len(written) > 0 {
		meta = append(meta, backupFile{rel: backupWritten, data: writtenList(written)})
	}
	if err := replaceBackup(root, dir, files, meta); err != nil {
		return none, false, err
	}
	cp.Dir, cp.Files = dir, len(files)
	return cp, true, nil
}

// holdsIncoming reports whether every file read from disk is already what the
// rewrite writes: the bytes and, for a skill or hook where the filesystem has
// one, the execute bit (a chmod is an edit).
func holdsIncoming(kind string, disk []backupFile, owned []string, incoming []contract.ArtifactFile) bool {
	return !slices.ContainsFunc(disk, func(f backupFile) bool {
		return !slices.ContainsFunc(incoming, func(in contract.ArtifactFile) bool {
			if kind == "agent" {
				return f.rel == owned[0] && bytes.Equal(f.data, in.Content)
			}
			return f.rel == in.Path && bytes.Equal(f.data, in.Content) &&
				(!execBitSupported || contract.EffectiveExecutable(kind, f.rel, f.exec) == in.Executable)
		})
	})
}

func backupDigest(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }

// keepOverPrevious decides what the next copy holds, given the files on disk
// and the previous copy at dir. A file is Cartographer's own when its bytes are
// about to be written, or were by the rewrite the previous copy preceded. When
// every file on disk is, the previous copy stands. While that rewrite is
// pending, the previous copy's version of an own or vanished file is carried
// into the next one; a completed copy is replaced whole. The second result is
// written plus, while pending, the digests recorded before.
func keepOverPrevious(anchor, dir string, disk []backupFile, written map[string][]string) ([]backupFile, map[string][]string, bool, error) {
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		return disk, written, false, nil
	}
	if err := safewrite.CheckPath(anchor, dir); err != nil {
		return nil, nil, false, err
	}
	before := map[string][]string{}
	data, _, err := safewrite.ReadRegularNoFollow(anchor, filepath.Join(dir, backupWritten), backupMaxFile)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, nil, false, err
	}
	for line := range strings.Lines(string(data)) {
		if digest, rel, ok := strings.Cut(strings.TrimSuffix(line, "\n"), " "); ok {
			before[rel] = append(before[rel], digest)
		}
	}
	own := func(f backupFile) bool {
		d := backupDigest(f.data)
		return slices.Contains(written[f.rel], d) || slices.Contains(before[f.rel], d)
	}
	stands := !slices.ContainsFunc(disk, func(f backupFile) bool { return !own(f) })

	if _, err := os.Lstat(filepath.Join(dir, backupPending)); errors.Is(err, fs.ErrNotExist) {
		return disk, written, stands, nil
	} else if err != nil {
		return nil, nil, false, err
	}
	for rel, digests := range before {
		for _, d := range digests {
			if !slices.Contains(written[rel], d) {
				written[rel] = append(written[rel], d)
			}
		}
	}
	merged := slices.DeleteFunc(slices.Clone(disk), own)
	taken := map[string]bool{}
	for _, f := range merged {
		taken[f.rel] = true
	}
	filesDir := filepath.Join(dir, "files")
	err = filepath.WalkDir(filesDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		rel, err := filepath.Rel(filesDir, path)
		if err != nil || taken[filepath.ToSlash(rel)] {
			return err
		}
		data, _, err := safewrite.ReadRegularNoFollow(anchor, path, backupMaxFile)
		if err != nil {
			return err
		}
		taken[filepath.ToSlash(rel)] = true
		merged = append(merged, backupFile{rel: filepath.ToSlash(rel), data: data})
		return nil
	})
	if err != nil {
		return nil, nil, false, err
	}
	// An own file the previous copy does not hold is kept as it is.
	for _, f := range disk {
		if !taken[f.rel] {
			merged = append(merged, f)
		}
	}
	return merged, written, stands, nil
}

func writtenList(written map[string][]string) []byte {
	var sb strings.Builder
	for _, rel := range slices.Sorted(maps.Keys(written)) {
		for _, d := range written[rel] {
			fmt.Fprintf(&sb, "%s %s\n", d, rel)
		}
	}
	return []byte(sb.String())
}

// markPending records, on a copy that stands, the rewrite about to happen.
func markPending(anchor, dir string, written map[string][]string) error {
	if err := writeBackupFile(anchor, filepath.Join(dir, backupWritten), writtenList(written), 0o600); err != nil {
		return err
	}
	return writeBackupFile(anchor, filepath.Join(dir, backupPending), nil, 0o600)
}

// settleBackup records that the rewrite after an artifact's copy is done: the
// next copy replaces this one whole.
func settleBackup(root, dir string) error {
	path := filepath.Join(dir, backupPending)
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return safewrite.Remove(filepath.Dir(root), path)
}

// keepBeforeRewrite is Apply's call at a write site: it copies what a diverged
// artifact has on disk before a rewrite and records it in result. An error
// means the artifact must not be rewritten. A dry run never fails: status runs
// one, and the copy changes nothing it computes.
func keepBeforeRewrite(opts ApplyOptions, result *AppliedResult, a contract.Artifact, reason string, incoming []contract.ArtifactFile) error {
	i := slices.IndexFunc(opts.Lock.Managed, func(mf ManagedFile) bool { return mf.Kind == a.Kind && mf.Name == a.Name })
	if i < 0 {
		return nil // written for the first time: nothing to compare
	}
	cp, ok, err := keepEditedCopy(opts, opts.Lock.Managed[i], opts.BackupDir, opts.BackupScope, reason, incoming)
	if err != nil {
		if opts.DryRun {
			return nil
		}
		return fmt.Errorf("%w: %w", ErrBackupFailed, err)
	}
	if ok {
		result.EditedCopies = append(result.EditedCopies, cp)
	}
	return nil
}

// KeepEditedCopies copies every agent, skill and hook among rows, the entries of
// one projection's lock that a caller is about to remove (reconnect), whose
// files differ from the recorded hash. It stops at the first copy that cannot be written, naming the
// artifact; the copies made until then are returned with the error. A dry run
// only reads.
func KeepEditedCopies(lock Lock, rows []ManagedFile, provider configurator.Provider, baseDir, root, scope string, dryRun bool) ([]EditedCopy, error) {
	opts := ApplyOptions{Provider: provider, BaseDir: baseDir, Lock: lock, DryRun: dryRun}
	var copies []EditedCopy
	seen := map[string]bool{}
	for _, mf := range rows {
		// One copy per artifact: a second row would replace the first's.
		key := mf.Kind + "/" + mf.Name
		if seen[key] {
			continue
		}
		seen[key] = true
		cp, ok, err := keepEditedCopy(opts, mf, root, scope, "reconnect", nil)
		if err != nil {
			return copies, fmt.Errorf("%s: %w", key, err)
		}
		if ok {
			copies = append(copies, cp)
		}
	}
	return copies, nil
}

// SweepBackups removes the copies of provider's projection in scope whose
// artifact is not in keep. root is the client directory's BackupDirName folder.
func SweepBackups(root, provider, scope string, keep []ManagedFile) error {
	kept := map[string]bool{}
	for _, mf := range keep {
		kept[filepath.Join(backupSegment(mf.Kind), backupSegment(mf.Name))] = true
	}
	anchor := filepath.Dir(root)
	providerDir := filepath.Join(root, backupSegment(provider))
	scopeDir := filepath.Join(providerDir, backupScopeKey(scope))
	kinds, err := readBackupDir(anchor, scopeDir)
	if err != nil {
		return err
	}
	var errs []error
	for _, kind := range kinds {
		kindDir := filepath.Join(scopeDir, kind.Name())
		names, err := readBackupDir(anchor, kindDir)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, e := range names {
			// A sibling left by a crash may hold the only copy: it goes or
			// stays with its artifact.
			name := strings.TrimSuffix(strings.TrimSuffix(e.Name(), backupNewSuffix), backupOldSuffix)
			if !kept[filepath.Join(kind.Name(), name)] {
				errs = append(errs, removeBackupTree(anchor, filepath.Join(kindDir, e.Name())))
			}
		}
		_ = safewrite.RemoveEmptyDir(kindDir) // fails while a copy is left
	}
	_ = safewrite.RemoveEmptyDir(scopeDir)
	_ = safewrite.RemoveEmptyDir(providerDir)
	return errors.Join(errs...)
}

// SweepLeftBackups removes the copies of the artifacts that left the lock: in
// previous, not in now. A copy of an artifact previous never named stays: the
// caller may hold entries out of the lock it passes, and reconnect empties it
// before an artifact it may not reinstall.
func SweepLeftBackups(root, provider, scope string, previous, now []ManagedFile) error {
	kept := map[string]bool{}
	for _, mf := range now {
		kept[mf.Kind+"/"+mf.Name] = true
	}
	anchor := filepath.Dir(root)
	providerDir := filepath.Join(root, backupSegment(provider))
	scopeDir := filepath.Join(providerDir, backupScopeKey(scope))
	var errs []error
	for _, mf := range previous {
		if kept[mf.Kind+"/"+mf.Name] {
			continue
		}
		kindDir := filepath.Join(scopeDir, backupSegment(mf.Kind))
		dir := filepath.Join(kindDir, backupSegment(mf.Name))
		for _, d := range []string{dir, dir + backupNewSuffix, dir + backupOldSuffix} {
			errs = append(errs, removeBackupTree(anchor, d))
		}
		// Each fails while a copy is left.
		_ = safewrite.RemoveEmptyDir(kindDir)
		_ = safewrite.RemoveEmptyDir(scopeDir)
		_ = safewrite.RemoveEmptyDir(providerDir)
	}
	return errors.Join(errs...)
}

// RemoveBackups removes every copy of provider's artifacts under root.
func RemoveBackups(root, provider string) error {
	return removeBackupTree(filepath.Dir(root), filepath.Join(root, backupSegment(provider)))
}

// RemoveBackupRoot removes root, the client directory's BackupDirName folder,
// and every copy in it.
func RemoveBackupRoot(root string) error {
	return removeBackupTree(filepath.Dir(root), root)
}

// readBackupDir lists a folder of ours, refusing a link on the way to it. A
// missing one is empty.
func readBackupDir(anchor, dir string) ([]os.DirEntry, error) {
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err := safewrite.CheckPath(anchor, dir); err != nil {
		return nil, err
	}
	return os.ReadDir(dir)
}

// replaceBackup builds the new copy beside dir and swaps it in. A failure
// before the swap leaves the previous copy. Every write, mkdir and remove is
// anchored at the client directory, the parent of root.
func replaceBackup(root, dir string, files, meta []backupFile) error {
	anchor := filepath.Dir(root)
	next, old := dir+backupNewSuffix, dir+backupOldSuffix

	// A crash between the two renames left the only copy at old.
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		if _, err := os.Lstat(old); err == nil {
			if err := renameBackup(anchor, old, dir); err != nil {
				return err
			}
		}
	}
	for _, stale := range []string{next, old} {
		if err := removeBackupTree(anchor, stale); err != nil {
			return err
		}
	}

	if err := safewrite.MkdirAllNoFollow(anchor, filepath.Join(next, "files"), 0o700); err != nil {
		return err
	}
	if err := narrowBackupModes(root, filepath.Dir(dir)); err != nil {
		return err
	}
	for _, f := range files {
		path := filepath.Join(next, "files", filepath.FromSlash(f.rel))
		if err := safewrite.MkdirAllNoFollow(anchor, filepath.Dir(path), 0o700); err != nil {
			return err
		}
		if err := writeBackupFile(anchor, path, f.data, 0o600); err != nil {
			return err
		}
	}
	for _, f := range meta {
		if err := writeBackupFile(anchor, filepath.Join(next, f.rel), f.data, 0o600); err != nil {
			return err
		}
	}

	replacing := true
	if err := renameBackup(anchor, dir, old); errors.Is(err, fs.ErrNotExist) {
		replacing = false
	} else if err != nil {
		return err
	}
	if err := renameBackup(anchor, next, dir); err != nil {
		if replacing {
			_ = renameBackup(anchor, old, dir)
		}
		return err
	}
	// The new copy is in place: a leftover of the old one is retried next time.
	_ = removeBackupTree(anchor, old)
	return nil
}

// renameBackup renames a folder of ours, refusing a link or a file standing in
// for it.
func renameBackup(anchor, from, to string) error {
	info, err := os.Lstat(from)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return safewrite.Refusal(from)
	}
	for _, p := range []string{from, to} {
		if err := safewrite.CheckPath(anchor, p); err != nil {
			return err
		}
	}
	return os.Rename(from, to)
}

// removeBackupTree removes a folder of ours file by file: never os.RemoveAll,
// and a link someone planted in it is refused, never followed. A missing dir is
// not an error.
func removeBackupTree(anchor, dir string) error {
	info, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return safewrite.Refusal(dir)
	}
	if err := safewrite.CheckPath(anchor, dir); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		path := filepath.Join(dir, e.Name())
		if e.IsDir() {
			err = removeBackupTree(anchor, path)
		} else {
			err = safewrite.Remove(anchor, path)
		}
		if err != nil {
			return err
		}
	}
	return safewrite.RemoveEmptyDir(dir)
}

// narrowBackupModes drops the group and other bits of the folders from dir up
// to root. Windows has none: the folder inherits the profile's access.
func narrowBackupModes(root, dir string) error {
	for {
		info, err := os.Lstat(dir)
		if err != nil {
			return err
		}
		if info.IsDir() && info.Mode().Perm()&0o077 != 0 {
			if err := os.Chmod(dir, info.Mode().Perm()&^0o077); err != nil {
				return err
			}
		}
		if dir == root || dir == filepath.Dir(dir) {
			return nil
		}
		dir = filepath.Dir(dir)
	}
}
