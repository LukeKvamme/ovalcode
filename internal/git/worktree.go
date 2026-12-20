package git

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Worktree describes one Git worktree entry from `git worktree list --porcelain`.
type Worktree struct {
	Path     string
	HeadSHA  string
	Branch   string
	Bare     bool
	Detached bool
	IsMain   bool
	Dirty    bool
	Managed  bool // true when located under <globalDir>/worktrees/
}

// WorktreePath computes the canonical ovalcode-managed worktree path:
// <globalDir>/worktrees/<repo-slug>-<8hex>/<sanitized-branch>.
func WorktreePath(globalDir, repoRoot, branch string) string {
	cleanRoot := filepath.Clean(repoRoot)
	base := sanitizeSlug(filepath.Base(cleanRoot))
	sum := sha256.Sum256([]byte(cleanRoot))
	repoKey := fmt.Sprintf("%s-%s", base, hex.EncodeToString(sum[:4]))
	branchSlug := sanitizeBranchDir(branch)
	return filepath.Join(globalDir, "worktrees", repoKey, branchSlug)
}

// WorktreeList lists all Git worktrees associated with repoDir.
func WorktreeList(ctx context.Context, globalDir, repoDir string) ([]Worktree, error) {
	root, err := requireRepoRoot(ctx, repoDir)
	if err != nil {
		return nil, err
	}
	out, err := runGitChecked(ctx, root, false, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}

	managedPrefix := ""
	if globalDir != "" {
		managedPrefix = filepath.Clean(filepath.Join(globalDir, "worktrees")) + string(filepath.Separator)
	}

	var list []Worktree
	var cur *Worktree
	flush := func() {
		if cur == nil {
			return
		}
		if len(list) == 0 {
			cur.IsMain = true
		}
		if managedPrefix != "" && strings.HasPrefix(filepath.Clean(cur.Path)+string(filepath.Separator), managedPrefix) {
			cur.Managed = true
		}
		if !cur.Bare {
			if st, ok := runGitRaw(ctx, cur.Path, "status", "--porcelain"); ok && strings.TrimSpace(st) != "" {
				cur.Dirty = true
			}
		}
		list = append(list, *cur)
		cur = nil
	}

	for _, line := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			flush()
			continue
		}
		switch {
		case strings.HasPrefix(line, "worktree "):
			flush()
			cur = &Worktree{Path: filepath.Clean(strings.TrimPrefix(line, "worktree "))}
		case cur == nil:
			continue
		case strings.HasPrefix(line, "HEAD "):
			sha := strings.TrimPrefix(line, "HEAD ")
			if len(sha) > 7 {
				sha = sha[:7]
			}
			cur.HeadSHA = sha
		case strings.HasPrefix(line, "branch "):
			ref := strings.TrimPrefix(line, "branch ")
			cur.Branch = strings.TrimPrefix(ref, "refs/heads/")
		case line == "bare":
			cur.Bare = true
		case line == "detached":
			cur.Detached = true
		}
	}
	flush()
	return list, nil
}

// WorktreeAdd creates a new Git worktree under ~/.oval/worktrees/<repo>/<branch> for branch.
// If branch already exists locally, checks it out; otherwise creates it from baseRef (or HEAD).
func WorktreeAdd(ctx context.Context, globalDir, repoDir, branch, baseRef string) (*Worktree, error) {
	root, err := requireRepoRoot(ctx, repoDir)
	if err != nil {
		return nil, err
	}
	if globalDir == "" {
		return nil, errors.New("globalDir must not be empty")
	}
	br := strings.TrimSpace(branch)
	if err := validateBranchName(ctx, root, br); err != nil {
		return nil, err
	}
	base := strings.TrimSpace(baseRef)
	if base != "" {
		if err := validateCommitRef(ctx, root, base); err != nil {
			return nil, err
		}
	}

	// Resolve main repo root so worktree keys remain identical even when called from a linked worktree.
	mainRoot := root
	if list, err := WorktreeList(ctx, globalDir, root); err == nil && len(list) > 0 {
		mainRoot = list[0].Path
	}

	wtPath := WorktreePath(globalDir, mainRoot, br)
	if _, err := os.Stat(wtPath); err == nil {
		return nil, fmt.Errorf("worktree directory already exists: %s", wtPath)
	}
	if err := os.MkdirAll(filepath.Dir(wtPath), 0o755); err != nil {
		return nil, fmt.Errorf("create worktrees parent dir: %w", err)
	}

	// Check if local branch already exists.
	_, branchExists := runGit(ctx, root, "show-ref", "--verify", "--quiet", "refs/heads/"+br)
	var args []string
	if branchExists {
		args = []string{"worktree", "add", wtPath, br}
	} else {
		args = []string{"worktree", "add", "-b", br, wtPath}
		if base != "" {
			args = append(args, base)
		}
	}

	if _, err := runGitChecked(ctx, root, false, args...); err != nil {
		return nil, err
	}

	sha, _ := runGit(ctx, wtPath, "rev-parse", "--short", "HEAD")
	return &Worktree{
		Path:    wtPath,
		HeadSHA: sha,
		Branch:  br,
		Managed: true,
	}, nil
}

