package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/LukeKvamme/ovalcode/internal/core"
)

type approvalDiffStats struct {
	files   int
	added   int
	deleted int
}

func summarizeUnifiedDiff(raw string) approvalDiffStats {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return approvalDiffStats{}
	}
	var stats approvalDiffStats
	seenFiles := make(map[string]bool)
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			fields := strings.Fields(line)
			if len(fields) >= 4 {
				seenFiles[fields[3]] = true
			}
		case strings.HasPrefix(line, "+++ "):
			path := strings.TrimPrefix(line, "+++ ")
			if path != "/dev/null" {
				seenFiles[path] = true
			}
		case strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++"):
			stats.added++
		case strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "---"):
			stats.deleted++
		}
	}
	stats.files = len(seenFiles)
	return stats
}

func formatApprovalDiffStats(stats approvalDiffStats) string {
	var parts []string
	if stats.files == 1 {
		parts = append(parts, "1 file")
	} else if stats.files > 1 {
		parts = append(parts, fmt.Sprintf("%d files", stats.files))
	}
	if stats.added > 0 || stats.deleted > 0 {
		parts = append(parts, fmt.Sprintf("+%d -%d", stats.added, stats.deleted))
	}
	return strings.Join(parts, "  ")
}

func (a *App) approvalMaxDiffLines() int {
	return min(12, max(6, a.height/3))
}

func (a *App) approvalBannerHeight() int {
	if a.pendingApproval == nil || a.approvalReviewOpen {
		return 0
	}
	lines := 5 // border(2) + title(1) + summary(1) + action bar(1)
	if a.pendingApproval.Warning != "" {
		lines++
	}
	if diff := strings.TrimSpace(a.pendingApproval.Diff); diff != "" {
		rawLines := len(strings.Split(diff, "\n"))
		maxLines := a.approvalMaxDiffLines()
		if rawLines > maxLines {
			lines += maxLines + 1 // +1 for "… (+N more lines — press v to review full diff)"
		} else {
			lines += rawLines
		}
	}
	return lines
}

func (a *App) approvalReviewHeaderLines(innerW int) []string {
	req := a.pendingApproval
	if req == nil {
		return nil
	}
	title := a.theme.warnBanner.Render("⚠ Approval Review") +
		"  " + a.theme.effortPill.Render(string(req.Target)) +
		"  " + a.theme.helpKey.Render(req.ToolName)
	if stats := formatApprovalDiffStats(summarizeUnifiedDiff(req.Diff)); stats != "" {
		title += "  " + a.theme.metaMuted.Render(stats)
	}
	if a.approvalVP.TotalLineCount() > a.approvalVP.VisibleLineCount() {
		pct := int(a.approvalVP.ScrollPercent() * 100)
		title += "  " + a.theme.metaMuted.Render(fmt.Sprintf("(%d%%)", pct))
	}

	lines := []string{
		title,
		a.theme.helpDesc.Width(innerW).Render(truncateDisplayWidth(req.Summary, innerW)),
	}
	if req.Warning != "" {
		lines = append(lines, a.theme.errBanner.Width(innerW).Render("⚠ "+req.Warning))
	}
	return lines
}

func (a *App) layoutApprovalReview() {
	if a.pendingApproval == nil || !a.approvalReviewOpen {
		return
	}
	reviewW := max(28, a.width)
	reviewH := max(6, a.height-2)
	innerW := max(20, reviewW-4)
	hdrLines := a.approvalReviewHeaderLines(innerW)
	// border(2) + header lines + blank(1) + blank(1) + action bar(1)
	vpH := max(1, reviewH-5-len(hdrLines))
	a.approvalVP.SetWidth(innerW)
	a.approvalVP.SetHeight(vpH)

	if a.approvalDiffW != innerW {
		yOff := a.approvalVP.YOffset()
		a.approvalDiffW = innerW
		diff := strings.TrimSpace(a.pendingApproval.Diff)
		if diff == "" {
			body := a.pendingApproval.Summary
			if body == "" {
				body = "(no diff attached)"
			}
			a.approvalVP.SetContent(a.theme.helpDesc.Width(innerW).Render(body))
		} else {
			a.approvalVP.SetContent(colorizeUnifiedDiff(diff, innerW, a.theme))
		}
		a.approvalVP.SetYOffset(yOff)
	}
}

func (a *App) openApprovalReview() {
	if a.pendingApproval == nil {
		return
	}
	a.approvalReviewOpen = true
	a.approvalDiffW = 0
	a.approvalVP.GotoTop()
	a.layoutApprovalReview()
}

func (a *App) clearApprovalState() {
	a.pendingApproval = nil
	a.approvalReviewOpen = false
	a.approvalDiffW = 0
	a.approvalVP.SetContent("")
	a.restoreFocusAfterApproval()
	a.relayout()
	a.refreshViewport()
}

