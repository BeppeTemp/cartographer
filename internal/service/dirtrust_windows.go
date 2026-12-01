//go:build windows

package service

// trustedLinkDir is always true on Windows: resolveStableBinPath returns the
// binary unchanged there, and Homebrew does not exist.
func trustedLinkDir(string) bool { return true }
