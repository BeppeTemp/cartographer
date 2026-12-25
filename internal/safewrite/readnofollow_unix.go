//go:build !windows

package safewrite

import (
	"errors"
	"os"
	"syscall"
)

// openReadNoFollow opens path for reading without following a link. O_NONBLOCK
// keeps a FIFO from being waited on; the fstat of the caller refuses it.
func openReadNoFollow(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENXIO) {
		return nil, errNotPlain
	}
	return f, err
}