func (a *App) updateApprovalKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	req := a.pendingApproval
	if req == nil {
		return a, nil
	}
	key := msg.String()

	if a.approvalReviewOpen {
		switch key {
		case "up", "k":
			a.approvalVP.ScrollUp(1)
			return a, nil
		case "down", "j":
			a.approvalVP.ScrollDown(1)
			return a, nil
		case "pgup", "ctrl+u":
			a.approvalVP.PageUp()
			return a, nil
		case "pgdown", "ctrl+d":
			a.approvalVP.PageDown()
			return a, nil
		case "home", "g":
			a.approvalVP.GotoTop()
			return a, nil
		case "end", "G":
			a.approvalVP.GotoBottom()
			return a, nil
		case "esc", "v", "V", "d", "D":
			a.approvalReviewOpen = false
			a.approvalDiffW = 0
			a.relayout()
			return a, nil
		case "y", "Y", "enter":
			a.eng.RespondApproval(req.ID, core.ApprovalApprove)
			a.clearApprovalState()
			return a, nil
		case "a", "A":
			if req.PerCallOnly {
				return a, nil
			}
			a.eng.RespondApproval(req.ID, core.ApprovalAllowSession)
			a.appendLocalEntry(viewEntry{
				kind: entryInfo,
				text: fmt.Sprintf("Approved %s for this session.", req.ToolName),
			})
			a.clearApprovalState()
			return a, nil
		case "n", "N", "ctrl+c":
			a.eng.RespondApproval(req.ID, core.ApprovalReject)
			a.clearApprovalState()
			return a, nil
		}
		return a, nil
	}

	switch key {
	case "v", "V", "d", "D":
		a.openApprovalReview()
		return a, nil

	case "y", "Y", "enter":
		a.eng.RespondApproval(req.ID, core.ApprovalApprove)
		a.clearApprovalState()
		return a, nil

	case "a", "A":
		if req.PerCallOnly {
			return a, nil
		}
		a.eng.RespondApproval(req.ID, core.ApprovalAllowSession)
		a.appendLocalEntry(viewEntry{
			kind: entryInfo,
			text: fmt.Sprintf("Approved %s for this session.", req.ToolName),
		})
		a.clearApprovalState()
		return a, nil

	case "n", "N", "esc", "ctrl+c":
		a.eng.RespondApproval(req.ID, core.ApprovalReject)
		a.clearApprovalState()
		return a, nil
	}
	return a, nil
}

func (a *App) restoreFocusAfterApproval() {
	if !a.modelPickerOpen && !a.settingsOpen && !a.sessionPickerOpen && !a.gitOpen && a.focusedTile == "" {
		a.composer.Focus()
	}
}

func (a *App) renderApprovalActions(inReview bool, perCallOnly bool) string {
	reviewHint := "[v] Full diff"
	if inReview {
		reviewHint = "↑/↓ scroll • [v/Esc] Back"
	}
	if perCallOnly {
		return a.theme.statusRunning.Render("[y] Allow once") +
			a.theme.metaMuted.Render(" • ") +
			a.theme.errBanner.Render("[n] Deny") +
			a.theme.metaMuted.Render(" • "+reviewHint+" (per-call approval required)")
	}
	return a.theme.statusRunning.Render("[y] Allow once") +
		a.theme.metaMuted.Render(" • ") +
		a.theme.helpKey.Render("[a] Allow for session") +
		a.theme.metaMuted.Render(" • ") +
		a.theme.errBanner.Render("[n] Deny") +
		a.theme.metaMuted.Render(" • "+reviewHint)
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
	if stats := formatApprovalDiffStats(summarizeUnifiedDiff(req.Diff)); stats != "" {
		title += "  " + a.theme.metaMuted.Render(stats)
	}

	lines := []string{
		title,
		a.theme.helpDesc.Width(innerW).Render(truncateDisplayWidth(req.Summary, innerW)),
	}
	if req.Warning != "" {
		lines = append(lines, a.theme.errBanner.Width(innerW).Render("⚠ "+req.Warning))
	}
	if diff := strings.TrimSpace(req.Diff); diff != "" {
		rawLines := strings.Split(diff, "\n")
		maxLines := a.approvalMaxDiffLines()
		slice := rawLines
		truncated := 0
		if len(rawLines) > maxLines {
			slice = rawLines[:maxLines]
			truncated = len(rawLines) - maxLines
		}
		lines = append(lines, colorizeUnifiedDiff(strings.Join(slice, "\n"), innerW, a.theme))
		if truncated > 0 {
			lines = append(lines, a.theme.metaMuted.Render(fmt.Sprintf("… (+%d more lines — press [v] to review full diff)", truncated)))
		}
	}
	lines = append(lines, a.renderApprovalActions(false, req.PerCallOnly))

	return a.theme.approvalBox.Width(a.width).Render(strings.Join(lines, "\n"))
}

func (a *App) renderApprovalReview(width, height int) string {
	req := a.pendingApproval
	if req == nil {
		return ""
	}
	innerW := max(20, width-4)
	hdr := strings.Join(a.approvalReviewHeaderLines(innerW), "\n")
	actions := a.theme.metaMuted.MaxHeight(1).Render(truncateDisplayWidth(stripANSI(a.renderApprovalActions(true, req.PerCallOnly)), innerW))
	if lipgloss.Width(a.renderApprovalActions(true, req.PerCallOnly)) <= innerW {
		actions = a.renderApprovalActions(true, req.PerCallOnly)
	}
	content := lipgloss.JoinVertical(
		lipgloss.Left,
		hdr,
		"",
		a.approvalVP.View(),
		"",
		actions,
	)
	return a.theme.approvalBox.Width(width).Height(height).MaxHeight(height).Render(content)
}
