//go:build windows

package mcpexec

import (
	"os"
	"os/exec"
)

// A run never starts on Windows: PrepareRun and RunScript refuse it first.
// These keep the package building.

func setNewSession(*exec.Cmd) {}

func signalGroup(int, os.Signal) {}

func processStatus(ps *os.ProcessState) (int, bool) { return ps.ExitCode(), false }
