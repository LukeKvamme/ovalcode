package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/LukeKvamme/ovalcode/internal/core"
)

func TestExtractLastTurnAssistantMultiStep(t *testing.T) {
	entries := []viewEntry{
		{kind: entryUser, text: "First question"},
		{kind: entryAssistant, text: "Old answer from turn 1."},
		{kind: entryUser, text: "Fix the bug in main.go"},
		{kind: entryThinking, text: "internal reasoning should not be copied"},
		{kind: entryAssistant, text: "Let me inspect main.go first."},
		{kind: entryTool, toolName: "read_file", text: "package main"},
		{kind: entryAssistant, text: "Found the issue — patching it now."},
		{kind: entryTool, toolName: "edit_file", text: "ok"},
		{kind: entryAssistant, text: "Done! Tests pass."},
		{kind: entryInfo, text: "info banner ignored"},
	}

	got := extractLastTurnAssistant(entries)
	want := "Let me inspect main.go first.\n\nFound the issue — patching it now.\n\nDone! Tests pass."
	if got != want {
		t.Fatalf("extractLastTurnAssistant mismatch:\ngot:\n%q\nwant:\n%q", got, want)
	}
}

func TestExtractLastTurnAssistantEmptyAfterLastUser(t *testing.T) {
	entries := []viewEntry{
		{kind: entryUser, text: "Turn 1"},
		{kind: entryAssistant, text: "Turn 1 reply"},
		{kind: entryUser, text: "Turn 2 (aborted before reply)"},
	}
	if got := extractLastTurnAssistant(entries); got != "" {
		t.Fatalf("expected empty copy when no assistant output after last user prompt, got %q", got)
	}
}

func TestExtractLastCodeBlock(t *testing.T) {
	entries := []viewEntry{
		{kind: entryUser, text: "Show examples"},
		{kind: entryAssistant, text: "First:\n```bash\necho hi\n```\nSecond:\n```go\npackage main\n\nfunc main() {\n\tprintln(\"ok\")\n}\n```\nDone."},
	}
	code, lang := extractLastCodeBlock(entries)
	if lang != "go" {
		t.Fatalf("expected lang 'go', got %q", lang)
	}
	want := "package main\n\nfunc main() {\n\tprintln(\"ok\")\n}"
	if code != want {
		t.Fatalf("code block mismatch:\ngot:\n%q\nwant:\n%q", code, want)
	}

	// Tilde fence with no language tag.
	c2, l2 := parseLastFencedBlock("~~~ \nhello\n~~~")
	if l2 != "" || c2 != "hello" {
		t.Fatalf("tilde fence mismatch: code=%q lang=%q", c2, l2)
	}
}

func TestExtractFullTranscript(t *testing.T) {
	entries := []viewEntry{
		{kind: entryInfo, text: "Session ready"},
		{kind: entryUser, text: "Hi"},
		{kind: entryAssistant, text: "Hello!"},
		{kind: entryUser, text: "Bye"},
		{kind: entryAssistant, text: "See ya!"},
	}
	got := extractFullTranscript(entries)
	if !strings.Contains(got, "## You\n\nHi") || !strings.Contains(got, "## ovalcode\n\nSee ya!") {
		t.Fatalf("unexpected transcript:\n%s", got)
	}
	if strings.Contains(got, "Session ready") {
		t.Fatalf("info banners should be excluded from transcript")
	}
}

