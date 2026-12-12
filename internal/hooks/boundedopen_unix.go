//go:build unix

package hooks

import (
	"os"
	"syscall"
)

// openNoBlock opens read-only without waiting for a writer: opening a FIFO
// would otherwise block until one appears.
func openNoBlock(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
}
