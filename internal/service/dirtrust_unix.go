//go:build !windows

package service

import (
	"os"
	"syscall"
)

// trustedLinkDir reports whether dir may hold a link the service executes on
// every start: a directory (not a symlink) owned by the current user or root
// and not world-writable (group write is allowed: Homebrew's prefix is
// group-writable by an admin group, already privileged). Any failure to tell is "no".
func trustedLinkDir(dir string) bool {
	fi, err := os.Lstat(dir)
	if err != nil || !fi.IsDir() || fi.Mode().Perm()&0o002 != 0 {
		return false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	return int(st.Uid) == os.Getuid() || st.Uid == 0
}
