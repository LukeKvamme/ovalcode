//go:build !unix

package tools

import "os/exec"

func setHostMakeProcGroup(_ *exec.Cmd) {}

func killHostMakeProcGroup(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.Kill()
}
