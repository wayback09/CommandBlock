package server

import (
	"os/exec"
	"strconv"
)

func ownProcessGroup(*exec.Cmd) {}

func killTree(cmd *exec.Cmd) {
	if exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid)).Run() != nil {
		_ = cmd.Process.Kill()
	}
}
