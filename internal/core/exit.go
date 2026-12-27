package core

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/LukeKvamme/ovalcode/internal/git"
	"github.com/LukeKvamme/ovalcode/internal/sandbox"
)

// ErrExitConfirmationRequired indicates that repo sandboxes may be shared with
// another ovalcode process but no human frontend approved stopping them.
var ErrExitConfirmationRequired = errors.New("repo sandbox cleanup requires confirmation")

// ExitTarget describes one sandbox considered during shutdown. Delete is only
// set for the current ephemeral workspace; discovered additional workloads are
// stopped rather than deleted because the daemon inventory has no lifecycle
// metadata for them.
type ExitTarget struct {
	ID        string
	Name      string
	Workspace string
	Status    string
	Current   bool
	Delete    bool
}

// ExitPlan is a read-only snapshot used by a frontend before exiting.
type ExitPlan struct {
	RepoRoot             string
	Targets              []ExitTarget
	RequiresConfirmation bool
	OtherProcess         bool
	ProcessWarning       string
}

// ApproveExit records the exact targets approved by a human frontend. Shutdown
// revalidates the inventory and will not stop newly discovered, unapproved
// targets.
func (e *Engine) ApproveExit(plan ExitPlan) {
	plan.Targets = append([]ExitTarget(nil), plan.Targets...)
	e.mu.Lock()
	e.approvedExit = &plan
	e.mu.Unlock()
}

// PlanExit discovers running ovalcode sandboxes associated with the current
// repository without changing their state. Confirmation is required when another
// ovalcode process may share the repo or process ownership cannot be verified.
func (e *Engine) PlanExit(ctx context.Context) (ExitPlan, error) {
	e.mu.Lock()
	if !e.started {
		e.mu.Unlock()
		return ExitPlan{}, ErrNotStarted
	}
	workspace := e.cfg.WorkspaceDir
	globalDir := e.cfg.GlobalDir
	inst := e.sbx
	ephemeral := e.ephemeral
	e.mu.Unlock()

	plan := ExitPlan{}
	if inst != nil {
		plan.Targets = append(plan.Targets, ExitTarget{
			ID:        inst.ID(),
			Name:      inst.DisplayName(),
			Workspace: inst.WorkDir(),
			Status:    inst.Status(),
			Current:   true,
			Delete:    ephemeral,
		})
	}

	info, err := git.Inspect(ctx, workspace)
	if err != nil {
		return plan, err
	}
	if info == nil || !info.IsGitRepo {
		return plan, nil
	}
	scope, err := makeRepoScope(ctx, globalDir, workspace, info)
	if err != nil {
		return plan, err
	}
	plan.RepoRoot = scope.mainRoot

	descriptors, err := e.sbxProv.List(ctx)
	if err != nil {
		return plan, err
	}
	for _, descriptor := range descriptors {
		if !strings.HasPrefix(descriptor.DisplayName, "ovalcode-") || !activeSandboxStatus(descriptor.Status) || !scope.matchesDescriptor(ctx, descriptor) {
			continue
		}
		if inst != nil && sameSandboxIdentity(descriptor.ID, descriptor.DisplayName, inst.ID(), inst.DisplayName()) {
			continue
		}
		workspaceDir := strings.Join(descriptor.WorkspaceDirs, ", ")
		plan.Targets = append(plan.Targets, ExitTarget{
			ID:        descriptor.ID,
			Name:      descriptor.DisplayName,
			Workspace: workspaceDir,
			Status:    descriptor.Status,
		})
	}
	otherProcess, processErr := e.checkOtherProcess(ctx, scope)
	if processErr != nil {
		// If process ownership cannot be checked, fail safe and ask rather
		// than potentially interrupting another ovalcode session.
		plan.OtherProcess = true
		plan.ProcessWarning = processErr.Error()
		plan.RequiresConfirmation = true
	} else if otherProcess {
		plan.OtherProcess = true
		plan.RequiresConfirmation = true
	}
	return plan, nil
}

