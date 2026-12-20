package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/LukeKvamme/ovalcode/internal/git"
	"github.com/LukeKvamme/ovalcode/internal/sandbox"
)

// RegisterBuiltinGitTools registers ovalcode's 12 constrained host-mediated Git tools.
// Read-only tools (git_status, git_diff, git_branches) run without prompting; write/remote tools
// require user approval unless listed in the active global agent's approved_tools, except
// git_branch_merge which implements PerCallApprovalTool and ALWAYS prompts per call.
func RegisterBuiltinGitTools(reg *Registry) error {
	gitTools := []Tool{
		gitStatusTool{},
		gitDiffTool{},
		gitStageTool{},
		gitCommitTool{},
		gitFetchTool{},
		gitPullTool{},
		gitPushTool{},
		gitBranchesTool{},
		gitBranchCreateTool{},
		gitBranchSwitchTool{},
		gitBranchDeleteTool{},
		gitBranchMergeTool{},
	}
	for _, t := range gitTools {
		if err := reg.registerAuditedHostTool(t); err != nil {
			return err
		}
	}
	return nil
}

// ---------------- git_status ----------------

type gitStatusTool struct{}

func (gitStatusTool) Name() string { return "git_status" }
func (gitStatusTool) Description() string {
	return "Inspect host Git repository status: branch, upstream ahead/behind counts, staged/unstaged/untracked files, remotes, and recent commits."
}
func (gitStatusTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{}}`)
}
func (gitStatusTool) Target() ExecutionTarget { return TargetHost }
func (gitStatusTool) ReadOnly() bool          { return true }
func (gitStatusTool) NeedsApproval() bool     { return false }

func (gitStatusTool) Execute(ctx context.Context, env ExecEnv, _ json.RawMessage) Result {
	if strings.TrimSpace(env.WorkspaceDir) == "" {
		return Result{Content: "git_status: workspace directory not configured", IsError: true}
	}
	rep, err := git.Status(ctx, env.WorkspaceDir)
	if err != nil {
		return Result{Content: err.Error(), IsError: true}
	}
	if !rep.Repo.IsGitRepo {
		return Result{Content: "Not a Git repository."}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Branch: %s", rep.Repo.Branch)
	if rep.Repo.HeadSHA != "" {
		fmt.Fprintf(&b, " (%s)", rep.Repo.HeadSHA)
	}
	if rep.Repo.IsWorktree {
		b.WriteString(" [worktree]")
	}
	b.WriteByte('\n')
	if rep.Repo.Upstream != "" {
		fmt.Fprintf(&b, "Upstream: %s (ahead %d, behind %d)\n", rep.Repo.Upstream, rep.Repo.Ahead, rep.Repo.Behind)
	} else if len(rep.Remotes) > 0 {
		fmt.Fprintf(&b, "Remotes: %s (no upstream set for current branch)\n", strings.Join(rep.Remotes, ", "))
	}

	if len(rep.Files) == 0 {
		b.WriteString("Working tree clean.\n")
	} else {
		fmt.Fprintf(&b, "Changed files (%d: %d staged, %d unstaged, %d untracked):\n",
			len(rep.Files), rep.Repo.StagedCount, rep.Repo.UnstagedCount, rep.Repo.UntrackedCount)
		for _, f := range rep.Files {
			fmt.Fprintf(&b, "  %s %s\n", f.StatusBadge(), f.Path)
		}
	}

	if len(rep.RecentCommits) > 0 {
		b.WriteString("Recent commits:\n")
		limit := min(len(rep.RecentCommits), 5)
		for _, c := range rep.RecentCommits[:limit] {
			fmt.Fprintf(&b, "  %s %s (%s)\n", c.ShortSHA, c.Subject, c.RelTime)
		}
	}
	return Result{Content: strings.TrimRight(b.String(), "\n")}
}

// ---------------- git_diff ----------------

type gitDiffTool struct{}

func (gitDiffTool) Name() string { return "git_diff" }
func (gitDiffTool) Description() string {
	return "Show unified Git diff on the host for unstaged or staged changes, optionally scoped to one file path."
}
func (gitDiffTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"staged": {"type": "boolean", "description": "If true, inspect staged (--cached) diff; otherwise unstaged diff"},
			"path": {"type": "string", "description": "Optional repository-relative file path"}
		}
	}`)
}
func (gitDiffTool) Target() ExecutionTarget { return TargetHost }
func (gitDiffTool) ReadOnly() bool          { return true }
func (gitDiffTool) NeedsApproval() bool     { return false }

