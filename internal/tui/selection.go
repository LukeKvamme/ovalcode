package tui

import (
	"strings"
	"unicode/utf8"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

const (
	selHighlightReset = "\x1b[0m"
)

type paneRect struct {
	pane   string
	x0, y0 int
	w, h   int
}

func (r paneRect) contains(x, y int) bool {
	return r.w > 0 && r.h > 0 && x >= r.x0 && x < r.x0+r.w && y >= r.y0 && y < r.y0+r.h
}

type textSelection struct {
	pane       string
	active     bool
	dragged    bool
	anchorLine int
	anchorCol  int
	focusLine  int
	focusCol   int
}

func (s textSelection) normalized() (startLine, startCol, endLine, endCol int) {
	if s.anchorLine < s.focusLine || (s.anchorLine == s.focusLine && s.anchorCol <= s.focusCol) {
		return s.anchorLine, s.anchorCol, s.focusLine, s.focusCol
	}
	return s.focusLine, s.focusCol, s.anchorLine, s.anchorCol
}

// selectablePaneRect returns the exact viewport content rectangle on screen for one
// selectable pane ("chat", "thinking", "tools", or "help").
func (a *App) selectablePaneRect(pane string) (paneRect, bool) {
	if !a.ready || a.width <= 0 || a.height <= 0 {
		return paneRect{}, false
	}
	headerH := 1
	vpH := a.viewport.Height()
	mainW := a.viewport.Width()
	railW := a.rightRailWidth()

	switch pane {
	case "chat":
		if a.narrowDrawerActive() {
			return paneRect{}, false
		}
		return paneRect{pane: "chat", x0: 0, y0: headerH, w: mainW, h: vpH}, mainW > 0 && vpH > 0

	case "help":
		if !a.helpOpen || a.gitOpen || a.modelPickerOpen || a.settingsOpen || a.sessionPickerOpen {
			return paneRect{}, false
		}
		if a.narrowDrawerActive() {
			return paneRect{
				pane: "help",
				x0:   2,
				y0:   headerH + 4,
				w:    a.helpVP.Width(),
				h:    a.helpVP.Height(),
			}, a.helpVP.Width() > 0 && a.helpVP.Height() > 0
		}
		if railW == 0 {
			return paneRect{}, false
		}
		// helpBox: top border (1) + title (1) + tabs (1) + blank (1) = 4 rows above helpVP.
		return paneRect{
			pane: "help",
			x0:   mainW + 2,
			y0:   headerH + 4,
			w:    a.helpVP.Width(),
			h:    a.helpVP.Height(),
		}, a.helpVP.Width() > 0 && a.helpVP.Height() > 0

	case "thinking":
		if railW == 0 || !a.showThinkingTile || a.helpOpen || a.gitOpen || a.modelPickerOpen || a.settingsOpen || a.sessionPickerOpen {
			return paneRect{}, false
		}
		// tileBox: top border (1) + header line (1) = 2 rows above thinkingVP.
		return paneRect{
			pane: "thinking",
			x0:   mainW + 2,
			y0:   headerH + 2,
			w:    a.thinkingVP.Width(),
			h:    a.thinkingVP.Height(),
		}, a.thinkingVP.Width() > 0 && a.thinkingVP.Height() > 0

	case "tools":
		if railW == 0 || !a.showToolsTile || a.helpOpen || a.gitOpen || a.modelPickerOpen || a.settingsOpen || a.sessionPickerOpen {
			return paneRect{}, false
		}
		tileTopY := headerH
		if a.showThinkingTile {
			tileTopY += a.thinkingTileHeight(vpH)
		}
		return paneRect{
			pane: "tools",
			x0:   mainW + 2,
			y0:   tileTopY + 2,
			w:    a.toolsVP.Width(),
			h:    a.toolsVP.Height(),
		}, a.toolsVP.Width() > 0 && a.toolsVP.Height() > 0
	}
	return paneRect{}, false
}

func (a *App) hitTestSelectablePane(x, y int) (paneRect, bool) {
	for _, pane := range []string{"chat", "thinking", "tools", "help"} {
		if r, ok := a.selectablePaneRect(pane); ok && r.contains(x, y) {
			return r, true
		}
	}
	return paneRect{}, false
}

func (a *App) paneViewport(pane string) *viewport.Model {
	switch pane {
	case "chat":
		return &a.viewport
	case "thinking":
		return &a.thinkingVP
	case "tools":
		return &a.toolsVP
	case "help":
		return &a.helpVP
	default:
		return nil
	}
}

// setPaneContent stores the unhighlighted rendered content for pane and updates the
// underlying viewport, re-applying the active highlight overlay if a drag is in progress.
func (a *App) setPaneContent(pane, raw string) {
	if a.paneRaw == nil {
		a.paneRaw = make(map[string]string, 4)
	}
	a.paneRaw[pane] = raw
	vp := a.paneViewport(pane)
	if vp == nil {
		return
	}
	yOff := vp.YOffset()
	display := raw
	if pane == "chat" {
		display = a.applyTranscriptSearchOverlay(display)
	}
	if a.sel.active && a.sel.dragged && a.sel.pane == pane {
		vp.SetContent(highlightContent(display, a.sel, a.theme.selOpenANSI))
		vp.SetYOffset(yOff)
		return
	}
	vp.SetContent(display)
}

func (a *App) refreshSelectionPane(pane string) {
	vp := a.paneViewport(pane)
	if vp == nil {
		return
	}
	raw := a.paneRaw[pane]
	yOff := vp.YOffset()
	display := raw
	if pane == "chat" {
		display = a.applyTranscriptSearchOverlay(display)
	}
	if a.sel.active && a.sel.dragged && a.sel.pane == pane {
		vp.SetContent(highlightContent(display, a.sel, a.theme.selOpenANSI))
	} else {
		vp.SetContent(display)
	}
	vp.SetYOffset(yOff)
}

func (a *App) selectionHoldsPane(pane string) bool {
	return a.sel.active && a.sel.dragged && a.sel.pane == pane
}

func selectionPaneMask(pane string) paneMask {
	switch pane {
	case "chat":
		return paneChat
	case "thinking":
		return paneThinking
	case "tools":
		return paneTools
	default:
		return 0
	}
}

// syncPipelineSelectionHold freezes rendered content only for the pane being dragged.
// Help has no streaming renderer and needs no hold. Raw pipeline ingestion remains lossless.
func (a *App) syncPipelineSelectionHold() {
	if a.pipeline == nil {
		return
	}
	var held paneMask
	if a.sel.active && a.sel.dragged {
		held = selectionPaneMask(a.sel.pane)
	}
	a.pipeline.setHeldMask(held)
}

func (a *App) clearSelection() {
	if !a.sel.active {
		return
	}
	pane := a.sel.pane
	a.sel = textSelection{}
	a.syncPipelineSelectionHold()
	a.refreshSelectionPane(pane)
}

func (a *App) screenToDocCoords(rect paneRect, vp *viewport.Model, x, y int) (line, col int) {
	raw := a.paneRaw[rect.pane]
	totalLines := strings.Count(raw, "\n") + 1
	if totalLines < 1 {
		totalLines = 1
	}

	relX := clampInt(x-rect.x0, 0, max(0, rect.w-1))
	relY := clampInt(y-rect.y0, 0, max(0, rect.h-1))
	docLine := clampInt(vp.YOffset()+relY, 0, totalLines-1)
	return docLine, relX
}

func (a *App) handleSelectionClick(m tea.MouseClickMsg) {
	pos := m.Mouse()
	if pos.Button != tea.MouseLeft {
		a.clearSelection()
		return
	}
	rect, ok := a.hitTestSelectablePane(pos.X, pos.Y)
	if !ok {
		a.clearSelection()
		return
	}
	vp := a.paneViewport(rect.pane)
	if vp == nil {
		return
	}
	if a.sel.active && a.sel.pane != rect.pane {
		a.clearSelection()
	}
	line, col := a.screenToDocCoords(rect, vp, pos.X, pos.Y)
	a.sel = textSelection{
		pane:       rect.pane,
		active:     true,
		dragged:    false,
		anchorLine: line,
		anchorCol:  col,
		focusLine:  line,
		focusCol:   col,
	}
	a.syncPipelineSelectionHold()
}

func (a *App) handleSelectionMotion(m tea.MouseMotionMsg) {
	if !a.sel.active {
		return
	}
	rect, ok := a.selectablePaneRect(a.sel.pane)
	if !ok {
		a.clearSelection()
		return
	}
	vp := a.paneViewport(a.sel.pane)
	if vp == nil {
		return
	}
	pos := m.Mouse()

	// Gently scroll the locked pane when dragging past its top/bottom edge.
	if pos.Y < rect.y0 {
		vp.ScrollUp(1)
		a.syncFollowFlag(a.sel.pane, false)
	} else if pos.Y >= rect.y0+rect.h {
		vp.ScrollDown(1)
		a.syncFollowFlag(a.sel.pane, vp.AtBottom())
	}

	line, col := a.screenToDocCoords(rect, vp, pos.X, pos.Y)
	if line == a.sel.focusLine && col == a.sel.focusCol && a.sel.dragged {
		return
	}
	a.sel.focusLine = line
	a.sel.focusCol = col
	if line != a.sel.anchorLine || col != a.sel.anchorCol {
		a.sel.dragged = true
	}
	a.syncPipelineSelectionHold()
	a.refreshSelectionPane(a.sel.pane)
}

func (a *App) handleSelectionRelease(m tea.MouseReleaseMsg) tea.Cmd {
	if !a.sel.active {
		return nil
	}
	sel := a.sel
	rect, ok := a.selectablePaneRect(sel.pane)
	if ok {
		if vp := a.paneViewport(sel.pane); vp != nil {
			pos := m.Mouse()
			line, col := a.screenToDocCoords(rect, vp, pos.X, pos.Y)
			sel.focusLine = line
			sel.focusCol = col
			if line != sel.anchorLine || col != sel.anchorCol {
				sel.dragged = true
			}
		}
	}

	raw := a.paneRaw[sel.pane]
	a.sel = textSelection{}
	a.syncPipelineSelectionHold()
	a.refreshSelectionPane(sel.pane)

	if !sel.dragged {
		if region, ok := hitAt(a.hitsForPane(sel.pane), sel.anchorLine, sel.anchorCol); ok {
			return a.handleHitAction(region)
		}
		return nil
	}
	selected := extractSelectedText(raw, sel)
	if strings.TrimSpace(selected) == "" {
		return nil
	}
	return a.copyText(selected, "")
}

func (a *App) syncFollowFlag(pane string, atBottom bool) {
	switch pane {
	case "chat":
		a.followBottom = atBottom
	case "thinking":
		a.followThinking = atBottom
	case "tools":
		a.followTools = atBottom
	}
}

// extractSelectedText extracts plain text (ANSI codes stripped, trailing padding trimmed)
// for the inclusive cell-coordinate range represented by sel.
func extractSelectedText(rawContent string, sel textSelection) string {
	if rawContent == "" {
		return ""
	}
	lines := strings.Split(rawContent, "\n")
	sLine, sCol, eLine, eCol := sel.normalized()
	sLine = clampInt(sLine, 0, len(lines)-1)
	eLine = clampInt(eLine, 0, len(lines)-1)
	codeLines := renderedCodeFrameLines(lines)

	// Frame headers and footers are visual chrome, not code. If a drag includes them,
	// copy the nearest code/prose boundary instead of copying the border characters.
	first, last := sLine, eLine
	for first <= last && codeLines[first] == frameDecoration {
		first++
	}
	for last >= first && codeLines[last] == frameDecoration {
		last--
	}
	if first > last {
		return ""
	}
	if first != sLine {
		sCol = 0
	}

	out := make([]string, 0, last-first+1)
	for i := first; i <= last; i++ {
		line, gutterWidth := selectionCopyLine(lines[i], codeLines[i])
		switch {
		case i == first && i == last:
			if last == eLine {
				out = append(out, extractLineRange(line, sCol-gutterWidth, eCol-gutterWidth, false))
			} else {
				out = append(out, extractLineRange(line, sCol-gutterWidth, 0, true))
			}
		case i == first:
			out = append(out, extractLineRange(line, sCol-gutterWidth, 0, true))
		case i == last:
			if last == eLine {
				out = append(out, extractLineRange(line, 0, eCol-gutterWidth, false))
			} else {
				out = append(out, extractLineRange(line, 0, 0, true))
			}
		default:
			out = append(out, strings.TrimRight(stripANSI(line), " \t"))
		}
	}
	return strings.TrimRight(strings.Join(out, "\n"), " \t")
}

type renderedCodeLineKind uint8

const (
	notCodeLine renderedCodeLineKind = iota
	codeBody
	frameDecoration
)

// renderedCodeFrameLines identifies lines in a renderStyledCodeFrame. Frame detection is
// deliberately conservative: table cards have the same outer shape but use a "Row N" title.
func renderedCodeFrameLines(lines []string) []renderedCodeLineKind {
	out := make([]renderedCodeLineKind, len(lines))
	plain := make([]string, len(lines))
	for i, line := range lines {
		plain[i] = strings.TrimRight(stripANSI(line), " \t")
	}
	for i := 0; i < len(lines); {
		if !strings.HasPrefix(plain[i], "╭─ ") || strings.HasPrefix(plain[i], "╭─ Row ") {
			i++
			continue
		}
		end := i + 1
		for end < len(lines) && !strings.HasPrefix(plain[end], "╰") {
			end++
		}
		if end >= len(lines) || end == i+1 {
			i++
			continue
		}
		valid := true
		for j := i + 1; j < end; j++ {
			if plain[j] != "│" && !strings.HasPrefix(plain[j], "│ ") {
				valid = false
				break
			}
		}
		if !valid {
			i++
			continue
		}
		out[i] = frameDecoration
		out[end] = frameDecoration
		for j := i + 1; j < end; j++ {
			out[j] = codeBody
		}
		i = end + 1
	}
	return out
}

// selectionCopyLine returns the text to copy and the number of display columns occupied
// by a decorative gutter. Working on plain text here also handles ANSI-styled gutters.
func selectionCopyLine(line string, kind renderedCodeLineKind) (string, int) {
	if kind != codeBody {
		return line, 0
	}
	plain := stripANSI(line)
	if strings.HasPrefix(plain, "│ ") {
		return plain[len("│ "):], 2
	}
	if plain == "│" {
		return "", 1
	}
	return line, 0
}

func extractLineRange(styledLine string, startCol, endCol int, toEndOfLine bool) string {
	plain := stripANSI(styledLine)
	var b strings.Builder
	col := 0
	for _, r := range plain {
		w := runeCellWidth(r)
		runeEnd := col + max(1, w) - 1
		if toEndOfLine {
			if runeEnd >= startCol {
				b.WriteRune(r)
			}
		} else {
			if runeEnd >= startCol && col <= endCol {
				b.WriteRune(r)
			}
			if col > endCol {
				break
			}
		}
		col += w
	}
	return strings.TrimRight(b.String(), " \t")
}

// highlightContent overlays crisp selection highlighting onto ONLY the lines touched by sel,
// preserving original ANSI SGR styling before and after the highlighted span on each line.
func highlightContent(rawContent string, sel textSelection, openANSI string) string {
	if rawContent == "" || !sel.active || !sel.dragged {
		return rawContent
	}
	if openANSI == "" {
		openANSI = "\x1b[7m"
	}
	lines := strings.Split(rawContent, "\n")
	sLine, sCol, eLine, eCol := sel.normalized()
	sLine = clampInt(sLine, 0, len(lines)-1)
	eLine = clampInt(eLine, 0, len(lines)-1)

	for i := sLine; i <= eLine; i++ {
		switch {
		case sLine == eLine:
			lines[i] = highlightLineRange(lines[i], sCol, eCol, false, openANSI)
		case i == sLine:
			lines[i] = highlightLineRange(lines[i], sCol, 0, true, openANSI)
		case i == eLine:
			lines[i] = highlightLineRange(lines[i], 0, eCol, false, openANSI)
		default:
			lines[i] = highlightLineRange(lines[i], 0, 0, true, openANSI)
		}
	}
	return strings.Join(lines, "\n")
}

func highlightLineRange(styledLine string, startCol, endCol int, toEndOfLine bool, openANSI string) string {
	var out strings.Builder
	out.Grow(len(styledLine) + 32)

	var activeSGR strings.Builder
	inHighlight := false
	col := 0

	for i := 0; i < len(styledLine); {
		if seq, n, isSGR, isReset := matchANSISequence(styledLine[i:]); n > 0 {
			if isSGR {
				if isReset {
					activeSGR.Reset()
				} else {
					activeSGR.WriteString(seq)
				}
			}
			if !inHighlight {
				out.WriteString(seq)
			}
			i += n
			continue
		}

		r, size := utf8.DecodeRuneInString(styledLine[i:])
		w := runeCellWidth(r)
		runeEnd := col + max(1, w) - 1
		selected := false
		if toEndOfLine {
			selected = runeEnd >= startCol
		} else {
			selected = runeEnd >= startCol && col <= endCol
		}

		if selected && !inHighlight {
			out.WriteString(selHighlightReset)
			out.WriteString(openANSI)
			inHighlight = true
		} else if !selected && inHighlight {
			out.WriteString(selHighlightReset)
			out.WriteString(activeSGR.String())
			inHighlight = false
		}
		out.WriteRune(r)
		col += w
		i += size
	}

	if inHighlight {
		out.WriteString(selHighlightReset)
	}
	return out.String()
}

// stripANSI removes ANSI CSI, OSC, and 2-byte ESC sequences from s.
func stripANSI(s string) string {
	if !strings.ContainsRune(s, '\x1b') {
		return s
	}
	var out strings.Builder
	out.Grow(len(s))
	for i := 0; i < len(s); {
		if _, n, _, _ := matchANSISequence(s[i:]); n > 0 {
			i += n
			continue
		}
		out.WriteByte(s[i])
		i++
	}
	return out.String()
}

// matchANSISequence parses one ANSI escape sequence starting at s[0] == '\x1b'.
func matchANSISequence(s string) (seq string, length int, isSGR bool, isReset bool) {
	if len(s) < 2 || s[0] != '\x1b' {
		return "", 0, false, false
	}
	switch s[1] {
	case '[': // CSI: ESC [ params intermediate final (0x40..0x7E)
		for i := 2; i < len(s); i++ {
			b := s[i]
			if b >= 0x40 && b <= 0x7E {
				seq = s[:i+1]
				if b == 'm' {
					params := s[2:i]
					return seq, i + 1, true, params == "" || params == "0"
				}
				return seq, i + 1, false, false
			}
		}
		return s, len(s), false, false

	case ']': // OSC: ESC ] ... (BEL or ST ESC \)
		for i := 2; i < len(s); i++ {
			if s[i] == '\x07' {
				return s[:i+1], i + 1, false, false
			}
			if s[i] == '\x1b' && i+1 < len(s) && s[i+1] == '\\' {
				return s[:i+2], i + 2, false, false
			}
		}
		return s, len(s), false, false

	default:
		// 2-byte escape sequence.
		return s[:2], 2, false, false
	}
}

func runeCellWidth(r rune) int {
	if r < 0x80 {
		if r == '\t' {
			return 4
		}
		if r < 0x20 || r == 0x7f {
			return 0
		}
		return 1
	}
	return lipgloss.Width(string(r))
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
