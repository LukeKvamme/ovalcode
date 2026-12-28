//go:build !unix

package main

import (
	"fmt"
	"os"
	"os/exec"
)

// replaceProcess starts the newly installed oval binary after the old TUI and engine have
// shut down, then releases the child so the old process can exit. Used on non-Unix platforms
// (e.g. Windows) where in-place exec replacement is unavailable.
func replaceProcess(plan restartPlan) error {
	env := plan.Env
	if len(env) == 0 {
		env = os.Environ()
	}
	cmd := exec.Command(plan.Executable, plan.Args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = env
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start refreshed oval: %w", err)
	}
	if err := cmd.Process.Release(); err != nil {
		return fmt.Errorf("release refreshed oval process: %w", err)
	}
	return nil
}
