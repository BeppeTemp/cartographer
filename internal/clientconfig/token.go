package clientconfig

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/safewrite"
)

// TokenFileName is the private copy of the bearer token (D699), next to
// FileName. Launchd, systemd user units and the Task Scheduler do not inherit a
// login shell's exports, so an unattended sync cannot read
// a `${NAME}` token; the file is what they read instead.
const TokenFileName = ".cartographer-token"

// TokenPath returns the full path to the first server's token file inside dir.
func TokenPath(dir string) string { return ServerTokenPath(dir, "") }

// ServerTokenPath is the token file of a server inside dir. server is "" for the
// first one, and the name of any other (see Config.TokenServer).
func ServerTokenPath(dir, server string) string {
	if server == "" {
		return filepath.Join(dir, TokenFileName)
	}
	return filepath.Join(dir, TokenFileName+"."+server)
}

// serverError names the server in an error about its token file; the first
// server's messages stay as they are.
func serverError(server string, err error) error {
	if err == nil || server == "" {
		return err
	}
	return fmt.Errorf("server %s: %w", server, err)
}

// WriteToken stores tok in dir's token file with mode 0600, atomically (temp
// file in the same directory, then rename). It refuses a token path that is a
// symlink or any non-regular file: the token must never be written through a
// link to somewhere else. On Windows the mode bits mean nothing; the file sits
// in the user's profile, whose default ACL already restricts it.
func WriteToken(dir, tok string) error { return WriteServerToken(dir, "", tok) }

// WriteServerToken is WriteToken for the token file of server.
func WriteServerToken(dir, server, tok string) error {
	return serverError(server, writeTokenFile(dir, ServerTokenPath(dir, server), tok))
}

func writeTokenFile(dir, path, tok string) error {
	if strings.TrimSpace(tok) == "" {
		return errors.New("clientconfig: empty token")
	}
	// dir is the root: it is the home or a directory the caller chose, and a
	// link there (a dotfile manager's) is the user's. The file is written
	// through safewrite, which refuses a link at the leaf and creates the
	// temp file exclusively (#2365).
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("clientconfig: mkdir %s: %w", dir, err)
	}
	if fi, err := os.Lstat(path); err == nil {
		if !fi.Mode().IsRegular() {
			return fmt.Errorf("clientconfig: %s is not a regular file (symlink?): refusing to write the token through it", path)
		}
		if err := respell(path, fi); err != nil {
			return fmt.Errorf("clientconfig: rename to %s: %w", path, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("clientconfig: stat %s: %w", path, err)
	}
	if err := safewrite.WriteFileAtomicNoFollow(dir, path, []byte(tok+"\n"), 0o600); err != nil {
		return fmt.Errorf("clientconfig: write %s: %w", path, err)
	}
	return nil
}

// respell gives the file at path, described by fi, the spelling of path. Where
// the file system ignores the case, the entry may be spelled otherwise, and a
// rename over it would keep that spelling, which RemoveDepartedToken reads.
func respell(path string, fi os.FileInfo) error {
	dir, name := filepath.Dir(path), filepath.Base(path)
	entries, err := os.ReadDir(dir)
	if err != nil || slices.ContainsFunc(entries, func(e os.DirEntry) bool { return e.Name() == name }) {
		return err
	}
	for _, e := range entries {
		other := filepath.Join(dir, e.Name())
		if !strings.EqualFold(e.Name(), name) {
			continue
		}
		if is, err := os.Lstat(other); err == nil && os.SameFile(fi, is) {
			return os.Rename(other, path)
		}
	}
	return nil
}

// RemoveDepartedToken removes the token file of a server that left the list,
// only when dir spells it exactly so. Where the file system ignores the case,
// the path of "s2" also reaches the file of a listed "S2": the spelling on disk
// says whose it is, which Lstat, answering for any spelling, does not.
func RemoveDepartedToken(dir, server string) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return serverError(server, fmt.Errorf("clientconfig: read %s: %w", dir, err))
	}
	name := filepath.Base(ServerTokenPath(dir, server))
	if !slices.ContainsFunc(entries, func(e os.DirEntry) bool { return e.Name() == name }) {
		return nil
	}
	return RemoveServerToken(dir, server)
}

// ReadToken returns the token stored in dir, or ("", nil) when there is none.
// On POSIX it refuses a file readable by group or others, and a symlink, with
// an error naming the fix: a token other users can read is already leaked, and
// a silent fallback would hide that.
func ReadToken(dir string) (string, error) { return ReadServerToken(dir, "") }

// ReadServerToken is ReadToken for the token file of server.
func ReadServerToken(dir, server string) (string, error) {
	tok, err := readTokenFile(ServerTokenPath(dir, server))
	return tok, serverError(server, err)
}

func readTokenFile(path string) (string, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", fmt.Errorf("clientconfig: stat %s: %w", path, err)
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("clientconfig: %s is not a regular file (symlink?): refusing to read it", path)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("clientconfig: %s is readable by other users (mode %04o): run `chmod 600 %s`", path, fi.Mode().Perm(), path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("clientconfig: read %s: %w", path, err)
	}
	return strings.TrimSpace(string(data)), nil
}

// RemoveToken deletes dir's token file; a missing file is not an error.
func RemoveToken(dir string) error { return RemoveServerToken(dir, "") }

// RemoveServerToken is RemoveToken for the token file of server.
func RemoveServerToken(dir, server string) error {
	path := ServerTokenPath(dir, server)
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return serverError(server, fmt.Errorf("clientconfig: remove %s: %w", path, err))
	}
	return nil
}
