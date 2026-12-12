package hooks

import (
	"io"
	"os"
)

// File classes of ReadBoundedFile, the vocabulary of every log line and health
// entry about a secret file: a class, never a path's content or a value.
const (
	FileUnreadable = "unreadable"
	FileNotRegular = "not_regular"
	FileTooLong    = "too_long"
)

// FileError is the failure of ReadBoundedFile. It carries the class only: no
// path, no content and no value ever enters its text, so a caller can log or
// wrap it as is.
type FileError struct{ Class string }

func (e *FileError) Error() string { return e.Class }

// ReadBoundedFile reads a small secret file by path (a symlink is followed at
// every read) without ever blocking or reading more than max bytes: the path
// is stat-ed first, through the link, and must be a regular file (a FIFO,
// device, socket or directory is not_regular and is never opened), a size over
// max is too_long before any read, and the read itself goes through a
// LimitReader of max+1 bytes, so a file that grows after the stat is still
// refused. The caller trims and validates the content. Hook credentials and
// token_file entries share it (D2776).
func ReadBoundedFile(path string, max int64) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, &FileError{Class: FileUnreadable}
	}
	if !info.Mode().IsRegular() {
		return nil, &FileError{Class: FileNotRegular}
	}
	if info.Size() > max {
		return nil, &FileError{Class: FileTooLong}
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, &FileError{Class: FileUnreadable}
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, &FileError{Class: FileUnreadable}
	}
	if int64(len(b)) > max {
		return nil, &FileError{Class: FileTooLong}
	}
	return b, nil
}