func TestSlashCopyCommandAndToastLifecycle(t *testing.T) {
	eng := &stubEngine{events: make(chan core.Event, 4)}
	app := NewApp(eng)
	var copied string
	app.clipboardFn = func(s string) error {
		copied = s
		return nil
	}

	// Size window so View() and footer work.
	app.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	app.entries = []viewEntry{
		{kind: entryUser, text: "Explain Go"},
		{kind: entryAssistant, text: "Step one."},
		{kind: entryTool, toolName: "read_file", text: "ignored"},
		{kind: entryAssistant, text: "Step two:\n```go\nfmt.Println(42)\n```"},
	}
	app.refreshViewport()

	// 1. Bare `/copy` copies all assistant output from the latest turn.
	app.composer.SetValue("/copy")
	app.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if copied != "Step one.\n\nStep two:\n```go\nfmt.Println(42)\n```" {
		t.Fatalf("/copy copied unexpected text: %q", copied)
	}
	if !strings.HasPrefix(app.toastMsg, "✓ Copied ") {
		t.Fatalf("expected copy toast in footer, got %q", app.toastMsg)
	}
	if !strings.Contains(stripANSI(app.renderFooter()), "✓ Copied ") {
		t.Fatalf("expected footer to render toast message: %s", stripANSI(app.renderFooter()))
	}

	// 2. `/copy code` copies only the fenced code block body.
	app.composer.SetValue("/copy code")
	app.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if copied != "fmt.Println(42)" {
		t.Fatalf("/copy code copied unexpected text: %q", copied)
	}
	if !strings.Contains(app.toastMsg, "go block") {
		t.Fatalf("expected language label in toast, got %q", app.toastMsg)
	}

	// 3. `/copy all` copies full conversation transcript.
	app.composer.SetValue("/copy all")
	app.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(copied, "## You\n\nExplain Go") || !strings.Contains(copied, "Step two:") {
		t.Fatalf("/copy all copied unexpected text: %q", copied)
	}

	// 4. Stale toast clear message does NOT clear a newer toast; matching seq DOES clear it.
	curSeq := app.toastSeq
	app.Update(copyToastClearMsg{seq: curSeq - 1})
	if app.toastMsg == "" {
		t.Fatalf("stale toastClearMsg cleared active toast")
	}
	app.Update(copyToastClearMsg{seq: curSeq})
	if app.toastMsg != "" {
		t.Fatalf("matching toastClearMsg should clear toast, got %q", app.toastMsg)
	}
}

func TestSelectionExtractAndHighlightPreservesANSILayout(t *testing.T) {
	red := lipgloss.NewStyle().Foreground(lipgloss.Color("#f7768e")).Render("hello")
	blue := lipgloss.NewStyle().Foreground(lipgloss.Color("#7aa2f7")).Render("world")
	styled := red + " " + blue + "\nsecond line here\nthird ✓ line"

	// Forward single-line selection ("lo wo").
	sel := textSelection{pane: "chat", active: true, dragged: true, anchorLine: 0, anchorCol: 3, focusLine: 0, focusCol: 7}
	if got := extractSelectedText(styled, sel); got != "lo wo" {
		t.Fatalf("single-line extract got %q, want %q", got, "lo wo")
	}

	// Reverse bottom-to-top multi-line selection (line 2 col 6 -> line 0 col 6).
	rev := textSelection{pane: "chat", active: true, dragged: true, anchorLine: 2, anchorCol: 6, focusLine: 0, focusCol: 6}
	gotRev := extractSelectedText(styled, rev)
	wantRev := "world\nsecond line here\nthird ✓"
	if gotRev != wantRev {
		t.Fatalf("reverse multi-line extract mismatch:\ngot:  %q\nwant: %q", gotRev, wantRev)
	}

	// Highlighting preserves exact visible text and visible cell width on every line.
	openANSI := defaultTheme().selOpenANSI
	hl := highlightContent(styled, sel, openANSI)
	if !strings.Contains(hl, openANSI) {
		t.Fatalf("expected selection highlight ANSI sequence in output")
	}
	if stripANSI(hl) != stripANSI(styled) {
		t.Fatalf("highlightContent altered plain text:\ngot:  %q\nwant: %q", stripANSI(hl), stripANSI(styled))
	}
	origLines := strings.Split(styled, "\n")
	hlLines := strings.Split(hl, "\n")
	for i := range origLines {
		if lipgloss.Width(hlLines[i]) != lipgloss.Width(origLines[i]) {
			t.Fatalf("line %d width changed: got %d want %d", i, lipgloss.Width(hlLines[i]), lipgloss.Width(origLines[i]))
		}
	}
}

