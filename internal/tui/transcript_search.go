package tui

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

type searchMatch struct {
	line   int // 0-indexed document line inside paneRaw["chat"]
	col0   int // inclusive display column
	col1   int // inclusive display column
	exact  bool
	scored int // higher = better
}

type historySearchMatch struct {
	historyIdx int
	text       string
	score      int
}

const searchMatchOtherANSI = "\x1b[4m" // subtle underline for non-active matches

func (a *App) searchBarHeight() int {
	if !a.searchOpen || a.pendingApproval != nil {
		return 0
	}
	return 3 // border(2) + 1 input/status line
}

func (a *App) openTranscriptSearch(initial string) {
	a.searchOpen = true
	a.searchMode = "transcript"
	a.searchInput.Placeholder = "Find in chat (Enter next • Ctrl+P prev • Esc close)"
	a.searchInput.SetValue(strings.TrimSpace(initial))
	a.searchInput.CursorEnd()
	a.composer.Blur()
	a.searchInput.Focus()
	a.recomputeTranscriptMatches(true)
	a.relayout()
	a.refreshSelectionPane("chat")
}

func (a *App) openHistorySearch() {
	a.searchOpen = true
	a.searchMode = "history"
	a.searchInput.Placeholder = "Reverse history search (Enter apply • ↑/↓ cycle • Esc cancel)"
	a.searchInput.SetValue("")
	a.composer.Blur()
	a.searchInput.Focus()
	a.recomputeHistoryMatches()
	a.relayout()
}

func (a *App) closeSearch() {
	if !a.searchOpen {
		return
	}
	wasTranscript := a.searchMode == "transcript"
	a.searchOpen = false
	a.searchMode = ""
	a.searchMatches = nil
	a.searchMatchIdx = 0
	a.historyMatches = nil
	a.historyMatchIdx = 0
	a.searchInput.Blur()
	if !a.modelPickerOpen && !a.settingsOpen && !a.sessionPickerOpen && !a.gitOpen && a.pendingApproval == nil && a.focusedTile == "" {
		a.composer.Focus()
	}
	a.relayout()
	if wasTranscript {
		a.refreshSelectionPane("chat")
	}
}

func (a *App) updateSearchKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := msg.String()

	if a.searchMode == "history" {
		switch key {
		case "esc", "ctrl+c":
			a.closeSearch()
			return a, nil
		case "up", "ctrl+p", "ctrl+r":
			if len(a.historyMatches) > 0 {
				a.historyMatchIdx = (a.historyMatchIdx + 1) % len(a.historyMatches)
			}
			return a, nil
		case "down", "ctrl+n":
			if len(a.historyMatches) > 0 {
				a.historyMatchIdx = (a.historyMatchIdx - 1 + len(a.historyMatches)) % len(a.historyMatches)
			}
			return a, nil
		case "enter":
			if len(a.historyMatches) > 0 && a.historyMatchIdx >= 0 && a.historyMatchIdx < len(a.historyMatches) {
				chosen := a.historyMatches[a.historyMatchIdx].text
				a.closeSearch()
				a.composer.SetValue(chosen)
				a.composer.MoveToEnd()
				a.syncComposerHeight()
				return a, nil
			}
			a.closeSearch()
			return a, nil
		}
		prev := a.searchInput.Value()
		var cmd tea.Cmd
		a.searchInput, cmd = a.searchInput.Update(msg)
		if a.searchInput.Value() != prev {
			a.recomputeHistoryMatches()
		}
		return a, cmd
	}

	// Transcript search mode.
	switch key {
	case "esc", "ctrl+c":
		a.closeSearch()
		return a, nil
	case "enter", "ctrl+n", "down":
		a.stepSearchMatch(1)
		return a, nil
	case "shift+enter", "ctrl+p", "up":
		a.stepSearchMatch(-1)
		return a, nil
	case "alt+[":
		a.jumpUserTurn(-1)
		return a, nil
	case "alt+]":
		a.jumpUserTurn(1)
		return a, nil
	}

	prev := a.searchInput.Value()
	var cmd tea.Cmd
	a.searchInput, cmd = a.searchInput.Update(msg)
	if a.searchInput.Value() != prev {
		a.recomputeTranscriptMatches(true)
		a.refreshSelectionPane("chat")
	}
	return a, cmd
}

func (a *App) recomputeTranscriptMatches(jump bool) {
	query := strings.TrimSpace(a.searchInput.Value())
	a.searchMatches = findTranscriptMatches(a.paneRaw["chat"], query)
	if len(a.searchMatches) == 0 {
		a.searchMatchIdx = 0
		return
	}
	if a.searchMatchIdx >= len(a.searchMatches) {
		a.searchMatchIdx = 0
	}
	if jump {
		// Jump to the match closest to the current viewport scroll position (or first match).
		curY := a.viewport.YOffset()
		best := 0
		for i, m := range a.searchMatches {
			if m.line >= curY {
				best = i
				break
			}
		}
		a.searchMatchIdx = best
		a.scrollToSearchMatch(a.searchMatchIdx)
	}
}

