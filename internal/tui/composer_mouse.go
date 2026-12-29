package tui

import (
	"strings"
	"unicode"

	tea "charm.land/bubbletea/v2"
)

type composerVisualRow struct {
	logicalLine int
	runeStart   int
	runes       []rune
}

type composerBoxRect struct {
	x0, y0 int // top-left of inner composer area (including prompt)
	w, h   int // width & height of inner composer area
	textX0 int // first text column (after 2-col prompt)
	textW  int // display width available for text
}

func (r composerBoxRect) containsInner(x, y int) bool {
	return r.w > 0 && r.h > 0 && x >= r.x0 && x < r.x0+r.w && y >= r.y0 && y < r.y0+r.h
}

func (a *App) composerRect() composerBoxRect {
	if !a.ready || a.width <= 0 || a.height <= 0 {
		return composerBoxRect{}
	}
	popupH := a.approvalBannerHeight()
	if popupH == 0 {
		popupH = a.searchBarHeight()
	}
	if popupH == 0 {
		popupH = a.popupHeight()
	}
	innerH := a.lastComposerHeight
	if innerH <= 0 {
		innerH = a.composer.Height()
	}
	// Layout order: header(1) + viewport(vpH) + popup(popupH) + composer top border(1)
	y0 := 1 + a.viewport.Height() + popupH + 1
	// Left border(1) + left padding(1) = 2; prompt("› " / "  ") = 2 more.
	x0 := 2
	innerW := max(1, a.composer.Width())
	textX0 := x0 + 2
	textW := max(1, innerW-2)
	return composerBoxRect{
		x0:     x0,
		y0:     y0,
		w:      innerW,
		h:      innerH,
		textX0: textX0,
		textW:  textW,
	}
}

func (a *App) handleComposerClick(m tea.MouseClickMsg) bool {
	pos := m.Mouse()
	if pos.Button != tea.MouseLeft {
		return false
	}
	if a.modelPickerOpen || a.settingsOpen || a.sessionPickerOpen || a.gitOpen || a.pendingApproval != nil || a.searchOpen {
		return false
	}
	rect := a.composerRect()
	if !rect.containsInner(pos.X, pos.Y) {
		return false
	}

	a.clearSelection()
	if a.focusedTile != "" {
		a.setTileFocus("")
	} else {
		a.composer.Focus()
	}

	relY := clampInt(pos.Y-rect.y0, 0, max(0, rect.h-1))
	relX := max(0, pos.X-rect.textX0)

	visualRows := buildComposerVisualRows(a.composer.Value(), rect.textW)
	if len(visualRows) == 0 {
		moveComposerCaret(&a.composer, 0, 0)
		return true
	}

	rowIdx := clampInt(a.composer.ScrollYOffset()+relY, 0, len(visualRows)-1)
	row := visualRows[rowIdx]
	targetCol := row.runeStart + runeOffsetAtDisplayCol(row.runes, relX)
	moveComposerCaret(&a.composer, row.logicalLine, targetCol)
	return true
}

func buildComposerVisualRows(value string, maxWidth int) []composerVisualRow {
	if maxWidth < 1 {
		maxWidth = 1
	}
	lines := strings.Split(value, "\n")
	var out []composerVisualRow
	for li, line := range lines {
		runes := []rune(line)
		if len(runes) == 0 {
			out = append(out, composerVisualRow{logicalLine: li})
			continue
		}
		out = append(out, wrapComposerRunes(li, runes, maxWidth)...)
	}
	return out
}

// wrapComposerRunes soft-wraps one logical line matching word-boundary wrapping with
// hard breaks for tokens wider than maxWidth and accurate display-width accounting.
func wrapComposerRunes(logicalLine int, runes []rune, maxWidth int) []composerVisualRow {
	var rows []composerVisualRow
	start := 0
	for start < len(runes) {
		col := 0
		end := start
		lastSpace := -1
		for end < len(runes) {
			rw := runeCellWidth(runes[end])
			if col+rw > maxWidth && end > start {
				break
			}
			if unicode.IsSpace(runes[end]) {
				lastSpace = end
			}
			col += rw
			end++
		}

		// Wrap at the last whitespace boundary when not already at end-of-line.
		breakAt := end
		nextStart := end
		if end < len(runes) && lastSpace > start {
			breakAt = lastSpace
			nextStart = lastSpace + 1
		}
		rows = append(rows, composerVisualRow{
			logicalLine: logicalLine,
			runeStart:   start,
			runes:       runes[start:breakAt],
		})
		start = nextStart
	}
	return rows
}

func runeOffsetAtDisplayCol(runes []rune, targetCol int) int {
	if targetCol <= 0 {
		return 0
	}
	col := 0
	for i, r := range runes {
		rw := runeCellWidth(r)
		if rw <= 0 {
			continue
		}
		// Clicking past the left half of a rune snaps cleanly to the following insertion point;
		// clicking on the left half places the caret before the rune.
		if targetCol < col+(rw+1)/2 {
			return i
		}
		col += rw
		if targetCol < col {
			return i + 1
		}
	}
	return len(runes)
}
