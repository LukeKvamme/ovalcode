package tui

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"charm.land/lipgloss/v2"
	"charm.land/lipgloss/v2/table"
)

// codeBlockAction describes a clickable header button inside one rendered fenced code block.
type codeBlockAction struct {
	kind   hitActionKind
	x0, x1 int // inclusive display columns on the block header line
}

// codeBlockMeta captures lossless source and hit coordinates for one fenced code block.
type codeBlockMeta struct {
	key     string
	lang    string
	code    string
	line    int // 0-indexed line relative to the rendered markdown output
	actions []codeBlockAction
}

type mdRenderCtx struct {
	entryID       uint64
	nextCodeIdx   int
	collapsedCode map[string]bool
	codeBlocks    []codeBlockMeta
}

// renderMarkdown formats Markdown text (headings, lists, blockquotes, inline styles,
// syntax-highlighted fenced code blocks, proportional word-wrapped Unicode tables with
// narrow card fallback, and Mermaid diagrams) strictly fitted to <= width columns.
// Raw source in viewEntry.text is never modified so /copy and JSONL stay lossless.
func renderMarkdown(src string, width int, th theme, streaming bool) string {
	out, _ := renderMarkdownWithMeta(src, width, th, streaming, 0, nil)
	return out
}

func renderMarkdownWithMeta(src string, width int, th theme, streaming bool, entryID uint64, collapsedCode map[string]bool) (string, []codeBlockMeta) {
	if width < 16 {
		width = 16
	}
	normalized := strings.ReplaceAll(src, "\r\n", "\n")
	if strings.TrimSpace(normalized) == "" {
		return "", nil
	}
	lines := strings.Split(normalized, "\n")
	ctx := &mdRenderCtx{
		entryID:       entryID,
		collapsedCode: collapsedCode,
	}
	blocks := renderMarkdownLinesWithCtx(lines, width, th, streaming, 0, ctx, 0)
	return strings.Join(blocks, "\n\n"), ctx.codeBlocks
}

func renderMarkdownLinesWithCtx(lines []string, width int, th theme, streaming bool, depth int, ctx *mdRenderCtx, lineBase int) []string {
	var blocks []string
	curLine := lineBase
	n := len(lines)
	i := 0

	appendBlock := func(blk string) {
		if len(blocks) > 0 {
			curLine++ // blank separator line from "\n\n"
		}
		blocks = append(blocks, blk)
		curLine += strings.Count(blk, "\n") + 1
	}

	for i < n {
		line := lines[i]
		trimmed := strings.TrimSpace(line)

		// Skip blank lines between blocks.
		if trimmed == "" {
			i++
			continue
		}

		// 1. Fenced code block (``` or ~~~).
		if ch, fLen, info, ok := matchFenceOpen(strings.TrimLeft(line, " \t")); ok {
			start := i + 1
			end := start
			closed := false
			for end < n {
				if isFenceClose(strings.TrimLeft(lines[end], " \t"), ch, fLen) {
					closed = true
					break
				}
				end++
			}
			codeBody := strings.Join(lines[start:end], "\n")
			lang := ""
			if fields := strings.Fields(info); len(fields) > 0 {
				lang = strings.ToLower(fields[0])
			}
			blockLine := curLine
			if len(blocks) > 0 {
				blockLine++ // "\n\n" separator precedes this block
			}
			blk, meta := renderCodeBlockWithMeta(codeBody, lang, closed, streaming, width, th, ctx, blockLine)
			if meta != nil {
				ctx.codeBlocks = append(ctx.codeBlocks, *meta)
			}
			appendBlock(blk)
			if closed {
				i = end + 1
			} else {
				i = n
			}
			continue
		}

		// 2. ATX Heading (# .. ######).
		if lvl, text, ok := parseHeading(trimmed); ok {
			appendBlock(renderHeading(lvl, text, width, th))
			i++
			continue
		}

		// 3. Horizontal rule (---, ***, ___).
		if isHorizontalRule(trimmed) {
			ruleW := min(width, max(16, width-2))
			appendBlock(th.mdHR.Render(strings.Repeat("─", ruleW)))
			i++
			continue
		}

		// 4. GFM Pipe Table (header row + delimiter row + 0+ body rows).
		if i+1 < n && isTableDelimiterRow(lines[i+1]) && strings.Contains(line, "|") {
			tbl, nextIdx := parseMarkdownTable(lines, i)
			if tbl != nil {
				appendBlock(renderMarkdownTable(tbl, width, th))
				i = nextIdx
				continue
			}
		}

		// 5. Blockquote (`> ...`), recursively rendered.
		if strings.HasPrefix(strings.TrimLeft(line, " \t"), ">") && depth < 4 {
			var qLines []string
			for i < n {
				lt := strings.TrimLeft(lines[i], " \t")
				if !strings.HasPrefix(lt, ">") {
					break
				}
				inner := strings.TrimPrefix(lt, ">")
				if strings.HasPrefix(inner, " ") {
					inner = inner[1:]
				}
				qLines = append(qLines, inner)
				i++
			}
			innerW := max(12, width-2)
			qBase := curLine
			if len(blocks) > 0 {
				qBase++
			}
			qBlockStart := len(ctx.codeBlocks)
			innerBlocks := renderMarkdownLinesWithCtx(qLines, innerW, th, streaming, depth+1, ctx, qBase)
			for ci := qBlockStart; ci < len(ctx.codeBlocks); ci++ {
				for ai := range ctx.codeBlocks[ci].actions {
					ctx.codeBlocks[ci].actions[ai].x0 += 2
					ctx.codeBlocks[ci].actions[ai].x1 += 2
				}
			}
			bar := th.mdQuoteBar.Render("┃ ")
			var outLines []string
			for bIdx, blk := range innerBlocks {
				if bIdx > 0 {
					outLines = append(outLines, th.mdQuoteBar.Render("┃"))
				}
				for _, rl := range strings.Split(blk, "\n") {
					outLines = append(outLines, bar+rl)
				}
			}
			appendBlock(strings.Join(outLines, "\n"))
			continue
		}

		// 6. List block (unordered, checklist, ordered) with hanging indent.
		if _, _, ok := parseListItem(line); ok {
			var listLines []string
			for i < n {
				if strings.TrimSpace(lines[i]) == "" {
					// Peek ahead: keep tight lists together if next non-empty line is also a list item.
					if i+1 < n {
						if _, _, nextOK := parseListItem(lines[i+1]); nextOK {
							listLines = append(listLines, "")
							i++
							continue
						}
					}
					break
				}
				if indent, item, ok := parseListItem(lines[i]); ok {
					listLines = append(listLines, renderListItem(indent, item, width, th))
					i++
					continue
				}
				// Indented continuation line belonging to previous list item.
				if strings.HasPrefix(lines[i], "  ") || strings.HasPrefix(lines[i], "\t") {
					cont := strings.TrimSpace(lines[i])
					styled := renderInline(cont, th)
					for _, wl := range wrapStyledLine(styled, max(12, width-4)) {
						listLines = append(listLines, "    "+wl)
					}
					i++
					continue
				}
				break
			}
			appendBlock(strings.Join(listLines, "\n"))
			continue
		}

		// 7. Paragraph: collect contiguous non-block lines.
		var paraLines []string
		for i < n {
			cur := lines[i]
			ct := strings.TrimSpace(cur)
			if ct == "" {
				break
			}
			if _, _, _, ok := matchFenceOpen(strings.TrimLeft(cur, " \t")); ok {
				break
			}
			if _, _, ok := parseHeading(ct); ok {
				break
			}
			if isHorizontalRule(ct) {
				break
			}
			if strings.HasPrefix(strings.TrimLeft(cur, " \t"), ">") {
				break
			}
			if _, _, ok := parseListItem(cur); ok {
				break
			}
			if i+1 < n && isTableDelimiterRow(lines[i+1]) && strings.Contains(cur, "|") {
				break
			}
			paraLines = append(paraLines, cur)
			i++
		}
		appendBlock(renderParagraph(paraLines, width, th))
	}

	return blocks
}

