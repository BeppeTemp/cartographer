package provisioning

// The copy of a hand-edited skill, agent or hook, taken before it is rewritten
// (D-new-backup-before-restore). Nothing reads it back: a restore stays a
// rewrite and the server the source of truth.

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/BeppeTemp/cartographer/internal/configurator"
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

// ErrBackupFailed is the refusal of a rewrite whose copy of the edited files
// could not be written: the files stay as they are and the next sync retries.
var ErrBackupFailed = errors.New("could not keep a copy of the edited files")

// writeBackupFile is a test seam: a failure part-way through building a copy.
var writeBackupFile = safewrite.WriteFileAtomicNoFollow

// EditedCopy describes the copy of one edited artifact.
type EditedCopy struct {
	Kind, Name string
	Dir        string // empty when no file could be copied
	Reason     string // "heal", "update"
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
}

// keepEditedCopy copies the files the lock owns of the agent, skill or hook mf
// into root (the client directory's BackupDirName) when they differ from what
// was recorded. It replaces the artifact's previous copy as a whole. ok is
// false when there is nothing to keep; on error the previous copy stands and
// the caller must not rewrite the artifact. An empty root keeps nothing, and a
// dry run only reads: the result is Planned.
func keepEditedCopy(opts ApplyOptions, mf ManagedFile, root, scope, reason string) (EditedCopy, bool, error) {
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
		if err == nil && (!exists || hash == mf.MaterializedHash) {
			return none, false, nil
		}
		if err == nil && mf.Kind == "agent" && opts.Provider == configurator.ProviderKiro {
			if data, rerr := os.ReadFile(full); rerr == nil && kiroUpgradeAccepted(mf, full, data) {
				return none, false, nil
			}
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
		files = append(files, backupFile{rel: rel, data: data})
	}
	if len(files) == 0 {
		// Nothing to write: the previous copy is worth more than an empty one.
		cp.Planned = opts.DryRun
		return cp, len(cp.Skipped) > 0, nil
	}
	if opts.DryRun {
		cp.Planned, cp.Files = true, len(files)
		return cp, true, nil
	}

	dir := backupDirFor(root, opts.Provider, scope, mf.Kind, mf.Name)
	// Never inside the client's destination tree, where a copy would be an
	// unowned file or a second skill the client loads.
	if rel, err := filepath.Rel(filepath.Dir(full), dir); err == nil && filepath.IsLocal(rel) {
		return none, false, fmt.Errorf("backup folder %s is inside %s", dir, filepath.Dir(full))
	}
	origin := fmt.Sprintf("directory: %s\ndate: %s\nreason: %s\n", filepath.ToSlash(dirRel), time.Now().UTC().Format(time.RFC3339), reason)
	if opts.Lock.ScopeOf() != contract.ScopeGlobal {
		origin += "workspace: " + opts.BaseDir + "\n"
	}
	if err := replaceBackup(root, dir, files, []byte(origin)); err != nil {
		return none, false, err
	}
	cp.Dir, cp.Files = dir, len(files)
	return cp, true, nil
}

// keepBeforeRewrite is Apply's call at a write site: it copies what a diverged
// artifact has on disk before a rewrite and records it in result. An error
// means the artifact must not be rewritten. A dry run never fails: status runs
// one, and the copy changes nothing it computes.
func keepBeforeRewrite(opts ApplyOptions, result *AppliedResult, a contract.Artifact, reason string) error {
	i := slices.IndexFunc(opts.Lock.Managed, func(mf ManagedFile) bool { return mf.Kind == a.Kind && mf.Name == a.Name })
	if i < 0 {
		return nil // written for the first time: nothing to compare
	}
	cp, ok, err := keepEditedCopy(opts, opts.Lock.Managed[i], opts.BackupDir, opts.BackupScope, reason)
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
func replaceBackup(root, dir string, files []backupFile, origin []byte) error {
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
	if err := writeBackupFile(anchor, filepath.Join(next, "ORIGIN.txt"), origin, 0o600); err != nil {
		return err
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
