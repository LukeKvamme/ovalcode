package git

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// Branch describes a local Git branch and its relationship to upstream and worktrees.
type Branch struct {
	Name         string
	HeadSHA      string
	Subject      string
	Upstream     string
	Ahead        int
	Behind       int
	Current      bool
	WorktreePath string // non-empty when checked out in another worktree
}

// MergePreview summarizes a non-destructive preflight dry-run of merging Incoming into BaseBranch.
type MergePreview struct {
	BaseBranch  string
	Incoming    string
	DiffStat    string
	Commits     []CommitEntry
	Clean       bool
	Conflicts   []string
	UpToDate    bool
	FastForward bool
}

// BranchCheckedOutElsewhereError is returned by BranchSwitch when the target branch is
// already checked out in a different Git worktree so the UI can offer to switch worktrees.
type BranchCheckedOutElsewhereError struct {
	Branch       string
	WorktreePath string
}

func (e *BranchCheckedOutElsewhereError) Error() string {
	return fmt.Sprintf("branch %q is already checked out in worktree %s (switch to that worktree instead)", e.Branch, e.WorktreePath)
}

var (
	aheadTrackRe  = regexp.MustCompile(`ahead (\d+)`)
	behindTrackRe = regexp.MustCompile(`behind (\d+)`)
)

// validateBranchName rejects empty names, flag-like names (starting with '-'), and any ref
// rejected by `git check-ref-format --branch`.
func validateBranchName(ctx context.Context, root, raw string) error {
	br := strings.TrimSpace(raw)
	if br == "" {
		return errors.New("branch name must not be empty")
	}
	if strings.HasPrefix(br, "-") {
		return fmt.Errorf("invalid branch name %q (cannot start with '-')", raw)
	}
	if _, err := runGitChecked(ctx, root, false, "check-ref-format", "--branch", br); err != nil {
		return fmt.Errorf("invalid branch name %q", raw)
	}
	return nil
}

// validateCommitRef rejects empty or flag-like refs and verifies the ref resolves to a commit.
func validateCommitRef(ctx context.Context, root, raw string) error {
	ref := strings.TrimSpace(raw)
	if ref == "" {
		return errors.New("ref must not be empty")
	}
	if strings.HasPrefix(ref, "-") {
		return fmt.Errorf("invalid ref %q (cannot start with '-')", raw)
	}
	if _, ok := runGit(ctx, root, "rev-parse", "--verify", "--quiet", ref+"^{commit}"); !ok {
		return fmt.Errorf("unknown or non-commit ref %q", raw)
	}
	return nil
}

// requireLocalBranch verifies name is a valid existing local branch under refs/heads/.
func requireLocalBranch(ctx context.Context, root, raw string) (string, error) {
	br := strings.TrimSpace(raw)
	if err := validateBranchName(ctx, root, br); err != nil {
		return "", err
	}
	if _, ok := runGit(ctx, root, "show-ref", "--verify", "--quiet", "refs/heads/"+br); !ok {
		return "", fmt.Errorf("local branch %q does not exist", br)
	}
	return br, nil
}

// trackedDirtyFiles returns repository-relative paths of staged or unstaged tracked changes.
// Untracked files are intentionally excluded so scratch files don't block ordinary branch switches.
func trackedDirtyFiles(ctx context.Context, root string) []string {
	raw, ok := runGitRaw(ctx, root, "status", "--porcelain=v1", "--untracked-files=no")
	if !ok || strings.TrimSpace(raw) == "" {
		return nil
	}
	changes := parsePorcelainStatus(raw)
	out := make([]string, 0, len(changes))
	for _, c := range changes {
		if c.Path != "" {
			out = append(out, c.Path)
		}
	}
	return out
}