func (gitDiffTool) Execute(ctx context.Context, env ExecEnv, rawArgs json.RawMessage) Result {
	var args struct {
		Staged bool   `json:"staged"`
		Path   string `json:"path"`
	}
	if len(rawArgs) > 0 {
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return Result{Content: "invalid arguments: " + err.Error(), IsError: true}
		}
	}
	out, err := git.Diff(ctx, env.WorkspaceDir, args.Staged, args.Path)
	if err != nil {
		return Result{Content: err.Error(), IsError: true}
	}
	if strings.TrimSpace(out) == "" {
		return Result{Content: "(no diff)"}
	}
	return Result{Content: out}
}

// ---------------- git_stage ----------------

type gitStageTool struct{}

func (gitStageTool) Name() string { return "git_stage" }
func (gitStageTool) Description() string {
	return "Stage or unstage repository files on the host (requires user approval unless in agent approved_tools)."
}
func (gitStageTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"paths": {"type": "array", "items": {"type": "string"}, "description": "Workspace-relative file paths to stage/unstage"},
			"all": {"type": "boolean", "description": "Stage all changes (git add -A) or unstage all when unstage=true"},
			"unstage": {"type": "boolean", "description": "If true, unstage instead of stage"}
		}
	}`)
}
func (gitStageTool) Target() ExecutionTarget { return TargetHost }
func (gitStageTool) ReadOnly() bool          { return false }
func (gitStageTool) NeedsApproval() bool     { return true }

func (gitStageTool) Execute(ctx context.Context, env ExecEnv, rawArgs json.RawMessage) Result {
	var args struct {
		Paths   []string `json:"paths"`
		All     bool     `json:"all"`
		Unstage bool     `json:"unstage"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return Result{Content: "invalid arguments: " + err.Error(), IsError: true}
	}
	if args.Unstage {
		if args.All {
			if err := git.UnstageAll(ctx, env.WorkspaceDir); err != nil {
				return Result{Content: err.Error(), IsError: true}
			}
			return Result{Content: "Unstaged all files."}
		}
		if err := git.Unstage(ctx, env.WorkspaceDir, args.Paths...); err != nil {
			return Result{Content: err.Error(), IsError: true}
		}
		return Result{Content: fmt.Sprintf("Unstaged %d path(s): %s", len(args.Paths), strings.Join(args.Paths, ", "))}
	}
	if args.All {
		if err := git.StageAll(ctx, env.WorkspaceDir); err != nil {
			return Result{Content: err.Error(), IsError: true}
		}
		return Result{Content: "Staged all changes."}
	}
	if err := git.Stage(ctx, env.WorkspaceDir, args.Paths...); err != nil {
		return Result{Content: err.Error(), IsError: true}
	}
	return Result{Content: fmt.Sprintf("Staged %d path(s): %s", len(args.Paths), strings.Join(args.Paths, ", "))}
}

// ---------------- git_commit ----------------

type gitCommitTool struct{}

func (gitCommitTool) Name() string { return "git_commit" }
func (gitCommitTool) Description() string {
	return "Create a local Git commit on the host from currently staged changes (requires user approval unless in agent approved_tools)."
}
func (gitCommitTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"message": {"type": "string", "description": "Commit message"}
		},
		"required": ["message"]
	}`)
}
func (gitCommitTool) Target() ExecutionTarget { return TargetHost }
func (gitCommitTool) ReadOnly() bool          { return false }
func (gitCommitTool) NeedsApproval() bool     { return true }

func (gitCommitTool) Execute(ctx context.Context, env ExecEnv, rawArgs json.RawMessage) Result {
	var args struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return Result{Content: "invalid arguments: " + err.Error(), IsError: true}
	}
	res, err := git.Commit(ctx, env.WorkspaceDir, args.Message)
	if err != nil {
		return Result{Content: err.Error(), IsError: true}
	}
	return Result{Content: fmt.Sprintf("Committed %s: %s", res.ShortSHA, res.Subject)}
}

// ---------------- git_fetch ----------------

type gitFetchTool struct{}

func (gitFetchTool) Name() string { return "git_fetch" }
func (gitFetchTool) Description() string {
	return "Fetch remote refs on the host via host SSH/credentials (`git fetch --prune`). Requires approval unless in agent approved_tools."
}
func (gitFetchTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"remote": {"type": "string", "description": "Configured remote name (defaults to origin)"}
		}
	}`)
}
func (gitFetchTool) Target() ExecutionTarget { return TargetHost }
func (gitFetchTool) ReadOnly() bool          { return false }
func (gitFetchTool) NeedsApproval() bool     { return true }

