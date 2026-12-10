//go:build !windows

package starcore

import (
	"errors"
	"syscall"
)

// connRefused reports a refused connection.
func connRefused(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED)
}