func dirtyTreeError(action string, files []string) error {
	shown := files
	suffix := ""
	if len(shown) > 6 {
		suffix = fmt.Sprintf(" (+%d more)", len(shown)-6)
		shown = shown[:6]
	}
	return fmt.Errorf("cannot %s with uncommitted tracked changes (%s%s); commit or discard changes first", action, strings.Join(shown, ", "), suffix)
}

// BranchList lists all local branches with commit metadata, upstream ahead/behind counts,
// current branch marker, and any linked worktree path where a branch is already checked out.
// Uses a single `git for-each-ref` call joined with `WorktreeList` for speed.
func BranchList(ctx context.Context, dir string) ([]Branch, error) {
	root, err := requireRepoRoot(ctx, dir)
	if err != nil {
		return nil, err
	}

	// Build a map of branch -> worktree path for branches checked out in OTHER worktrees.
	otherWorktrees := make(map[string]string)
	if wts, werr := WorktreeList(ctx, "", root); werr == nil {
		cleanRoot := filepath.Clean(root)
		for _, wt := range wts {
			if wt.Branch != "" && filepath.Clean(wt.Path) != cleanRoot {
				otherWorktrees[wt.Branch] = wt.Path
			}
		}
	}

	const sep = "\x1f"
	format := strings.Join([]string{
		"%(HEAD)",
		"%(refname:short)",
		"%(objectname:short)",
		"%(upstream:short)",
		"%(upstream:track)",
		"%(contents:subject)",
	}, sep)
	raw, ok := runGitRaw(ctx, root, "for-each-ref", "--sort=-HEAD", "--sort=refname", "--format="+format, "refs/heads/")
	if !ok {
		return nil, errors.New("failed to list local branches")
	}

	var branches []Branch
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		parts := strings.Split(line, sep)
		if len(parts) < 6 {
			continue
		}
		br := Branch{
			Current:  strings.TrimSpace(parts[0]) == "*",
			Name:     strings.TrimSpace(parts[1]),
			HeadSHA:  strings.TrimSpace(parts[2]),
			Upstream: strings.TrimSpace(parts[3]),
			Subject:  strings.TrimSpace(parts[5]),
		}
		track := parts[4]
		if m := aheadTrackRe.FindStringSubmatch(track); len(m) == 2 {
			br.Ahead, _ = strconv.Atoi(m[1])
		}
		if m := behindTrackRe.FindStringSubmatch(track); len(m) == 2 {
			br.Behind, _ = strconv.Atoi(m[1])
		}
		if wtPath, exists := otherWorktrees[br.Name]; exists {
			br.WorktreePath = wtPath
		}
		branches = append(branches, br)
	}

	// Handle an unborn repository (0 commits right after `git init`) cleanly.
	if len(branches) == 0 {
		if cur, ok := runGit(ctx, root, "symbolic-ref", "--short", "HEAD"); ok && cur != "" {
			branches = append(branches, Branch{
				Name:    cur,
				Subject: "(unborn — no commits yet)",
				Current: true,
			})
		}
	}
	return branches, nil
}

// BranchCreate creates a new local branch from baseRef (or HEAD when empty) and optionally
// switches the current workspace to it immediately.
func BranchCreate(ctx context.Context, dir, name, baseRef string, switchNow bool) error {
	root, err := requireRepoRoot(ctx, dir)
	if err != nil {
		return err
	}
	br := strings.TrimSpace(name)
	if err := validateBranchName(ctx, root, br); err != nil {
		return err
	}
	if _, exists := runGit(ctx, root, "show-ref", "--verify", "--quiet", "refs/heads/"+br); exists {
		return fmt.Errorf("local branch %q already exists", br)
	}

	base := strings.TrimSpace(baseRef)
	hasHead := false
	if _, ok := runGit(ctx, root, "rev-parse", "--verify", "--quiet", "HEAD^{commit}"); ok {
		hasHead = true
	}

	if base != "" {
		if err := validateCommitRef(ctx, root, base); err != nil {
			return err
		}
	} else if !hasHead {
		if !switchNow {
			return errors.New("cannot create an unswitched branch before the initial commit (create with switch=true or make a commit first)")
		}
		// Unborn repo with switchNow: switch HEAD to the new unborn branch name cleanly.
		_, err := runGitChecked(ctx, root, false, "symbolic-ref", "HEAD", "refs/heads/"+br)
		return err
	}

	if switchNow {
		// Switching to a different base commit with tracked dirty files risks clobbering work.
		if base != "" {
			if dirty := trackedDirtyFiles(ctx, root); len(dirty) > 0 {
				return dirtyTreeError("create and switch to branch "+br+" from "+base, dirty)
			}
		}
		args := []string{"switch", "-c", br}
		if base != "" {
			args = append(args, base)
		}
		_, err := runGitChecked(ctx, root, false, args...)
		return err
	}

	args := []string{"branch", br}
	if base != "" {
		args = append(args, base)
	}
	_, err = runGitChecked(ctx, root, false, args...)
	return err
}