func (a *App) stepSearchMatch(delta int) {
	if len(a.searchMatches) == 0 {
		return
	}
	n := len(a.searchMatches)
	a.searchMatchIdx = (a.searchMatchIdx + delta + n) % n
	a.scrollToSearchMatch(a.searchMatchIdx)
	a.refreshSelectionPane("chat")
}

func (a *App) scrollToSearchMatch(idx int) {
	if idx < 0 || idx >= len(a.searchMatches) {
		return
	}
	target := a.searchMatches[idx].line
	vh := max(1, a.viewport.Height())
	// Center match vertically when possible for comfortable reading context.
	a.viewport.SetYOffset(max(0, target-vh/3))
	a.followBottom = a.viewport.AtBottom()
}

func (a *App) recomputeHistoryMatches() {
	query := strings.TrimSpace(a.searchInput.Value())
	a.historyMatches = fuzzySearchPromptHistory(a.inputHistory, query)
	a.historyMatchIdx = 0
}

func (a *App) renderSearchBar() string {
	w := max(10, a.width)
	innerW := max(8, w-4)

	if a.searchMode == "history" {
		count := "0 matches"
		preview := ""
		if len(a.historyMatches) > 0 {
			m := a.historyMatches[a.historyMatchIdx]
			count = fmt.Sprintf("%d/%d", a.historyMatchIdx+1, len(a.historyMatches))
			preview = strings.ReplaceAll(m.text, "\n", " ↵ ")
		}
		prefix := a.theme.helpKey.Render("History ") + a.theme.metaMuted.Render(count+" │ ")
		a.searchInput.SetWidth(clampInt(innerW/3, 10, 32))
		inputView := a.searchInput.View()
		usedW := lipgloss.Width(prefix) + lipgloss.Width(inputView)
		line := prefix + inputView
		if preview != "" && innerW-usedW > 6 {
			rem := innerW - usedW - 3
			line += a.theme.metaMuted.Render(" │ ") + a.theme.helpDesc.Render(truncateDisplayWidth(preview, rem))
		}
		return a.theme.suggestBox.Width(w).MaxHeight(3).Render(line)
	}

	prefix := a.theme.helpKey.Render("Find ")
	var status string
	switch {
	case strings.TrimSpace(a.searchInput.Value()) == "":
		status = a.theme.metaMuted.Render("type to search • Enter/Ctrl+P • Esc")
	case len(a.searchMatches) == 0:
		status = a.theme.errBanner.Render("0 matches")
	default:
		status = a.theme.statusRunning.Render(fmt.Sprintf("%d/%d", a.searchMatchIdx+1, len(a.searchMatches))) +
			a.theme.metaMuted.Render(" • Enter/Ctrl+P • Esc")
	}
	statusW := lipgloss.Width(status)
	inputW := max(10, innerW-lipgloss.Width(prefix)-statusW-3)
	a.searchInput.SetWidth(inputW)
	line := prefix + a.searchInput.View() + a.theme.metaMuted.Render(" │ ") + status
	return a.theme.suggestBox.Width(w).MaxHeight(3).Render(line)
}

func (a *App) applyTranscriptSearchOverlay(raw string) string {
	if !a.searchOpen || a.searchMode != "transcript" || len(a.searchMatches) == 0 || raw == "" {
		return raw
	}
	lines := strings.Split(raw, "\n")
	byLine := make(map[int][]int)
	for i, m := range a.searchMatches {
		if m.line >= 0 && m.line < len(lines) {
			byLine[m.line] = append(byLine[m.line], i)
		}
	}
	for lineIdx, idxs := range byLine {
		styled := lines[lineIdx]
		// Apply non-active matches first, then active match last so it stands out cleanly.
		activeIdx := -1
		for _, mi := range idxs {
			if mi == a.searchMatchIdx {
				activeIdx = mi
				continue
			}
			m := a.searchMatches[mi]
			styled = highlightLineRange(styled, m.col0, m.col1, false, searchMatchOtherANSI)
		}
		if activeIdx >= 0 {
			m := a.searchMatches[activeIdx]
			styled = highlightLineRange(styled, m.col0, m.col1, false, a.theme.selOpenANSI)
		}
		lines[lineIdx] = styled
	}
	return strings.Join(lines, "\n")
}

