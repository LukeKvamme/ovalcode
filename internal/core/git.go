package core

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"ovalcode/internal/git"
	"ovalcode/internal/llm"
)

func (e *Engine) refreshGitStatus(ctx context.Context) {
	info, err := git.Inspect(ctx, e.cfg.WorkspaceDir)
	if err != nil || info == nil {
		return
	}
	e.emit(GitStatusEvent{Info: *info})
}

// GitStatus returns detailed local + remote-tracking Git status for the active workspace.
func (e *Engine) GitStatus(ctx context.Context) (*git.StatusReport, error) {
	rep, err := git.Status(ctx, e.cfg.WorkspaceDir)
	if err != nil {
		return nil, err
	}
	e.emit(GitStatusEvent{Info: rep.Repo})
	return rep, nil
}

// GitInit runs `git init` in the active workspace directory.
func (e *Engine) GitInit(ctx context.Context) error {
	if err := git.InitRepo(ctx, e.cfg.WorkspaceDir); err != nil {
		return err
	}
	e.refreshGitStatus(ctx)
	return nil
}

// GitDiff returns unified diff output for staged or unstaged changes (optionally scoped to path).
func (e *Engine) GitDiff(ctx context.Context, staged bool, path string) (string, error) {
	return git.Diff(ctx, e.cfg.WorkspaceDir, staged, path)
}

// GitStage stages the specified workspace-relative paths.
func (e *Engine) GitStage(ctx context.Context, paths ...string) error {
	if err := git.Stage(ctx, e.cfg.WorkspaceDir, paths...); err != nil {
		return err
	}
	e.refreshGitStatus(ctx)
	return nil
}

// GitStageAll stages all workspace changes (`git add -A`).
func (e *Engine) GitStageAll(ctx context.Context) error {
	if err := git.StageAll(ctx, e.cfg.WorkspaceDir); err != nil {
		return err
	}
	e.refreshGitStatus(ctx)
	return nil
}

// GitUnstage unstages the specified workspace-relative paths.
func (e *Engine) GitUnstage(ctx context.Context, paths ...string) error {
	if err := git.Unstage(ctx, e.cfg.WorkspaceDir, paths...); err != nil {
		return err
	}
	e.refreshGitStatus(ctx)
	return nil
}

// GitUnstageAll unstages all staged changes.
func (e *Engine) GitUnstageAll(ctx context.Context) error {
	if err := git.UnstageAll(ctx, e.cfg.WorkspaceDir); err != nil {
		return err
	}
	e.refreshGitStatus(ctx)
	return nil
}

// GitDiscard discards unstaged changes for a tracked file or deletes an untracked file.
func (e *Engine) GitDiscard(ctx context.Context, path string, untracked bool) error {
	if err := git.Discard(ctx, e.cfg.WorkspaceDir, path, untracked); err != nil {
		return err
	}
	e.refreshGitStatus(ctx)
	return nil
}

// GitCommit commits currently staged changes on the host.
func (e *Engine) GitCommit(ctx context.Context, message string) (git.CommitResult, error) {
	res, err := git.Commit(ctx, e.cfg.WorkspaceDir, message)
	if err != nil {
		return git.CommitResult{}, err
	}
	e.refreshGitStatus(ctx)
	return res, nil
}

