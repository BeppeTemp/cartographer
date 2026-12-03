package tray

import (
	"os"
	"path/filepath"
)

// ExeIdentity is what tells one build of the tray's executable from another:
// the path it was launched as, the file that path resolves to, and that file's
// size and modification time. A Homebrew upgrade retargets the symlink (the
// resolved path changes); an installer overwrites the file (size or mtime).
type ExeIdentity struct {
	Path   string // as launched (os.Executable)
	Target string // filepath.EvalSymlinks(Path)
	Size   int64
	MTime  int64 // UnixNano
}

// ReadExeIdentity reads the identity of the file at path. An error means the
// target is gone (or unreadable).
func ReadExeIdentity(path string) (ExeIdentity, error) {
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return ExeIdentity{}, err
	}
	fi, err := os.Stat(target)
	if err != nil {
		return ExeIdentity{}, err
	}
	return ExeIdentity{Path: path, Target: target, Size: fi.Size(), MTime: fi.ModTime().UnixNano()}, nil
}

// ExeWatch compares the running executable's identity with the file now at its
// path. A difference counts only when two consecutive checks see one (a file
// caught mid-replacement does not trigger it).
type ExeWatch struct {
	start   ExeIdentity
	read    func(string) (ExeIdentity, error) // ReadExeIdentity; a test may replace it
	logf    func(string, ...any)
	strikes int
	wasGone bool // the last differing check found the path unreadable
	// loggedGone and loggedRelaunch remember which verdict was logged, so a
	// path that is gone and later comes back logs each once.
	loggedGone, loggedRelaunch bool
}

// NewExeWatch records the identity of the executable at path.
func NewExeWatch(path string, logf func(string, ...any)) (*ExeWatch, error) {
	id, err := ReadExeIdentity(path)
	if err != nil {
		return nil, err
	}
	return &ExeWatch{start: id, read: ReadExeIdentity, logf: logf}, nil
}

// Changed re-reads the executable and reports whether it differs from the one
// recorded at start on this and the previous call, so the caller must call it
// once per poll tick and nowhere else (a menu open next to a tick would count
// twice). relaunch says the launch path itself still resolves, to another
// build: a service manager that starts the tray again from that path then finds
// the new binary. When the path is gone (a plist that names a versioned
// Cellar path) a relaunch would find nothing, so the tray must stay up; the
// caller keeps calling, and the verdict turns to relaunch when a build appears
// at the path again. It logs each verdict once, without saying what the tray
// does next: only the caller knows whether it exits (see Run's checkExe).
func (w *ExeWatch) Changed() (changed, relaunch bool) {
	cur, err := w.read(w.start.Path)
	if err == nil && cur == w.start {
		w.strikes = 0
		return false, false
	}
	if gone := err != nil; gone != w.wasGone {
		// The verdict turned (gone <-> another build at the path): it must
		// hold for two consecutive checks again.
		w.wasGone = gone
		w.strikes = 0
	}
	w.strikes++
	if w.strikes < 2 {
		return false, false
	}
	logged := &w.loggedGone
	if err == nil {
		logged = &w.loggedRelaunch
	}
	if !*logged {
		*logged = true
		if w.logf != nil {
			now := "gone"
			if err == nil {
				now = cur.Target
			}
			w.logf("tray: executable changed (%s -> %s)", w.start.Target, now)
		}
	}
	return true, err == nil
}

// RelaunchesOnFailure says whether the service manager of goos starts the tray
// again after a non-zero exit: launchd does (KeepAlive/SuccessfulExit=false),
// the Windows task and the others do not, so there the tray stays up and shows
// a menu row instead (D1482).
func RelaunchesOnFailure(goos string) bool { return goos == "darwin" }

// UpgradedText is the menu row shown where the tray cannot relaunch itself.
const UpgradedText = "Cartographer was upgraded: restart the tray"