// BranchSwitch switches the active workspace in-place to an existing local branch.
// Refuses dirty tracked working trees and branches checked out in another worktree.
func BranchSwitch(ctx context.Context, dir, name string) error {
	root, err := requireRepoRoot(ctx, dir)
	if err != nil {
		return err
	}
	br, err := requireLocalBranch(ctx, root, name)
	if err != nil {
		return err
	}

	// Check if already on this branch.
	if cur, ok := runGit(ctx, root, "symbolic-ref", "--short", "HEAD"); ok && cur == br {
		return nil
	}

	// Refuse if checked out in another worktree so the caller can offer a worktree switch.
	if wts, werr := WorktreeList(ctx, "", root); werr == nil {
		cleanRoot := filepath.Clean(root)
		for _, wt := range wts {
			if wt.Branch == br && filepath.Clean(wt.Path) != cleanRoot {
				return &BranchCheckedOutElsewhereError{Branch: br, WorktreePath: wt.Path}
			}
		}
	}

	if dirty := trackedDirtyFiles(ctx, root); len(dirty) > 0 {
		return dirtyTreeError("switch to branch "+br, dirty)
	}

	_, err = runGitChecked(ctx, root, false, "switch", br)
	return err
}

// BranchDelete deletes a local branch. Uses safe `-d` by default; `-D` only when force=true.
// Refuses deleting the currently checked-out branch or a branch checked out in another worktree.
func BranchDelete(ctx context.Context, dir, name string, force bool) error {
	root, err := requireRepoRoot(ctx, dir)
	if err != nil {
		return err
	}
	br, err := requireLocalBranch(ctx, root, name)
	if err != nil {
		return err
	}

	if cur, ok := runGit(ctx, root, "symbolic-ref", "--short", "HEAD"); ok && cur == br {
		return fmt.Errorf("cannot delete currently checked-out branch %q", br)
	}

	if wts, werr := WorktreeList(ctx, "", root); werr == nil {
		cleanRoot := filepath.Clean(root)
		for _, wt := range wts {
			if wt.Branch == br && filepath.Clean(wt.Path) != cleanRoot {
				return fmt.Errorf("cannot delete branch %q: it is checked out in worktree %s", br, wt.Path)
			}
		}
	}

	flag := "-d"
	if force {
		flag = "-D"
	}
	_, err = runGitChecked(ctx, root, false, "branch", flag, br)
	return err
}

// BranchDiff returns the unified diff of changes introduced by branch relative to HEAD (`HEAD...branch`).
func BranchDiff(ctx context.Context, dir, branch string) (string, error) {
	root, err := requireRepoRoot(ctx, dir)
	if err != nil {
		return "", err
	}
	br, err := requireLocalBranch(ctx, root, branch)
	if err != nil {
		return "", err
	}
	if _, ok := runGit(ctx, root, "rev-parse", "--verify", "--quiet", "HEAD^{commit}"); !ok {
		return "", errors.New("repository has no commits yet")
	}
	return runGitChecked(ctx, root, false, "diff", "HEAD..."+br)
}

