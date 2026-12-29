package tui

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/LukeKvamme/ovalcode/internal/config"
	"github.com/LukeKvamme/ovalcode/internal/core"
)

func TestIndividualActivityBlockExpandAndGlobalToggle(t *testing.T) {
	cfg, err := config.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &stubEngine{cfg: cfg, events: make(chan core.Event, 4)}
	app := NewApp(eng)
	app.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	app.entries = []viewEntry{
		{id: 1, kind: entryUser, text: "check project"},
		{id: 2, kind: entryThinking, text: "secret reasoning"},
		{id: 3, kind: entryTool, toolName: "read_file", target: "sandbox", args: "a.go", text: "OLDER_OUTPUT", duration: 10 * time.Millisecond},
		{id: 4, kind: entryTool, toolName: "run_command", target: "sandbox", args: "go test", text: "LATEST_OUTPUT", duration: 25 * time.Millisecond},
		{id: 5, kind: entryAssistant, text: "done"},
	}
	app.refreshViewport()

	// Compact initially: neither tool output nor thinking prose visible.
	plain := stripANSI(app.paneRaw["chat"])
	if strings.Contains(plain, "LATEST_OUTPUT") || strings.Contains(plain, "OLDER_OUTPUT") || strings.Contains(plain, "secret reasoning") {
		t.Fatalf("expected all activity collapsed initially:\n%s", plain)
	}

	// Alt+T expands ONLY the latest tool (id 4); older tool (id 3) and thinking (id 2) stay collapsed.
	app.Update(tea.KeyPressMsg{Code: 't', Mod: tea.ModAlt})
	plain = stripANSI(app.paneRaw["chat"])
	if !strings.Contains(plain, "LATEST_OUTPUT") {
		t.Fatalf("expected Alt+T to expand latest tool:\n%s", plain)
	}
	if strings.Contains(plain, "OLDER_OUTPUT") {
		t.Fatalf("expected older tool to remain collapsed:\n%s", plain)
	}
	if strings.Contains(plain, "secret reasoning") {
		t.Fatalf("expected thinking to remain collapsed:\n%s", plain)
	}

	// Alt+R expands thinking independently while keeping latest tool expanded.
	app.Update(tea.KeyPressMsg{Code: 'r', Mod: tea.ModAlt})
	plain = stripANSI(app.paneRaw["chat"])
	if !strings.Contains(plain, "secret reasoning") || !strings.Contains(plain, "LATEST_OUTPUT") {
		t.Fatalf("expected both thinking and latest tool expanded:\n%s", plain)
	}

	// Mouse click on the collapsed older tool header expands just that tool too.
	olderHit, ok := findHit(app.chatHits, hitToggleEntry, 3)
	if !ok {
		t.Fatalf("expected hitToggleEntry region for older tool id=3, hits=%+v", app.chatHits)
	}
	app.handleHitAction(olderHit)
	if !strings.Contains(stripANSI(app.paneRaw["chat"]), "OLDER_OUTPUT") {
		t.Fatalf("expected clicking older tool hit region to expand it")
	}

	// Global Ctrl+O clears individual overrides and toggles globally.
	app.Update(tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl})
	if len(app.expandOverrides) != 0 {
		t.Fatalf("expected Ctrl+O to clear per-entry overrides, got %+v", app.expandOverrides)
	}
}

