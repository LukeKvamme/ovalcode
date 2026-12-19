package git

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// RepoInfo summarizes host Git repository state for status display and preflight checks.
type RepoInfo struct {
	IsGitRepo      bool
	Root           string
	Branch         string
	HeadSHA        string
	Upstream       string
	Ahead          int
	Behind         int
	IsWorktree     bool
	Dirty          bool
	ChangedCount   int
	StagedCount    int
	UnstagedCount  int
	UntrackedCount int
}

// FileChange represents one file reported by `git status --porcelain=v1`.
type FileChange struct {
	Path           string
	OrigPath       string // populated for renames/copies
	IndexStatus    byte
	WorktreeStatus byte
	Staged         bool
	Unstaged       bool
	Untracked      bool
	Deleted        bool
}

// CommitEntry represents one commit in recent log output.
type CommitEntry struct {
	ShortSHA string
	Subject  string
	Author   string
	RelTime  string
}

// StatusReport provides full local + remote-tracking status for the `/git` panel and host git tools.
type StatusReport struct {
	Repo          RepoInfo
	Files         []FileChange
	Remotes       []string
	RecentCommits []CommitEntry
}

// Inspect inspects dir using the local git binary. Non-git directories return IsGitRepo=false without error.
func Inspect(ctx context.Context, dir string) (*RepoInfo, error) {
	rep, err := Status(ctx, dir)
	if err != nil {
		return &RepoInfo{}, err
	}
	return &rep.Repo, nil
}

// Status returns detailed local & upstream status, file changes, remotes, and recent commits for dir.
// Non-git directories return Repo.IsGitRepo=false with nil error.
func Status(ctx context.Context, dir string) (*StatusReport, error) {
	rep := &StatusReport{}
	if _, err := exec.LookPath("git"); err != nil {
		return rep, nil
	}

	root, ok := runGit(ctx, dir, "rev-parse", "--show-toplevel")
	if !ok || root == "" {
		return rep, nil
	}
	rep.Repo.IsGitRepo = true
	rep.Repo.Root = filepath.Clean(root)

	// Detect whether dir is a linked worktree vs the main repository checkout.
	gitDir, ok1 := runGit(ctx, dir, "rev-parse", "--git-dir")
	commonDir, ok2 := runGit(ctx, dir, "rev-parse", "--git-common-dir")
	if ok1 && ok2 && gitDir != "" && commonDir != "" {
		absGit := gitDir
		if !filepath.IsAbs(absGit) {
			absGit = filepath.Join(dir, absGit)
		}
		absCommon := commonDir
		if !filepath.IsAbs(absCommon) {
			absCommon = filepath.Join(dir, absCommon)
		}
		rep.Repo.IsWorktree = filepath.Clean(absGit) != filepath.Clean(absCommon)
	}

	// Branch name (works even on an unborn HEAD right after `git init`).
	if branch, ok := runGit(ctx, dir, "symbolic-ref", "--short", "HEAD"); ok && branch != "" {
		rep.Repo.Branch = branch
	} else if branch, ok := runGit(ctx, dir, "rev-parse", "--abbrev-ref", "HEAD"); ok && branch != "" {
		rep.Repo.Branch = branch
	}
	if sha, ok := runGit(ctx, dir, "rev-parse", "--short", "HEAD"); ok {
		rep.Repo.HeadSHA = sha
	}

	if upstream, ok := runGit(ctx, dir, "rev-parse", "--abbrev-ref", "--symbolic-full-name", "@{u}"); ok && upstream != "" {
		rep.Repo.Upstream = upstream
		if counts, ok := runGit(ctx, dir, "rev-list", "--left-right", "--count", upstream+"...HEAD"); ok {
			parts := strings.Fields(counts)
			if len(parts) == 2 {
				rep.Repo.Behind, _ = strconv.Atoi(parts[0])
				rep.Repo.Ahead, _ = strconv.Atoi(parts[1])
			}
		}
	}

	if status, ok := runGitRaw(ctx, dir, "status", "--porcelain=v1", "-uall"); ok {
		rep.Files = parsePorcelainStatus(status)
		for _, f := range rep.Files {
			if f.Staged {
				rep.Repo.StagedCount++
			}
			if f.Unstaged {
				rep.Repo.UnstagedCount++
			}
			if f.Untracked {
				rep.Repo.UntrackedCount++
			}
		}
		rep.Repo.ChangedCount = len(rep.Files)
		rep.Repo.Dirty = len(rep.Files) > 0
	}

	if remotesOut, ok := runGitRaw(ctx, dir, "remote"); ok {
		for _, line := range strings.Split(strings.TrimSpace(remotesOut), "\n") {
			if r := strings.TrimSpace(line); r != "" {
				rep.Remotes = append(rep.Remotes, r)
			}
		}
	}

	if logOut, ok := runGitRaw(ctx, dir, "log", "-n", "20", "--format=%h%x1f%s%x1f%an%x1f%cr"); ok {
		for _, line := range strings.Split(strings.TrimRight(logOut, "\r\n"), "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			parts := strings.Split(line, "\x1f")
			if len(parts) >= 4 {
				rep.RecentCommits = append(rep.RecentCommits, CommitEntry{
					ShortSHA: parts[0],
					Subject:  parts[1],
					Author:   parts[2],
					RelTime:  parts[3],
				})
			}
		}
	}

	return rep, nil
}

// InitRepo initializes a new Git repository in dir.
func InitRepo(ctx context.Context, dir string) error {
	_, err := runGitChecked(ctx, dir, false, "init")
	return err
}

func parsePorcelainStatus(raw string) []FileChange {
	var out []FileChange
	for _, line := range strings.Split(strings.TrimRight(raw, "\r\n"), "\n") {
		if len(line) < 4 {
			continue
		}
		x := line[0]
		y := line[1]
		pathPart := line[3:]
		origPath := ""
		if (x == 'R' || x == 'C' || y == 'R' || y == 'C') && strings.Contains(pathPart, " -> ") {
			if before, after, ok := strings.Cut(pathPart, " -> "); ok {
				origPath = unquoteGitPath(before)
				pathPart = after
			}
		}
		p := unquoteGitPath(pathPart)
		untracked := x == '?' && y == '?'
		staged := !untracked && x != ' ' && x != '?'
		unstaged := !untracked && y != ' ' && y != '?'
		deleted := x == 'D' || y == 'D'
		out = append(out, FileChange{
			Path:           p,
			OrigPath:       origPath,
			IndexStatus:    x,
			WorktreeStatus: y,
			Staged:         staged,
			Unstaged:       unstaged,
			Untracked:      untracked,
			Deleted:        deleted,
		})
	}
	return out
}

func unquoteGitPath(p string) string {
	p = strings.TrimSpace(p)
	if len(p) >= 2 && p[0] == '"' && p[len(p)-1] == '"' {
		if u, err := strconv.Unquote(p); err == nil {
			return u
		}
	}
	return p
}

// StatusBadge returns a compact human-readable 2-char status code for UI lists.
func (f FileChange) StatusBadge() string {
	if f.Untracked {
		return "??"
	}
	return fmt.Sprintf("%c%c", f.IndexStatus, f.WorktreeStatus)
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