func (gitFetchTool) Execute(ctx context.Context, env ExecEnv, rawArgs json.RawMessage) Result {
	var args struct {
		Remote string `json:"remote"`
	}
	if len(rawArgs) > 0 {
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return Result{Content: "invalid arguments: " + err.Error(), IsError: true}
		}
	}
	out, err := git.Fetch(ctx, env.WorkspaceDir, args.Remote)
	if err != nil {
		return Result{Content: err.Error(), IsError: true}
	}
	return Result{Content: out}
}

// ---------------- git_pull ----------------

type gitPullTool struct{}

func (gitPullTool) Name() string { return "git_pull" }
func (gitPullTool) Description() string {
	return "Fast-forward pull from a configured remote on the host (`git pull --ff-only`). Requires approval unless in agent approved_tools."
}
func (gitPullTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"remote": {"type": "string", "description": "Configured remote name (optional)"}
		}
	}`)
}
func (gitPullTool) Target() ExecutionTarget { return TargetHost }
func (gitPullTool) ReadOnly() bool          { return false }
func (gitPullTool) NeedsApproval() bool     { return true }

func (gitPullTool) Execute(ctx context.Context, env ExecEnv, rawArgs json.RawMessage) Result {
	var args struct {
		Remote string `json:"remote"`
	}
	if len(rawArgs) > 0 {
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return Result{Content: "invalid arguments: " + err.Error(), IsError: true}
		}
	}
	out, err := git.PullFF(ctx, env.WorkspaceDir, args.Remote)
	if err != nil {
		return Result{Content: err.Error(), IsError: true}
	}
	return Result{Content: out}
}

// ---------------- git_push ----------------

type gitPushTool struct{}

func (gitPushTool) Name() string { return "git_push" }
func (gitPushTool) Description() string {
	return "Push the current branch to a configured named remote on the host via host SSH/credentials (never force-pushes). Requires approval unless in agent approved_tools."
}
func (gitPushTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"remote": {"type": "string", "description": "Configured remote name (defaults to origin)"},
			"branch": {"type": "string", "description": "Branch to push (defaults to current branch)"}
		}
	}`)
}
func (gitPushTool) Target() ExecutionTarget { return TargetHost }
func (gitPushTool) ReadOnly() bool          { return false }
func (gitPushTool) NeedsApproval() bool     { return true }

func (gitPushTool) Execute(ctx context.Context, env ExecEnv, rawArgs json.RawMessage) Result {
	var args struct {
		Remote string `json:"remote"`
		Branch string `json:"branch"`
	}
	if len(rawArgs) > 0 {
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return Result{Content: "invalid arguments: " + err.Error(), IsError: true}
		}
	}
	out, err := git.Push(ctx, env.WorkspaceDir, args.Remote, args.Branch)
	if err != nil {
		return Result{Content: err.Error(), IsError: true}
	}
	return Result{Content: out}
}

func checkHostBranchWriteAllowed(env ExecEnv, toolName string) *Result {
	if strings.TrimSpace(env.WorkspaceDir) == "" {
		return &Result{Content: toolName + ": workspace directory not configured", IsError: true}
	}
	if env.SandboxMode == sandbox.ModeClone {
		return &Result{
			Content: fmt.Sprintf("%s is only available in Direct Mode workspaces (in Clone Mode, host branch mutations are handled via the review/merge workflow)", toolName),
			IsError: true,
		}
	}
	return nil
}

// ---------------- git_branches ----------------

type gitBranchesTool struct{}

