package gitx

import (
	"errors"
	"fmt"
	"log"
	"os"
)

// TempDirProblem says that the temporary folder cannot take a file, nil when it
// can. It is asked only after something failed, never before a write: a missing
// folder otherwise reads as the failure of whatever needed it (#3042). Its text
// reaches tool callers, so the folder and the OS error go to the log only
// (D1278).
func TempDirProblem() error {
	f, err := os.CreateTemp("", "cartographer-tmp-*")
	if err == nil {
		f.Close()
		os.Remove(f.Name())
		return nil
	}
	log.Printf("the temporary folder %s cannot be used: %v", os.TempDir(), err)
	return errors.New("the temporary folder cannot be used: TMPDIR of the server must be an existing, writable folder")
}

// tempErr is the error of a temporary file or folder that could not be made.
func tempErr(what string, err error) error {
	if problem := TempDirProblem(); problem != nil {
		return fmt.Errorf("%s: %w", what, problem)
	}
	return fmt.Errorf("%s: %w", what, err)
}
