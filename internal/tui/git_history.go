package tui

import (
	"path/filepath"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/LukeKvamme/ovalcode/internal/git"
)

type gitHistoryDisplayRow struct {
	entryIdx int
	main     bool
	text     string
}

func (a *App) updateGitHistoryKey(key string) (tea.Model, tea.Cmd) {
	switch key {
	case "up", "k":
		a.moveGitHistoryCursor(-1)
	case "down", "j":
		a.moveGitHistoryCursor(1)
	case "pgup":
		a.moveGitHistoryCursor(-max(1, a.viewport.Height()/2))
	case "pgdown":
		a.moveGitHistoryCursor(max(1, a.viewport.Height()/2))
	case "home":
		a.gitHistoryIdx = firstGitHistoryCommit(a.gitHistory)
	case "end":
		a.gitHistoryIdx = lastGitHistoryCommit(a.gitHistory)
	}
	return a, nil
}

// moveGitHistoryCursor moves between commit rows and skips Git's graph-only connector rows.
func (a *App) moveGitHistoryCursor(delta int) {
	if len(a.gitHistory) == 0 || delta == 0 {
		if len(a.gitHistory) == 0 {
			a.gitHistoryIdx = 0
		}
		return
	}
	step := 1
	steps := delta
	if delta < 0 {
		step = -1
		steps = -delta
	}
	next := a.gitHistoryIdx
	for range steps {
		for {
			next += step
			if next < 0 || next >= len(a.gitHistory) {
				break
			}
			if a.gitHistory[next].SHA != "" {
				break
			}
		}
		if next < 0 || next >= len(a.gitHistory) {
			return
		}
		a.gitHistoryIdx = next
	}
}

func (a *App) renderGitHistoryTab(innerW, availH int) string {
	if a.gitStatus == nil || !a.gitStatus.Repo.IsGitRepo {
		return a.theme.metaMuted.Render("No Git repository.")
	}
	if len(a.gitHistory) == 0 {
		return a.theme.metaMuted.Render("No commits found.")
	}

	display := a.gitHistoryDisplayRows(innerW)
	visible := max(4, availH-5)
	a.ensureGitHistoryCursorVisible(display, visible)
	start := clampInt(a.gitHistoryScroll, 0, max(0, len(display)-visible))
	end := min(len(display), start+visible)
	lines := make([]string, 0, visible+2)
	for _, row := range display[start:end] {
		lines = append(lines, row.text)
	}
	if end < len(display) {
		lines = append(lines, a.theme.metaMuted.Render("… scroll for more commits"))
	}
	lines = append(lines, "", a.theme.metaMuted.Width(innerW).Render("Read-only • ↑/↓ select • PgUp/PgDn scroll • r refresh"))
	return strings.Join(lines, "\n")
}

// gitHistoryDisplayRows builds the exact rows used for rendering and scrolling. Only the
// selected commit gets detail rows, so branch/worktree labels remain readable in the narrow rail.
func (a *App) gitHistoryDisplayRows(innerW int) []gitHistoryDisplayRow {
	rows := make([]gitHistoryDisplayRow, 0, len(a.gitHistory)*2)
	for i, entry := range a.gitHistory {
		rows = append(rows, gitHistoryDisplayRow{entryIdx: i, main: true, text: a.renderGitHistoryRow(i, innerW)})
		if i != a.gitHistoryIdx || entry.SHA == "" {
			continue
		}
		if refs := a.gitHistoryRefLabels(entry); len(refs) > 0 {
			rows = append(rows, gitHistoryDisplayRow{
				entryIdx: i,
				text:     "    " + a.theme.effortPill.Render(truncateDisplayWidth(strings.Join(refs, ", "), innerW-4)),
			})
		}
		rows = append(rows, gitHistoryDisplayRow{
			entryIdx: i,
			text:     "    " + a.theme.metaMuted.Render(truncateDisplayWidth(entry.Author+" · "+entry.When, innerW-4)),
		})
	}
	return rows
}

func (a *App) ensureGitHistoryCursorVisible(display []gitHistoryDisplayRow, visible int) {
	selected := 0
	for i, row := range display {
		if row.main && row.entryIdx == a.gitHistoryIdx {
			selected = i
			break
		}
	}
	if selected < a.gitHistoryScroll {
		a.gitHistoryScroll = selected
	}
	if selected >= a.gitHistoryScroll+visible {
		a.gitHistoryScroll = selected - visible + 1
	}
	a.gitHistoryScroll = clampInt(a.gitHistoryScroll, 0, max(0, len(display)-visible))
}

func (a *App) renderGitHistoryRow(idx, innerW int) string {
	entry := a.gitHistory[idx]
	cursor := "  "
	if idx == a.gitHistoryIdx && entry.SHA != "" {
		cursor = a.theme.suggestSel.Render("▸ ")
	}
	if entry.SHA == "" {
		return cursor + a.theme.metaMuted.Render(truncateDisplayWidth(entry.Graph, innerW-2))
	}

	graph := truncateDisplayWidth(entry.Graph, max(1, innerW/4))
	shortSHA := entry.SHA[:min(7, len(entry.SHA))]
	prefixWidth := lipgloss.Width(cursor) + lipgloss.Width(graph) + 1 + lipgloss.Width(shortSHA) + 1
	subjectWidth := max(1, innerW-prefixWidth)
	var row string
	if idx == a.gitHistoryIdx {
		row = cursor + a.theme.suggestSel.Render(graph+" "+shortSHA+" "+truncateDisplayWidth(entry.Subject, subjectWidth))
	} else {
		row = cursor + a.theme.helpKey.Render(graph) + " " +
			a.theme.helpKey.Render(shortSHA) + " " +
			a.theme.helpDesc.Render(truncateDisplayWidth(entry.Subject, subjectWidth))
	}
	return row
}

func (a *App) gitHistoryRefLabels(entry git.HistoryEntry) []string {
	// Put worktree checkouts first: they are the organizational detail most likely to be
	// truncated in a narrow right rail.
	refs := make([]string, 0, len(entry.Refs)+len(a.gitWorktrees))
	for _, wt := range a.gitWorktrees {
		if wt.HeadSHA == "" || !strings.HasPrefix(entry.SHA, wt.HeadSHA) {
			continue
		}
		label := "wt:" + filepath.Base(wt.Path)
		if wt.IsMain {
			label = "wt:main"
		}
		if wt.Dirty {
			label += "*"
		}
		refs = append(refs, label)
	}
	for _, ref := range entry.Refs {
		refs = append(refs, strings.Replace(ref, "tag: ", "tag:", 1))
	}
	return refs
}

func firstGitHistoryCommit(entries []git.HistoryEntry) int {
	for i, entry := range entries {
		if entry.SHA != "" {
			return i
		}
	}
	return 0
}

func lastGitHistoryCommit(entries []git.HistoryEntry) int {
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].SHA != "" {
			return i
		}
	}
	return max(0, len(entries)-1)
}