func (gitBranchesTool) Name() string { return "git_branches" }
func (gitBranchesTool) Description() string {
	return "List local Git branches on the host, including current branch marker, short SHA, commit subject, upstream ahead/behind counts, and any linked worktree checkout path."
}
func (gitBranchesTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{}}`)
}
func (gitBranchesTool) Target() ExecutionTarget { return TargetHost }
func (gitBranchesTool) ReadOnly() bool          { return true }
func (gitBranchesTool) NeedsApproval() bool     { return false }

func (gitBranchesTool) Execute(ctx context.Context, env ExecEnv, _ json.RawMessage) Result {
	if strings.TrimSpace(env.WorkspaceDir) == "" {
		return Result{Content: "git_branches: workspace directory not configured", IsError: true}
	}
	branches, err := git.BranchList(ctx, env.WorkspaceDir)
	if err != nil {
		return Result{Content: err.Error(), IsError: true}
	}
	if len(branches) == 0 {
		return Result{Content: "(no local branches)"}
	}
	var b strings.Builder
	for _, br := range branches {
		marker := "  "
		if br.Current {
			marker = "* "
		}
		fmt.Fprintf(&b, "%s%s", marker, br.Name)
		if br.HeadSHA != "" {
			fmt.Fprintf(&b, " (%s)", br.HeadSHA)
		}
		if br.Upstream != "" {
			fmt.Fprintf(&b, " [%s ↑%d ↓%d]", br.Upstream, br.Ahead, br.Behind)
		}
		if br.WorktreePath != "" {
			fmt.Fprintf(&b, " [worktree: %s]", br.WorktreePath)
		}
		if br.Subject != "" {
			fmt.Fprintf(&b, " — %s", br.Subject)
		}
		b.WriteByte('\n')
	}
	return Result{Content: strings.TrimRight(b.String(), "\n")}
}

// ---------------- git_branch_create ----------------

type gitBranchCreateTool struct{}

func (gitBranchCreateTool) Name() string { return "git_branch_create" }
func (gitBranchCreateTool) Description() string {
	return "Create a new local Git branch on the host from HEAD or an explicit base commit/branch ref, optionally switching the active workspace to it immediately. Requires user approval."
}
func (gitBranchCreateTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"name": {"type": "string", "description": "New local branch name (e.g. feat/enemy-ai)"},
			"base_ref": {"type": "string", "description": "Optional starting branch or commit ref (defaults to HEAD)"},
			"switch": {"type": "boolean", "description": "If true, switch the active workspace to the newly created branch immediately"}
		},
		"required": ["name"]
	}`)
}
func (gitBranchCreateTool) Target() ExecutionTarget { return TargetHost }
func (gitBranchCreateTool) ReadOnly() bool          { return false }
func (gitBranchCreateTool) NeedsApproval() bool     { return true }

func (gitBranchCreateTool) Execute(ctx context.Context, env ExecEnv, rawArgs json.RawMessage) Result {
	if errRes := checkHostBranchWriteAllowed(env, "git_branch_create"); errRes != nil {
		return *errRes
	}
	var args struct {
		Name    string `json:"name"`
		BaseRef string `json:"base_ref"`
		Switch  bool   `json:"switch"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return Result{Content: "invalid arguments: " + err.Error(), IsError: true}
	}
	if err := git.BranchCreate(ctx, env.WorkspaceDir, args.Name, args.BaseRef, args.Switch); err != nil {
		return Result{Content: err.Error(), IsError: true}
	}
	info, _ := git.Inspect(ctx, env.WorkspaceDir)
	curBranch := strings.TrimSpace(args.Name)
	sha := ""
	if info != nil && info.IsGitRepo {
		if info.Branch != "" {
			curBranch = info.Branch
		}
		sha = info.HeadSHA
	}
	if args.Switch {
		return Result{Content: fmt.Sprintf("Created and switched to branch %s (HEAD %s).", curBranch, sha)}
	}
	return Result{Content: fmt.Sprintf("Created branch %s (active branch remains %s, HEAD %s).", strings.TrimSpace(args.Name), curBranch, sha)}
}

// ---------------- git_branch_switch ----------------

type gitBranchSwitchTool struct{}

func (gitBranchSwitchTool) Name() string { return "git_branch_switch" }
func (gitBranchSwitchTool) Description() string {
	return "Switch the active workspace in-place to an existing local Git branch while preserving the current sandbox and session. Refuses dirty tracked trees and branches checked out in another worktree. Requires user approval."
}
func (gitBranchSwitchTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"name": {"type": "string", "description": "Existing local branch name to switch to"}
		},
		"required": ["name"]
	}`)
}
func (gitBranchSwitchTool) Target() ExecutionTarget { return TargetHost }
func (gitBranchSwitchTool) ReadOnly() bool          { return false }
func (gitBranchSwitchTool) NeedsApproval() bool     { return true }