func TestSelectionCopyOmitsRenderedCodeFrameDecorations(t *testing.T) {
	const code = "#!/usr/bin/env bash\nset -euo pipefail\n\necho \"Hello, ovalcode!\""
	raw := renderMarkdown("```bash\n"+code+"\n```", 80, defaultTheme(), false)
	lines := strings.Split(stripANSI(raw), "\n")
	if len(lines) < 3 {
		t.Fatalf("expected rendered code frame, got %q", stripANSI(raw))
	}

	// Select the entire visible frame. Only the code body should reach the clipboard.
	sel := textSelection{
		pane: "chat", active: true, dragged: true,
		anchorLine: 0, anchorCol: 0,
		focusLine: len(lines) - 1, focusCol: lipgloss.Width(lines[len(lines)-1]),
	}
	if got := extractSelectedText(raw, sel); got != code {
		t.Fatalf("code frame copy mismatch:\ngot:  %q\nwant: %q", got, code)
	}

	// A partial selection starts at the first code cell, after the decorative gutter.
	firstCodeLine := 1
	sel = textSelection{
		pane: "chat", active: true, dragged: true,
		anchorLine: firstCodeLine, anchorCol: 2,
		focusLine: firstCodeLine, focusCol: 2 + lipgloss.Width("#!/usr/bin/env") - 1,
	}
	if got, want := extractSelectedText(raw, sel), "#!/usr/bin/env"; got != want {
		t.Fatalf("partial code copy mismatch: got %q, want %q", got, want)
	}
}

func TestSelectionCopyPreservesLiteralCodeBars(t *testing.T) {
	const code = "printf '%s\\n' '│ literal'\n│ literal border"
	raw := renderMarkdown("```text\n"+code+"\n```", 80, defaultTheme(), false)
	lines := strings.Split(stripANSI(raw), "\n")
	firstCodeLine := 1
	sel := textSelection{
		pane: "chat", active: true, dragged: true,
		anchorLine: firstCodeLine, anchorCol: 0,
		focusLine: firstCodeLine, focusCol: lipgloss.Width(lines[firstCodeLine]),
	}
	if got, want := extractSelectedText(raw, sel), "printf '%s\\n' '│ literal'"; got != want {
		t.Fatalf("literal code bar was altered: got %q, want %q", got, want)
	}
}

func TestMouseDragCopiesCodeWithoutRenderedFrame(t *testing.T) {
	const code = "#!/usr/bin/env bash\nset -euo pipefail\n\necho \"Hello, ovalcode!\""
	eng := &stubEngine{events: make(chan core.Event, 4)}
	app := NewApp(eng)
	var copied string
	app.clipboardFn = func(s string) error {
		copied = s
		return nil
	}
	app.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	app.entries = []viewEntry{{kind: entryAssistant, text: "```bash\n" + code + "\n```"}}
	app.refreshViewport()
	app.viewport.GotoTop()

	rect, ok := app.selectablePaneRect("chat")
	if !ok {
		t.Fatal("expected chat pane rect")
	}
	lines := strings.Split(stripANSI(app.paneRaw["chat"]), "\n")
	firstLine, lastLine := -1, -1
	for i, line := range lines {
		switch {
		case strings.Contains(line, "#!/usr/bin/env bash"):
			firstLine = i
		case strings.Contains(line, `echo "Hello, ovalcode!"`):
			lastLine = i
		}
	}
	if firstLine < 0 || lastLine < firstLine {
		t.Fatalf("could not locate rendered code lines: %v", lines)
	}
	if !strings.Contains(lines[firstLine], "│ ") {
		t.Fatalf("test must exercise the rendered code gutter: %q", lines[firstLine])
	}

	startX := rect.x0 + 2 // first code cell, immediately after the visual gutter
	endX := startX + lipgloss.Width(`echo "Hello, ovalcode!"`) - 1
	app.Update(tea.MouseClickMsg{X: startX, Y: rect.y0 + firstLine, Button: tea.MouseLeft})
	app.Update(tea.MouseMotionMsg{X: endX, Y: rect.y0 + lastLine, Button: tea.MouseLeft})
	app.Update(tea.MouseReleaseMsg{X: endX, Y: rect.y0 + lastLine, Button: tea.MouseLeft})

	if copied != code {
		t.Fatalf("mouse copy included rendered decorations:\ngot:  %q\nwant: %q", copied, code)
	}
}

