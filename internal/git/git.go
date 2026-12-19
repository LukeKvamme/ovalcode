package git

import (
	"bytes"
	"context"
	"os/exec"
	"path/filepath"
	"strings"
)

// RepoInfo summarizes host Git repository state for status display and preflight checks.
type RepoInfo struct {
	IsGitRepo    bool
	Root         string
	Branch       string
	HeadSHA      string
	Dirty        bool
	ChangedCount int
}

// Inspect inspects dir using the local git binary. Non-git directories return IsGitRepo=false without error.
func Inspect(ctx context.Context, dir string) (*RepoInfo, error) {
	info := &RepoInfo{}
	if _, err := exec.LookPath("git"); err != nil {
		return info, nil
	}

	root, ok := runGit(ctx, dir, "rev-parse", "--show-toplevel")
	if !ok || root == "" {
		return info, nil
	}
	info.IsGitRepo = true
	info.Root = filepath.Clean(root)

	// Branch name (works even on an unborn HEAD right after `git init`).
	if branch, ok := runGit(ctx, dir, "symbolic-ref", "--short", "HEAD"); ok && branch != "" {
		info.Branch = branch
	} else if branch, ok := runGit(ctx, dir, "rev-parse", "--abbrev-ref", "HEAD"); ok && branch != "" {
		info.Branch = branch
	}
	if sha, ok := runGit(ctx, dir, "rev-parse", "--short", "HEAD"); ok {
		info.HeadSHA = sha
	}

	if status, ok := runGitRaw(ctx, dir, "status", "--porcelain"); ok {
		lines := strings.Split(strings.TrimRight(status, "\r\n"), "\n")
		count := 0
		for _, line := range lines {
			if strings.TrimSpace(line) != "" {
				count++
			}
		}
		info.ChangedCount = count
		info.Dirty = count > 0
	}

	return info, nil
}

func runGit(ctx context.Context, dir string, args ...string) (string, bool) {
	out, ok := runGitRaw(ctx, dir, args...)
	return strings.TrimSpace(out), ok
}

func runGitRaw(ctx context.Context, dir string, args ...string) (string, bool) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "GIT_TERMINAL_PROMPT=0")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", false
	}
	return stdout.String(), true
}