func parseHeading(trimmed string) (level int, text string, ok bool) {
	i := 0
	for i < len(trimmed) && i < 6 && trimmed[i] == '#' {
		i++
	}
	if i == 0 || i >= len(trimmed) || trimmed[i] != ' ' {
		return 0, "", false
	}
	body := strings.TrimSpace(trimmed[i+1:])
	body = strings.TrimRight(body, " #")
	return i, body, true
}

func renderHeading(level int, text string, width int, th theme) string {
	var st lipgloss.Style
	switch level {
	case 1:
		st = th.mdH1
	case 2:
		st = th.mdH2
	case 3:
		st = th.mdH3
	default:
		st = th.mdH4
	}
	rendered := renderInlineWithBase(text, th, st)
	wrapped := wrapStyledLine(rendered, width)
	switch level {
	case 1:
		ulW := min(width, max(8, lipgloss.Width(wrapped[0])))
		return strings.Join(wrapped, "\n") + "\n" + th.mdH1.Render(strings.Repeat("━", ulW))
	case 2:
		ulW := min(width, max(6, lipgloss.Width(wrapped[0])))
		return strings.Join(wrapped, "\n") + "\n" + th.mdHR.Render(strings.Repeat("─", ulW))
	default:
		return strings.Join(wrapped, "\n")
	}
}

func isHorizontalRule(trimmed string) bool {
	if len(trimmed) < 3 {
		return false
	}
	var ch byte
	count := 0
	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		if c == ' ' || c == '\t' {
			continue
		}
		if c != '-' && c != '*' && c != '_' {
			return false
		}
		if ch == 0 {
			ch = c
		} else if c != ch {
			return false
		}
		count++
	}
	return count >= 3
}

type mdListItem struct {
	ordered  bool
	numLabel string
	check    int // 0=none, 1=unchecked, 2=checked
	text     string
}

