package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// CommitResult summarizes a completed local commit.
type CommitResult struct {
	ShortSHA string
	Subject  string
	Output   string
}

// PushPlan describes what `git push` will push so the user can review and confirm before pushing.
type PushPlan struct {
	Remote      string
	Branch      string
	Upstream    string
	SetUpstream bool
	IsProtected bool
	Commits     []CommitEntry
}

// Diff returns a unified diff for the repository, optionally scoped to staged changes and/or a specific path.
func Diff(ctx context.Context, dir string, staged bool, path string) (string, error) {
	root, err := requireRepoRoot(ctx, dir)
	if err != nil {
		return "", err
	}

	args := []string{"diff"}
	if staged {
		args = append(args, "--cached")
	}
	if p := strings.TrimSpace(path); p != "" {
		cleanRel, err := validateRepoRelPath(root, p)
		if err != nil {
			return "", err
		}
		// If unstaged diff is requested for an untracked file, build a readable diff preview.
		if !staged {
			if out, ok := runGitRaw(ctx, root, "ls-files", "--error-unmatch", "--", cleanRel); !ok && out == "" {
				return renderUntrackedDiff(root, cleanRel)
			}
		}
		args = append(args, "--", cleanRel)
	}

	out, err := runGitChecked(ctx, root, false, args...)
	if err != nil {
		return "", err
	}
	return out, nil
}

func renderUntrackedDiff(root, relPath string) (string, error) {
	full := filepath.Join(root, relPath)
	info, err := os.Stat(full)
	if err != nil {
		return "", err
	}
	if info.IsDir() {
		return fmt.Sprintf("Untracked directory: %s/\n", relPath), nil
	}
	const maxPreview = 64 * 1024
	data, err := os.ReadFile(full)
	if err != nil {
		return "", err
	}
	truncated := false
	if len(data) > maxPreview {
		data = data[:maxPreview]
		truncated = true
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return fmt.Sprintf("diff --git a/%s b/%s\nnew file (binary, %d bytes)\n", relPath, relPath, info.Size()), nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "diff --git a/%s b/%s\nnew file\n--- /dev/null\n+++ b/%s\n", relPath, relPath, relPath)
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	fmt.Fprintf(&b, "@@ -0,0 +1,%d @@\n", len(lines))
	for _, l := range lines {
		b.WriteByte('+')
		b.WriteString(l)
		b.WriteByte('\n')
	}
	if truncated {
		b.WriteString("… (truncated)\n")
	}
	return b.String(), nil
}

// Stage stages one or more workspace-relative paths.
func Stage(ctx context.Context, dir string, paths ...string) error {
	root, err := requireRepoRoot(ctx, dir)
	if err != nil {
		return err
	}
	if len(paths) == 0 {
		return errors.New("git stage: at least one path is required")
	}
	cleanPaths := make([]string, 0, len(paths))
	for _, p := range paths {
		rel, err := validateRepoRelPath(root, p)
		if err != nil {
			return err
		}
		cleanPaths = append(cleanPaths, rel)
	}
	args := append([]string{"add", "--"}, cleanPaths...)
	_, err = runGitChecked(ctx, root, false, args...)
	return err
}

// StageAll stages all tracked and untracked changes (`git add -A`).
func StageAll(ctx context.Context, dir string) error {
	root, err := requireRepoRoot(ctx, dir)
	if err != nil {
		return err
	}
	_, err = runGitChecked(ctx, root, false, "add", "-A")
	return err
}

// Unstage unstages one or more workspace-relative paths (supports unborn HEAD).
func Unstage(ctx context.Context, dir string, paths ...string) error {
	root, err := requireRepoRoot(ctx, dir)
	if err != nil {
		return err
	}
	if len(paths) == 0 {
		return errors.New("git unstage: at least one path is required")
	}
	cleanPaths := make([]string, 0, len(paths))
	for _, p := range paths {
		rel, err := validateRepoRelPath(root, p)
		if err != nil {
			return err
		}
		cleanPaths = append(cleanPaths, rel)
	}
	if hasHeadCommit(ctx, root) {
		args := append([]string{"restore", "--staged", "--"}, cleanPaths...)
		_, err = runGitChecked(ctx, root, false, args...)
		return err
	}
	args := append([]string{"rm", "--cached", "-r", "--"}, cleanPaths...)
	_, err = runGitChecked(ctx, root, false, args...)
	return err
}

// UnstageAll unstages all staged files (supports unborn HEAD).
func UnstageAll(ctx context.Context, dir string) error {
	root, err := requireRepoRoot(ctx, dir)
	if err != nil {
		return err
	}
	if hasHeadCommit(ctx, root) {
		_, err = runGitChecked(ctx, root, false, "reset", "HEAD", "--")
		return err
	}
	_, err = runGitChecked(ctx, root, false, "rm", "--cached", "-r", ".")
	return err
}

