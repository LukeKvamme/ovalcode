package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/LukeKvamme/ovalcode/internal/core"
)

func (a *App) approvalBannerHeight() int {
	if a.pendingApproval == nil {
		return 0
	}
	lines := 4 // border(2) + title(1) + summary(1) + action bar(1) -> wait: 2+1+1+1 = 5
	lines = 5
	if a.pendingApproval.Warning != "" {
		lines++
	}
	if diff := strings.TrimSpace(a.pendingApproval.Diff); diff != "" {
		dl := len(strings.Split(diff, "\n"))
		lines += min(dl, 6)
	}
	return lines
}

func (a *App) updateApprovalKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	req := a.pendingApproval
	if req == nil {
		return a, nil
	}
	switch msg.String() {
	case "y", "Y", "enter":
		a.eng.RespondApproval(req.ID, core.ApprovalApprove)
		a.pendingApproval = nil
		a.restoreFocusAfterApproval()
		a.layout()
		a.refreshViewport()
		return a, nil

	case "a", "A":
		if req.PerCallOnly {
			return a, nil
		}
		a.eng.RespondApproval(req.ID, core.ApprovalAllowSession)
		a.entries = append(a.entries, viewEntry{
			kind: entryInfo,
			text: fmt.Sprintf("Approved %s for this session.", req.ToolName),
		})
		a.pendingApproval = nil
		a.restoreFocusAfterApproval()
		a.layout()
		a.refreshViewport()
		return a, nil

	case "n", "N", "esc", "ctrl+c":
		a.eng.RespondApproval(req.ID, core.ApprovalReject)
		a.pendingApproval = nil
		a.restoreFocusAfterApproval()
		a.layout()
		a.refreshViewport()
		return a, nil
	}
	return a, nil
}

func (a *App) restoreFocusAfterApproval() {
	if !a.modelPickerOpen && !a.settingsOpen && !a.sessionPickerOpen && !a.gitOpen && a.focusedTile == "" {
		a.composer.Focus()
	}
}

func (a *App) renderApprovalBanner() string {
	req := a.pendingApproval
	if req == nil {
		return ""
	}
	innerW := max(24, a.width-4)
	title := a.theme.warnBanner.Render("⚠ Approval Required") +
		"  " + a.theme.effortPill.Render(string(req.Target)) +
		"  " + a.theme.helpKey.Render(req.ToolName)

	lines := []string{
		title,
		a.theme.helpDesc.Width(innerW).Render(truncatePlain(req.Summary, innerW)),
	}
	if req.Warning != "" {
		lines = append(lines, a.theme.errBanner.Width(innerW).Render("⚠ "+req.Warning))
	}
	if diff := strings.TrimSpace(req.Diff); diff != "" {
		rawLines := strings.Split(diff, "\n")
		maxLines := 6
		for i, l := range rawLines {
			if i >= maxLines {
				lines = append(lines, a.theme.metaMuted.Render(fmt.Sprintf("… (+%d more lines)", len(rawLines)-maxLines)))
				break
			}
			lines = append(lines, a.theme.metaMuted.Render(truncatePlain(l, innerW)))
		}
	}
	var actions string
	if req.PerCallOnly {
		actions = a.theme.statusRunning.Render("[y] Allow once") +
			a.theme.metaMuted.Render("  •  ") +
			a.theme.errBanner.Render("[n / Esc] Deny") +
			a.theme.metaMuted.Render("  (per-call approval required)")
	} else {
		actions = a.theme.statusRunning.Render("[y] Allow once") +
			a.theme.metaMuted.Render("  •  ") +
			a.theme.helpKey.Render("[a] Allow for session") +
			a.theme.metaMuted.Render("  •  ") +
			a.theme.errBanner.Render("[n / Esc] Deny")
	}
	lines = append(lines, actions)

	return a.theme.approvalBox.Width(a.width).Render(strings.Join(lines, "\n"))
}
