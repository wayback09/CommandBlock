//go:build !windows

package server

import (
	"os/exec"
	"syscall"
)

// ownProcessGroup lets killTree reach Java when it was started by a run.sh script.
func ownProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func killTree(cmd *exec.Cmd) {
	if syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) != nil {
		_ = cmd.Process.Kill()
	}
}
