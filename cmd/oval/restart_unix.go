//go:build unix

package main

import (
	"fmt"
	"os"
	"syscall"
)

// replaceProcess replaces the current process in-place so the restarted oval binary
// preserves the foreground process group, PID, and controlling TTY cleanly.
func replaceProcess(plan restartPlan) error {
	env := plan.Env
	if len(env) == 0 {
		env = os.Environ()
	}
	argv := append([]string{plan.Executable}, plan.Args...)
	if err := syscall.Exec(plan.Executable, argv, env); err != nil {
		return fmt.Errorf("exec refreshed oval: %w", err)
	}
	return nil
}
