//go:build !windows

package mcpexec

import (
	"os"
	"os/exec"
	"syscall"
)

// setNewSession gives the script its own session: no controlling terminal (so
// /dev/tty is not there for it) and a process group of its own, which a
// forwarded signal reaches whole.
func setNewSession(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setsid = true
}

// signalGroup sends s to the process group led by pid.
func signalGroup(pid int, s os.Signal) {
	sig, ok := s.(syscall.Signal)
	if !ok {
		sig = syscall.SIGTERM
	}
	_ = syscall.Kill(-pid, sig)
}

// processStatus is the exit status of a finished process: 128+n when a signal
// ended it.
func processStatus(ps *os.ProcessState) (int, bool) {
	if ws, ok := ps.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return runSignalBase + int(ws.Signal()), true
	}
	return ps.ExitCode(), false
}
