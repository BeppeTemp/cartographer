package safewrite

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Seams for fault injection: a full disk and a kill between the truncate and
// the write are the failures the atomic writer exists for, and no test host
// produces them on demand.
var (
	syncFile   = func(f *os.File) error { return f.Sync() }
	renameFile = os.Rename
)

// WriteFileAtomicNoFollow replaces the file at path with data in one step, for
// files the user shares with Cartographer (CLAUDE.md, a client's settings JSON,
// config.toml, the lockfile): os.WriteFile truncates first, so ENOSPC, a crash or
// a SessionStart hook killed by its client's timeout between the truncate and the
// write leaves the user's file empty or partial (#1502).
//
// The file and every directory component between baseDir and it are checked as
// CheckPath does; a destination behind a link is refused. The data goes to a
// temp file in the same directory (created exclusively, O_EXCL), is fsynced, and
// renamed over path; the rename replaces a link rather than following it, except for a link the
// allow set lists, which is resolved and the target written, the link kept. The
// mode of an existing file is kept, perm applies to a new one. When the file
// already holds exactly data nothing is written, so its mtime and inode stay
// (a client's file watcher is not woken at every sync). A failure removes the
// temp file and leaves path as it was.
func WriteFileAtomicNoFollow(baseDir, path string, data []byte, perm os.FileMode) error {
	_, err := WriteFileAtomicNoFollowChanged(baseDir, path, data, perm)
	return err
}

// maxLinkHops bounds the chain behind a listed link.
const maxLinkHops = 32

// resolveLink follows link through a chain of links to the first path that is
// not one (it may not exist: a dangling link is created through). Every link of
// the chain must be listed, else the chain stops there with the usual refusal.
// A relative target is resolved as the kernel does, against the physical
// directory of the link (a listed directory link above it changes what ".."
// means); a hop is matched in its physical spelling against the allow set
// (canonicalized when set, so a user may list the logical path they see).
func resolveLink(link string) (string, error) {
	phys := link
	for range maxLinkHops {
		info, err := os.Lstat(phys)
		if err != nil || info.Mode()&os.ModeSymlink == 0 {
			return phys, nil
		}
		if phys != link && !isAllowedPhys(phys) {
			return "", refusal(phys)
		}
		t, err := os.Readlink(phys)
		if err != nil {
			return "", err
		}
		if filepath.IsAbs(t) {
			phys = canonicalPath(t)
			continue
		}
		parent := filepath.Dir(phys)
		if real, evalErr := filepath.EvalSymlinks(parent); evalErr == nil {
			parent = real
		}
		phys = filepath.Join(parent, t)
	}
	return "", fmt.Errorf("%w: symlink %s leads through more than %d links", ErrSymlinkDestination, link, maxLinkHops)
}

// WriteFileAtomicNoFollowChanged is WriteFileAtomicNoFollow that also says
// whether the file was written (false: it already held exactly data).
//
// What it does not keep, unlike an in-place write: it replaces a read-only (0444)
// file that os.WriteFile would have refused, and a rename gives the file a new
// inode, so the owner, ACLs, extended attributes and hard links of the original
// are not carried over; only the permission bits are. It refuses nothing the
// in-place writer accepted.
func WriteFileAtomicNoFollowChanged(baseDir, path string, data []byte, perm os.FileMode) (changed bool, err error) {
	return writeAtomic(baseDir, path, data, perm, nil)
}

// ErrChangedUnderneath marks a write given up because the file no longer held
// the bytes the caller merged into: another process (a client saving its own
// state) wrote it between the read and the rename (#2639).
var ErrChangedUnderneath = errors.New("file changed while it was being updated")