// GitGenerateCommitMessage asks the active LLM to draft a concise conventional commit message
// from the currently staged diff (`git diff --cached`).
func (e *Engine) GitGenerateCommitMessage(ctx context.Context) (string, error) {
	diff, err := git.Diff(ctx, e.cfg.WorkspaceDir, true, "")
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(diff) == "" {
		return "", errors.New("no staged changes to summarize (stage files first)")
	}
	const maxDiffChars = 16000
	if len(diff) > maxDiffChars {
		diff = diff[:maxDiffChars] + "\n... (diff truncated)\n"
	}

	e.mu.Lock()
	prov := e.provider
	e.mu.Unlock()
	if prov == nil {
		return "", ErrNotStarted
	}

	evCh, err := prov.Stream(ctx, llm.ChatRequest{
		Model:        prov.Profile().Model,
		SystemPrompt: "Write a single concise conventional commit message (imperative mood, <=72 chars, e.g. `feat: add foo` or `fix(git): handle bar`). Output ONLY the commit message line with no quotes, markdown, or explanation.",
		Messages:     []llm.Message{{Role: llm.RoleUser, Content: "Staged diff:\n\n" + diff}},
		MaxTokens:    128,
		Thinking:     "off",
	})
	if err != nil {
		return "", fmt.Errorf("commit message generation failed: %w", err)
	}
	var out strings.Builder
	for ev := range evCh {
		switch ev.Type {
		case llm.EventTextDelta:
			out.WriteString(ev.Text)
		case llm.EventError:
			return "", ev.Err
		}
	}
	msg := strings.TrimSpace(out.String())
	msg = strings.Trim(msg, "`\"'")
	if first, _, ok := strings.Cut(msg, "\n"); ok {
		msg = strings.TrimSpace(first)
	}
	if msg == "" {
		return "", errors.New("model returned an empty commit message")
	}
	return msg, nil
}

// GitFetch runs `git fetch --prune` on the host using host SSH/credentials.
func (e *Engine) GitFetch(ctx context.Context, remote string) (string, error) {
	out, err := git.Fetch(ctx, e.cfg.WorkspaceDir, remote)
	if err != nil {
		return "", err
	}
	e.refreshGitStatus(ctx)
	return out, nil
}

// GitPullFF runs `git pull --ff-only` on the host using host SSH/credentials.
func (e *Engine) GitPullFF(ctx context.Context, remote string) (string, error) {
	out, err := git.PullFF(ctx, e.cfg.WorkspaceDir, remote)
	if err != nil {
		return "", err
	}
	e.refreshGitStatus(ctx)
	return out, nil
}

// GitPushPreview builds a PushPlan showing exact commits and protected-branch status before pushing.
func (e *Engine) GitPushPreview(ctx context.Context, remote, branch string) (*git.PushPlan, error) {
	return git.PushPreview(ctx, e.cfg.WorkspaceDir, remote, branch)
}

// GitPush pushes the branch to a configured named remote on the host (never force-pushes).
func (e *Engine) GitPush(ctx context.Context, remote, branch string) (string, error) {
	out, err := git.Push(ctx, e.cfg.WorkspaceDir, remote, branch)
	if err != nil {
		return "", err
	}
	e.refreshGitStatus(ctx)
	return out, nil
}

// GitWorktreeList lists all Git worktrees for the active repository.
func (e *Engine) GitWorktreeList(ctx context.Context) ([]git.Worktree, error) {
	return git.WorktreeList(ctx, e.cfg.GlobalDir, e.cfg.WorkspaceDir)
}

// GitWorktreeAdd creates a managed worktree under ~/.oval/worktrees/<repo>/<branch>.
func (e *Engine) GitWorktreeAdd(ctx context.Context, branch, baseRef string) (*git.Worktree, error) {
	return git.WorktreeAdd(ctx, e.cfg.GlobalDir, e.cfg.WorkspaceDir, branch, baseRef)
}

// GitWorktreeRemove removes a linked worktree (refuses removing the main repo checkout).
func (e *Engine) GitWorktreeRemove(ctx context.Context, wtPath string, force bool) error {
	return git.WorktreeRemove(ctx, e.cfg.WorkspaceDir, wtPath, force)
}

// GitCheckMerge runs a non-destructive dry-run conflict check for merging branch into HEAD.
func (e *Engine) GitCheckMerge(ctx context.Context, branch string) (clean bool, conflicts []string, diffStat string, err error) {
	return git.CheckMerge(ctx, e.cfg.WorkspaceDir, "HEAD", branch)
}

// GitMergeBranch merges branch into the currently checked-out branch of the active workspace.
func (e *Engine) GitMergeBranch(ctx context.Context, branch string) (string, error) {
	out, err := git.MergeBranch(ctx, e.cfg.WorkspaceDir, branch)
	if err != nil {
		return "", err
	}
	e.refreshGitStatus(ctx)
	return out, nil
}