func sameSandboxIdentity(idA, nameA, idB, nameB string) bool {
	if idA != "" && idB != "" && idA == idB {
		return true
	}
	return nameA != "" && nameB != "" && nameA == nameB
}

func activeSandboxStatus(status string) bool {
	fields := strings.Fields(strings.ToLower(strings.TrimSpace(status)))
	if len(fields) == 0 {
		return true
	}
	switch fields[0] {
	case "stopped", "failed", "deleting", "deleted", "exited":
		return false
	default:
		// Unknown/transitioning states are treated as active conservatively;
		// cleanup will report a stop error rather than silently ignoring them.
		return true
	}
}

type repoScope struct {
	mainRoot      string
	worktreeRoots []string
	managedRoot   string
}

func makeRepoScope(ctx context.Context, globalDir, workspace string, info *git.RepoInfo) (repoScope, error) {
	worktrees, err := git.WorktreeList(ctx, globalDir, workspace)
	if err != nil {
		return repoScope{}, err
	}
	mainRoot := info.Root
	if len(worktrees) > 0 && worktrees[0].Path != "" {
		// git worktree list reports the main checkout first, including when
		// called from a linked worktree.
		mainRoot = worktrees[0].Path
	}
	scope := repoScope{mainRoot: canonicalExitPath(mainRoot)}
	seen := map[string]bool{}
	for _, root := range []string{mainRoot, info.Root} {
		if root = canonicalExitPath(root); root != "" && !seen[root] {
			seen[root] = true
			scope.worktreeRoots = append(scope.worktreeRoots, root)
		}
	}
	for _, worktree := range worktrees {
		if root := canonicalExitPath(worktree.Path); root != "" && !seen[root] {
			seen[root] = true
			scope.worktreeRoots = append(scope.worktreeRoots, root)
		}
	}
	if globalDir != "" && mainRoot != "" {
		// WorktreePath is <global>/worktrees/<repo-key>/<branch>; retaining
		// the repo-key directory also covers removed/stale managed worktrees.
		scope.managedRoot = canonicalExitPath(filepath.Dir(git.WorktreePath(globalDir, mainRoot, "cleanup")))
	}
	return scope, nil
}

func (s repoScope) matchesDescriptor(ctx context.Context, descriptor sandbox.SandboxDescriptor) bool {
	for _, workspace := range descriptor.WorkspaceDirs {
		if !s.matchesPath(workspace) {
			continue
		}
		// A nested independent Git repository is not part of this repo just
		// because its directory is below the main checkout. Missing/stale
		// managed worktrees have no Git metadata and remain covered by the
		// canonical managed-path check above.
		if info, err := git.Inspect(ctx, workspace); err == nil && info != nil && info.IsGitRepo {
			root := canonicalExitPath(info.Root)
			if !s.ownsGitRoot(root) {
				continue
			}
		}
		return true
	}
	return false
}

func (s repoScope) ownsGitRoot(root string) bool {
	if root == "" {
		return false
	}
	if root == s.mainRoot {
		return true
	}
	for _, worktreeRoot := range s.worktreeRoots {
		if root == worktreeRoot {
			return true
		}
	}
	return false
}

func (s repoScope) matchesPath(workspace string) bool {
	candidate := canonicalExitPath(workspace)
	if candidate == "" {
		return false
	}
	if pathWithin(s.mainRoot, candidate) || pathWithin(s.managedRoot, candidate) {
		return true
	}
	for _, root := range s.worktreeRoots {
		if pathWithin(root, candidate) {
			return true
		}
	}
	return false
}

func canonicalExitPath(path string) string {
	if strings.TrimSpace(path) == "" {
		return ""
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return ""
	}
	if evaluated, err := filepath.EvalSymlinks(abs); err == nil {
		abs = evaluated
	}
	return filepath.Clean(abs)
}