// BranchMergePreview runs a non-destructive dry-run preview of merging incoming into current HEAD.
func BranchMergePreview(ctx context.Context, dir, incoming string) (*MergePreview, error) {
	root, err := requireRepoRoot(ctx, dir)
	if err != nil {
		return nil, err
	}
	inc, err := requireLocalBranch(ctx, root, incoming)
	if err != nil {
		return nil, err
	}
	if _, ok := runGit(ctx, root, "rev-parse", "--verify", "--quiet", "HEAD^{commit}"); !ok {
		return nil, errors.New("cannot preview merge: repository has no commits yet")
	}

	baseBranch, ok := runGit(ctx, root, "symbolic-ref", "--short", "HEAD")
	if !ok || baseBranch == "" {
		baseBranch = "HEAD"
	}
	if baseBranch == inc {
		return nil, fmt.Errorf("cannot merge branch %q into itself", inc)
	}

	prev := &MergePreview{
		BaseBranch: baseBranch,
		Incoming:   inc,
	}

	// Already up-to-date if incoming is an ancestor of HEAD.
	if _, isAnc := runGit(ctx, root, "merge-base", "--is-ancestor", inc, "HEAD"); isAnc {
		prev.UpToDate = true
		prev.Clean = true
		return prev, nil
	}

	// Fast-forward if HEAD is an ancestor of incoming.
	if _, canFF := runGit(ctx, root, "merge-base", "--is-ancestor", "HEAD", inc); canFF {
		prev.FastForward = true
	}

	if logOut, ok := runGitRaw(ctx, root, "log", "--format=%h%x1f%s%x1f%an%x1f%ar", "-n", "30", "HEAD.."+inc); ok {
		prev.Commits = parseCommitLog(logOut)
	}

	clean, conflicts, diffStat, err := CheckMerge(ctx, root, "HEAD", inc)
	if err != nil {
		return nil, err
	}
	prev.Clean = clean
	prev.Conflicts = conflicts
	prev.DiffStat = diffStat
	return prev, nil
}

// BranchMerge merges an existing local branch into the current checked-out branch after
// verifying a clean tracked working tree and non-destructive merge-tree preflight.
func BranchMerge(ctx context.Context, dir, incoming string) (string, error) {
	root, err := requireRepoRoot(ctx, dir)
	if err != nil {
		return "", err
	}
	inc, err := requireLocalBranch(ctx, root, incoming)
	if err != nil {
		return "", err
	}
	if _, ok := runGit(ctx, root, "symbolic-ref", "--short", "HEAD"); !ok {
		return "", errors.New("cannot merge into a detached HEAD; switch to a local branch first")
	}
	if dirty := trackedDirtyFiles(ctx, root); len(dirty) > 0 {
		return "", dirtyTreeError("merge branch "+inc, dirty)
	}

	prev, err := BranchMergePreview(ctx, root, inc)
	if err != nil {
		return "", err
	}
	if prev.UpToDate {
		return fmt.Sprintf("Already up to date (%s is already merged into %s).", inc, prev.BaseBranch), nil
	}
	if !prev.Clean {
		return "", fmt.Errorf("cannot merge %q into %q: merge conflicts detected:\n%s", inc, prev.BaseBranch, strings.Join(prev.Conflicts, "\n"))
	}

	return MergeBranch(ctx, root, inc)
}

func parseCommitLog(raw string) []CommitEntry {
	var commits []CommitEntry
	for _, line := range strings.Split(strings.TrimRight(strings.ReplaceAll(raw, "\r\n", "\n"), "\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		parts := strings.Split(line, "\x1f")
		if len(parts) >= 4 {
			commits = append(commits, CommitEntry{
				ShortSHA: parts[0],
				Subject:  parts[1],
				Author:   parts[2],
				RelTime:  parts[3],
			})
		}
	}
	return commits
}
