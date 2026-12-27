package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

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

// SandboxRecoveryAction selects an explicit, human-approved recovery strategy
// for a workspace switch whose sandbox start had an uncertain outcome.
type SandboxRecoveryAction string

const (
	RecoveryNone          SandboxRecoveryAction = ""
	RecoveryPollRetry     SandboxRecoveryAction = "poll_retry"
	RecoveryRestartDaemon SandboxRecoveryAction = "restart_daemon"
	RecoveryResetTarget   SandboxRecoveryAction = "reset_target"
)

// SwitchWorkspace swaps the active workspace (such as switching into a Git worktree under
// ~/.oval/worktrees/<repo>/<branch> or back to main), attaching/starting its dedicated microVM
// and opening or resuming its workspace JSONL session. Mismatched or legacy sandboxes are
// never silently deleted or rebuilt.
func (e *Engine) SwitchWorkspace(ctx context.Context, targetDir string) error {
	return e.switchWorkspace(ctx, targetDir, RecoveryNone)
}

// ResetAndSwitchWorkspace explicitly recreates the target sandbox, allowing
// configured global sandbox.features builds, and transitions the live session into it.
func (e *Engine) ResetAndSwitchWorkspace(ctx context.Context, targetDir string) error {
	return e.switchWorkspace(ctx, targetDir, RecoveryResetTarget)
}

// SwitchWorkspaceRecover retries a failed workspace switch using only the
// recovery action explicitly selected by the user.
func (e *Engine) SwitchWorkspaceRecover(ctx context.Context, targetDir string, action SandboxRecoveryAction) error {
	switch action {
	case RecoveryPollRetry, RecoveryRestartDaemon, RecoveryResetTarget:
		return e.switchWorkspace(ctx, targetDir, action)
	default:
		return fmt.Errorf("unsupported sandbox recovery action %q", action)
	}
}

