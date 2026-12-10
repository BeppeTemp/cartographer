//go:build windows

package starcore

import (
	"errors"
	"syscall"
)

// connRefused reports a refused connection: on Windows the dial error is
// WSAECONNREFUSED (10061), which does not match syscall.ECONNREFUSED.
func connRefused(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.Errno(10061))
}
