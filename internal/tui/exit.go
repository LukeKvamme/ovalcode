package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/LukeKvamme/ovalcode/internal/core"
)

type exitPlanMsg struct {
	seq  uint64
	plan core.ExitPlan
	err  error
}

// requestExit performs read-only discovery before allowing the process to
// exit. The actual cleanup remains in Engine.Shutdown, which is also the
// fallback for signals and other non-TUI exits.
func (a *App) requestExit() tea.Cmd {
	if a.exitPlanning || a.pendingExit != nil {
		return nil
	}
	a.exitSeq++
	seq := a.exitSeq
	a.exitPlanning = true
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		plan, err := a.eng.PlanExit(ctx)
		return exitPlanMsg{seq: seq, plan: plan, err: err}
	}
}

func (a *App) updateExitPlan(msg exitPlanMsg) (tea.Model, tea.Cmd) {
	if msg.seq != a.exitSeq {
		return a, nil
	}
	a.exitPlanning = false
	if msg.err != nil {
		// Do not guess at repo ownership when inventory is unavailable. Offer
		// an explicit current-only exit; a later successful inventory refresh
		// still cannot stop targets that were not in this approved plan.
		plan := msg.plan
		plan.OtherProcess = true
		plan.RequiresConfirmation = true
		plan.ProcessWarning = msg.err.Error()
		a.pendingExit = &plan
		a.composer.Blur()
		a.layout()
		a.refreshViewport()
		return a, nil
	}
	if msg.plan.RequiresConfirmation {
		plan := msg.plan
		a.pendingExit = &plan
		a.composer.Blur()
		a.layout()
		a.refreshViewport()
		return a, nil
	}
	a.eng.ApproveExit(msg.plan)
	return a, tea.Quit
}

func (a *App) updateExitPromptKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	plan := a.pendingExit
	if plan == nil {
		return a, nil
	}
	switch msg.String() {
	case "y", "Y", "enter":
		a.eng.ApproveExit(*plan)
		a.pendingExit = nil
		a.layout()
		a.refreshViewport()
		return a, tea.Quit
	case "n", "N", "esc", "ctrl+c":
		a.pendingExit = nil
		a.entries = append(a.entries, viewEntry{kind: entryInfo, text: "Repo-wide SBX cleanup cancelled; ovalcode is still running."})
		a.layout()
		a.refreshViewport()
		a.restoreFocusAfterApproval()
	}
	return a, nil
}

func (a *App) exitPromptHeight() int {
	if a.pendingExit == nil {
		return 0
	}
	additional := exitPromptTargets(a.pendingExit)
	shown := min(len(additional), 5)
	height := 5 + shown // border(2) + title/explanation/actions(3) + targets
	if len(additional) > shown {
		height++
	}
	return height
}

func (a *App) renderExitPrompt() string {
	plan := a.pendingExit
	if plan == nil {
		return ""
	}
	innerW := max(24, a.width-4)
	additional := exitPromptTargets(plan)
	title := "⚠ Stop additional repo SBXs and exit?"
	explanation := "Additional running SBXs may be in use by another ovalcode process."
	if plan.OtherProcess {
		title = "⚠ Stop shared repo SBXs and exit?"
		explanation = "Another ovalcode process may be using this repo; confirm before stopping its SBXs."
		if plan.ProcessWarning != "" {
			explanation += " Process check: " + plan.ProcessWarning
		}
	}
	lines := []string{
		a.theme.warnBanner.Render(title),
		a.theme.helpDesc.Render(truncatePlain(explanation, innerW)),
	}
	shown := min(len(additional), 5)
	for _, target := range additional[:shown] {
		action := "stop"
		if target.Delete {
			action = "delete"
		}
		text := fmt.Sprintf("• %s — %s [%s]", target.Name, target.Workspace, action)
		lines = append(lines, a.theme.helpKey.Render(truncatePlain(text, innerW)))
	}
	if len(additional) > shown {
		lines = append(lines, a.theme.metaMuted.Render(fmt.Sprintf("… (+%d more)", len(additional)-shown)))
	}
	lines = append(lines, a.theme.statusRunning.Render(truncatePlain("[y / Enter] Stop listed SBXs & exit  •  [n / Esc] Cancel", innerW)))
	return a.theme.approvalBox.Width(a.width).Render(strings.Join(lines, "\n"))
}

func additionalExitTargets(targets []core.ExitTarget) []core.ExitTarget {
	result := make([]core.ExitTarget, 0, len(targets))
	for _, target := range targets {
		if !target.Current {
			result = append(result, target)
		}
	}
	return result
}

func exitPromptTargets(plan *core.ExitPlan) []core.ExitTarget {
	if plan.OtherProcess {
		// A second process can share the current SBX itself, so show the
		// current target as well as any additional repo targets.
		return plan.Targets
	}
	return additionalExitTargets(plan.Targets)
}
