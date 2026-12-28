package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/LukeKvamme/ovalcode/internal/config"
	"github.com/LukeKvamme/ovalcode/internal/git"
	"github.com/LukeKvamme/ovalcode/internal/llm"
	"github.com/LukeKvamme/ovalcode/internal/sandbox"
	"github.com/LukeKvamme/ovalcode/internal/session"
)

func (e *Engine) refreshGitStatus(ctx context.Context) {
	info, err := git.Inspect(ctx, e.cfg.WorkspaceDir)
	if err != nil || info == nil {
		return
	}
	e.mu.Lock()
	e.gitInfo = info
	e.mu.Unlock()
	e.emit(GitStatusEvent{Info: *info})
}

// GitStatus returns detailed local + remote-tracking Git status for the active workspace.
func (e *Engine) GitStatus(ctx context.Context) (*git.StatusReport, error) {
	rep, err := git.Status(ctx, e.cfg.WorkspaceDir)
	if err != nil {
		return nil, err
	}
	info := rep.Repo
	e.mu.Lock()
	e.gitInfo = &info
	e.mu.Unlock()
	e.emit(GitStatusEvent{Info: rep.Repo})
	return rep, nil
}

// SwitchWorkspace swaps the active workspace (such as switching into a Git worktree under
// ~/.oval/worktrees/<repo>/<branch> or back to main), refreshing the lightweight OS-native
// sandbox for targetDir and opening or resuming its workspace JSONL session.
func (e *Engine) SwitchWorkspace(ctx context.Context, targetDir string) error {
	absTarget, err := filepath.Abs(strings.TrimSpace(targetDir))
	if err != nil {
		return fmt.Errorf("resolve workspace path: %w", err)
	}
	st, err := os.Stat(absTarget)
	if err != nil || !st.IsDir() {
		return fmt.Errorf("workspace directory does not exist: %s", absTarget)
	}

	e.mu.Lock()
	if !e.started {
		e.mu.Unlock()
		return ErrNotStarted
	}
	if e.turnActive {
		e.mu.Unlock()
		return ErrTurnInProgress
	}
	if filepath.Clean(e.cfg.WorkspaceDir) == filepath.Clean(absTarget) {
		e.mu.Unlock()
		e.emit(InfoEvent{Message: "Already in workspace " + absTarget})
		return nil
	}
	globalDir := e.cfg.GlobalDir
	activeModel := e.activeModel
	activeAgent := e.activeAgent
	netOverride := e.networkOverride
	ctxLimit := e.contextLimit
	oldSandbox := e.sandboxInst
	oldStore := e.store
	e.mu.Unlock()

	newCfg, err := config.Load(globalDir, absTarget)
	if err != nil {
		return fmt.Errorf("load workspace config: %w", err)
	}
	gitInfo, _ := git.Inspect(ctx, absTarget)
	if gitInfo == nil {
		gitInfo = &git.RepoInfo{}
	}

	netPolicy := newCfg.Settings.Sandbox.Network.DefaultPolicy
	if netOverride != "" {
		netPolicy = netOverride
	}
	newSpec := sandbox.Spec{
		WorkspaceDir: newCfg.WorkspaceDir,
		Backend:      e.sandboxProv.Backend(),
		ROPaths:      slices.Clone(newCfg.Settings.Sandbox.ROPaths),
		Network: sandbox.NetworkSpec{
			DefaultPolicy: netPolicy,
		},
	}

	var (
		newInst        sandbox.Instance
		newSandboxErr  error
		sandboxID      string
		sandboxName    string
		sandboxBackend = e.sandboxProv.Backend()
		sandboxStatus  = "unavailable"
		netMode        = "unavailable"
	)
	if _, perr := e.sandboxProv.Preflight(ctx); perr != nil {
		newSandboxErr = fmt.Errorf("sandbox preflight failed: %w", perr)
	} else {
		newInst, err = e.sandboxProv.Ensure(ctx, newSpec)
		if err != nil {
			return fmt.Errorf("ensure sandbox for %s: %w", absTarget, err)
		}
		sandboxID = newInst.ID()
		sandboxName = newInst.DisplayName()
		sandboxBackend = newInst.Backend()
		sandboxStatus = newInst.Status()
		netSum, netErr := newInst.NetworkPolicy(ctx)
		netMode = sandbox.ResolveNetworkMode(netSum, netErr, netPolicy)
	}

	// Open latest session for target workspace if auto_resume is enabled, else start fresh.
	var (
		newStore      *session.Store
		replayedMsgs  []llm.Message
		resumedItems  []HistoryItem
		resumedTotals session.Totals
	)
	if newCfg.Settings.Sessions.AutoResume {
		if latestPath, ferr := session.FindLatest(globalDir, absTarget); ferr == nil && latestPath != "" {
			if s, recs, oerr := session.Open(latestPath); oerr == nil {
				newStore = s
				replayedMsgs, resumedItems = replayRecords(recs)
				resumedTotals = session.ReplayTotals(recs)
			}
		}
	}
	if newStore == nil {
		newStore, err = session.New(globalDir, absTarget, session.Meta{
			Workspace:   absTarget,
			Model:       activeModel,
			Agent:       activeAgent,
			SandboxName: sandboxName,
		})
		if err != nil {
			_ = e.cleanupSandboxOnError(ctx, newInst)
			return fmt.Errorf("create session for %s: %w", absTarget, err)
		}
	}

	_ = newStore.Append(session.Record{
		Type:        session.TypeSandboxEvent,
		SandboxName: sandboxName,
		State:       sandboxStatus,
		Detail:      fmt.Sprintf("switch backend=%s network=%s", sandboxBackend, netMode),
	})

	// Clean up the previous sandbox temp dir & close the previous session store cleanly.
	if oldSandbox != nil {
		_ = oldSandbox.Stop(ctx)
	}
	if oldStore != nil {
		_ = oldStore.Close()
	}

	ctxUsed := estimateHistoryTokens(replayedMsgs)

	e.mu.Lock()
	e.cfg = newCfg
	e.sandboxInst = newInst
	e.sandboxErr = newSandboxErr
	e.store = newStore
	e.gitInfo = gitInfo
	e.messages = replayedMsgs
	e.contextUsed = ctxUsed
	e.totalInput = resumedTotals.InputTokens
	e.totalOutput = resumedTotals.OutputTokens
	e.totalCacheRead = resumedTotals.CacheReadTokens
	e.totalCacheWr = resumedTotals.CacheWriteTokens
	e.totalCostUSD = resumedTotals.CostUSD
	e.mu.Unlock()

	for _, w := range newCfg.Warnings {
		e.emit(WarningEvent{Code: "config_trust", Message: w})
	}
	e.emit(WorkspaceSwitchedEvent{
		Workspace:      absTarget,
		Branch:         gitInfo.Branch,
		Upstream:       gitInfo.Upstream,
		Ahead:          gitInfo.Ahead,
		Behind:         gitInfo.Behind,
		IsWorktree:     gitInfo.IsWorktree,
		DirtyTree:      gitInfo.Dirty,
		SandboxID:      sandboxID,
		SandboxName:    sandboxName,
		SandboxBackend: sandboxBackend,
		SandboxStatus:  sandboxStatus,
		NetworkMode:    netMode,
		SessionID:      newStore.ID(),
		SessionPath:    newStore.Path(),
		Messages:       resumedItems,
		Totals:         resumedTotals,
		ContextUsed:    ctxUsed,
		ContextLimit:   ctxLimit,
	})
	e.emit(GitStatusEvent{Info: *gitInfo})
	return nil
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
	e.mu.Lock()
	active := e.turnActive
	e.mu.Unlock()
	if active {
		return "", ErrTurnInProgress
	}
	out, err := git.BranchMerge(ctx, e.cfg.WorkspaceDir, branch)
	if err != nil {
		return "", err
	}
	e.reloadRepoPromptsSilent()
	e.refreshGitStatus(ctx)
	return out, nil
}