func TestCodeBlockPerBlockCopyAndCollapseActions(t *testing.T) {
	cfg, err := config.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &stubEngine{cfg: cfg, events: make(chan core.Event, 4)}
	app := NewApp(eng)
	var copied string
	app.clipboardFn = func(s string) error {
		copied = s
		return nil
	}
	app.Update(tea.WindowSizeMsg{Width: 100, Height: 36})

	md := "First:\n\n```go\nfmt.Println(\"first\")\n```\n\nSecond:\n\n```python\nprint(\"second\")\n```"
	app.entries = []viewEntry{
		{id: 1, kind: entryUser, text: "show examples"},
		{id: 2, kind: entryAssistant, text: md},
	}
	app.refreshViewport()

	// Find first code block actions (key "2:0").
	var copyFirst, langFirst, toggleFirst hitRegion
	var gotCopy, gotLang, gotToggle bool
	for _, h := range app.chatHits {
		if h.blockKey != "2:0" {
			continue
		}
		switch h.kind {
		case hitCopyCode:
			copyFirst, gotCopy = h, true
		case hitCopyCodeLang:
			langFirst, gotLang = h, true
		case hitToggleCode:
			toggleFirst, gotToggle = h, true
		}
	}
	if !gotCopy || !gotLang || !gotToggle {
		t.Fatalf("expected [copy], [+lang], and [▾] regions for first block 2:0, hits=%+v", app.chatHits)
	}

	// Copy raw code targets the FIRST block, not the latest block.
	app.handleHitAction(copyFirst)
	if copied != `fmt.Println("first")` {
		t.Fatalf("expected first raw code block copied, got %q", copied)
	}

	// Copy with language context wraps with fences & lang.
	app.handleHitAction(langFirst)
	if copied != "```go\nfmt.Println(\"first\")\n```" {
		t.Fatalf("expected fenced go block copied, got %q", copied)
	}

	// Collapse first block: hides first body, keeps second body visible, shows "(1 line)".
	app.handleHitAction(toggleFirst)
	plain := stripANSI(app.paneRaw["chat"])
	if strings.Contains(plain, `fmt.Println("first")`) {
		t.Fatalf("expected first block collapsed:\n%s", plain)
	}
	if !strings.Contains(plain, "go (1 line)") || !strings.Contains(plain, `print("second")`) {
		t.Fatalf("expected collapsed summary for first block and second block still expanded:\n%s", plain)
	}

	// Clicking toggle again expands it back.
	app.handleHitAction(toggleFirst)
	if !strings.Contains(stripANSI(app.paneRaw["chat"]), `fmt.Println("first")`) {
		t.Fatalf("expected first block expanded again")
	}

	// Drag selection across the code block still strips header buttons and gutter!
	lines := strings.Split(app.paneRaw["chat"], "\n")
	selText := extractSelectedText(app.paneRaw["chat"], textSelection{
		pane:       "chat",
		active:     true,
		dragged:    true,
		anchorLine: toggleFirst.line,
		anchorCol:  0,
		focusLine:  min(len(lines)-1, toggleFirst.line+2),
		focusCol:   80,
	})
	if strings.Contains(selText, "[copy]") || strings.Contains(selText, "╭─") || strings.Contains(selText, "│") {
		t.Fatalf("expected drag-selection to omit code frame chrome & buttons, got %q", selText)
	}
}

func TestCodeBlockActionsRespectNarrowWidth(t *testing.T) {
	th := defaultTheme()
	out, actions := renderActionCodeFrame("x := 1\ny := 2", "go", "go", 28, th, false)
	if h := lipgloss.Width(strings.Split(out, "\n")[0]); h > 28 {
		t.Fatalf("expected narrow code header <= 28 cols, got %d (%q)", h, stripANSI(strings.Split(out, "\n")[0]))
	}
	for _, a := range actions {
		if a.kind == hitCopyCodeLang {
			t.Fatalf("expected [+lang] omitted at narrow width 28")
		}
	}
}

func TestCacheHitPreservesCodeBlockHits(t *testing.T) {
	cfg := renderConfig{
		ready:    true,
		chatW:    80,
		theme:    defaultTheme(),
		themeGen: 1,
	}
	entries := []entrySnap{
		{id: 1, rev: 1, kind: entryUser, text: "hi"},
		{id: 2, rev: 1, kind: entryAssistant, text: "```go\nreturn 1\n```"},
	}
	r := newPaneRenderer()
	_, hits1 := r.renderChatPaneWithHits(entries, cfg, time.Now())
	missesAfterFirst := r.cacheMisses
	_, hits2 := r.renderChatPaneWithHits(entries, cfg, time.Now())
	if r.cacheMisses != missesAfterFirst {
		t.Fatalf("expected cache hit on second render")
	}
	if len(hits1) == 0 || len(hits2) != len(hits1) {
		t.Fatalf("expected identical code-block hits on cache hit: %d vs %d", len(hits1), len(hits2))
	}
}

func findHit(hits []hitRegion, kind hitActionKind, entryID uint64) (hitRegion, bool) {
	for _, h := range hits {
		if h.kind == kind && h.entryID == entryID {
			return h, true
		}
	}
	return hitRegion{}, false
}
