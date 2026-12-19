package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"ovalcode/internal/git"
)

// RegisterBuiltinGitTools registers ovalcode's 7 constrained host-mediated Git tools.
// Read-only tools (git_status, git_diff) run without prompting; write/remote tools
// (git_stage, git_commit, git_fetch, git_pull, git_push) require user approval unless
// explicitly listed in the active global agent's approved_tools.
func RegisterBuiltinGitTools(reg *Registry) error {
	gitTools := []Tool{
		gitStatusTool{},
		gitDiffTool{},
		gitStageTool{},
		gitCommitTool{},
		gitFetchTool{},
		gitPullTool{},
		gitPushTool{},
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