func parseListItem(line string) (indent int, item mdListItem, ok bool) {
	i := 0
	for i < len(line) {
		if line[i] == ' ' {
			indent++
			i++
		} else if line[i] == '\t' {
			indent += 2
			i++
		} else {
			break
		}
	}
	rest := line[i:]
	if len(rest) >= 2 && (rest[0] == '-' || rest[0] == '*' || rest[0] == '+') && rest[1] == ' ' {
		body := strings.TrimSpace(rest[2:])
		check := 0
		if strings.HasPrefix(body, "[ ] ") {
			check = 1
			body = strings.TrimSpace(body[4:])
		} else if strings.HasPrefix(body, "[x] ") || strings.HasPrefix(body, "[X] ") {
			check = 2
			body = strings.TrimSpace(body[4:])
		}
		return indent, mdListItem{ordered: false, check: check, text: body}, true
	}

	// Ordered list: `1. text` or `12) text`.
	j := 0
	for j < len(rest) && j < 4 && rest[j] >= '0' && rest[j] <= '9' {
		j++
	}
	if j > 0 && j+1 < len(rest) && (rest[j] == '.' || rest[j] == ')') && rest[j+1] == ' ' {
		return indent, mdListItem{
			ordered:  true,
			numLabel: rest[:j+1],
			text:     strings.TrimSpace(rest[j+2:]),
		}, true
	}
	return 0, mdListItem{}, false
}

func renderListItem(indent int, item mdListItem, width int, th theme) string {
	nestLevel := min(indent/2, 4)
	lead := strings.Repeat("  ", nestLevel)

	var marker string
	var markerW int
	switch {
	case item.ordered:
		marker = th.mdBullet.Render(item.numLabel) + " "
		markerW = len(item.numLabel) + 1
	case item.check == 2:
		marker = th.mdCheckDone.Render("☑") + " "
		markerW = 2
	case item.check == 1:
		marker = th.mdCheckTodo.Render("☐") + " "
		markerW = 2
	default:
		bullets := []string{"•", "◦", "▪", "▫", "·"}
		marker = th.mdBullet.Render(bullets[nestLevel]) + " "
		markerW = 2
	}

	prefixW := len(lead) + markerW
	bodyW := max(12, width-prefixW)
	styled := renderInline(item.text, th)
	wrapped := wrapStyledLine(styled, bodyW)

	hang := strings.Repeat(" ", prefixW)
	out := make([]string, len(wrapped))
	for i, wl := range wrapped {
		if i == 0 {
			out[i] = lead + marker + wl
		} else {
			out[i] = hang + wl
		}
	}
	return strings.Join(out, "\n")
}

