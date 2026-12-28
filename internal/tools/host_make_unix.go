//go:build unix

package tools

import (
	"os/exec"
	"syscall"
)

func setHostMakeProcGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func killHostMakeProcGroup(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	// Kill the entire process group so child processes spawned by make cannot leak.
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}