func TestMouseDragHighlightToCopyClampsStrictlyInsideChatPane(t *testing.T) {
	eng := &stubEngine{events: make(chan core.Event, 4)}
	app := NewApp(eng)
	app.showThinkingTile = true
	app.showToolsTile = false

	var copied string
	copyCalls := 0
	app.clipboardFn = func(s string) error {
		copied = s
		copyCalls++
		return nil
	}

	app.Update(tea.WindowSizeMsg{Width: 120, Height: 24})
	app.entries = []viewEntry{
		{kind: entryThinking, text: "SECRET_RIGHT_RAIL_THINKING_TEXT"},
		{kind: entryAssistant, text: "AlphaBetaGamma left chat content"},
	}
	app.refreshViewport()
	app.viewport.GotoTop()

	chatRect, ok := app.selectablePaneRect("chat")
	if !ok {
		t.Fatal("expected chat pane rect")
	}
	thinkRect, ok := app.selectablePaneRect("thinking")
	if !ok {
		t.Fatal("expected thinking pane rect")
	}

	// Locate which doc line inside chat contains "AlphaBetaGamma".
	chatLines := strings.Split(stripANSI(app.paneRaw["chat"]), "\n")
	targetLine := -1
	for i, l := range chatLines {
		if strings.Contains(l, "AlphaBetaGamma") {
			targetLine = i
			break
		}
	}
	if targetLine < 0 {
		t.Fatalf("could not find AlphaBetaGamma in chat lines: %v", chatLines)
	}

	// 1. Plain single click (no drag) should NOT copy anything.
	y := chatRect.y0 + targetLine
	app.Update(tea.MouseClickMsg{X: chatRect.x0 + 2, Y: y, Button: tea.MouseLeft})
	app.Update(tea.MouseReleaseMsg{X: chatRect.x0 + 2, Y: y, Button: tea.MouseLeft})
	if copyCalls != 0 {
		t.Fatalf("plain click should not copy, got %d copies (%q)", copyCalls, copied)
	}

	// 2. Click inside Chat and drag FAR RIGHT into the Thinking tile — MUST clamp to Chat and NEVER bleed into Thinking!
	app.Update(tea.MouseClickMsg{X: chatRect.x0, Y: y, Button: tea.MouseLeft})
	app.Update(tea.MouseMotionMsg{X: thinkRect.x0 + 20, Y: y, Button: tea.MouseLeft})
	if !app.sel.active || !app.sel.dragged || app.sel.pane != "chat" {
		t.Fatalf("expected active dragged chat selection, got %+v", app.sel)
	}
	if !strings.Contains(app.viewport.View(), app.theme.selOpenANSI) {
		t.Fatalf("expected live highlight rendered inside chat viewport during drag")
	}

	app.Update(tea.MouseReleaseMsg{X: thinkRect.x0 + 20, Y: y, Button: tea.MouseLeft})
	if app.sel.active {
		t.Fatalf("selection should clear on mouse release")
	}
	if copyCalls != 1 {
		t.Fatalf("expected 1 copy on drag release, got %d", copyCalls)
	}
	if !strings.Contains(copied, "AlphaBetaGamma") {
		t.Fatalf("expected copied chat text to contain AlphaBetaGamma, got %q", copied)
	}
	if strings.Contains(copied, "SECRET_RIGHT_RAIL_THINKING_TEXT") {
		t.Fatalf("selection bled across pane border into right rail: %q", copied)
	}
	if !strings.HasPrefix(app.toastMsg, "✓ Copied ") {
		t.Fatalf("expected confirmation toast after drag-copy, got %q", app.toastMsg)
	}

	// 3. Drag strictly inside the Thinking side tile copies Thinking text cleanly!
	app.thinkingVP.GotoTop()
	thinkLines := strings.Split(stripANSI(app.paneRaw["thinking"]), "\n")
	thinkLine := -1
	for i, l := range thinkLines {
		if strings.Contains(l, "SECRET_RIGHT_RAIL") {
			thinkLine = i
			break
		}
	}
	if thinkLine < 0 {
		t.Fatalf("expected thinking text in thinking pane: %v", thinkLines)
	}
	ty := thinkRect.y0 + thinkLine
	app.Update(tea.MouseClickMsg{X: thinkRect.x0, Y: ty, Button: tea.MouseLeft})
	app.Update(tea.MouseMotionMsg{X: thinkRect.x0 + 16, Y: ty, Button: tea.MouseLeft})
	app.Update(tea.MouseReleaseMsg{X: thinkRect.x0 + 16, Y: ty, Button: tea.MouseLeft})
	if copyCalls != 2 || !strings.Contains(copied, "SECRET_RIGHT_RAIL") {
		t.Fatalf("expected thinking tile drag to copy SECRET_RIGHT_RAIL, calls=%d copied=%q", copyCalls, copied)
	}
}
