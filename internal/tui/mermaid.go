package tui

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"charm.land/lipgloss/v2"
)

// renderMermaidDiagram detects the Mermaid diagram type and renders it as a theme-styled
// pure-Go Unicode architecture diagram strictly fitted to <= maxWidth columns.
// Returns ("", false) when the diagram type is unsupported or malformed so the caller
// falls back cleanly to a highlighted source frame.
func renderMermaidDiagram(code string, maxWidth int, th theme) (string, bool) {
	if maxWidth < 24 {
		maxWidth = 24
	}
	lines := cleanMermaidLines(code)
	if len(lines) == 0 {
		return "", false
	}

	first := strings.TrimSpace(lines[0])
	lower := strings.ToLower(first)

	switch {
	case strings.HasPrefix(lower, "graph "), strings.HasPrefix(lower, "flowchart "), lower == "graph", lower == "flowchart":
		g := parseFlowchart(lines)
		if len(g.nodes) == 0 {
			return "", false
		}
		return renderFlowchart(g, maxWidth, th), true

	case strings.HasPrefix(lower, "sequencediagram"):
		seq := parseSequenceDiagram(lines[1:])
		if len(seq.participants) == 0 || len(seq.events) == 0 {
			return "", false
		}
		return renderSequenceDiagram(seq, maxWidth, th), true

	case strings.HasPrefix(lower, "statediagram"):
		g := parseStateDiagram(lines[1:])
		if len(g.nodes) == 0 {
			return "", false
		}
		return renderFlowchart(g, maxWidth, th), true

	default:
		return "", false
	}
}

func cleanMermaidLines(code string) []string {
	rawLines := strings.Split(strings.ReplaceAll(code, "\r\n", "\n"), "\n")
	var out []string
	for _, l := range rawLines {
		// Strip %% comments.
		if idx := strings.Index(l, "%%"); idx >= 0 {
			l = l[:idx]
		}
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		// Split semicolon-separated statements on one line (outside quotes/brackets).
		for _, part := range splitMermaidStatements(l) {
			p := strings.TrimSpace(part)
			if p != "" {
				out = append(out, p)
			}
		}
	}
	return out
}

