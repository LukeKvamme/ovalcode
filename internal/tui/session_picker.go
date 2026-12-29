package tui

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/LukeKvamme/ovalcode/internal/session"
)

func (a *App) openSessionPicker(initialQuery string) {
	a.helpOpen = false
	a.closeModelPicker()
	a.closeSettings()
	a.closeGitPanel()
	a.setTileFocus("")
	a.composer.Blur()
	a.sessionPickerOpen = true
	a.sessionPickerIdx = 0
	a.sessionScrollTop = 0
	a.sessionFilter.SetValue(strings.TrimSpace(initialQuery))
	a.sessionFilter.CursorEnd()
	a.sessionFilter.Focus()
	a.reloadSessions()
	a.relayout()
}

func (a *App) closeSessionPicker() {
	if !a.sessionPickerOpen {
		return
	}
	a.sessionPickerOpen = false
	a.sessionFilter.Blur()
	a.composer.Focus()
	a.relayout()
}

func (a *App) reloadSessions() {
	items, err := a.eng.ListSessions()
	if err != nil {
		a.appendLocalEntry(viewEntry{kind: entryError, text: "List sessions error: " + err.Error()})
		a.sessionList = nil
		return
	}
	a.sessionList = items
	a.clampSessionPickerCursor()
}

func (a *App) filteredSessions() []session.Summary {
	query := a.sessionFilter.Value()
	if strings.TrimSpace(query) == "" {
		return a.sessionList
	}
	var out []session.Summary
	for _, s := range a.sessionList {
		if s.MatchesQuery(query) {
			out = append(out, s)
		}
	}
	return out
}

func (a *App) sessionPickerVisibleCards(height int) int {
	// Border (2) + title (1) + search (1) + blank (1) + footer (1) = 6 overhead rows; each card is 2 lines.
	return max(2, (height-6)/2)
}

func (a *App) clampSessionPickerCursor() {
	items := a.filteredSessions()
	if len(items) == 0 {
		a.sessionPickerIdx = 0
		a.sessionScrollTop = 0
		return
	}
	if a.sessionPickerIdx >= len(items) {
		a.sessionPickerIdx = len(items) - 1
	}
	if a.sessionPickerIdx < 0 {
		a.sessionPickerIdx = 0
	}
	vis := a.sessionPickerVisibleCards(a.viewport.Height())
	if a.sessionPickerIdx < a.sessionScrollTop {
		a.sessionScrollTop = a.sessionPickerIdx
	}
	if a.sessionPickerIdx >= a.sessionScrollTop+vis {
		a.sessionScrollTop = a.sessionPickerIdx - vis + 1
	}
	if a.sessionScrollTop < 0 {
		a.sessionScrollTop = 0
	}
}

func (a *App) updateSessionPickerKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	items := a.filteredSessions()
	vis := a.sessionPickerVisibleCards(a.viewport.Height())

	switch msg.String() {
	case "esc", "ctrl+c":
		a.closeSessionPicker()
		a.refreshViewport()
		return a, nil

	case "ctrl+r":
		a.reloadSessions()
		return a, nil

	case "down", "ctrl+n":
		if len(items) > 0 && a.sessionPickerIdx < len(items)-1 {
			a.sessionPickerIdx++
			a.clampSessionPickerCursor()
		}
		return a, nil

	case "up", "ctrl+p":
		if len(items) > 0 && a.sessionPickerIdx > 0 {
			a.sessionPickerIdx--
			a.clampSessionPickerCursor()
		}
		return a, nil

	case "pgdown":
		if len(items) > 0 {
			a.sessionPickerIdx = min(len(items)-1, a.sessionPickerIdx+vis)
			a.clampSessionPickerCursor()
		}
		return a, nil

	case "pgup":
		if len(items) > 0 {
			a.sessionPickerIdx = max(0, a.sessionPickerIdx-vis)
			a.clampSessionPickerCursor()
		}
		return a, nil

	case "enter":
		if len(items) == 0 {
			return a, nil
		}
		chosen := items[a.sessionPickerIdx]
		a.closeSessionPicker()
		if err := a.eng.SwitchSession(chosen.Path); err != nil {
			a.appendLocalEntry(viewEntry{kind: entryError, text: err.Error()})
		}
		a.refreshViewport()
		return a, nil
	}

	prev := a.sessionFilter.Value()
	var cmd tea.Cmd
	a.sessionFilter, cmd = a.sessionFilter.Update(msg)
	if a.sessionFilter.Value() != prev {
		a.sessionPickerIdx = 0
		a.sessionScrollTop = 0
		a.clampSessionPickerCursor()
	}
	return a, cmd
}