func (e *Engine) switchWorkspace(ctx context.Context, targetDir string, recovery SandboxRecoveryAction) error {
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
		if recovery == RecoveryResetTarget {
			return e.ResetSandbox(ctx)
		}
		e.emit(InfoEvent{Message: "Already in workspace " + absTarget})
		return nil
	}
	globalDir := e.cfg.GlobalDir
	activeModel := e.activeModel
	activeAgent := e.activeAgent
	sbxMode := e.sbxMode
	ephemeral := e.ephemeral
	ctxLimit := e.contextLimit
	oldSbx := e.sbx
	oldStore := e.store
	oldSpec, specErr := e.sandboxSpecLocked(false)
	e.mu.Unlock()
	if specErr != nil {
		return fmt.Errorf("prepare current workspace sandbox spec: %w", specErr)
	}

	newCfg, err := config.Load(globalDir, absTarget)
	if err != nil {
		return fmt.Errorf("load workspace config: %w", err)
	}
	gitInfo, _ := git.Inspect(ctx, absTarget)
	if gitInfo == nil {
		gitInfo = &git.RepoInfo{}
	}

	// Ensure the new workspace sandbox BEFORE tearing down the current one so any failure leaves state intact.
	newStateDir := ""
	var newFeatures []sandbox.FeatureSource
	if strings.TrimSpace(newCfg.GlobalDir) != "" {
		newStateDir = filepath.Join(newCfg.GlobalDir, "sandboxes")
	}
	if len(newCfg.Settings.Sandbox.Features) > 0 {
		if strings.TrimSpace(newCfg.GlobalDir) == "" {
			return fmt.Errorf("sandbox features for %s require a host-owned global config directory", absTarget)
		}
		var matErr error
		newFeatures, matErr = sandbox.MaterializeFeatures(filepath.Join(newCfg.GlobalDir, "kits"), newCfg.Settings.Sandbox.Features)
		if matErr != nil {
			return fmt.Errorf("materialize sandbox features for %s: %w", absTarget, matErr)
		}
	}
	newSpec := sandbox.Spec{
		WorkspaceDir: newCfg.WorkspaceDir,
		Mode:         sbxMode,
		Kit:          newCfg.Settings.Sandbox.Kit,
		Features:     newFeatures,
		CPUs:         newCfg.Settings.Sandbox.CPUs,
		MemoryMiB:    newCfg.Settings.Sandbox.MemoryMiB,
		Network: sandbox.NetworkSpec{
			DefaultPolicy: newCfg.Settings.Sandbox.Network.DefaultPolicy,
			AllowHosts:    newCfg.Settings.Sandbox.Network.AllowHosts,
		},
		StateDir:          newStateDir,
		AllowHybridCreate: recovery == RecoveryResetTarget,
	}
	var newInst sandbox.Instance
	switch recovery {
	case RecoveryNone:
		newInst, err = e.sbxProv.Ensure(ctx, newSpec)
	case RecoveryPollRetry:
		newInst, err = e.sbxProv.EnsureWithRetry(ctx, newSpec)
	case RecoveryResetTarget:
		newInst, err = e.sbxProv.Reset(ctx, newSpec)
	case RecoveryRestartDaemon:
		e.emit(SandboxStatusEvent{State: "restarting", Message: "Restarting sbx daemon for workspace recovery (all local sandboxes will stop)..."})
		if restartErr := e.sbxProv.RestartDaemon(ctx); restartErr != nil {
			return fmt.Errorf("restart sbx daemon for %s: %w", absTarget, restartErr)
		}
		newInst, err = e.sbxProv.EnsureWithRetry(ctx, newSpec)
	default:
		return fmt.Errorf("unsupported sandbox recovery action %q", recovery)
	}
	if err != nil {
		return e.workspaceRecoveryError(ctx, recovery, oldSpec, fmt.Errorf("ensure sandbox for %s: %w", absTarget, err))
	}
	netSum, netErr := newInst.NetworkPolicy(ctx)
	netMode := sandbox.ResolveNetworkMode(netSum, netErr, newCfg.Settings.Sandbox.Network.DefaultPolicy)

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
			Mode:        string(sbxMode),
			Model:       activeModel,
			Agent:       activeAgent,
			SandboxName: newInst.DisplayName(),
		})
		if err != nil {
			_ = e.cleanupSandboxOnError(ctx, newInst)
			return e.workspaceRecoveryError(ctx, recovery, oldSpec, fmt.Errorf("create session for %s: %w", absTarget, err))
		}
	}

	_ = newStore.Append(session.Record{
		Type:        session.TypeSandboxEvent,
		SandboxName: newInst.DisplayName(),
		State:       newInst.Status(),
		Detail:      fmt.Sprintf("switch mode=%s network=%s", sbxMode, netMode),
	})

	// Stop (or delete if ephemeral) the previous sandbox & close the previous session store cleanly.
	if oldSbx != nil {
		if ephemeral {
			_ = oldSbx.Delete(ctx)
		} else {
			_ = oldSbx.Stop(ctx)
		}
	}
	if oldStore != nil {
		_ = oldStore.Close()
	}

	ctxUsed := estimateHistoryTokens(replayedMsgs)

	e.mu.Lock()
	e.cfg = newCfg
	e.sbx = newInst
	e.sbxErr = nil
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
		Workspace:     absTarget,
		Branch:        gitInfo.Branch,
		Upstream:      gitInfo.Upstream,
		Ahead:         gitInfo.Ahead,
		Behind:        gitInfo.Behind,
		IsWorktree:    gitInfo.IsWorktree,
		DirtyTree:     gitInfo.Dirty,
		SandboxID:     newInst.ID(),
		SandboxName:   newInst.DisplayName(),
		SandboxStatus: newInst.Status(),
		NetworkMode:   netMode,
		SessionID:     newStore.ID(),
		SessionPath:   newStore.Path(),
		Messages:      resumedItems,
		Totals:        resumedTotals,
		ContextUsed:   ctxUsed,
		ContextLimit:  ctxLimit,
	})
	e.emit(GitStatusEvent{Info: *gitInfo})
	if recovery == RecoveryResetTarget {
		e.emitWarmHint(absTarget)
	}
	return nil
}

func (e *Engine) workspaceRecoveryError(ctx context.Context, recovery SandboxRecoveryAction, oldSpec sandbox.Spec, switchErr error) error {
	if recovery != RecoveryRestartDaemon {
		return switchErr
	}
	// The daemon restart already stopped the old workspace. Give restoration a
	// fresh bounded context so a target retry cannot consume its entire deadline.
	restoreCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	if _, restoreErr := e.reensureActiveSandbox(restoreCtx, oldSpec); restoreErr != nil {
		return fmt.Errorf("%w; additionally failed to restore previous workspace sandbox: %v", switchErr, restoreErr)
	}
	return switchErr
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