func splitMermaidStatements(line string) []string {
	if !strings.ContainsRune(line, ';') {
		return []string{line}
	}
	var out []string
	var cur strings.Builder
	inQuote := false
	bracketDepth := 0
	for i := 0; i < len(line); i++ {
		ch := line[i]
		switch ch {
		case '"':
			inQuote = !inQuote
		case '[', '(', '{':
			if !inQuote {
				bracketDepth++
			}
		case ']', ')', '}':
			if !inQuote && bracketDepth > 0 {
				bracketDepth--
			}
		case ';':
			if !inQuote && bracketDepth == 0 {
				out = append(out, cur.String())
				cur.Reset()
				continue
			}
		}
		cur.WriteByte(ch)
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

// ---------------------------------------------------------------------------
// 2D Styled Unicode Canvas with 4-Bit Box-Junction Merging
// ---------------------------------------------------------------------------

const (
	maskUp    uint8 = 1 << 0
	maskRight uint8 = 1 << 1
	maskDown  uint8 = 1 << 2
	maskLeft  uint8 = 1 << 3
)

type mmCell struct {
	ch    rune
	style lipgloss.Style
	mask  uint8
	set   bool
}

type mmCanvas struct {
	w, h    int
	cells   []mmCell
	rounded bool
}

func newMMCanvas(w, h int, rounded bool) *mmCanvas {
	if w < 1 {
		w = 1
	}
	if h < 1 {
		h = 1
	}
	return &mmCanvas{
		w:       w,
		h:       h,
		cells:   make([]mmCell, w*h),
		rounded: rounded,
	}
}

func (c *mmCanvas) inBounds(x, y int) bool {
	return x >= 0 && x < c.w && y >= 0 && y < c.h
}

func (c *mmCanvas) setChar(x, y int, ch rune, st lipgloss.Style) {
	if !c.inBounds(x, y) {
		return
	}
	c.cells[y*c.w+x] = mmCell{ch: ch, style: st, mask: 0, set: true}
}

func (c *mmCanvas) drawText(x, y int, txt string, st lipgloss.Style) {
	col := x
	for _, r := range txt {
		rw := runeCellWidth(r)
		if rw <= 0 {
			continue
		}
		if col >= c.w {
			break
		}
		if col >= 0 {
			c.setChar(col, y, r, st)
			// Mark trailing cell for double-width runes so columns stay aligned.
			if rw == 2 && col+1 < c.w {
				c.cells[y*c.w+col+1] = mmCell{ch: 0, set: true}
			}
		}
		col += rw
	}
}

func (c *mmCanvas) mergeLineMask(x, y int, addMask uint8, st lipgloss.Style) {
	if !c.inBounds(x, y) {
		return
	}
	cell := &c.cells[y*c.w+x]
	// Don't overwrite explicit box borders/text unless it's already a line mask cell or empty.
	if cell.set && cell.mask == 0 {
		return
	}
	cell.mask |= addMask
	cell.ch = maskToBoxRune(cell.mask, c.rounded)
	cell.style = st
	cell.set = true
}

func maskToBoxRune(m uint8, rounded bool) rune {
	switch m {
	case maskUp, maskDown, maskUp | maskDown:
		return '│'
	case maskLeft, maskRight, maskLeft | maskRight:
		return '─'
	case maskDown | maskRight:
		if rounded {
			return '╭'
		}
		return '┌'
	case maskDown | maskLeft:
		if rounded {
			return '╮'
		}
		return '┐'
	case maskUp | maskRight:
		if rounded {
			return '╰'
		}
		return '└'
	case maskUp | maskLeft:
		if rounded {
			return '╯'
		}
		return '┘'
	case maskUp | maskDown | maskRight:
		return '├'
	case maskUp | maskDown | maskLeft:
		return '┤'
	case maskLeft | maskRight | maskDown:
		return '┬'
	case maskLeft | maskRight | maskUp:
		return '┴'
	case maskUp | maskDown | maskLeft | maskRight:
		return '┼'
	default:
		return '·'
	}
}

func (c *mmCanvas) drawHLine(x1, x2, y int, style edgeKind, st lipgloss.Style) {
	if x1 > x2 {
		x1, x2 = x2, x1
	}
	for x := x1; x <= x2; x++ {
		switch style {
		case edgeDotted:
			if c.inBounds(x, y) && !c.cells[y*c.w+x].set {
				c.setChar(x, y, '┄', st)
			}
		case edgeThick:
			if c.inBounds(x, y) && (!c.cells[y*c.w+x].set || c.cells[y*c.w+x].ch == '┄' || c.cells[y*c.w+x].ch == '┆') {
				c.setChar(x, y, '═', st)
			}
		default:
			var m uint8
			if x > x1 {
				m |= maskLeft
			}
			if x < x2 {
				m |= maskRight
			}
			if m == 0 {
				m = maskLeft | maskRight
			}
			c.mergeLineMask(x, y, m, st)
		}
	}
}

func (c *mmCanvas) drawVLine(x, y1, y2 int, style edgeKind, st lipgloss.Style) {
	if y1 > y2 {
		y1, y2 = y2, y1
	}
	for y := y1; y <= y2; y++ {
		switch style {
		case edgeDotted:
			if c.inBounds(x, y) && !c.cells[y*c.w+x].set {
				c.setChar(x, y, '┆', st)
			}
		case edgeThick:
			if c.inBounds(x, y) && (!c.cells[y*c.w+x].set || c.cells[y*c.w+x].ch == '┄' || c.cells[y*c.w+x].ch == '┆') {
				c.setChar(x, y, '║', st)
			}
		default:
			var m uint8
			if y > y1 {
				m |= maskUp
			}
			if y < y2 {
				m |= maskDown
			}
			if m == 0 {
				m = maskUp | maskDown
			}
			c.mergeLineMask(x, y, m, st)
		}
	}
}

func (c *mmCanvas) drawBox(x, y, w, h int, shape nodeShape, label string, th theme) {
	if w < 4 {
		w = 4
	}
	if h < 3 {
		h = 3
	}
	tl, tr, bl, br := '┌', '┐', '└', '┘'
	hz, vt := '─', '│'
	borderSt := th.mmBorder

	switch shape {
	case shapeRounded, shapeStadium:
		tl, tr, bl, br = '╭', '╮', '╰', '╯'
	case shapeDatabase:
		tl, tr, bl, br = '╭', '╮', '╰', '╯'
		hz = '═'
		borderSt = th.mmDBBorder
	case shapeDecision:
		tl, tr, bl, br = '◇', '◇', '◇', '◇'
		borderSt = th.mmDecisionBorder
	case shapeCircle:
		tl, tr, bl, br = '╭', '╮', '╰', '╯'
		vt = '│'
	default:
		if c.rounded {
			tl, tr, bl, br = '╭', '╮', '╰', '╯'
		}
	}

	c.setChar(x, y, tl, borderSt)
	c.setChar(x+w-1, y, tr, borderSt)
	c.setChar(x, y+h-1, bl, borderSt)
	c.setChar(x+w-1, y+h-1, br, borderSt)

	for cx := x + 1; cx < x+w-1; cx++ {
		c.setChar(cx, y, hz, borderSt)
		c.setChar(cx, y+h-1, hz, borderSt)
	}
	for cy := y + 1; cy < y+h-1; cy++ {
		c.setChar(x, cy, vt, borderSt)
		c.setChar(x+w-1, cy, vt, borderSt)
	}

	// Render centered label line(s) inside the box.
	innerW := max(1, w-4)
	lines := strings.Split(label, "\n")
	startY := y + 1
	for i, l := range lines {
		if startY+i >= y+h-1 {
			break
		}
		trimmed := truncateDisplayWidth(strings.TrimSpace(l), innerW)
		lw := lipgloss.Width(trimmed)
		padLeft := (w - 2 - lw) / 2
		if padLeft < 1 {
			padLeft = 1
		}
		c.drawText(x+1+padLeft, startY+i, trimmed, th.mmBoxText)
	}
}

func truncateDisplayWidth(s string, maxW int) string {
	if maxW <= 0 {
		return ""
	}
	if lipgloss.Width(s) <= maxW {
		return s
	}
	if maxW == 1 {
		return "…"
	}
	var b strings.Builder
	col := 0
	for _, r := range s {
		rw := runeCellWidth(r)
		if col+rw > maxW-1 {
			b.WriteRune('…')
			break
		}
		b.WriteRune(r)
		col += rw
	}
	return b.String()
}

func (c *mmCanvas) drawSubgraphFrame(x, y, w, h int, title string, th theme) {
	if w < 6 || h < 4 {
		return
	}
	tl, tr, bl, br := '┌', '┐', '└', '┘'
	if c.rounded {
		tl, tr, bl, br = '╭', '╮', '╰', '╯'
	}
	st := th.mmSubgraphBorder
	c.setChar(x, y, tl, st)
	c.setChar(x+w-1, y, tr, st)
	c.setChar(x, y+h-1, bl, st)
	c.setChar(x+w-1, y+h-1, br, st)

	for cx := x + 1; cx < x+w-1; cx++ {
		c.setChar(cx, y, '─', st)
		c.setChar(cx, y+h-1, '─', st)
	}
	for cy := y + 1; cy < y+h-1; cy++ {
		c.setChar(x, cy, '│', st)
		c.setChar(x+w-1, cy, '│', st)
	}

	if title != "" {
		maxTitle := max(4, w-6)
		t := " " + truncateDisplayWidth(title, maxTitle) + " "
		c.drawText(x+2, y, t, th.mmSubgraphTitle)
	}
}

func (c *mmCanvas) render(maxWidth int) string {
	// Trim empty top/bottom rows cleanly.
	minY, maxY := c.h, -1
	for y := 0; y < c.h; y++ {
		for x := 0; x < c.w; x++ {
			cell := c.cells[y*c.w+x]
			if cell.set && cell.ch != 0 && cell.ch != ' ' {
				if y < minY {
					minY = y
				}
				if y > maxY {
					maxY = y
				}
			}
		}
	}
	if maxY < minY {
		return ""
	}

	out := make([]string, 0, maxY-minY+1)
	for y := minY; y <= maxY; y++ {
		// Trim trailing unset/space cells on this row.
		endX := -1
		limitX := min(c.w, maxWidth)
		for x := limitX - 1; x >= 0; x-- {
			cell := c.cells[y*c.w+x]
			if cell.set && cell.ch != 0 && cell.ch != ' ' {
				endX = x
				break
			}
		}
		if endX < 0 {
			out = append(out, "")
			continue
		}
		var b strings.Builder
		for x := 0; x <= endX; x++ {
			cell := c.cells[y*c.w+x]
			if !cell.set {
				b.WriteByte(' ')
				continue
			}
			if cell.ch == 0 {
				continue // trailing placeholder of wide rune
			}
			b.WriteString(cell.style.Render(string(cell.ch)))
		}
		out = append(out, b.String())
	}
	return strings.Join(out, "\n")
}

// ---------------------------------------------------------------------------
// Flowchart / Architecture Graph Parser & Layout Engine
// ---------------------------------------------------------------------------

type nodeShape int

const (
	shapeRect nodeShape = iota
	shapeRounded
	shapeStadium
	shapeDecision
	shapeDatabase
	shapeCircle
)

type edgeKind int

const (
	edgeSolid edgeKind = iota
	edgeDotted
	edgeThick
)

type mmNode struct {
	id         string
	label      string
	shape      nodeShape
	subgraphID string
	layer      int
	x, y, w, h int
}

type mmEdge struct {
	from   string
	to     string
	label  string
	kind   edgeKind
	bidir  bool
	noHead bool
}

type mmSubgraph struct {
	id    string
	title string
	nodes []string
}

type mmGraph struct {
	dir       string // "TD", "LR", "BT", "RL"
	nodes     []*mmNode
	nodeByID  map[string]*mmNode
	edges     []mmEdge
	subgraphs []*mmSubgraph
}

func (g *mmGraph) ensureNode(id, label string, shape nodeShape, hasShape bool, subgraphID string) *mmNode {
	if n, ok := g.nodeByID[id]; ok {
		if hasShape {
			n.label = label
			n.shape = shape
		}
		if n.subgraphID == "" && subgraphID != "" {
			n.subgraphID = subgraphID
		}
		return n
	}
	if label == "" {
		label = id
	}
	n := &mmNode{
		id:         id,
		label:      cleanMermaidLabel(label),
		shape:      shape,
		subgraphID: subgraphID,
	}
	g.nodeByID[id] = n
	g.nodes = append(g.nodes, n)
	return n
}

func cleanMermaidLabel(s string) string {
	s = strings.TrimSpace(s)
	s = strings.Trim(s, `"`)
	s = strings.ReplaceAll(s, "<br/>", "\n")
	s = strings.ReplaceAll(s, "<br>", "\n")
	s = strings.ReplaceAll(s, "<br />", "\n")
	s = strings.ReplaceAll(s, `\n`, "\n")
	return strings.TrimSpace(s)
}

func parseFlowchart(lines []string) *mmGraph {
	g := &mmGraph{
		dir:      "TD",
		nodeByID: make(map[string]*mmNode),
	}

	// Parse direction on header (`graph LR`, `flowchart TD`, etc.).
	fields := strings.Fields(lines[0])
	if len(fields) >= 2 {
		d := strings.ToUpper(fields[1])
		switch d {
		case "TD", "TB":
			g.dir = "TD"
		case "LR":
			g.dir = "LR"
		case "BT":
			g.dir = "BT"
		case "RL":
			g.dir = "RL"
		}
	}

	var sgStack []*mmSubgraph
	curSG := func() string {
		if len(sgStack) == 0 {
			return ""
		}
		return sgStack[len(sgStack)-1].id
	}

	for _, line := range lines[1:] {
		lower := strings.ToLower(line)
		// Ignore purely visual CSS directives.
		if strings.HasPrefix(lower, "classdef ") || strings.HasPrefix(lower, "class ") ||
			strings.HasPrefix(lower, "style ") || strings.HasPrefix(lower, "linkstyle ") ||
			strings.HasPrefix(lower, "click ") {
			continue
		}
		if strings.HasPrefix(lower, "direction ") {
			continue
		}

		// Subgraph open/close.
		if strings.HasPrefix(lower, "subgraph ") || lower == "subgraph" {
			sgID, sgTitle := parseSubgraphHeader(line)
			sg := &mmSubgraph{id: sgID, title: sgTitle}
			g.subgraphs = append(g.subgraphs, sg)
			sgStack = append(sgStack, sg)
			continue
		}
		if lower == "end" {
			if len(sgStack) > 0 {
				sgStack = sgStack[:len(sgStack)-1]
			}
			continue
		}

		// Try parsing a chained edge statement (`A[Client] -->|HTTP| B[API] --> C[(DB)]`).
		if parseEdgeChain(line, g, curSG()) {
			continue
		}

		// Standalone node declaration (`A[Web Server]`).
		if id, lbl, sh, hasSh, ok := parseNodeToken(line); ok {
			g.ensureNode(id, lbl, sh, hasSh, curSG())
		}
	}

	// Populate subgraph membership lists cleanly.
	sgByID := make(map[string]*mmSubgraph, len(g.subgraphs))
	for _, sg := range g.subgraphs {
		sgByID[sg.id] = sg
	}
	for _, n := range g.nodes {
		if sg, ok := sgByID[n.subgraphID]; ok {
			sg.nodes = append(sg.nodes, n.id)
		}
	}
	return g
}

func parseSubgraphHeader(line string) (id, title string) {
	rest := strings.TrimSpace(line[len("subgraph"):])
	if rest == "" {
		return "group", "Group"
	}
	// `subgraph Host["Host Machine (Trusted)"]`
	if idx := strings.IndexByte(rest, '['); idx > 0 && strings.HasSuffix(rest, "]") {
		id = strings.TrimSpace(rest[:idx])
		title = cleanMermaidLabel(rest[idx+1 : len(rest)-1])
		return id, title
	}
	title = cleanMermaidLabel(rest)
	id = strings.Fields(title)[0]
	return id, title
}

type arrowMatch struct {
	start, end int
	kind       edgeKind
	label      string
	bidir      bool
	noHead     bool
}

// findNextArrow finds the leftmost Mermaid flowchart edge operator outside brackets/quotes.
func findNextArrow(s string) (arrowMatch, bool) {
	inQuote := false
	brDepth := 0
	n := len(s)

	for i := 0; i < n; i++ {
		ch := s[i]
		if ch == '"' {
			inQuote = !inQuote
			continue
		}
		if inQuote {
			continue
		}
		if ch == '[' || ch == '(' || ch == '{' {
			brDepth++
			continue
		}
		if ch == ']' || ch == ')' || ch == '}' {
			if brDepth > 0 {
				brDepth--
			}
			continue
		}
		if brDepth > 0 {
			continue
		}

		// Labeled inline arrows: `-- label -->`, `-. label .->`, `== label ==>`
		if strings.HasPrefix(s[i:], "-- ") || strings.HasPrefix(s[i:], "-. ") || strings.HasPrefix(s[i:], "== ") {
			kind := edgeSolid
			endTok := "-->"
			if strings.HasPrefix(s[i:], "-.") {
				kind = edgeDotted
				endTok = ".->"
			} else if strings.HasPrefix(s[i:], "==") {
				kind = edgeThick
				endTok = "==>"
			}
			if closeIdx := strings.Index(s[i+3:], endTok); closeIdx >= 0 {
				lbl := strings.TrimSpace(s[i+3 : i+3+closeIdx])
				return arrowMatch{
					start: i,
					end:   i + 3 + closeIdx + len(endTok),
					kind:  kind,
					label: cleanMermaidLabel(lbl),
				}, true
			}
		}

		// Standard arrow tokens (longest first!).
		patterns := []struct {
			tok    string
			kind   edgeKind
			bidir  bool
			noHead bool
		}{
			{"<-->", edgeSolid, true, false},
			{"<-.->", edgeDotted, true, false},
			{"<==>", edgeThick, true, false},
			{"-.->", edgeDotted, false, false},
			{"===>", edgeThick, false, false},
			{"==>", edgeThick, false, false},
			{"--->", edgeSolid, false, false},
			{"-->", edgeSolid, false, false},
			{"-.-", edgeDotted, false, true},
			{"===", edgeThick, false, true},
			{"---", edgeSolid, false, true},
		}
		for _, p := range patterns {
			if strings.HasPrefix(s[i:], p.tok) {
				end := i + len(p.tok)
				lbl := ""
				// Check for immediate `|label|` right after the arrow!
				rest := strings.TrimLeft(s[end:], " ")
				ws := len(s[end:]) - len(rest)
				if strings.HasPrefix(rest, "|") {
					if closePipe := strings.IndexByte(rest[1:], '|'); closePipe >= 0 {
						lbl = cleanMermaidLabel(rest[1 : 1+closePipe])
						end = end + ws + 1 + closePipe + 1
					}
				}
				return arrowMatch{
					start:  i,
					end:    end,
					kind:   p.kind,
					label:  lbl,
					bidir:  p.bidir,
					noHead: p.noHead,
				}, true
			}
		}
	}
	return arrowMatch{}, false
}

func parseEdgeChain(line string, g *mmGraph, subgraphID string) bool {
	rest := line
	foundAny := false

	for {
		am, ok := findNextArrow(rest)
		if !ok {
			return foundAny
		}

		leftPart := strings.TrimSpace(rest[:am.start])
		leftGroup := parseNodeGroup(leftPart, g, subgraphID)
		if len(leftGroup) == 0 {
			return foundAny
		}
		foundAny = true
		rest = strings.TrimSpace(rest[am.end:])

		// Check if another arrow follows later in the chain.
		nextAm, hasMore := findNextArrow(rest)
		var rightPart string
		if hasMore {
			rightPart = strings.TrimSpace(rest[:nextAm.start])
		} else {
			rightPart = rest
		}
		rightGroup := parseNodeGroup(rightPart, g, subgraphID)
		for _, src := range leftGroup {
			for _, dst := range rightGroup {
				g.edges = append(g.edges, mmEdge{
					from:   src.id,
					to:     dst.id,
					label:  am.label,
					kind:   am.kind,
					bidir:  am.bidir,
					noHead: am.noHead,
				})
			}
		}
		if !hasMore {
			return true
		}
		rest = rightPart + " " + strings.TrimSpace(rest[nextAm.start:])
	}
}

func parseNodeGroup(part string, g *mmGraph, subgraphID string) []*mmNode {
	var out []*mmNode
	for _, tok := range strings.Split(part, "&") {
		if id, lbl, sh, hasSh, ok := parseNodeToken(strings.TrimSpace(tok)); ok {
			out = append(out, g.ensureNode(id, lbl, sh, hasSh, subgraphID))
		}
	}
	return out
}

func parseNodeToken(tok string) (id, label string, shape nodeShape, hasShape, ok bool) {
	tok = strings.TrimSpace(tok)
	if tok == "" {
		return "", "", shapeRect, false, false
	}
	// Strip optional `:::className` suffix.
	if idx := strings.Index(tok, ":::"); idx > 0 {
		tok = strings.TrimSpace(tok[:idx])
	}

	// Find first shape opener `[`, `(`, `{`.
	openIdx := strings.IndexAny(tok, "[({")
	if openIdx < 0 {
		// Bare node ID.
		id = strings.Fields(tok)[0]
		return id, id, shapeRect, false, id != ""
	}
	id = strings.TrimSpace(tok[:openIdx])
	if id == "" {
		return "", "", shapeRect, false, false
	}
	rest := strings.TrimSpace(tok[openIdx:])

	shapeDelims := []struct {
		open, close string
		shape       nodeShape
	}{
		{"([", "])", shapeStadium},
		{"[(", ")]", shapeDatabase},
		{"((", "))", shapeCircle},
		{"[[", "]]", shapeRect},
		{"{{", "}}", shapeDecision},
		{"[", "]", shapeRect},
		{"(", ")", shapeRounded},
		{"{", "}", shapeDecision},
	}
	for _, sd := range shapeDelims {
		if strings.HasPrefix(rest, sd.open) && strings.HasSuffix(rest, sd.close) && len(rest) >= len(sd.open)+len(sd.close) {
			inner := rest[len(sd.open) : len(rest)-len(sd.close)]
			return id, cleanMermaidLabel(inner), sd.shape, true, true
		}
	}
	return id, id, shapeRect, false, true
}

// parseStateDiagram maps `stateDiagram-v2` onto mmGraph cleanly!
func parseStateDiagram(lines []string) *mmGraph {
	g := &mmGraph{
		dir:      "TD",
		nodeByID: make(map[string]*mmNode),
	}
	stateID := func(raw string, isStart bool) (string, string, nodeShape) {
		raw = strings.TrimSpace(raw)
		if raw == "[*]" {
			if isStart {
				return "__start__", "● Start", shapeCircle
			}
			return "__end__", "◉ End", shapeCircle
		}
		return raw, raw, shapeRounded
	}

	for _, line := range lines {
		lower := strings.ToLower(line)
		if strings.HasPrefix(lower, "direction ") {
			d := strings.ToUpper(strings.TrimSpace(line[len("direction "):]))
			if d == "LR" || d == "TD" || d == "TB" {
				if d == "TB" {
					d = "TD"
				}
				g.dir = d
			}
			continue
		}
		if idx := strings.Index(line, "-->"); idx > 0 {
			left := strings.TrimSpace(line[:idx])
			right := strings.TrimSpace(line[idx+3:])
			lbl := ""
			if colon := strings.IndexByte(right, ':'); colon > 0 {
				lbl = strings.TrimSpace(right[colon+1:])
				right = strings.TrimSpace(right[:colon])
			}
			sid, slbl, ssh := stateID(left, true)
			did, dlbl, dsh := stateID(right, false)
			g.ensureNode(sid, slbl, ssh, true, "")
			g.ensureNode(did, dlbl, dsh, true, "")
			g.edges = append(g.edges, mmEdge{from: sid, to: did, label: lbl, kind: edgeSolid})
		}
	}
	return g
}

// assignLayers performs cycle-safe topological layering (longest path from roots).
func assignLayers(g *mmGraph) [][]*mmNode {
	inDeg := make(map[string]int, len(g.nodes))
	adj := make(map[string][]string, len(g.nodes))
	for _, n := range g.nodes {
		n.layer = 0
		inDeg[n.id] = 0
	}
	for _, e := range g.edges {
		if e.from == e.to {
			continue
		}
		adj[e.from] = append(adj[e.from], e.to)
		inDeg[e.to]++
	}

	// Kahn's topological sort with deterministic original order + graceful cycle break.
	visited := make(map[string]bool, len(g.nodes))
	var topo []*mmNode
	for len(topo) < len(g.nodes) {
		progressed := false
		for _, n := range g.nodes {
			if visited[n.id] || inDeg[n.id] > 0 {
				continue
			}
			visited[n.id] = true
			topo = append(topo, n)
			progressed = true
			for _, dst := range adj[n.id] {
				inDeg[dst]--
			}
		}
		if !progressed {
			// Cycle break: pick first unvisited node in declaration order.
			for _, n := range g.nodes {
				if !visited[n.id] {
					visited[n.id] = true
					topo = append(topo, n)
					for _, dst := range adj[n.id] {
						inDeg[dst]--
					}
					break
				}
			}
		}
	}

	// Assign longest-path layers forward along DAG edges only (ignore back-edges).
	topoPos := make(map[string]int, len(topo))
	for i, n := range topo {
		topoPos[n.id] = i
	}
	maxLayer := 0
	for _, n := range topo {
		for _, dst := range adj[n.id] {
			if topoPos[dst] > topoPos[n.id] {
				dn := g.nodeByID[dst]
				if dn.layer < n.layer+1 {
					dn.layer = n.layer + 1
					if dn.layer > maxLayer {
						maxLayer = dn.layer
					}
				}
			}
		}
	}

	layers := make([][]*mmNode, maxLayer+1)
	for _, n := range g.nodes {
		layers[n.layer] = append(layers[n.layer], n)
	}

	// Keep same-subgraph nodes grouped adjacently inside each layer for crisp trust-boundary boxes.
	if len(g.subgraphs) > 0 {
		sgOrder := make(map[string]int, len(g.subgraphs)+1)
		sgOrder[""] = len(g.subgraphs) + 1
		for i, sg := range g.subgraphs {
			sgOrder[sg.id] = i
		}
		for l := range layers {
			slices.SortStableFunc(layers[l], func(a, b *mmNode) int {
				return sgOrder[a.subgraphID] - sgOrder[b.subgraphID]
			})
		}
	}

	if g.dir == "BT" || g.dir == "RL" {
		slices.Reverse(layers)
	}
	return layers
}

func measureNodeBox(n *mmNode, maxBoxW int) (w, h int) {
	lines := strings.Split(n.label, "\n")
	maxLineW := 0
	for _, l := range lines {
		if lw := lipgloss.Width(strings.TrimSpace(l)); lw > maxLineW {
			maxLineW = lw
		}
	}
	w = max(8, min(maxBoxW, maxLineW+4))
	h = max(3, len(lines)+2)
	return w, h
}

func renderFlowchart(g *mmGraph, maxWidth int, th theme) string {
	layers := assignLayers(g)
	if len(layers) == 0 {
		return ""
	}

	// Decide orientation: try LR when requested; auto-reflow to TD if too wide for pane!
	reflowed := false
	if g.dir == "LR" || g.dir == "RL" {
		if out, ok := renderFlowchartLR(g, layers, maxWidth, th); ok {
			return out
		}
		reflowed = true
	}

	out := renderFlowchartTD(g, layers, maxWidth, th)
	if reflowed {
		out += "\n" + th.mmCaption.Render(fmt.Sprintf("(auto-reflowed LR→TD to fit %d cols)", maxWidth))
	}
	return out
}

func renderFlowchartLR(g *mmGraph, layers [][]*mmNode, maxWidth int, th theme) (string, bool) {
	colGap := 6
	rowGap := 2
	// Reserve extra gap when edges have labels between adjacent columns.
	colW := make([]int, len(layers))
	for c, layer := range layers {
		for _, n := range layer {
			n.w, n.h = measureNodeBox(n, 24)
			if n.w > colW[c] {
				colW[c] = n.w
			}
		}
	}

	// Check edge label widths between adjacent layers.
	gapW := make([]int, len(layers))
	for i := range gapW {
		gapW[i] = colGap
	}
	for _, e := range g.edges {
		src, dst := g.nodeByID[e.from], g.nodeByID[e.to]
		if src == nil || dst == nil || e.label == "" {
			continue
		}
		if dst.layer == src.layer+1 {
			needed := lipgloss.Width(e.label) + 4
			if needed > gapW[src.layer] {
				gapW[src.layer] = min(needed, 18)
			}
		}
	}

	padX := 1
	padY := 1
	if len(g.subgraphs) > 0 {
		padX = 3
		padY = 2
	}

	totalW := padX * 2
	for c := range layers {
		totalW += colW[c]
		if c < len(layers)-1 {
			totalW += gapW[c]
		}
	}
	if totalW > maxWidth {
		return "", false
	}

	// Compute max height across columns.
	maxColH := 0
	colHeights := make([]int, len(layers))
	for c, layer := range layers {
		h := 0
		for i, n := range layer {
			h += n.h
			if i < len(layer)-1 {
				h += rowGap
			}
		}
		colHeights[c] = h
		if h > maxColH {
			maxColH = h
		}
	}
	totalH := maxColH + padY*2 + 2

	// Position nodes column-by-column, vertically centered.
	curX := padX
	for c, layer := range layers {
		curY := padY + (maxColH-colHeights[c])/2
		for _, n := range layer {
			n.x = curX + (colW[c]-n.w)/2
			n.y = curY
			curY += n.h + rowGap
		}
		curX += colW[c] + gapW[c]
	}

	rounded := th.border == lipgloss.RoundedBorder()
	canvas := newMMCanvas(totalW, totalH, rounded)

	// 1. Subgraph trust-boundary frames (drawn behind boxes).
	drawSubgraphsOnCanvas(canvas, g, th)

	// 2. Draw edges (dotted first, then solid, then thick so primary links stay crisp).
	edgeOrder := make([]mmEdge, len(g.edges))
	copy(edgeOrder, g.edges)
	slices.SortStableFunc(edgeOrder, func(a, b mmEdge) int {
		rank := func(k edgeKind) int {
			switch k {
			case edgeDotted:
				return 0
			case edgeSolid:
				return 1
			default:
				return 2
			}
		}
		return rank(a.kind) - rank(b.kind)
	})
	for _, e := range edgeOrder {
		src, dst := g.nodeByID[e.from], g.nodeByID[e.to]
		if src == nil || dst == nil || src == dst {
			continue
		}
		sy := src.y + src.h/2
		dy := dst.y + dst.h/2
		if dst.x >= src.x+src.w {
			sx := src.x + src.w
			dx := dst.x - 1
			midX := (sx + dx) / 2
			canvas.drawHLine(sx, midX, sy, e.kind, th.mmEdge)
			if sy != dy {
				canvas.drawVLine(midX, sy, dy, e.kind, th.mmEdge)
			}
			canvas.drawHLine(midX, dx, dy, e.kind, th.mmEdge)
			if !e.noHead {
				canvas.setChar(dx, dy, '▶', th.mmEdge)
			}
			if e.bidir {
				canvas.setChar(sx, sy, '◀', th.mmEdge)
			}
			if e.label != "" {
				lbl := truncateDisplayWidth(e.label, max(4, dx-sx-2))
				lx := sx + max(1, (dx-sx-lipgloss.Width(lbl))/2)
				ly := sy - 1
				if sy != dy {
					ly = (sy + dy) / 2
				}
				canvas.drawText(lx, max(0, ly), lbl, th.mmEdgeLabel)
			}
		} else {
			// Back-edge routed cleanly along bottom margin.
			by := totalH - 1
			sx := src.x + src.w/2
			dx := dst.x + dst.w/2
			canvas.drawVLine(sx, src.y+src.h, by, e.kind, th.mmEdge)
			canvas.drawHLine(sx, dx, by, e.kind, th.mmEdge)
			canvas.drawVLine(dx, dst.y+dst.h, by, e.kind, th.mmEdge)
			if !e.noHead {
				canvas.setChar(dx, dst.y+dst.h, '▲', th.mmEdge)
			}
		}
	}

	// 3. Draw node boxes on top so borders & labels stay razor-sharp.
	for _, n := range g.nodes {
		canvas.drawBox(n.x, n.y, n.w, n.h, n.shape, n.label, th)
	}

	return canvas.render(maxWidth), true
}

func renderFlowchartTD(g *mmGraph, layers [][]*mmNode, maxWidth int, th theme) string {
	hasSubgraphs := len(g.subgraphs) > 0
	padX := 1
	if hasSubgraphs {
		padX = 3
	}
	availW := max(18, maxWidth-padX*2)
	nodeGapX := 4
	layerGapY := 3

	// Build cleanly separated visual rows:
	// When subgraphs exist, lay out each subgraph tier completely before starting the next
	// subgraph so trust-boundary frames NEVER overlap and cross-subgraph edges sit cleanly
	// in the corridor between frames!
	var visualRows [][]*mmNode
	appendTierLayers := func(tierLayers [][]*mmNode) {
		for _, layer := range tierLayers {
			if len(layer) == 0 {
				continue
			}
			maxBoxW := max(12, min(30, availW))
			if len(layer) > 1 {
				maxBoxW = max(12, min(26, (availW-nodeGapX*(len(layer)-1))/min(len(layer), 3)))
			}
			var curRow []*mmNode
			curW := 0
			for _, n := range layer {
				n.w, n.h = measureNodeBox(n, maxBoxW)
				addW := n.w
				if len(curRow) > 0 {
					addW += nodeGapX
				}
				if len(curRow) > 0 && curW+addW > availW {
					visualRows = append(visualRows, curRow)
					curRow = []*mmNode{n}
					curW = n.w
				} else {
					curRow = append(curRow, n)
					curW += addW
				}
			}
			if len(curRow) > 0 {
				visualRows = append(visualRows, curRow)
			}
		}
	}

	if hasSubgraphs {
		// Group nodes into ordered tiers: each declared subgraph in order, plus any ungrouped nodes.
		var tierKeys []string
		seenTier := make(map[string]bool)
		// Any ungrouped root nodes appearing before subgraphs go first.
		for _, n := range g.nodes {
			if n.subgraphID == "" && !seenTier[""] {
				tierKeys = append(tierKeys, "")
				seenTier[""] = true
				break
			}
		}
		for _, sg := range g.subgraphs {
			if len(sg.nodes) > 0 && !seenTier[sg.id] {
				tierKeys = append(tierKeys, sg.id)
				seenTier[sg.id] = true
			}
		}
		for _, tk := range tierKeys {
			var tierLayers [][]*mmNode
			for _, layer := range layers {
				var subset []*mmNode
				for _, n := range layer {
					if n.subgraphID == tk {
						subset = append(subset, n)
					}
				}
				if len(subset) > 0 {
					tierLayers = append(tierLayers, subset)
				}
			}
			appendTierLayers(tierLayers)
		}
	} else {
		appendTierLayers(layers)
	}

	// Calculate total height and center each visual row horizontally inside maxWidth.
	// Leave a generous 4-row cross-subgraph corridor between distinct subgraph frames so
	// trust-boundary titles and cross-boundary edge labels NEVER collide!
	curY := 1
	if hasSubgraphs {
		curY = 2
	}
	prevSG := ""
	for rIdx, row := range visualRows {
		rowSG := ""
		if len(row) > 0 {
			rowSG = row[0].subgraphID
		}
		if rIdx > 0 && hasSubgraphs && rowSG != prevSG {
			curY += 3 // extra corridor for previous bottom border + edge label + next top border/title
		}
		rowMaxH := 3
		rowW := 0
		for i, n := range row {
			if n.h > rowMaxH {
				rowMaxH = n.h
			}
			rowW += n.w
			if i < len(row)-1 {
				rowW += nodeGapX
			}
		}
		startX := padX + max(0, (availW-rowW)/2)
		cx := startX
		for _, n := range row {
			n.x = cx
			n.y = curY
			cx += n.w + nodeGapX
		}
		curY += rowMaxH + layerGapY
		prevSG = rowSG
	}

	totalH := curY + 2
	rounded := th.border == lipgloss.RoundedBorder()
	canvas := newMMCanvas(maxWidth, totalH, rounded)

	// 1. Subgraph trust-boundary frames (record title row Y so edge labels never overwrite titles!).
	sgTitleRows := drawSubgraphsOnCanvas(canvas, g, th)

	// 2. Orthogonal top-down edges (and cycle back-edges).
	var labelAnnotations []string
	for eIdx, e := range g.edges {
		src, dst := g.nodeByID[e.from], g.nodeByID[e.to]
		if src == nil || dst == nil || src == dst {
			continue
		}
		sx := src.x + src.w/2
		dx := dst.x + dst.w/2

		if dst.y > src.y {
			// Normal downward edge.
			sy := src.y + src.h
			dy := dst.y - 1
			midY := sy + (dy-sy)/2
			if midY < sy {
				midY = sy
			}
			// If crossing into a different subgraph, place horizontal turn & label cleanly in the corridor
			// right above the destination subgraph's top border!
			if src.subgraphID != dst.subgraphID && dst.subgraphID != "" {
				corridorY := dst.y - 3
				if corridorY > sy && corridorY < dy {
					midY = corridorY
				}
			}
			canvas.drawVLine(sx, sy, midY, e.kind, th.mmEdge)
			if sx != dx {
				canvas.drawHLine(sx, dx, midY, e.kind, th.mmEdge)
			}
			canvas.drawVLine(dx, midY, dy, e.kind, th.mmEdge)
			if !e.noHead {
				canvas.setChar(dx, dy, '▼', th.mmEdge)
			}
			if e.bidir {
				canvas.setChar(sx, sy, '▲', th.mmEdge)
			}
			if e.label != "" {
				lbl := " " + truncateDisplayWidth(e.label, max(8, maxWidth/2)) + " "
				lx := (sx+dx)/2 - lipgloss.Width(lbl)/2
				lx = clampInt(lx, 1, max(1, maxWidth-lipgloss.Width(lbl)-1))
				labelY := midY
				if sgTitleRows[labelY] && labelY-1 > sy {
					labelY--
				}
				if dy-sy >= 2 && !sgTitleRows[labelY] {
					canvas.drawText(lx, labelY, lbl, th.mmEdgeLabel)
				} else {
					labelAnnotations = append(labelAnnotations, fmt.Sprintf("%s → %s: %s", firstLine(src.label), firstLine(dst.label), e.label))
				}
			}
		} else if dst.y == src.y {
			// Same-row horizontal edge.
			my := src.y + src.h/2
			if dst.x > src.x {
				canvas.drawHLine(src.x+src.w, dst.x-1, my, e.kind, th.mmEdge)
				if !e.noHead {
					canvas.setChar(dst.x-1, my, '▶', th.mmEdge)
				}
				if e.bidir {
					canvas.setChar(src.x+src.w, my, '◀', th.mmEdge)
				}
			} else {
				canvas.drawHLine(dst.x+dst.w, src.x-1, my, e.kind, th.mmEdge)
				if !e.noHead {
					canvas.setChar(dst.x+dst.w, my, '◀', th.mmEdge)
				}
				if e.bidir {
					canvas.setChar(src.x-1, my, '▶', th.mmEdge)
				}
			}
			if e.label != "" {
				labelAnnotations = append(labelAnnotations, fmt.Sprintf("%s → %s: %s", firstLine(src.label), firstLine(dst.label), e.label))
			}
		} else {
			// Back-edge (cycle): route cleanly along right gutter!
			gx := min(maxWidth-1, max(src.x+src.w, dst.x+dst.w)+2+(eIdx%2))
			sy := src.y + src.h/2
			dy := dst.y + dst.h/2
			canvas.drawHLine(src.x+src.w, gx, sy, e.kind, th.mmEdge)
			canvas.drawVLine(gx, dy, sy, e.kind, th.mmEdge)
			canvas.drawHLine(dst.x+dst.w, gx, dy, e.kind, th.mmEdge)
			if !e.noHead {
				canvas.setChar(dst.x+dst.w, dy, '◀', th.mmEdge)
			}
			if e.label != "" {
				labelAnnotations = append(labelAnnotations, fmt.Sprintf("%s ↩ %s: %s", firstLine(src.label), firstLine(dst.label), e.label))
			}
		}
	}

	// 3. Draw node boxes on top so borders & labels remain crisp.
	for _, n := range g.nodes {
		canvas.drawBox(n.x, n.y, n.w, n.h, n.shape, n.label, th)
	}

	rendered := canvas.render(maxWidth)
	if len(labelAnnotations) > 0 {
		rendered += "\n" + th.mmCaption.Render("Edges: "+strings.Join(labelAnnotations, " • "))
	}
	return rendered
}

func drawSubgraphsOnCanvas(canvas *mmCanvas, g *mmGraph, th theme) map[int]bool {
	titleRows := make(map[int]bool, len(g.subgraphs))
	for _, sg := range g.subgraphs {
		if len(sg.nodes) == 0 {
			continue
		}
		minX, minY := canvas.w, canvas.h
		maxX, maxY := 0, 0
		for _, id := range sg.nodes {
			n := g.nodeByID[id]
			if n == nil {
				continue
			}
			if n.x < minX {
				minX = n.x
			}
			if n.y < minY {
				minY = n.y
			}
			if n.x+n.w > maxX {
				maxX = n.x + n.w
			}
			if n.y+n.h > maxY {
				maxY = n.y + n.h
			}
		}
		if maxX <= minX || maxY <= minY {
			continue
		}
		fx := max(0, minX-2)
		fy := max(0, minY-2)
		fw := min(canvas.w-fx, (maxX-minX)+4)
		fh := min(canvas.h-fy, (maxY-minY)+3)
		// Ensure title fits comfortably inside the subgraph header bar (centered around nodes!).
		minTitleW := lipgloss.Width(sg.title) + 6
		if fw < minTitleW {
			extra := minTitleW - fw
			fx = max(0, fx-extra/2)
			fw = min(canvas.w-fx, minTitleW)
		}
		titleRows[fy] = true
		canvas.drawSubgraphFrame(fx, fy, fw, fh, sg.title, th)
	}
	return titleRows
}

func firstLine(s string) string {
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		return s[:idx]
	}
	return s
}

// ---------------------------------------------------------------------------
// Sequence Diagram Parser & Renderer (Lifelines + Compact Narrow Fallback)
// ---------------------------------------------------------------------------

type seqParticipant struct {
	id    string
	label string
	actor bool
}

type seqEventKind int

const (
	seqMessage seqEventKind = iota
	seqNote
	seqFrameStart
	seqFrameElse
	seqFrameEnd
)

type seqEvent struct {
	kind   seqEventKind
	from   string
	to     string
	text   string
	dashed bool
}

type seqDiagram struct {
	participants []*seqParticipant
	byID         map[string]*seqParticipant
	events       []seqEvent
}

func (d *seqDiagram) ensure(id, label string, actor bool) *seqParticipant {
	if p, ok := d.byID[id]; ok {
		if label != "" && label != id {
			p.label = label
		}
		if actor {
			p.actor = true
		}
		return p
	}
	if label == "" {
		label = id
	}
	p := &seqParticipant{id: id, label: label, actor: actor}
	d.byID[id] = p
	d.participants = append(d.participants, p)
	return p
}

func parseSequenceDiagram(lines []string) *seqDiagram {
	d := &seqDiagram{byID: make(map[string]*seqParticipant)}

	for _, line := range lines {
		lower := strings.ToLower(line)
		switch {
		case strings.HasPrefix(lower, "participant "), strings.HasPrefix(lower, "actor "):
			isActor := strings.HasPrefix(lower, "actor ")
			rest := strings.TrimSpace(line[strings.IndexByte(line, ' ')+1:])
			id, lbl := rest, rest
			if asIdx := strings.Index(strings.ToLower(rest), " as "); asIdx > 0 {
				id = strings.TrimSpace(rest[:asIdx])
				lbl = strings.TrimSpace(rest[asIdx+4:])
			}
			d.ensure(id, cleanMermaidLabel(lbl), isActor)

		case strings.HasPrefix(lower, "note "):
			if colon := strings.IndexByte(line, ':'); colon > 0 {
				txt := strings.TrimSpace(line[colon+1:])
				target := strings.TrimSpace(line[5:colon])
				d.events = append(d.events, seqEvent{kind: seqNote, from: target, text: cleanMermaidLabel(txt)})
			}

		case strings.HasPrefix(lower, "loop "), strings.HasPrefix(lower, "alt "), strings.HasPrefix(lower, "opt "), strings.HasPrefix(lower, "par "):
			d.events = append(d.events, seqEvent{kind: seqFrameStart, text: line})

		case strings.HasPrefix(lower, "else"):
			d.events = append(d.events, seqEvent{kind: seqFrameElse, text: line})

		case lower == "end":
			d.events = append(d.events, seqEvent{kind: seqFrameEnd})

		default:
			if ev, ok := parseSeqMessage(line, d); ok {
				d.events = append(d.events, ev)
			}
		}
	}
	return d
}

func parseSeqMessage(line string, d *seqDiagram) (seqEvent, bool) {
	arrows := []struct {
		tok    string
		dashed bool
	}{
		{"-->>+", true}, {"-->>-", true}, {"-->>", true},
		{"-->+", true}, {"-->-", true}, {"-->", true},
		{"--x", true}, {"--)", true},
		{"->>+", false}, {"->>-", false}, {"->>", false},
		{"->+", false}, {"->-", false}, {"->", false},
		{"-x", false}, {"-)", false},
	}
	for _, a := range arrows {
		if idx := strings.Index(line, a.tok); idx > 0 {
			from := strings.TrimSpace(line[:idx])
			rest := strings.TrimSpace(line[idx+len(a.tok):])
			to := rest
			msg := ""
			if colon := strings.IndexByte(rest, ':'); colon > 0 {
				to = strings.TrimSpace(rest[:colon])
				msg = strings.TrimSpace(rest[colon+1:])
			}
			if from == "" || to == "" {
				return seqEvent{}, false
			}
			d.ensure(from, from, false)
			d.ensure(to, to, false)
			return seqEvent{
				kind:   seqMessage,
				from:   from,
				to:     to,
				text:   cleanMermaidLabel(msg),
				dashed: a.dashed,
			}, true
		}
	}
	return seqEvent{}, false
}

func renderSequenceDiagram(d *seqDiagram, maxWidth int, th theme) string {
	numP := len(d.participants)
	if numP == 0 {
		return ""
	}

	// If too many participants to space lifelines cleanly (>=12 cols/participant),
	// fall back to a crisp numbered vertical protocol trace!
	if numP*12 > maxWidth || numP > 6 {
		return renderSequenceCompact(d, maxWidth, th)
	}

	// Allocate equal columns across maxWidth.
	colSpan := maxWidth / numP
	boxW := min(colSpan-2, 18)
	if boxW < 8 {
		return renderSequenceCompact(d, maxWidth, th)
	}
	centers := make([]int, numP)
	idxByID := make(map[string]int, numP)
	for i, p := range d.participants {
		centers[i] = i*colSpan + colSpan/2
		idxByID[p.id] = i
	}

	// Pre-compute total height: header boxes (3) + 1 + events (2-3 rows each) + bottom line (1).
	totalH := 5
	for _, ev := range d.events {
		switch ev.kind {
		case seqMessage:
			totalH += 3
		case seqNote:
			totalH += 3
		default:
			totalH += 2
		}
	}

	rounded := th.border == lipgloss.RoundedBorder()
	canvas := newMMCanvas(maxWidth, totalH, rounded)

	// 1. Draw vertical lifelines first so arrows/notes overlay cleanly.
	for _, cx := range centers {
		for y := 3; y < totalH-1; y++ {
			canvas.setChar(cx, y, '│', th.mmLifeline)
		}
	}

	// 2. Draw participant header boxes.
	for i, p := range d.participants {
		lbl := p.label
		if p.actor {
			lbl = "☺ " + lbl
		}
		bx := clampInt(centers[i]-boxW/2, 0, max(0, maxWidth-boxW))
		sh := shapeRect
		if p.actor {
			sh = shapeRounded
		}
		canvas.drawBox(bx, 0, boxW, 3, sh, lbl, th)
	}

	// 3. Draw messages, notes, and loop/alt frames down the lifelines.
	curY := 4
	for _, ev := range d.events {
		switch ev.kind {
		case seqMessage:
			fi, ok1 := idxByID[ev.from]
			ti, ok2 := idxByID[ev.to]
			if !ok1 || !ok2 {
				continue
			}
			fx, tx := centers[fi], centers[ti]
			if fi == ti {
				// Self-call arrow.
				lbl := truncatePlain(ev.text, max(8, maxWidth-fx-4))
				canvas.drawText(fx+2, curY, lbl, th.mmEdgeLabel)
				canvas.drawText(fx, curY+1, "├─▶ (self)", th.mmEdge)
				curY += 3
				continue
			}

			leftX, rightX := min(fx, tx), max(fx, tx)
			span := rightX - leftX
			lbl := truncatePlain(ev.text, max(6, span-2))
			lblX := leftX + max(1, (span-lipgloss.Width(lbl))/2)
			canvas.drawText(lblX, curY, lbl, th.mmEdgeLabel)

			lineCh := '─'
			if ev.dashed {
				lineCh = '┄'
			}
			for x := leftX + 1; x < rightX; x++ {
				canvas.setChar(x, curY+1, lineCh, th.mmEdge)
			}
			if fx < tx {
				canvas.setChar(fx, curY+1, '├', th.mmEdge)
				canvas.setChar(tx-1, curY+1, '▶', th.mmEdge)
			} else {
				canvas.setChar(fx, curY+1, '┤', th.mmEdge)
				canvas.setChar(tx+1, curY+1, '◀', th.mmEdge)
			}
			curY += 3

		case seqNote:
			noteTxt := " " + truncatePlain(ev.text, max(10, maxWidth-6)) + " "
			nw := lipgloss.Width(noteTxt) + 2
			nx := max(0, (maxWidth-nw)/2)
			canvas.setChar(nx, curY, '╭', th.mmNoteBorder)
			for x := nx + 1; x < nx+nw-1; x++ {
				canvas.setChar(x, curY, '─', th.mmNoteBorder)
				canvas.setChar(x, curY+2, '─', th.mmNoteBorder)
			}
			canvas.setChar(nx+nw-1, curY, '╮', th.mmNoteBorder)
			canvas.setChar(nx, curY+1, '│', th.mmNoteBorder)
			canvas.drawText(nx+1, curY+1, noteTxt, th.mmNoteText)
			canvas.setChar(nx+nw-1, curY+1, '│', th.mmNoteBorder)
			canvas.setChar(nx, curY+2, '╰', th.mmNoteBorder)
			canvas.setChar(nx+nw-1, curY+2, '╯', th.mmNoteBorder)
			curY += 3

		case seqFrameStart:
			lbl := "┌─ " + truncatePlain(ev.text, max(8, maxWidth-6)) + " "
			canvas.drawText(0, curY, lbl, th.mmSubgraphTitle)
			for x := lipgloss.Width(lbl); x < maxWidth-1; x++ {
				canvas.setChar(x, curY, '─', th.mmSubgraphBorder)
			}
			curY += 2

		case seqFrameElse:
			lbl := "├─ " + truncatePlain(ev.text, max(8, maxWidth-6)) + " "
			canvas.drawText(0, curY, lbl, th.mmSubgraphTitle)
			for x := lipgloss.Width(lbl); x < maxWidth-1; x++ {
				canvas.setChar(x, curY, '┄', th.mmSubgraphBorder)
			}
			curY += 2

		case seqFrameEnd:
			canvas.setChar(0, curY, '└', th.mmSubgraphBorder)
			for x := 1; x < maxWidth-1; x++ {
				canvas.setChar(x, curY, '─', th.mmSubgraphBorder)
			}
			curY += 2
		}
	}

	return canvas.render(maxWidth)
}

func renderSequenceCompact(d *seqDiagram, maxWidth int, th theme) string {
	var lines []string
	var names []string
	for _, p := range d.participants {
		names = append(names, p.label)
	}
	lines = append(lines, th.mmSubgraphTitle.Render("Sequence: ")+th.mmBoxText.Render(truncatePlain(strings.Join(names, " • "), max(12, maxWidth-10))))
	step := 0
	for _, ev := range d.events {
		switch ev.kind {
		case seqMessage:
			step++
			arrow := "──▶"
			if ev.dashed {
				arrow = "┄┄▶"
			}
			fromLbl := d.byID[ev.from].label
			toLbl := d.byID[ev.to].label
			row := fmt.Sprintf("%2d. %s %s %s: %s", step,
				th.mmBoxText.Render(fromLbl),
				th.mmEdge.Render(arrow),
				th.mmBoxText.Render(toLbl),
				th.mmEdgeLabel.Render(ev.text),
			)
			lines = append(lines, wrapStyledLine(row, maxWidth)...)
		case seqNote:
			lines = append(lines, wrapStyledLine(th.mmNoteText.Render("    Note: "+ev.text), maxWidth)...)
		case seqFrameStart, seqFrameElse:
			lines = append(lines, th.mmSubgraphTitle.Render("  ▸ "+ev.text))
		}
	}
	return strings.Join(lines, "\n")
}

// Compile-time check that utf8 is available if needed for future helpers.
var _ = utf8.RuneError
