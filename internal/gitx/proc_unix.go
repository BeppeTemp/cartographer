//go:build !windows

package gitx

import (
	"os/exec"
	"syscall"
)

// killGroupOnCancel makes a cancelled command take its children with it.
// git fetch over http runs git-remote-http as a child: killing only git
// leaves that child stuck on the silent socket, one orphan per timeout.
func killGroupOnCancel(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
}

// terminateGroupOnCancel asks the group to end instead of killing it: git
// removes its lock and temporary files on SIGTERM. killGroupLeftover, after
// Wait, ends what did not obey.
func terminateGroupOnCancel(cmd *exec.Cmd) {
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
}

func killGroupLeftover(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) // ESRCH: nothing left
	}
}
