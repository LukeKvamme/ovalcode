package tui

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/LukeKvamme/ovalcode/internal/core"
)

func exitTestPlan(additional bool) core.ExitPlan {
	plan := core.ExitPlan{Targets: []core.ExitTarget{{ID: "current", Name: "ovalcode-main", Workspace: "/repo", Status: "running", Current: true}}}
	if additional {
		plan.Targets = append(plan.Targets, core.ExitTarget{ID: "other", Name: "ovalcode-feature", Workspace: "/repo-worktree", Status: "running"})
		plan.RequiresConfirmation = true
		plan.OtherProcess = true
	}
	return plan
}

func TestExitImmediateWhenOnlyCurrentSandbox(t *testing.T) {
	app, eng := newSandboxRecoveryTestApp(t)
	eng.exitPlan = exitTestPlan(false)
	cmd := app.handleSlashCommand("/exit")
	if cmd == nil {
		t.Fatal("expected /exit to request an exit plan")
	}
	model, quitCmd := app.Update(cmd())
	app = model.(*App)
	if quitCmd == nil {
		t.Fatal("expected immediate exit command")
	}
	if _, ok := quitCmd().(tea.QuitMsg); !ok {
		t.Fatalf("expected tea.QuitMsg, got %T", quitCmd())
	}
	if eng.approvedExit == nil {
		t.Fatal("expected current-only plan to be approved automatically")
	}
}

func TestExitPromptForAdditionalRepoSandbox(t *testing.T) {
	app, eng := newSandboxRecoveryTestApp(t)
	eng.exitPlan = exitTestPlan(true)
	model, cmd := app.Update(app.requestExit()())
	app = model.(*App)
	if cmd != nil || app.pendingExit == nil {
		t.Fatal("expected additional repo SBX to open confirmation prompt")
	}
	if eng.approvedExit != nil {
		t.Fatal("plan approved before user confirmation")
	}
	view := app.View().Content
	for _, want := range []string{"ovalcode-feature", "another ovalcode process", "[y / Enter]", "[n / Esc]"} {
		if !strings.Contains(strings.ToLower(view), strings.ToLower(want)) {
			t.Errorf("exit prompt missing %q:\n%s", want, view)
		}
	}
	if got, want := lipgloss.Height(app.renderExitPrompt()), app.exitPromptHeight(); got != want {
		t.Fatalf("rendered prompt height=%d, layout height=%d", got, want)
	}

	model, cmd = app.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	app = model.(*App)
	if cmd != nil || app.pendingExit != nil || eng.approvedExit != nil {
		t.Fatal("Escape should cancel exit without approving cleanup")
	}

	model, cmd = app.Update(app.requestExit()())
	app = model.(*App)
	model, quitCmd := app.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	app = model.(*App)
	if quitCmd == nil || eng.approvedExit == nil {
		t.Fatal("confirmation should approve the plan and exit")
	}
	if _, ok := quitCmd().(tea.QuitMsg); !ok {
		t.Fatalf("expected tea.QuitMsg after confirmation, got %T", quitCmd())
	}
}

func TestExitPromptIncludesCurrentWhenProcessIsShared(t *testing.T) {
	app, eng := newSandboxRecoveryTestApp(t)
	eng.exitPlan = exitTestPlan(false)
	eng.exitPlan.OtherProcess = true
	eng.exitPlan.RequiresConfirmation = true
	model, cmd := app.Update(app.requestExit()())
	app = model.(*App)
	if cmd != nil || app.pendingExit == nil {
		t.Fatal("shared current SBX should open confirmation prompt")
	}
	view := app.View().Content
	if !strings.Contains(view, "ovalcode-main") || !strings.Contains(view, "shared repo") {
		t.Fatalf("shared prompt does not show current target:\n%s", view)
	}
}

func TestExitInventoryErrorRequiresExplicitApproval(t *testing.T) {
	app, eng := newSandboxRecoveryTestApp(t)
	eng.exitPlan = exitTestPlan(false)
	eng.exitPlanErr = errors.New("inventory unavailable")
	model, cmd := app.Update(app.requestExit()())
	app = model.(*App)
	if cmd != nil || app.pendingExit == nil || eng.approvedExit != nil {
		t.Fatal("inventory failure should prompt instead of exiting without approval")
	}
	if app.pendingExit.ProcessWarning != "inventory unavailable" || !strings.Contains(app.View().Content, "Process check") {
		t.Fatalf("inventory error missing from prompt:\n%s", app.View().Content)
	}
}

func TestExitPlanningCancellationIgnoresStaleResults(t *testing.T) {
	app, eng := newSandboxRecoveryTestApp(t)
	app.exitPlanning = true
	app.exitSeq = 1
	model, cmd := app.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	app = model.(*App)
	if cmd != nil || app.exitPlanning || app.exitSeq != 2 {
		t.Fatal("Escape did not cancel exit planning")
	}
	model, cmd = app.Update(exitPlanMsg{seq: 1, plan: exitTestPlan(false)})
	app = model.(*App)
	if cmd != nil || app.pendingExit != nil || eng.approvedExit != nil {
		t.Fatal("stale exit plan was not ignored")
	}
}

func TestDoubleCtrlCUsesRepoExitPlan(t *testing.T) {
	app, eng := newSandboxRecoveryTestApp(t)
	eng.exitPlan = exitTestPlan(false)
	app.composer.Reset()
	app.turnActive = false
	app.lastCtrlC = time.Time{}
	ctrlC := tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}
	model, cmd := app.Update(ctrlC)
	app = model.(*App)
	if cmd != nil {
		t.Fatal("first Ctrl+C should only arm exit")
	}
	model, cmd = app.Update(ctrlC)
	app = model.(*App)
	if cmd == nil {
		t.Fatal("second Ctrl+C should request repo exit plan")
	}
	model, quitCmd := app.Update(cmd())
	app = model.(*App)
	if quitCmd == nil || eng.approvedExit == nil {
		t.Fatal("double Ctrl+C did not approve and exit")
	}
	if _, ok := quitCmd().(tea.QuitMsg); !ok {
		t.Fatalf("expected tea.QuitMsg, got %T", quitCmd())
	}
}