func renderParagraph(lines []string, width int, th theme) string {
	// Respect explicit Markdown hard line breaks (trailing 2 spaces or `\`) while joining soft wraps.
	var segments []string
	var cur strings.Builder
	for idx, l := range lines {
		hardBreak := strings.HasSuffix(l, "  ") || strings.HasSuffix(l, `\`)
		clean := strings.TrimSpace(strings.TrimSuffix(l, `\`))
		if cur.Len() > 0 && clean != "" {
			cur.WriteByte(' ')
		}
		cur.WriteString(clean)
		if hardBreak || idx == len(lines)-1 {
			segments = append(segments, cur.String())
			cur.Reset()
		}
	}

	var out []string
	for _, seg := range segments {
		styled := renderInline(seg, th)
		out = append(out, wrapStyledLine(styled, width)...)
	}
	return strings.Join(out, "\n")
}

// renderCodeBlock renders fenced code blocks and routes closed ```mermaid blocks
// to the pure-Go Mermaid architecture diagram renderer.
func renderCodeBlock(code, lang string, closed, streaming bool, width int, th theme) string {
	out, _ := renderCodeBlockWithMeta(code, lang, closed, streaming, width, th, nil, 0)
	return out
}

func renderCodeBlockWithMeta(code, lang string, closed, streaming bool, width int, th theme, ctx *mdRenderCtx, blockLine int) (string, *codeBlockMeta) {
	if lang == "mermaid" {
		if !closed && streaming {
			return renderStyledCodeFrame(code, "mermaid (streaming…)", "mermaid", width, th), nil
		}
		if rendered, ok := renderMermaidDiagram(code, width, th); ok {
			return rendered, nil
		}
		label := "mermaid (raw source — /copy code)"
		if ctx != nil && ctx.entryID != 0 {
			key := codeBlockKey(ctx.entryID, ctx.nextCodeIdx)
			ctx.nextCodeIdx++
			collapsed := ctx.collapsedCode != nil && ctx.collapsedCode[key]
			out, actions := renderActionCodeFrame(code, "mermaid", "mermaid", width, th, collapsed)
			return out, &codeBlockMeta{key: key, lang: "mermaid", code: code, line: blockLine, actions: actions}
		}
		return renderStyledCodeFrame(code, label, "mermaid", width, th), nil
	}
	label := lang
	if label == "" {
		label = "code"
	}
	if ctx != nil && ctx.entryID != 0 {
		key := codeBlockKey(ctx.entryID, ctx.nextCodeIdx)
		ctx.nextCodeIdx++
		collapsed := ctx.collapsedCode != nil && ctx.collapsedCode[key]
		out, actions := renderActionCodeFrame(code, label, lang, width, th, collapsed)
		return out, &codeBlockMeta{key: key, lang: lang, code: code, line: blockLine, actions: actions}
	}
	return renderStyledCodeFrame(code, label, lang, width, th), nil
}

func renderActionCodeFrame(code, headerLabel, highlightLang string, width int, th theme, collapsed bool) (string, []codeBlockAction) {
	innerW := max(12, width-3) // "│ " (2 cols) + safety margin
	lineCount := 0
	if code != "" {
		lineCount = strings.Count(strings.TrimRight(code, "\n"), "\n") + 1
	}
	displayLabel := headerLabel
	if collapsed {
		unit := "lines"
		if lineCount == 1 {
			unit = "line"
		}
		displayLabel = fmt.Sprintf("%s (%d %s)", headerLabel, lineCount, unit)
	}

	copyLbl := "[copy]"
	langLbl := "[+lang]"
	toggleLbl := "[▾]"
	if collapsed {
		toggleLbl = "[▸]"
	}

	showLangBtn := width >= 36
	btnStrip := copyLbl + " " + toggleLbl
	if showLangBtn {
		btnStrip = copyLbl + " " + langLbl + " " + toggleLbl
	}

	prefix := "╭─ "
	prefixW := lipgloss.Width(prefix)
	btnStripW := lipgloss.Width(btnStrip)
	// Ensure header label truncates cleanly if terminal is narrow so buttons stay aligned.
	maxLabelW := max(4, width-prefixW-btnStripW-3)
	if lipgloss.Width(displayLabel) > maxLabelW {
		displayLabel = truncateDisplayWidth(displayLabel, maxLabelW)
	}
	labelW := lipgloss.Width(displayLabel)
	fillLen := max(1, width-prefixW-labelW-2-btnStripW)

	header := th.mdCodeBorder.Render(prefix) +
		th.mdCodeHeader.Render(displayLabel) +
		th.mdCodeBorder.Render(" "+strings.Repeat("─", fillLen)+" ")

	col := prefixW + labelW + 1 + fillLen + 1
	var actions []codeBlockAction
	copyEnd := col + lipgloss.Width(copyLbl) - 1
	header += th.metaMuted.Render(copyLbl)
	actions = append(actions, codeBlockAction{kind: hitCopyCode, x0: col, x1: copyEnd})
	col = copyEnd + 1

	if showLangBtn {
		header += th.mdCodeBorder.Render(" ")
		col++
		langEnd := col + lipgloss.Width(langLbl) - 1
		header += th.metaMuted.Render(langLbl)
		actions = append(actions, codeBlockAction{kind: hitCopyCodeLang, x0: col, x1: langEnd})
		col = langEnd + 1
	}
	header += th.mdCodeBorder.Render(" ")
	col++
	toggleEnd := col + lipgloss.Width(toggleLbl) - 1
	header += th.metaMuted.Render(toggleLbl)
	actions = append(actions, codeBlockAction{kind: hitToggleCode, x0: col, x1: toggleEnd})

	if collapsed {
		return header, actions
	}

	hlLines := highlightCode(code, highlightLang, th)
	footer := th.mdCodeBorder.Render("╰" + strings.Repeat("─", max(4, width-1)))
	gutter := th.mdCodeBorder.Render("│ ")
	out := make([]string, 0, len(hlLines)+2)
	out = append(out, header)
	for _, hl := range hlLines {
		if lipgloss.Width(hl) <= innerW {
			out = append(out, gutter+hl)
			continue
		}
		for _, wl := range wrapStyledLine(hl, innerW) {
			out = append(out, gutter+wl)
		}
	}
	out = append(out, footer)
	return strings.Join(out, "\n"), actions
}

func renderStyledCodeFrame(code, headerLabel, highlightLang string, width int, th theme) string {
	innerW := max(12, width-3) // "│ " (2 cols) + safety margin
	hlLines := highlightCode(code, highlightLang, th)

	topBarLen := max(4, width-lipgloss.Width(headerLabel)-4)
	header := th.mdCodeBorder.Render("╭─ ") + th.mdCodeHeader.Render(headerLabel) + th.mdCodeBorder.Render(" "+strings.Repeat("─", topBarLen))
	footer := th.mdCodeBorder.Render("╰" + strings.Repeat("─", max(4, width-1)))
	gutter := th.mdCodeBorder.Render("│ ")

	out := make([]string, 0, len(hlLines)+2)
	out = append(out, header)
	for _, hl := range hlLines {
		if lipgloss.Width(hl) <= innerW {
			out = append(out, gutter+hl)
			continue
		}
		for _, wl := range wrapStyledLine(hl, innerW) {
			out = append(out, gutter+wl)
		}
	}
	out = append(out, footer)
	return strings.Join(out, "\n")
}

// ---------------------------------------------------------------------------
// GFM Pipe Tables (Proportional Width Budgeting + Word Wrapping + Card Fallback)
// ---------------------------------------------------------------------------

type mdTable struct {
	headers []string
	aligns  []lipgloss.Position
	rows    [][]string
}

func isTableDelimiterRow(line string) bool {
	trimmed := strings.TrimSpace(line)
	if !strings.Contains(trimmed, "-") || !strings.Contains(trimmed, "|") {
		return false
	}
	cells := splitTableRow(trimmed)
	if len(cells) == 0 {
		return false
	}
	for _, c := range cells {
		c = strings.TrimSpace(c)
		if len(c) < 1 {
			return false
		}
		core := strings.TrimPrefix(strings.TrimSuffix(c, ":"), ":")
		if len(core) < 1 {
			return false
		}
		for i := 0; i < len(core); i++ {
			if core[i] != '-' {
				return false
			}
		}
	}
	return true
}

func parseTableAlignments(line string) []lipgloss.Position {
	cells := splitTableRow(strings.TrimSpace(line))
	aligns := make([]lipgloss.Position, len(cells))
	for i, c := range cells {
		c = strings.TrimSpace(c)
		left := strings.HasPrefix(c, ":")
		right := strings.HasSuffix(c, ":")
		switch {
		case left && right:
			aligns[i] = lipgloss.Center
		case right:
			aligns[i] = lipgloss.Right
		default:
			aligns[i] = lipgloss.Left
		}
	}
	return aligns
}

// splitTableRow splits a Markdown pipe row while respecting escaped pipes `\|`
// and pipes inside inline backtick code spans (e.g. | `a | b` | desc |).
func splitTableRow(line string) []string {
	s := strings.TrimSpace(line)
	s = strings.TrimPrefix(s, "|")
	if strings.HasSuffix(s, "|") && !strings.HasSuffix(s, `\|`) {
		s = s[:len(s)-1]
	}

	var cells []string
	var cur strings.Builder
	inCode := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if ch == '\\' && i+1 < len(s) && s[i+1] == '|' {
			cur.WriteByte('|')
			i++
			continue
		}
		if ch == '`' {
			inCode = !inCode
			cur.WriteByte(ch)
			continue
		}
		if ch == '|' && !inCode {
			cells = append(cells, strings.TrimSpace(cur.String()))
			cur.Reset()
			continue
		}
		cur.WriteByte(ch)
	}
	cells = append(cells, strings.TrimSpace(cur.String()))
	return cells
}

func parseMarkdownTable(lines []string, start int) (*mdTable, int) {
	headers := splitTableRow(lines[start])
	aligns := parseTableAlignments(lines[start+1])
	numCols := len(headers)
	if numCols == 0 {
		return nil, start
	}
	// Normalize alignment count to header count.
	for len(aligns) < numCols {
		aligns = append(aligns, lipgloss.Left)
	}
	aligns = aligns[:numCols]

	var rows [][]string
	i := start + 2
	for i < len(lines) {
		trimmed := strings.TrimSpace(lines[i])
		if trimmed == "" || !strings.Contains(trimmed, "|") {
			break
		}
		if _, _, _, ok := matchFenceOpen(trimmed); ok {
			break
		}
		cells := splitTableRow(trimmed)
		for len(cells) < numCols {
			cells = append(cells, "")
		}
		rows = append(rows, cells[:numCols])
		i++
	}
	return &mdTable{headers: headers, aligns: aligns, rows: rows}, i
}

func renderMarkdownTable(tbl *mdTable, width int, th theme) string {
	numCols := len(tbl.headers)
	if numCols == 0 {
		return ""
	}

	// Render inline formatting inside headers and cells first so we measure exact display widths.
	styledHeaders := make([]string, numCols)
	natWidth := make([]int, numCols)
	for c, h := range tbl.headers {
		styledHeaders[c] = renderInlineWithBase(h, th, th.mdTableHeader)
		natWidth[c] = max(3, lipgloss.Width(styledHeaders[c]))
	}

	styledRows := make([][]string, len(tbl.rows))
	for r, row := range tbl.rows {
		styledRows[r] = make([]string, numCols)
		for c, cell := range row {
			s := renderInline(cell, th)
			styledRows[r][c] = s
			if cw := lipgloss.Width(s); cw > natWidth[c] {
				natWidth[c] = cw
			}
		}
	}

	// Overhead for Unicode box table: (numCols+1) border chars + 2 spaces horizontal padding per cell.
	overhead := (numCols + 1) + 2*numCols
	avail := width - overhead

	// Responsive fallback: if columns would collapse below ~9 chars average, render clean stacked cards!
	if avail < numCols*9 || (numCols >= 5 && avail < numCols*10) {
		return renderTableAsCards(tbl, styledHeaders, styledRows, width, th)
	}

	colWidths := allocateColumnWidths(natWidth, avail, 8)

	// Word-wrap headers and cells explicitly to their proportional column budgets (zero mid-word breaks!).
	wrappedHeaders := make([]string, numCols)
	for c, sh := range styledHeaders {
		wrappedHeaders[c] = strings.Join(wrapStyledLine(sh, colWidths[c]), "\n")
	}

	anyMultiLine := false
	wrappedRows := make([][]string, len(styledRows))
	for r, row := range styledRows {
		wrappedRows[r] = make([]string, numCols)
		for c, cell := range row {
			wl := wrapStyledLine(cell, colWidths[c])
			if len(wl) > 1 {
				anyMultiLine = true
			}
			wrappedRows[r][c] = strings.Join(wl, "\n")
		}
	}

	t := table.New().
		Border(th.border).
		BorderStyle(th.mdTableBorder).
		BorderHeader(true).
		BorderColumn(true).
		BorderRow(anyMultiLine).
		Wrap(true).
		Headers(wrappedHeaders...).
		Rows(wrappedRows...).
		StyleFunc(func(row, col int) lipgloss.Style {
			align := lipgloss.Left
			if col >= 0 && col < len(tbl.aligns) {
				align = tbl.aligns[col]
			}
			var st lipgloss.Style
			switch {
			case row == table.HeaderRow:
				st = th.mdTableHeader
			case row%2 == 1:
				st = th.mdTableAltCell
			default:
				st = th.mdTableCell
			}
			return st.Padding(0, 1).Align(align)
		})

	return t.Render()
}

// allocateColumnWidths distributes avail character cells proportionally so short columns
// (e.g. Status/Done) keep their natural width while wide columns share the remaining space.
func allocateColumnWidths(natural []int, avail, minCol int) []int {
	n := len(natural)
	widths := make([]int, n)
	totalNat := 0
	for _, w := range natural {
		totalNat += w
	}
	if totalNat <= avail {
		copy(widths, natural)
		return widths
	}

	// Iteratively lock columns whose natural width is <= equal share of remaining budget.
	locked := make([]bool, n)
	rem := avail
	remCount := n
	for {
		if remCount <= 0 {
			break
		}
		share := max(minCol, rem/remCount)
		changed := false
		for i, nat := range natural {
			if !locked[i] && nat <= share {
				widths[i] = max(minCol, nat)
				if nat < minCol {
					widths[i] = nat // don't force tiny 3-char ID cols wider than needed
				}
				locked[i] = true
				rem -= widths[i]
				remCount--
				changed = true
			}
		}
		if !changed {
			break
		}
	}

	// Distribute remaining width proportionally across unlocked wide columns.
	if remCount > 0 {
		wideSum := 0
		for i, nat := range natural {
			if !locked[i] {
				wideSum += nat
			}
		}
		assigned := 0
		lastUnlocked := -1
		for i, nat := range natural {
			if locked[i] {
				continue
			}
			lastUnlocked = i
			w := max(minCol, (rem*nat)/max(1, wideSum))
			widths[i] = w
			assigned += w
		}
		// Trim or distribute rounding delta cleanly onto the widest unlocked column.
		delta := rem - assigned
		if lastUnlocked >= 0 && delta != 0 {
			widestIdx := lastUnlocked
			for i := range widths {
				if !locked[i] && widths[i] > widths[widestIdx] {
					widestIdx = i
				}
			}
			if widths[widestIdx]+delta >= minCol {
				widths[widestIdx] += delta
			}
		}
	}

	// Hard safety invariant: sum(widths) must never exceed avail.
	for {
		sum := 0
		widest := 0
		for i, w := range widths {
			sum += w
			if w > widths[widest] {
				widest = i
			}
		}
		if sum <= avail || widths[widest] <= 4 {
			break
		}
		widths[widest]--
	}
	return widths
}

func renderTableAsCards(tbl *mdTable, styledHeaders []string, styledRows [][]string, width int, th theme) string {
	innerW := max(14, width-3)
	keyW := 0
	plainHeaders := make([]string, len(tbl.headers))
	for i := range tbl.headers {
		ph := strings.TrimSpace(stripANSI(styledHeaders[i]))
		plainHeaders[i] = ph
		if w := lipgloss.Width(ph); w > keyW {
			keyW = w
		}
	}
	keyW = min(keyW, max(8, innerW/3))

	var cards []string
	gutter := th.mdCardBorder.Render("│ ")
	for rIdx, row := range styledRows {
		title := fmt.Sprintf("Row %d", rIdx+1)
		topDash := max(3, width-len(title)-4)
		var lines []string
		lines = append(lines, th.mdCardBorder.Render("╭─ ")+th.mdTableHeader.Render(title)+th.mdCardBorder.Render(" "+strings.Repeat("─", topDash)))
		for c, val := range row {
			if strings.TrimSpace(stripANSI(val)) == "" {
				continue
			}
			kLabel := truncatePlain(plainHeaders[c], keyW)
			pad := strings.Repeat(" ", max(0, keyW-lipgloss.Width(kLabel)))
			prefix := th.mdCardKey.Render(kLabel+":") + pad + " "
			valW := max(10, innerW-(keyW+2))
			wl := wrapStyledLine(val, valW)
			hang := strings.Repeat(" ", keyW+2)
			for i, wline := range wl {
				if i == 0 {
					lines = append(lines, gutter+prefix+wline)
				} else {
					lines = append(lines, gutter+hang+wline)
				}
			}
		}
		lines = append(lines, th.mdCardBorder.Render("╰"+strings.Repeat("─", max(4, width-1))))
		cards = append(cards, strings.Join(lines, "\n"))
	}
	if len(cards) == 0 {
		return strings.Join(styledHeaders, " │ ")
	}
	return strings.Join(cards, "\n")
}

// ---------------------------------------------------------------------------
// Inline Markdown Parser (Precedence-Safe + Word-Bounded Underscores)
// ---------------------------------------------------------------------------

func renderInline(s string, th theme) string {
	return renderInlineWithBase(s, th, lipgloss.NewStyle())
}

func renderInlineWithBase(s string, th theme, base lipgloss.Style) string {
	hasBase := base.GetBold() || base.GetItalic() || base.GetUnderline() || base.GetForeground() != nil
	emitPlain := func(out *strings.Builder, txt string) {
		if txt == "" {
			return
		}
		if hasBase {
			out.WriteString(base.Render(txt))
		} else {
			out.WriteString(txt)
		}
	}

	var out strings.Builder
	var plain strings.Builder
	flush := func() {
		if plain.Len() > 0 {
			emitPlain(&out, plain.String())
			plain.Reset()
		}
	}

	n := len(s)
	i := 0
	for i < n {
		ch := s[i]

		// 1. Backslash escapes (\*, \_, \`, \|, \[, \], \~).
		if ch == '\\' && i+1 < n && strings.ContainsRune(`\*_~|[]()>`+"`", rune(s[i+1])) {
			plain.WriteByte(s[i+1])
			i += 2
			continue
		}

		// 2. Inline code span (`code` or ``code with ` tick``).
		if ch == '`' {
			ticks := 0
			for i+ticks < n && s[i+ticks] == '`' {
				ticks++
			}
			delim := s[i : i+ticks]
			if closeIdx := strings.Index(s[i+ticks:], delim); closeIdx >= 0 {
				flush()
				code := s[i+ticks : i+ticks+closeIdx]
				if len(code) >= 2 && strings.HasPrefix(code, " ") && strings.HasSuffix(code, " ") && strings.TrimSpace(code) != "" {
					code = code[1 : len(code)-1]
				}
				out.WriteString(th.mdInlineCode.Render(" " + code + " "))
				i = i + ticks + closeIdx + ticks
				continue
			}
		}

		// 3. Markdown link [label](url).
		if ch == '[' {
			if label, url, endIdx, ok := matchMarkdownLink(s, i); ok {
				flush()
				out.WriteString(th.mdLinkText.Render(label))
				if url != "" && url != label {
					out.WriteString(th.mdLinkURL.Render(" (" + url + ")"))
				}
				i = endIdx
				continue
			}
		}

		// 4. Bold + Italic (***text***).
		if strings.HasPrefix(s[i:], "***") {
			if endIdx := findClosingDelim(s, i+3, "***", false); endIdx > i+3 {
				flush()
				out.WriteString(th.mdBoldItalic.Render(s[i+3 : endIdx]))
				i = endIdx + 3
				continue
			}
		}

		// 5. Bold (**text** or word-bounded __text__).
		if strings.HasPrefix(s[i:], "**") {
			if endIdx := findClosingDelim(s, i+2, "**", false); endIdx > i+2 {
				flush()
				out.WriteString(renderInlineWithBase(s[i+2:endIdx], th, th.mdBold))
				i = endIdx + 2
				continue
			}
		}
		if strings.HasPrefix(s[i:], "__") && isWordBoundaryBefore(s, i) {
			if endIdx := findClosingDelim(s, i+2, "__", true); endIdx > i+2 {
				flush()
				out.WriteString(renderInlineWithBase(s[i+2:endIdx], th, th.mdBold))
				i = endIdx + 2
				continue
			}
		}

		// 6. Strikethrough (~~text~~).
		if strings.HasPrefix(s[i:], "~~") {
			if endIdx := findClosingDelim(s, i+2, "~~", false); endIdx > i+2 {
				flush()
				out.WriteString(th.mdStrike.Render(s[i+2 : endIdx]))
				i = endIdx + 2
				continue
			}
		}

		// 7. Italic (*text* or strictly word-bounded _text_ so approved_tools is NEVER italicized!).
		if ch == '*' && i+1 < n && s[i+1] != ' ' && s[i+1] != '*' {
			if endIdx := findClosingDelim(s, i+1, "*", false); endIdx > i+1 {
				flush()
				out.WriteString(renderInlineWithBase(s[i+1:endIdx], th, th.mdItalic))
				i = endIdx + 1
				continue
			}
		}
		if ch == '_' && isWordBoundaryBefore(s, i) && i+1 < n && s[i+1] != ' ' && s[i+1] != '_' {
			if endIdx := findClosingDelim(s, i+1, "_", true); endIdx > i+1 {
				flush()
				out.WriteString(renderInlineWithBase(s[i+1:endIdx], th, th.mdItalic))
				i = endIdx + 1
				continue
			}
		}

		r, sz := utf8.DecodeRuneInString(s[i:])
		plain.WriteRune(r)
		i += sz
	}

	flush()
	return out.String()
}

func matchMarkdownLink(s string, start int) (label, url string, endIdx int, ok bool) {
	closeBracket := -1
	depth := 0
	for i := start; i < len(s); i++ {
		if s[i] == '[' {
			depth++
		} else if s[i] == ']' {
			depth--
			if depth == 0 {
				closeBracket = i
				break
			}
		}
	}
	if closeBracket < 0 || closeBracket+1 >= len(s) || s[closeBracket+1] != '(' {
		return "", "", 0, false
	}
	closeParen := -1
	pDepth := 0
	for i := closeBracket + 1; i < len(s); i++ {
		if s[i] == '(' {
			pDepth++
		} else if s[i] == ')' {
			pDepth--
			if pDepth == 0 {
				closeParen = i
				break
			}
		}
	}
	if closeParen < 0 {
		return "", "", 0, false
	}
	return s[start+1 : closeBracket], strings.TrimSpace(s[closeBracket+2 : closeParen]), closeParen + 1, true
}

func isWordBoundaryBefore(s string, idx int) bool {
	if idx <= 0 {
		return true
	}
	r, _ := utf8.DecodeLastRuneInString(s[:idx])
	return !unicode.IsLetter(r) && !unicode.IsDigit(r)
}

func isWordBoundaryAfter(s string, idx int) bool {
	if idx >= len(s) {
		return true
	}
	r, _ := utf8.DecodeRuneInString(s[idx:])
	return !unicode.IsLetter(r) && !unicode.IsDigit(r)
}

func findClosingDelim(s string, from int, delim string, requireWordAfter bool) int {
	for i := from; i <= len(s)-len(delim); i++ {
		if s[i] == '\\' {
			i++
			continue
		}
		if s[i] == '`' {
			// Don't match closing delimiter inside an inline code span.
			if nextTick := strings.IndexByte(s[i+1:], '`'); nextTick >= 0 {
				i += nextTick + 1
				continue
			}
		}
		if strings.HasPrefix(s[i:], delim) {
			if i > from && s[i-1] == ' ' {
				continue
			}
			if requireWordAfter && !isWordBoundaryAfter(s, i+len(delim)) {
				continue
			}
			return i
		}
	}
	return -1
}

// ---------------------------------------------------------------------------
// ANSI-Preserving Word-Boundary Wrapper (Zero Mid-Word Splits, Zero SGR Leaks)
// ---------------------------------------------------------------------------

// wrapStyledLine wraps one ANSI-styled line cleanly to <= maxW display columns,
// breaking at whitespace whenever possible and carrying active SGR codes across breaks.
func wrapStyledLine(s string, maxW int) []string {
	if maxW <= 0 || lipgloss.Width(s) <= maxW {
		return []string{s}
	}

	// Tokenize into words + spaces preserving exact ANSI SGR transitions on every rune.
	type styledRune struct {
		r   rune
		w   int
		sgr string // active SGR immediately before this rune
	}
	var seq []styledRune
	var activeSGR strings.Builder

	for i := 0; i < len(s); {
		if esc, n, isSGR, isReset := matchANSISequence(s[i:]); n > 0 {
			if isSGR {
				if isReset {
					activeSGR.Reset()
				} else {
					activeSGR.WriteString(esc)
				}
			}
			i += n
			continue
		}
		r, sz := utf8.DecodeRuneInString(s[i:])
		seq = append(seq, styledRune{r: r, w: runeCellWidth(r), sgr: activeSGR.String()})
		i += sz
	}

	if len(seq) == 0 {
		return []string{""}
	}

	renderRun := func(run []styledRune) string {
		// Trim trailing spaces at wrap boundary.
		end := len(run)
		for end > 0 && run[end-1].r == ' ' {
			end--
		}
		if end == 0 {
			return ""
		}
		var b strings.Builder
		curSGR := ""
		for _, sr := range run[:end] {
			if sr.sgr != curSGR {
				b.WriteString("\x1b[0m")
				b.WriteString(sr.sgr)
				curSGR = sr.sgr
			}
			b.WriteRune(sr.r)
		}
		if curSGR != "" {
			b.WriteString("\x1b[0m")
		}
		return b.String()
	}

	var out []string
	start := 0
	for start < len(seq) {
		// Skip leading spaces on wrapped continuation lines (preserve on line 0).
		if len(out) > 0 {
			for start < len(seq) && seq[start].r == ' ' {
				start++
			}
			if start >= len(seq) {
				break
			}
		}

		col := 0
		lastSpace := -1
		pos := start
		for pos < len(seq) {
			w := seq[pos].w
			if col+w > maxW {
				break
			}
			if seq[pos].r == ' ' {
				lastSpace = pos
			}
			col += w
			pos++
		}

		if pos >= len(seq) {
			out = append(out, renderRun(seq[start:]))
			break
		}

		if lastSpace > start {
			out = append(out, renderRun(seq[start:lastSpace]))
			start = lastSpace + 1
		} else {
			// Single contiguous word wider than maxW: hard-break cleanly at maxW.
			if pos == start {
				pos = start + 1
			}
			out = append(out, renderRun(seq[start:pos]))
			start = pos
		}
	}
	if len(out) == 0 {
		return []string{""}
	}
	return out
}
