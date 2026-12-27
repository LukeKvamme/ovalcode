package core

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

func (e *Engine) checkOtherProcess(ctx context.Context, scope repoScope) (bool, error) {
	e.mu.Lock()
	check := e.processCheck
	e.mu.Unlock()
	if check != nil {
		return check(ctx, scope)
	}
	return detectOtherOvalProcess(ctx, scope)
}

// detectOtherOvalProcess conservatively looks for another ovalcode process
// whose cwd or workspace argument belongs to the same repo. If ownership cannot
// be established for a recognized oval process, it returns true so the frontend
// asks before stopping anything shared.
func detectOtherOvalProcess(ctx context.Context, scope repoScope) (bool, error) {
	if runtime.GOOS != "linux" {
		return detectOtherOvalProcessPS(ctx)
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return false, fmt.Errorf("inspect processes: %w", err)
	}
	self := os.Getpid()
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid == self {
			continue
		}
		base := filepath.Join("/proc", entry.Name())
		raw, err := os.ReadFile(filepath.Join(base, "cmdline"))
		if err != nil {
			continue // The process exited or is not inspectable by this user.
		}
		args := strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00")
		if len(args) == 0 || !isOvalExecutable(args[0]) {
			continue
		}
		cwd, cwdErr := os.Readlink(filepath.Join(base, "cwd"))
		if cwdErr != nil {
			// A recognized oval process with unknown ownership is a reason to
			// prompt, not a reason to assume it is unrelated.
			return true, nil
		}
		if scope.matchesPath(cwd) || ovalArgsMatchScope(args, cwd, scope) {
			return true, nil
		}
	}
	return false, nil
}

func detectOtherOvalProcessPS(ctx context.Context) (bool, error) {
	out, err := exec.CommandContext(ctx, "ps", "-eo", "pid=,args=").Output()
	if err != nil {
		return false, fmt.Errorf("inspect processes: %w", err)
	}
	self := os.Getpid()
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		pid, err := strconv.Atoi(fields[0])
		if err != nil || pid == self || !isOvalExecutable(fields[1]) {
			continue
		}
		// Without cwd inspection on this platform, any other oval process is
		// treated as potentially sharing the repo.
		return true, nil
	}
	return false, nil
}

func isOvalExecutable(arg string) bool {
	base := strings.ToLower(filepath.Base(strings.TrimSpace(arg)))
	base = strings.TrimSuffix(base, ".exe")
	return base == "oval" || base == "ov" || base == "ovalcode"
}

func ovalArgsMatchScope(args []string, cwd string, scope repoScope) bool {
	for i := 1; i < len(args); i++ {
		arg := strings.TrimSpace(args[i])
		if arg == "" {
			continue
		}
		candidate := ""
		switch {
		case arg == "--workspace" || arg == "-w":
			if i+1 < len(args) {
				i++
				candidate = args[i]
			}
		case strings.HasPrefix(arg, "--workspace="):
			candidate = strings.TrimPrefix(arg, "--workspace=")
		case strings.HasPrefix(arg, "-w="):
			candidate = strings.TrimPrefix(arg, "-w=")
		case strings.HasPrefix(arg, "-"):
			continue
		default:
			// The CLI accepts a positional workspace. Checking other
			// positional values too is conservative and only causes a prompt.
			candidate = arg
		}
		if candidate == "" {
			continue
		}
		if !filepath.IsAbs(candidate) && cwd != "" {
			candidate = filepath.Join(cwd, candidate)
		}
		if scope.matchesPath(candidate) {
			return true
		}
	}
	return false
}
