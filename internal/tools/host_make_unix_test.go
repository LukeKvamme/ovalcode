//go:build unix

package tools

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestHostMakeTimeoutKillsProcessGroup(t *testing.T) {
	workspace := t.TempDir()
	pidFile := filepath.Join(workspace, "child.pid")
	makefile := "vet:\n\t@sh -c 'sleep 30 & echo $$! > child.pid; wait'\n"
	if err := os.WriteFile(filepath.Join(workspace, "Makefile"), []byte(makefile), 0o644); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()

	env := ExecEnv{WorkspaceDir: workspace, HostMakeWorkspaces: []string{workspace}}
	res := (hostMakeTool{}).Execute(ctx, env, []byte(`{"target":"vet"}`))
	if !res.IsError || res.ExitCode != -1 || !strings.Contains(res.Content, "timed out") {
		t.Fatalf("expected timeout result, got %+v", res)
	}

	rawPID, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("child pid file not written before timeout: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(rawPID)))
	if err != nil || pid <= 0 {
		t.Fatalf("invalid child pid %q: %v", string(rawPID), err)
	}

	deadline := time.Now().Add(1 * time.Second)
	for time.Now().Before(deadline) {
		err := syscall.Kill(pid, 0)
		if errors.Is(err, syscall.ESRCH) {
			return
		}
		if stat, readErr := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat")); readErr == nil {
			if idx := strings.LastIndex(string(stat), ") "); idx != -1 && len(stat) > idx+2 && stat[idx+2] == 'Z' {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	t.Fatalf("child process %d still alive after host_make timeout", pid)
}