// WorktreeRemove removes a linked worktree (refuses removing the main repository checkout).
func WorktreeRemove(ctx context.Context, repoDir, wtPath string, force bool) error {
	root, err := requireRepoRoot(ctx, repoDir)
	if err != nil {
		return err
	}
	target := filepath.Clean(wtPath)
	list, err := WorktreeList(ctx, "", root)
	if err != nil {
		return err
	}
	if len(list) > 0 && filepath.Clean(list[0].Path) == target {
		return errors.New("refusing to remove the main repository worktree")
	}

	args := []string{"worktree", "remove"}
	if force {
		args = append(args, "--force")
	}
	args = append(args, target)
	if _, err := runGitChecked(ctx, root, false, args...); err != nil {
		return err
	}
	_, _ = runGitChecked(ctx, root, false, "worktree", "prune")
	return nil
}

// CheckMerge runs a non-destructive dry-run merge conflict check via `git merge-tree --write-tree`.
// Never modifies the working tree or index.
// Distinguishes genuine merge conflicts (exit code 1) from invalid refs or execution errors (returned as err).
func CheckMerge(ctx context.Context, repoDir, baseRef, incomingRef string) (clean bool, conflicts []string, diffStat string, err error) {
	root, err := requireRepoRoot(ctx, repoDir)
	if err != nil {
		return false, nil, "", err
	}
	base := strings.TrimSpace(baseRef)
	if base == "" {
		base = "HEAD"
	} else if err := validateCommitRef(ctx, root, base); err != nil {
		return false, nil, "", err
	}
	inc := strings.TrimSpace(incomingRef)
	if err := validateCommitRef(ctx, root, inc); err != nil {
		return false, nil, "", err
	}

	diffStat, _ = runGitRaw(ctx, root, "diff", "--stat", base+"..."+inc)

	cmd := exec.CommandContext(ctx, "git", "merge-tree", "--write-tree", "--name-only", base, inc)
	cmd.Dir = root
	cmd.Env = append(cmd.Environ(), "GIT_TERMINAL_PROMPT=0")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	if runErr == nil {
		return true, nil, strings.TrimSpace(diffStat), nil
	}

	var exitErr *exec.ExitError
	if !errors.As(runErr, &exitErr) || exitErr.ExitCode() != 1 {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = strings.TrimSpace(stdout.String())
		}
		if detail == "" {
			detail = runErr.Error()
		}
		return false, nil, strings.TrimSpace(diffStat), fmt.Errorf("git merge-tree failed: %s", detail)
	}

	// Exit code 1 from `git merge-tree --write-tree --name-only` indicates merge conflicts.
	combined := strings.ReplaceAll(stdout.String()+"\n"+stderr.String(), "\r\n", "\n")
	lines := strings.Split(combined, "\n")
	for _, l := range lines {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "CONFLICT ") {
			conflicts = append(conflicts, l)
		}
	}
	if len(conflicts) == 0 {
		// Fall back to the conflicting file list emitted right after the tree OID on line 0.
		for i, l := range strings.Split(strings.ReplaceAll(stdout.String(), "\r\n", "\n"), "\n") {
			l = strings.TrimSpace(l)
			if i == 0 || l == "" {
				continue
			}
			conflicts = append(conflicts, l)
		}
	}
	if len(conflicts) == 0 {
		conflicts = append(conflicts, "merge conflicts detected")
	}
	return false, conflicts, strings.TrimSpace(diffStat), nil
}

// MergeBranch merges incoming branch into the current checked-out branch of repoDir.
func MergeBranch(ctx context.Context, repoDir, branch string) (string, error) {
	root, err := requireRepoRoot(ctx, dirOrRoot(repoDir))
	if err != nil {
		return "", err
	}
	br := strings.TrimSpace(branch)
	if br == "" || strings.HasPrefix(br, "-") {
		return "", fmt.Errorf("invalid branch name %q", branch)
	}
	return runGitChecked(ctx, root, false, "merge", "--no-edit", br)
}

func dirOrRoot(d string) string {
	if strings.TrimSpace(d) == "" {
		return "."
	}
	return d
}

func sanitizeSlug(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
		case r == '-' || r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-_")
	if out == "" {
		return "repo"
	}
	if len(out) > 32 {
		out = out[:32]
	}
	return out
}

func sanitizeBranchDir(branch string) string {
	repl := strings.NewReplacer("/", "--", "\\", "--", " ", "-", ":", "-")
	clean := strings.Trim(repl.Replace(strings.TrimSpace(branch)), "-.")
	if clean == "" {
		return "branch"
	}
	return clean
}