func (a *App) renderSessionPicker(width, height int) string {
	innerW := max(20, width-4)
	items := a.filteredSessions()
	activeID, activePath, _ := a.eng.SessionInfo()

	title := a.theme.helpTitle.Render("Sessions") + "  " +
		a.theme.metaMuted.Render(fmt.Sprintf("%d/%d in %s", len(items), len(a.sessionList), filepath.Base(a.workspace)))
	searchLine := a.theme.metaMuted.Render("Search: ") + a.sessionFilter.View()

	vis := a.sessionPickerVisibleCards(height)
	a.clampSessionPickerCursor()

	var rows []string
	if len(items) == 0 {
		rows = append(rows, a.theme.metaMuted.Render("No matching sessions. Clear search or start chatting!"))
	} else {
		end := min(len(items), a.sessionScrollTop+vis)
		for i := a.sessionScrollTop; i < end; i++ {
			s := items[i]
			isCurrent := s.ID == activeID || (activePath != "" && s.Path == activePath)

			cursor := "  "
			if i == a.sessionPickerIdx {
				cursor = a.theme.suggestSel.Render("▸ ")
			}
			marker := "  "
			if isCurrent {
				marker = a.theme.suggestActive.Render("● ")
			}

			preview := truncatePlain(s.Preview, max(12, innerW-5))
			if i == a.sessionPickerIdx {
				rows = append(rows, lipgloss.NewStyle().MaxWidth(innerW).MaxHeight(1).Render(cursor+marker+a.theme.suggestSel.Render(preview)))
			} else {
				rows = append(rows, lipgloss.NewStyle().MaxWidth(innerW).MaxHeight(1).Render(cursor+marker+a.theme.suggestItem.Render(preview)))
			}

			metaParts := []string{formatRelativeAge(s.ModTime)}
			if s.Totals.Turns > 0 {
				metaParts = append(metaParts, fmt.Sprintf("%dt", s.Totals.Turns))
			} else {
				metaParts = append(metaParts, fmt.Sprintf("%dm", s.MessageCount))
			}
			if s.Totals.InputTokens > 0 || s.Totals.OutputTokens > 0 {
				metaParts = append(metaParts, fmt.Sprintf("↑%s ↓%s", formatK(s.Totals.InputTokens), formatK(s.Totals.OutputTokens)))
			}
			if s.Totals.CostUSD > 0 {
				metaParts = append(metaParts, formatCostUSD(s.Totals.CostUSD))
			}
			if s.Model != "" {
				metaParts = append(metaParts, truncatePlain(s.Model, 22))
			}
			metaLine := "    " + strings.Join(metaParts, " • ")
			rows = append(rows, a.theme.metaMuted.MaxWidth(innerW).MaxHeight(1).Render(metaLine))
		}
	}

	targetLines := vis * 2
	for len(rows) < targetLines {
		rows = append(rows, "")
	}
	footerHint := a.theme.metaMuted.MaxWidth(innerW).MaxHeight(1).Render("Enter resume • Type to search • Ctrl+R refresh • Esc close")

	content := lipgloss.JoinVertical(
		lipgloss.Left,
		title,
		searchLine,
		"",
		strings.Join(rows, "\n"),
		footerHint,
	)
	return a.theme.helpBox.Width(width).Height(height).MaxHeight(height).Render(content)
}

func formatRelativeAge(t time.Time) string {
	if t.IsZero() {
		return "unknown"
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	case d < 7*24*time.Hour:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	default:
		return t.Format("Jan 2")
	}
}