// Discard discards unstaged changes for a tracked file or deletes an untracked file strictly inside the repo.
func Discard(ctx context.Context, dir, path string, untracked bool) error {
	root, err := requireRepoRoot(ctx, dir)
	if err != nil {
		return err
	}
	rel, err := validateRepoRelPath(root, path)
	if err != nil {
		return err
	}
	if untracked {
		return os.RemoveAll(filepath.Join(root, rel))
	}
	_, err = runGitChecked(ctx, root, false, "restore", "--", rel)
	return err
}

// Remove stages removal of tracked files (`git rm`).
func Remove(ctx context.Context, dir string, paths ...string) error {
	root, err := requireRepoRoot(ctx, dir)
	if err != nil {
		return err
	}
	if len(paths) == 0 {
		return errors.New("git remove: at least one path is required")
	}
	cleanPaths := make([]string, 0, len(paths))
	for _, p := range paths {
		rel, err := validateRepoRelPath(root, p)
		if err != nil {
			return err
		}
		cleanPaths = append(cleanPaths, rel)
	}
	args := append([]string{"rm", "--"}, cleanPaths...)
	_, err = runGitChecked(ctx, root, false, args...)
	return err
}

// Commit commits currently staged changes with message.
func Commit(ctx context.Context, dir, message string) (CommitResult, error) {
	root, err := requireRepoRoot(ctx, dir)
	if err != nil {
		return CommitResult{}, err
	}
	msg := strings.TrimSpace(message)
	if msg == "" {
		return CommitResult{}, errors.New("git commit: commit message must not be empty")
	}
	out, err := runGitChecked(ctx, root, false, "commit", "-m", msg)
	if err != nil {
		return CommitResult{}, err
	}
	sha, _ := runGit(ctx, root, "rev-parse", "--short", "HEAD")
	firstLine, _, _ := strings.Cut(msg, "\n")
	return CommitResult{
		ShortSHA: sha,
		Subject:  firstLine,
		Output:   strings.TrimSpace(out),
	}, nil
}

// Fetch runs `git fetch --prune` on the Host against a configured named remote (never an arbitrary URL).
func Fetch(ctx context.Context, dir, remote string) (string, error) {
	root, err := requireRepoRoot(ctx, dir)
	if err != nil {
		return "", err
	}
	rem, err := resolveNamedRemote(ctx, root, remote)
	if err != nil {
		return "", err
	}
	out, err := runGitChecked(ctx, root, true, "fetch", "--prune", rem)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(out) == "" {
		return fmt.Sprintf("Fetched %s (up to date)", rem), nil
	}
	return strings.TrimSpace(out), nil
}