func pathWithin(base, candidate string) bool {
	if base == "" || candidate == "" {
		return false
	}
	// Never treat a filesystem root as permission to stop every sandbox.
	if filepath.Dir(base) == base {
		return candidate == base
	}
	rel, err := filepath.Rel(base, candidate)
	if err != nil || filepath.IsAbs(rel) {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func exitTargetApproved(target ExitTarget, approved []ExitTarget) bool {
	for _, candidate := range approved {
		if target.ID != "" && candidate.ID != "" && target.ID == candidate.ID {
			return true
		}
		if target.Name != "" && candidate.Name != "" && target.Name == candidate.Name {
			return true
		}
	}
	return false
}

// shutdown performs the actual cleanup after the frontend has had an
// opportunity to approve repo targets. If no approval exists and sharing is
// possible, only the known current sandbox is cleaned as a conservative fallback.
func (e *Engine) shutdown(ctx context.Context) error {
	e.mu.Lock()
	if e.shuttingDown {
		e.mu.Unlock()
		return nil
	}
	e.shuttingDown = true
	cancel := e.cancelTurn
	done := e.turnDone
	inst := e.sbx
	store := e.store
	ephemeral := e.ephemeral
	started := e.started
	var approved *ExitPlan
	if e.approvedExit != nil {
		cp := *e.approvedExit
		cp.Targets = append([]ExitTarget(nil), e.approvedExit.Targets...)
		approved = &cp
	}
	e.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
		}
	}

	var errs []error
	skipCurrent := false
	var plan ExitPlan
	var planErr error
	if started {
		plan, planErr = e.PlanExit(ctx)
	}
	if !started {
		// Event-pump and teardown tests may construct an Engine without Start;
		// there is no repo session to discover in that case.
	} else if planErr != nil {
		// Inventory failure must not turn into a best-guess repo-wide stop.
		// Clean the known active instance and report that repo cleanup was
		// incomplete so the caller can investigate the remaining SBXs.
		errs = append(errs, fmt.Errorf("plan repo sandbox cleanup: %w", planErr))
	} else {
		targets := plan.Targets
		switch {
		case approved == nil && plan.RequiresConfirmation:
			errs = append(errs, ErrExitConfirmationRequired)
			targets = currentExitTargets(targets)
		case approved != nil:
			if plan.OtherProcess && !approved.OtherProcess {
				// Sharing changed after consent. Do not clean even the current
				// instance until a frontend approves the new plan.
				errs = append(errs, fmt.Errorf("%w: shared process appeared after exit approval", ErrExitConfirmationRequired))
				targets = nil
				skipCurrent = true
				break
			}
			filtered := make([]ExitTarget, 0, len(targets))
			for _, target := range targets {
				if target.Current || exitTargetApproved(target, approved.Targets) {
					filtered = append(filtered, target)
					continue
				}
				errs = append(errs, fmt.Errorf("skipped unapproved repo sandbox %s during exit", target.Name))
			}
			targets = filtered
		}

		for _, target := range targets {
			if target.Current || target.ID == "" {
				continue
			}
			if err := e.sbxProv.StopByID(ctx, target.ID); err != nil {
				errs = append(errs, fmt.Errorf("stop repo sandbox %s: %w", target.Name, err))
			}
		}
	}

	// The known active instance is always cleaned up, including when inventory
	// failed or additional targets were not approved.
	if inst != nil && !skipCurrent {
		if ephemeral {
			if err := inst.Delete(ctx); err != nil {
				errs = append(errs, fmt.Errorf("delete ephemeral sandbox: %w", err))
			}
		} else if err := inst.Stop(ctx); err != nil {
			errs = append(errs, fmt.Errorf("stop persistent sandbox: %w", err))
		}
	}
	if store != nil {
		if err := store.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func currentExitTargets(targets []ExitTarget) []ExitTarget {
	result := make([]ExitTarget, 0, 1)
	for _, target := range targets {
		if target.Current {
			result = append(result, target)
		}
	}
	return result
}