// findTranscriptMatches searches plain-text lines for case-insensitive exact matches first,
// falling back to ordered fuzzy subsequence matching when a line has no exact hit.
func findTranscriptMatches(raw, query string) []searchMatch {
	query = strings.TrimSpace(query)
	if raw == "" || query == "" {
		return nil
	}
	qLower := strings.ToLower(query)
	qRunes := []rune(qLower)
	lines := strings.Split(raw, "\n")

	var exactMatches, fuzzyMatches []searchMatch
	for lineIdx, rawLine := range lines {
		plain := stripANSI(rawLine)
		if plain == "" {
			continue
		}
		pLower := strings.ToLower(plain)
		// Exact case-insensitive substring occurrences on this line.
		foundExact := false
		offset := 0
		for {
			pos := strings.Index(pLower[offset:], qLower)
			if pos < 0 {
				break
			}
			byteStart := offset + pos
			byteEnd := byteStart + len(qLower)
			col0 := displayColAtByte(plain, byteStart)
			col1 := displayColAtByte(plain, byteEnd) - 1
			if col1 < col0 {
				col1 = col0
			}
			exactMatches = append(exactMatches, searchMatch{
				line:   lineIdx,
				col0:   col0,
				col1:   col1,
				exact:  true,
				scored: 1000,
			})
			foundExact = true
			offset = byteEnd
		}
		if foundExact {
			continue
		}
		if col0, col1, score, ok := fuzzyMatchSpan(plain, qRunes); ok {
			fuzzyMatches = append(fuzzyMatches, searchMatch{
				line:   lineIdx,
				col0:   col0,
				col1:   col1,
				exact:  false,
				scored: score,
			})
		}
	}
	if len(exactMatches) > 0 {
		return exactMatches
	}
	return fuzzyMatches
}

// fuzzyMatchSpan returns the display-column span of an ordered case-insensitive rune match.
func fuzzyMatchSpan(plain string, qRunes []rune) (col0, col1, score int, ok bool) {
	if len(qRunes) == 0 {
		return 0, 0, 0, false
	}
	qi := 0
	col := 0
	firstCol := -1
	lastCol := -1
	prevMatchCol := -2
	for _, r := range plain {
		rw := runeCellWidth(r)
		if unicode.ToLower(r) == qRunes[qi] {
			if firstCol < 0 {
				firstCol = col
			}
			lastCol = col + max(1, rw) - 1
			score += 10
			if col == prevMatchCol+1 {
				score += 5 // contiguous character bonus
			}
			prevMatchCol = lastCol
			qi++
			if qi == len(qRunes) {
				// Favor tighter spans.
				span := max(1, lastCol-firstCol+1)
				score -= max(0, span-len(qRunes))
				return firstCol, lastCol, score, true
			}
		}
		col += rw
	}
	return 0, 0, 0, false
}

func displayColAtByte(s string, byteIdx int) int {
	col := 0
	for i := 0; i < len(s) && i < byteIdx; {
		r, sz := utf8.DecodeRuneInString(s[i:])
		col += runeCellWidth(r)
		i += sz
	}
	return col
}

// fuzzySearchPromptHistory returns unique history entries matching query, ranked newest-first
// on ties (or highest fuzzy score first when query is non-empty).
func fuzzySearchPromptHistory(history []string, query string) []historySearchMatch {
	seen := make(map[string]bool, len(history))
	query = strings.TrimSpace(query)
	qLower := strings.ToLower(query)
	qRunes := []rune(qLower)

	var matches []historySearchMatch
	for i := len(history) - 1; i >= 0; i-- {
		text := history[i]
		if seen[text] {
			continue
		}
		seen[text] = true
		if query == "" {
			matches = append(matches, historySearchMatch{historyIdx: i, text: text, score: 1})
			continue
		}
		lower := strings.ToLower(text)
		if strings.Contains(lower, qLower) {
			matches = append(matches, historySearchMatch{historyIdx: i, text: text, score: 1000})
			continue
		}
		if _, _, score, ok := fuzzyMatchSpan(text, qRunes); ok {
			matches = append(matches, historySearchMatch{historyIdx: i, text: text, score: score})
		}
	}
	// Stable insertion-sort style preference: exact/higher scores ahead of weaker fuzzy hits, newest first within same score.
	for i := 1; i < len(matches); i++ {
		cur := matches[i]
		j := i - 1
		for j >= 0 && matches[j].score < cur.score {
			matches[j+1] = matches[j]
			j--
		}
		matches[j+1] = cur
	}
	return matches
}

// findUserTurnLines returns the 0-indexed document lines where rendered user prompts start.
func findUserTurnLines(raw string) []int {
	if raw == "" {
		return nil
	}
	lines := strings.Split(raw, "\n")
	var out []int
	for i, l := range lines {
		plain := stripANSI(l)
		if strings.HasPrefix(plain, " › ") || strings.HasPrefix(plain, "▌ › ") {
			out = append(out, i)
		}
	}
	return out
}

func (a *App) jumpUserTurn(delta int) bool {
	turnLines := findUserTurnLines(a.paneRaw["chat"])
	if len(turnLines) == 0 {
		return false
	}
	curY := a.viewport.YOffset()
	target := -1
	if delta < 0 {
		for i := len(turnLines) - 1; i >= 0; i-- {
			if turnLines[i] < curY {
				target = turnLines[i]
				break
			}
		}
		if target < 0 {
			target = turnLines[0]
		}
	} else {
		for _, ln := range turnLines {
			if ln > curY {
				target = ln
				break
			}
		}
		if target < 0 {
			target = turnLines[len(turnLines)-1]
		}
	}
	a.viewport.SetYOffset(target)
	a.followBottom = a.viewport.AtBottom()
	return true
}