// PullFF runs safe fast-forward-only `git pull --ff-only` on the Host.
func PullFF(ctx context.Context, dir, remote string) (string, error) {
	root, err := requireRepoRoot(ctx, dir)
	if err != nil {
		return "", err
	}
	args := []string{"pull", "--ff-only"}
	if strings.TrimSpace(remote) != "" {
		rem, err := resolveNamedRemote(ctx, root, remote)
		if err != nil {
			return "", err
		}
		args = append(args, rem)
	}
	out, err := runGitChecked(ctx, root, true, args...)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// PushPreview inspects what `Push` would send so the user can review commits and branch protection before pushing.
func PushPreview(ctx context.Context, dir, remote, branch string) (*PushPlan, error) {
	root, err := requireRepoRoot(ctx, dir)
	if err != nil {
		return nil, err
	}
	rep, err := Status(ctx, root)
	if err != nil {
		return nil, err
	}
	rem, err := resolveNamedRemote(ctx, root, remote)
	if err != nil {
		return nil, err
	}
	br := strings.TrimSpace(branch)
	if br == "" {
		br = rep.Repo.Branch
	}
	if br == "" || br == "HEAD" {
		return nil, errors.New("cannot push detached HEAD; checkout a branch first")
	}

	plan := &PushPlan{
		Remote:      rem,
		Branch:      br,
		Upstream:    rep.Repo.Upstream,
		SetUpstream: rep.Repo.Upstream == "",
		IsProtected: br == "main" || br == "master",
	}

	logRange := br
	if rep.Repo.Upstream != "" {
		logRange = rep.Repo.Upstream + ".." + br
	}
	if out, ok := runGitRaw(ctx, root, "log", "-n", "20", "--format=%h%x1f%s%x1f%an%x1f%cr", logRange); ok {
		for _, line := range strings.Split(strings.TrimRight(out, "\r\n"), "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			parts := strings.Split(line, "\x1f")
			if len(parts) >= 4 {
				plan.Commits = append(plan.Commits, CommitEntry{
					ShortSHA: parts[0],
					Subject:  parts[1],
					Author:   parts[2],
					RelTime:  parts[3],
				})
			}
		}
	}
	return plan, nil
}

// Push pushes the branch to a configured named remote on the Host. Never uses --force.
func Push(ctx context.Context, dir, remote, branch string) (string, error) {
	plan, err := PushPreview(ctx, dir, remote, branch)
	if err != nil {
		return "", err
	}
	root, err := requireRepoRoot(ctx, dir)
	if err != nil {
		return "", err
	}
	args := []string{"push"}
	if plan.SetUpstream {
		args = append(args, "-u")
	}
	args = append(args, plan.Remote, plan.Branch)
	out, err := runGitChecked(ctx, root, true, args...)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(out) == "" {
		return fmt.Sprintf("Pushed %s -> %s/%s", plan.Branch, plan.Remote, plan.Branch), nil
	}
	return strings.TrimSpace(out), nil
}

func requireRepoRoot(ctx context.Context, dir string) (string, error) {
	if _, err := exec.LookPath("git"); err != nil {
		return "", errors.New("git binary not found on PATH")
	}
	root, ok := runGit(ctx, dir, "rev-parse", "--show-toplevel")
	if !ok || root == "" {
		return "", fmt.Errorf("%s is not inside a Git repository", dir)
	}
	return filepath.Clean(root), nil
}

func hasHeadCommit(ctx context.Context, root string) bool {
	_, ok := runGit(ctx, root, "rev-parse", "--verify", "HEAD")
	return ok
}

func validateRepoRelPath(root, raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "", errors.New("path must not be empty")
	}
	if strings.HasPrefix(p, "-") {
		return "", fmt.Errorf("invalid path %q", raw)
	}
	var abs string
	if filepath.IsAbs(p) {
		abs = filepath.Clean(p)
	} else {
		abs = filepath.Clean(filepath.Join(root, p))
	}
	rel, err := filepath.Rel(root, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q escapes repository root", raw)
	}
	return filepath.ToSlash(rel), nil
}

func resolveNamedRemote(ctx context.Context, root, remote string) (string, error) {
	remotesOut, ok := runGitRaw(ctx, root, "remote")
	if !ok {
		return "", errors.New("failed to list git remotes")
	}
	var remotes []string
	for _, line := range strings.Split(strings.TrimSpace(remotesOut), "\n") {
		if r := strings.TrimSpace(line); r != "" {
			remotes = append(remotes, r)
		}
	}
	if len(remotes) == 0 {
		return "", errors.New("no git remotes configured (add one with `git remote add origin <url>`)")
	}
	rem := strings.TrimSpace(remote)
	if rem == "" {
		if slices.Contains(remotes, "origin") {
			return "origin", nil
		}
		return remotes[0], nil
	}
	// Strictly reject arbitrary URLs or flags — only configured named remotes are allowed.
	if strings.ContainsAny(rem, ":/\\ \t") || strings.HasPrefix(rem, "-") || !slices.Contains(remotes, rem) {
		return "", fmt.Errorf("unknown git remote %q (configured: %s)", rem, strings.Join(remotes, ", "))
	}
	return rem, nil
}

func runGitChecked(ctx context.Context, dir string, remoteOp bool, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	env := append(cmd.Environ(), "GIT_TERMINAL_PROMPT=0")
	if remoteOp && strings.TrimSpace(os.Getenv("GIT_SSH_COMMAND")) == "" {
		// Prevent hidden TUI hangs if an SSH key needs a passphrase or host-key prompt.
		env = append(env, "GIT_SSH_COMMAND=ssh -o BatchMode=yes")
	}
	cmd.Env = env

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	combined := strings.TrimSpace(stdout.String())
	errOut := strings.TrimSpace(stderr.String())
	if err != nil {
		detail := errOut
		if detail == "" {
			detail = combined
		}
		if remoteOp && (strings.Contains(detail, "Permission denied (publickey)") ||
			strings.Contains(detail, "Host key verification failed") ||
			strings.Contains(detail, "could not read Username")) {
			detail += "\nHint: ensure your host SSH key is loaded (`ssh-add`) or credential helper is signed in."
		}
		if detail == "" {
			detail = err.Error()
		}
		return "", fmt.Errorf("git %s failed: %s", strings.Join(args, " "), detail)
	}
	if combined == "" && errOut != "" {
		return errOut, nil
	}
	return combined, nil
}
