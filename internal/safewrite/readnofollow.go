package safewrite

import (
	"errors"
	"fmt"
	"io"
	"os"
)

// ErrTooLarge is returned by ReadRegularNoFollow for a file over its limit.
var ErrTooLarge = errors.New("file is too large")

// ReadRegularNoFollow reads the regular file at path, at most max bytes, and
// returns its mode. The path is checked as CheckPath does. The leaf is never
// followed, not even a link the allow set lists: it is opened without following
// and checked on the open file, so a link, directory or FIFO there is refused
// with ErrSymlinkDestination.
func ReadRegularNoFollow(baseDir, path string, max int64) ([]byte, os.FileMode, error) {
	if err := CheckPath(baseDir, path); err != nil {
		return nil, 0, err
	}
	beforeOpen(path)
	f, err := openReadNoFollow(path)
	if err != nil {
		if errors.Is(err, errNotPlain) {
			return nil, 0, refusal(path)
		}
		return nil, 0, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, 0, err
	}
	if !info.Mode().IsRegular() {
		return nil, 0, refusal(path)
	}
	// The read is bounded too: the file may grow after the Stat.
	var data []byte
	if info.Size() <= max {
		if data, err = io.ReadAll(io.LimitReader(f, max+1)); err != nil {
			return nil, 0, err
		}
	}
	if info.Size() > max || int64(len(data)) > max {
		return nil, 0, fmt.Errorf("%w: %s is over %d bytes", ErrTooLarge, path, max)
	}
	return data, info.Mode(), nil
}
