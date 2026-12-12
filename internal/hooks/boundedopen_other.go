//go:build !unix

package hooks

import "os"

// openNoBlock: a Windows path cannot be a POSIX FIFO, and os.Open of a named
// pipe path does not wait for a writer.
func openNoBlock(path string) (*os.File, error) { return os.Open(path) }
