package core

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LukeKvamme/ovalcode/internal/git"
	"github.com/LukeKvamme/ovalcode/internal/sandbox"
)

func initExitTestRepo(t *testing.T, workspace string) {
	t.Helper()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = workspace
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-b", "main")
	run("config", "user.email", "exit-test@ovalcode.local")
	run("config", "user.name", "Exit Test")
	if err := os.WriteFile(filepath.Join(workspace, "README.md"), []byte("exit test\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "README.md")
	run("commit", "-m", "initial")
}

func newExitTestEngine(t *testing.T, prov *sandbox.MockProvider) (*Engine, string) {
	t.Helper()
	eng, workspace, _ := newSandboxRecoveryTestEngine(t, prov)
	initExitTestRepo(t, workspace)
	return eng, workspace
}

func addRunningExitWorktree(t *testing.T, eng *Engine, prov *sandbox.MockProvider, branch string) (git.Worktree, sandbox.Instance) {
	t.Helper()
	worktree, err := git.WorktreeAdd(context.Background(), eng.Config().GlobalDir, eng.Config().WorkspaceDir, branch, "")
	if err != nil {
		t.Fatal(err)
	}
	inst, err := prov.Ensure(context.Background(), sandbox.Spec{WorkspaceDir: worktree.Path, Mode: sandbox.ModeDirect})
	if err != nil {
		t.Fatal(err)
	}
	return *worktree, inst
}

func TestPlanExitIncludesOnlyRunningRepoSandboxes(t *testing.T) {
	prov := sandbox.NewMockProvider()
	eng, workspace := newExitTestEngine(t, prov)
	_, runningRepo := addRunningExitWorktree(t, eng, prov, "feature/running")
	_, stoppedRepo := addRunningExitWorktree(t, eng, prov, "feature/stopped")
	if err := stoppedRepo.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	outside, err := prov.Ensure(context.Background(), sandbox.Spec{WorkspaceDir: t.TempDir(), Mode: sandbox.ModeDirect})
	if err != nil {
		t.Fatal(err)
	}
	unrelated, err := prov.Ensure(context.Background(), sandbox.Spec{WorkspaceDir: workspace, Mode: sandbox.ModeDirect, DisplayName: "sbx-kit-builder"})
	if err != nil {
		t.Fatal(err)
	}

	plan, err := eng.PlanExit(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if plan.RequiresConfirmation {
		t.Fatal("repo SBXs should clean up immediately when no other process is detected")
	}
	if plan.RepoRoot != canonicalExitPath(workspace) {
		t.Fatalf("RepoRoot = %q, want %q", plan.RepoRoot, canonicalExitPath(workspace))
	}
	if len(plan.Targets) != 2 {
		t.Fatalf("targets = %+v, want current and one running repo worktree", plan.Targets)
	}
	byName := map[string]ExitTarget{}
	for _, target := range plan.Targets {
		byName[target.Name] = target
	}
	if _, ok := byName[eng.sbx.DisplayName()]; !ok {
		t.Error("current sandbox missing from exit plan")
	}
	if _, ok := byName[runningRepo.DisplayName()]; !ok {
		t.Error("running repo worktree missing from exit plan")
	}
	for _, excluded := range []sandbox.Instance{stoppedRepo, outside, unrelated} {
		if _, ok := byName[excluded.DisplayName()]; ok {
			t.Errorf("excluded sandbox %s appeared in plan", excluded.DisplayName())
		}
	}
}

func TestPlanExitExcludesNestedIndependentRepo(t *testing.T) {
	prov := sandbox.NewMockProvider()
	eng, workspace := newExitTestEngine(t, prov)
	nested := filepath.Join(workspace, "nested")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	initExitTestRepo(t, nested)
	nestedSBX, err := prov.Ensure(context.Background(), sandbox.Spec{WorkspaceDir: nested, Mode: sandbox.ModeDirect})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := eng.PlanExit(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range plan.Targets {
		if target.Name == nestedSBX.DisplayName() {
			t.Fatalf("nested independent repo SBX was included: %+v", plan.Targets)
		}
	}
}

func TestPlanExitPromptsWhenAnotherProcessMayShareCurrentSBX(t *testing.T) {
	prov := sandbox.NewMockProvider()
	eng, _ := newExitTestEngine(t, prov)
	eng.processCheck = func(context.Context, repoScope) (bool, error) { return true, nil }
	plan, err := eng.PlanExit(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !plan.OtherProcess || !plan.RequiresConfirmation || len(plan.Targets) != 1 || !plan.Targets[0].Current {
		t.Fatalf("shared current SBX should require confirmation: %+v", plan)
	}
}

func TestPlanExitPromptsWhenProcessCheckFails(t *testing.T) {
	prov := sandbox.NewMockProvider()
	eng, _ := newExitTestEngine(t, prov)
	eng.processCheck = func(context.Context, repoScope) (bool, error) { return false, errors.New("proc unavailable") }
	plan, err := eng.PlanExit(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !plan.OtherProcess || !plan.RequiresConfirmation || plan.ProcessWarning == "" {
		t.Fatalf("process check failure should fail safe: %+v", plan)
	}
}

func TestOvalProcessMatching(t *testing.T) {
	scope := repoScope{mainRoot: "/repo", worktreeRoots: []string{"/repo-worktree"}}
	if !isOvalExecutable("/usr/local/bin/oval") || !isOvalExecutable("ov") || !isOvalExecutable("ovalcode.exe") {
		t.Fatal("expected oval executable names to be recognized")
	}
	if isOvalExecutable("python") || isOvalExecutable("not-oval") {
		t.Fatal("unrelated executable recognized as oval")
	}
	if !ovalArgsMatchScope([]string{"oval", "--workspace", "/repo"}, "/", scope) {
		t.Fatal("expected workspace argument to match repo")
	}
	if ovalArgsMatchScope([]string{"oval", "--workspace", "/other"}, "/", scope) {
		t.Fatal("unrelated workspace matched repo")
	}
}

func TestShutdownWithoutApprovalStopsOnlyCurrentRepoSandbox(t *testing.T) {
	prov := sandbox.NewMockProvider()
	eng, _ := newExitTestEngine(t, prov)
	eng.processCheck = func(context.Context, repoScope) (bool, error) { return true, nil }
	_, additional := addRunningExitWorktree(t, eng, prov, "feature/additional")
	current := eng.sbx

	err := eng.Shutdown(context.Background())
	if !errors.Is(err, ErrExitConfirmationRequired) {
		t.Fatalf("Shutdown error = %v, want ErrExitConfirmationRequired", err)
	}
	if current.Status() != "stopped" {
		t.Errorf("current status = %q, want stopped", current.Status())
	}
	if additional.Status() != "running" {
		t.Errorf("unapproved additional status = %q, want running", additional.Status())
	}
}

func TestShutdownWithoutOtherProcessStopsAllRepoSandboxes(t *testing.T) {
	prov := sandbox.NewMockProvider()
	eng, _ := newExitTestEngine(t, prov)
	_, additional := addRunningExitWorktree(t, eng, prov, "feature/immediate")
	current := eng.sbx
	if err := eng.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown() error: %v", err)
	}
	if current.Status() != "stopped" || additional.Status() != "stopped" {
		t.Fatalf("repo targets not stopped: current=%q additional=%q", current.Status(), additional.Status())
	}
}

func TestShutdownApprovedRevalidatesAndSkipsNewTargets(t *testing.T) {
	prov := sandbox.NewMockProvider()
	eng, _ := newExitTestEngine(t, prov)
	_, approvedAdditional := addRunningExitWorktree(t, eng, prov, "feature/approved")
	outside, err := prov.Ensure(context.Background(), sandbox.Spec{WorkspaceDir: t.TempDir(), Mode: sandbox.ModeDirect})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := eng.PlanExit(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	eng.ApproveExit(plan)
	_, newAdditional := addRunningExitWorktree(t, eng, prov, "feature/new-after-approval")
	current := eng.sbx

	err = eng.Shutdown(context.Background())
	if err == nil || !strings.Contains(err.Error(), "skipped unapproved repo sandbox") {
		t.Fatalf("Shutdown error = %v, want unapproved-target warning", err)
	}
	if current.Status() != "stopped" || approvedAdditional.Status() != "stopped" {
		t.Errorf("approved targets not stopped: current=%q additional=%q", current.Status(), approvedAdditional.Status())
	}
	if newAdditional.Status() != "running" {
		t.Errorf("new unapproved target status = %q, want running", newAdditional.Status())
	}
	if outside.Status() != "running" {
		t.Errorf("unrelated outside sandbox status = %q, want running", outside.Status())
	}
}

func TestShutdownRevalidatesSharingAfterApproval(t *testing.T) {
	prov := sandbox.NewMockProvider()
	eng, _ := newExitTestEngine(t, prov)
	calls := 0
	eng.processCheck = func(context.Context, repoScope) (bool, error) {
		calls++
		return calls > 1, nil
	}
	plan, err := eng.PlanExit(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	eng.ApproveExit(plan)
	current := eng.sbx
	err = eng.Shutdown(context.Background())
	if !errors.Is(err, ErrExitConfirmationRequired) {
		t.Fatalf("Shutdown error = %v, want confirmation after sharing changes", err)
	}
	if current.Status() != "running" {
		t.Fatalf("newly shared current SBX was stopped without fresh approval: %q", current.Status())
	}
}

func TestShutdownWithoutAdditionalTargetsNeedsNoApproval(t *testing.T) {
	prov := sandbox.NewMockProvider()
	eng, _ := newExitTestEngine(t, prov)
	outside, err := prov.Ensure(context.Background(), sandbox.Spec{WorkspaceDir: t.TempDir(), Mode: sandbox.ModeDirect})
	if err != nil {
		t.Fatal(err)
	}
	current := eng.sbx
	if err := eng.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown() error: %v", err)
	}
	if current.Status() != "stopped" || outside.Status() != "running" {
		t.Fatalf("current=%q outside=%q", current.Status(), outside.Status())
	}
}

func TestShutdownInventoryFailureCleansOnlyCurrentAndReports(t *testing.T) {
	prov := sandbox.NewMockProvider()
	eng, _ := newExitTestEngine(t, prov)
	_, additional := addRunningExitWorktree(t, eng, prov, "feature/inventory-error")
	prov.ListErr = errors.New("inventory unavailable")
	current := eng.sbx
	err := eng.Shutdown(context.Background())
	if err == nil || !strings.Contains(err.Error(), "plan repo sandbox cleanup") {
		t.Fatalf("Shutdown error = %v, want inventory failure", err)
	}
	if current.Status() != "stopped" || additional.Status() != "running" {
		t.Fatalf("unsafe inventory fallback: current=%q additional=%q", current.Status(), additional.Status())
	}
}

func TestExitPlanPreservesCurrentEphemeralDeleteAndStopsOthers(t *testing.T) {
	prov := sandbox.NewMockProvider()
	eng, _ := newExitTestEngine(t, prov)
	_, additional := addRunningExitWorktree(t, eng, prov, "feature/ephemeral")
	eng.mu.Lock()
	eng.ephemeral = true
	eng.mu.Unlock()
	current := eng.sbx.(*sandbox.MockInstance)
	additionalMock := additional.(*sandbox.MockInstance)
	plan, err := eng.PlanExit(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Targets) != 2 || !plan.Targets[0].Delete || plan.Targets[1].Delete {
		t.Fatalf("unexpected lifecycle targets: %+v", plan.Targets)
	}
	eng.ApproveExit(plan)
	if err := eng.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if current.DeleteCalls != 1 || additionalMock.StopCalls != 1 || additionalMock.DeleteCalls != 0 {
		t.Fatalf("lifecycle calls: current delete=%d additional stop=%d delete=%d", current.DeleteCalls, additionalMock.StopCalls, additionalMock.DeleteCalls)
	}
}