// WriteFileAtomicNoFollowIfUnchanged is WriteFileAtomicNoFollowChanged for a
// read-merge-write: base is what the caller read and merged into data
// (existed false: the file was absent). Just before the rename the file is read
// again, and when it differs from base nothing is written and the error matches
// ErrChangedUnderneath, so the caller can merge again from the new bytes. The
// window between that check and the rename is not closed (no lock is shared
// with a client), only made microseconds wide instead of the whole merge.
func WriteFileAtomicNoFollowIfUnchanged(baseDir, path string, data []byte, perm os.FileMode, base []byte, existed bool) (changed bool, err error) {
	return writeAtomic(baseDir, path, data, perm, &baseline{bytes: base, existed: existed})
}

// RetryChanged runs edit once more on ErrChangedUnderneath.
func RetryChanged(edit func() error) error {
	err := edit()
	if errors.Is(err, ErrChangedUnderneath) {
		err = edit()
	}
	return err
}

// RemoveIfUnchanged is Remove, refused when the file no longer holds base.
func RemoveIfUnchanged(baseDir, path string, base []byte) error {
	if !(&baseline{bytes: base, existed: true}).unchanged(path) {
		return fmt.Errorf("%w: %s", ErrChangedUnderneath, path)
	}
	return Remove(baseDir, path)
}

type baseline struct {
	bytes   []byte
	existed bool
}

// unchanged reports whether path still holds what b read.
func (b *baseline) unchanged(path string) bool {
	cur, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return !b.existed
	}
	return err == nil && b.existed && bytes.Equal(cur, b.bytes)
}

func writeAtomic(baseDir, path string, data []byte, perm os.FileMode, base *baseline) (changed bool, err error) {
	if err := CheckPath(baseDir, path); err != nil {
		return false, err
	}
	// A listed leaf link is followed: the temp file and the rename act on the
	// resolved target, so the link survives (a rename over path would replace it).
	link := path
	if info, lerr := os.Lstat(path); lerr == nil && info.Mode()&os.ModeSymlink != 0 && isAllowed(path) {
		if path, err = resolveLink(path); err != nil {
			return false, err
		}
		defer func() { err = notWritable(baseDir, link, err, true) }()
	} else {
		defer func() { err = notWritable(baseDir, link, err, false) }()
	}
	mode := perm
	if info, statErr := os.Lstat(path); statErr == nil {
		if !info.Mode().IsRegular() && link != path {
			return false, refusal(link)
		}
		if info.Mode().IsRegular() {
			mode = info.Mode().Perm()
			if existing, readErr := os.ReadFile(path); readErr == nil && bytes.Equal(existing, data) {
				return false, nil
			}
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return false, statErr
	}

	RemoveStaleTemps(filepath.Dir(path), "."+filepath.Base(path)+".cartographer-tmp-")
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".cartographer-tmp-*")
	if err != nil {
		return false, err
	}
	tmpName := tmp.Name()
	defer func() {
		if err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()
	if _, err = tmp.Write(data); err != nil {
		return false, fmt.Errorf("write %s: %w", tmpName, err)
	}
	if err = syncFile(tmp); err != nil {
		return false, fmt.Errorf("sync %s: %w", tmpName, err)
	}
	if err = tmp.Close(); err != nil {
		return false, err
	}
	if err = os.Chmod(tmpName, mode); err != nil {
		return false, err
	}
	if base != nil && !base.unchanged(path) {
		return false, fmt.Errorf("%w: %s", ErrChangedUnderneath, link)
	}
	if err = renameFile(tmpName, path); err != nil {
		return false, err
	}
	return true, nil
}

// StaleTempAge is how old a temp file of an atomic write must be to be taken for
// the leftover of a killed process (the hook timeout above): a write in
// progress, in this or another process, is seconds old.
const StaleTempAge = time.Hour

// RemoveStaleTemps removes the regular files of dir whose name starts with
// prefix and that were last modified more than StaleTempAge ago: the temp files
// a killed atomic write left beside the file. Best effort, a failure is ignored,
// and a link or a directory is never touched.
func RemoveStaleTemps(dir, prefix string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), prefix) || !e.Type().IsRegular() {
			continue
		}
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > StaleTempAge {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}
