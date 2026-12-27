//go:build unix

package sandbox

import (
	"os/exec"
	"syscall"
)

func setProcGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func killProcGroup(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	// Kill the entire process group so child processes spawned by `sh -c` cannot leak.
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}