func (gitBranchSwitchTool) Execute(ctx context.Context, env ExecEnv, rawArgs json.RawMessage) Result {
	if errRes := checkHostBranchWriteAllowed(env, "git_branch_switch"); errRes != nil {
		return *errRes
	}
	var args struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return Result{Content: "invalid arguments: " + err.Error(), IsError: true}
	}
	if err := git.BranchSwitch(ctx, env.WorkspaceDir, args.Name); err != nil {
		return Result{Content: err.Error(), IsError: true}
	}
	info, _ := git.Inspect(ctx, env.WorkspaceDir)
	if info != nil && info.IsGitRepo {
		return Result{Content: fmt.Sprintf("Switched active workspace to branch %s (HEAD %s).", info.Branch, info.HeadSHA)}
	}
	return Result{Content: fmt.Sprintf("Switched active workspace to branch %s.", strings.TrimSpace(args.Name))}
}

// ---------------- git_branch_delete ----------------

type gitBranchDeleteTool struct{}

func (gitBranchDeleteTool) Name() string { return "git_branch_delete" }
func (gitBranchDeleteTool) Description() string {
	return "Safely delete a fully-merged local Git branch (`git branch -d`, never force-deletes). Refuses deleting the active branch or a branch checked out in another worktree. Requires user approval."
}
func (gitBranchDeleteTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"name": {"type": "string", "description": "Local branch name to safely delete (-d only; unmerged branches are refused)"}
		},
		"required": ["name"]
	}`)
}
func (gitBranchDeleteTool) Target() ExecutionTarget { return TargetHost }
func (gitBranchDeleteTool) ReadOnly() bool          { return false }
func (gitBranchDeleteTool) NeedsApproval() bool     { return true }

func (gitBranchDeleteTool) Execute(ctx context.Context, env ExecEnv, rawArgs json.RawMessage) Result {
	if errRes := checkHostBranchWriteAllowed(env, "git_branch_delete"); errRes != nil {
		return *errRes
	}
	var args struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return Result{Content: "invalid arguments: " + err.Error(), IsError: true}
	}
	// Never expose force (-D) to agent-callable tools; force-delete stays strictly in the TUI.
	if err := git.BranchDelete(ctx, env.WorkspaceDir, args.Name, false); err != nil {
		return Result{Content: err.Error(), IsError: true}
	}
	return Result{Content: fmt.Sprintf("Deleted merged local branch %s.", strings.TrimSpace(args.Name))}
}

// ---------------- git_branch_merge ----------------

type gitBranchMergeTool struct{}

func (gitBranchMergeTool) Name() string { return "git_branch_merge" }
func (gitBranchMergeTool) Description() string {
	return "Merge an existing local Git branch into the currently checked-out branch after a non-destructive conflict preflight (`git merge-tree`). ALWAYS prompts the user per invocation (cannot be session-approved or auto-approved)."
}
func (gitBranchMergeTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"branch": {"type": "string", "description": "Existing local branch name to merge into the currently checked-out branch"}
		},
		"required": ["branch"]
	}`)
}
func (gitBranchMergeTool) Target() ExecutionTarget { return TargetHost }
func (gitBranchMergeTool) ReadOnly() bool          { return false }
func (gitBranchMergeTool) NeedsApproval() bool     { return true }
func (gitBranchMergeTool) AlwaysPrompt() bool      { return true }

func (gitBranchMergeTool) Execute(ctx context.Context, env ExecEnv, rawArgs json.RawMessage) Result {
	if errRes := checkHostBranchWriteAllowed(env, "git_branch_merge"); errRes != nil {
		return *errRes
	}
	var args struct {
		Branch string `json:"branch"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return Result{Content: "invalid arguments: " + err.Error(), IsError: true}
	}
	out, err := git.BranchMerge(ctx, env.WorkspaceDir, args.Branch)
	if err != nil {
		return Result{Content: err.Error(), IsError: true}
	}
	info, _ := git.Inspect(ctx, env.WorkspaceDir)
	summary := strings.TrimSpace(out)
	if info != nil && info.IsGitRepo {
		if summary != "" {
			return Result{Content: fmt.Sprintf("Merged %s into %s (HEAD %s):\n%s", strings.TrimSpace(args.Branch), info.Branch, info.HeadSHA, summary)}
		}
		return Result{Content: fmt.Sprintf("Merged %s into %s (HEAD %s).", strings.TrimSpace(args.Branch), info.Branch, info.HeadSHA)}
	}
	if summary == "" {
		summary = fmt.Sprintf("Merged branch %s.", strings.TrimSpace(args.Branch))
	}
	return Result{Content: summary}
}