// GitBranches lists all local Git branches in the active workspace repository.
func (e *Engine) GitBranches(ctx context.Context) ([]git.Branch, error) {
	return git.BranchList(ctx, e.cfg.WorkspaceDir)
}

// GitHistory returns the read-only all-refs commit graph for the active repository.
func (e *Engine) GitHistory(ctx context.Context) ([]git.HistoryEntry, error) {
	return git.HistoryGraph(ctx, e.cfg.WorkspaceDir)
}

// GitBranchCreate creates a new local branch from baseRef (or HEAD) and optionally switches to it.
func (e *Engine) GitBranchCreate(ctx context.Context, name, baseRef string, switchNow bool) error {
	if switchNow {
		e.mu.Lock()
		active := e.turnActive
		e.mu.Unlock()
		if active {
			return ErrTurnInProgress
		}
	}
	if err := git.BranchCreate(ctx, e.cfg.WorkspaceDir, name, baseRef, switchNow); err != nil {
		return err
	}
	if switchNow {
		e.reloadRepoPromptsSilent()
	}
	e.refreshGitStatus(ctx)
	return nil
}

// GitBranchSwitch switches the active workspace in-place to an existing local branch,
// preserving the current workspace, sandbox, and JSONL session (emits GitStatusEvent only).
func (e *Engine) GitBranchSwitch(ctx context.Context, name string) error {
	e.mu.Lock()
	active := e.turnActive
	e.mu.Unlock()
	if active {
		return ErrTurnInProgress
	}
	if err := git.BranchSwitch(ctx, e.cfg.WorkspaceDir, name); err != nil {
		return err
	}
	e.reloadRepoPromptsSilent()
	e.refreshGitStatus(ctx)
	return nil
}

// GitBranchDelete deletes a local branch (safe `-d` unless force=true).
func (e *Engine) GitBranchDelete(ctx context.Context, name string, force bool) error {
	if err := git.BranchDelete(ctx, e.cfg.WorkspaceDir, name, force); err != nil {
		return err
	}
	e.refreshGitStatus(ctx)
	return nil
}

// GitBranchDiff returns the unified diff of changes on branch relative to HEAD (`HEAD...branch`).
func (e *Engine) GitBranchDiff(ctx context.Context, branch string) (string, error) {
	return git.BranchDiff(ctx, e.cfg.WorkspaceDir, branch)
}

// GitBranchMergePreview runs a non-destructive preflight preview for merging branch into HEAD.
func (e *Engine) GitBranchMergePreview(ctx context.Context, branch string) (*git.MergePreview, error) {
	return git.BranchMergePreview(ctx, e.cfg.WorkspaceDir, branch)
}
