package tui

import (
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/LukeKvamme/ovalcode/internal/config"
	"github.com/LukeKvamme/ovalcode/internal/core"
)

func TestTranscriptSearchExactFuzzyOverlayAndWrap(t *testing.T) {
	cfg, err := config.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &stubEngine{cfg: cfg, events: make(chan core.Event, 4)}
	app := NewApp(eng)
	app.Update(tea.WindowSizeMsg{Width: 100, Height: 20})

	app.entries = []viewEntry{
		{id: 1, kind: entryUser, text: "first alpha question"},
		{id: 2, kind: entryAssistant, text: "here is some filler\n" + strings.Repeat("filler line\n", 18) + "ALPHA again"},
		{id: 3, kind: entryUser, text: "second question"},
		{id: 4, kind: entryAssistant, text: "final beta_gamma_delta note"},
	}
	app.refreshViewport()
	origRaw := app.paneRaw["chat"]

	// Open transcript search via Ctrl+F.
	app.Update(tea.KeyPressMsg{Code: 'f', Mod: tea.ModCtrl})
	if !app.searchOpen || app.searchMode != "transcript" {
		t.Fatalf("expected Ctrl+F to open transcript search")
	}

	// Exact case-insensitive query finds both "alpha" and "ALPHA".
	app.searchInput.SetValue("alpha")
	app.recomputeTranscriptMatches(true)
	app.refreshSelectionPane("chat")
	if len(app.searchMatches) != 2 {
		t.Fatalf("expected 2 exact matches for 'alpha', got %+v", app.searchMatches)
	}
	// Raw transcript must remain completely unmutated.
	if app.paneRaw["chat"] != origRaw {
		t.Fatalf("expected raw transcript unchanged by search overlay")
	}
	if !strings.Contains(app.viewport.GetContent(), app.theme.selOpenANSI) {
		t.Fatalf("expected active match highlight ANSI sequence in rendered viewport")
	}

	// Next wraps around from 1/2 -> 2/2 -> 1/2; Prev wraps backward.
	app.stepSearchMatch(1)
	if app.searchMatchIdx != 1 {
		t.Fatalf("expected match idx 1 after step(+1), got %d", app.searchMatchIdx)
	}
	app.stepSearchMatch(1)
	if app.searchMatchIdx != 0 {
		t.Fatalf("expected wrap to match idx 0 after step(+1), got %d", app.searchMatchIdx)
	}
	app.stepSearchMatch(-1)
	if app.searchMatchIdx != 1 {
		t.Fatalf("expected wrap to match idx 1 after step(-1), got %d", app.searchMatchIdx)
	}

	// Fuzzy fallback matches "bgd" -> "beta_gamma_delta".
	app.searchInput.SetValue("bgd")
	app.recomputeTranscriptMatches(true)
	if len(app.searchMatches) == 0 || app.searchMatches[0].exact {
		t.Fatalf("expected fuzzy match for 'bgd', got %+v", app.searchMatches)
	}

	// Closing search clears highlights & restores raw content cleanly.
	app.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if app.searchOpen || len(app.searchMatches) != 0 {
		t.Fatalf("expected Esc to close search and clear matches")
	}
	if app.viewport.GetContent() != origRaw {
		t.Fatalf("expected viewport restored to unhighlighted content after Esc")
	}
}

func TestUserTurnJumpNavigation(t *testing.T) {
	cfg, err := config.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &stubEngine{cfg: cfg, events: make(chan core.Event, 4)}
	app := NewApp(eng)
	app.Update(tea.WindowSizeMsg{Width: 100, Height: 18})

	for i := range 4 {
		app.entries = append(app.entries,
			viewEntry{id: uint64(i*2 + 1), kind: entryUser, text: fmt.Sprintf("user turn %d", i)},
			viewEntry{id: uint64(i*2 + 2), kind: entryAssistant, text: strings.Repeat(fmt.Sprintf("reply %d\n", i), 12)},
		)
	}
	app.refreshViewport()
	turnLines := findUserTurnLines(app.paneRaw["chat"])
	if len(turnLines) != 4 {
		t.Fatalf("expected 4 detected user turn lines, got %v", turnLines)
	}

	app.viewport.SetYOffset(0)
	// Alt+] jumps forward to turn 1.
	app.Update(tea.KeyPressMsg{Code: ']', Mod: tea.ModAlt})
	if app.viewport.YOffset() != turnLines[1] {
		t.Fatalf("expected Alt+] to jump to line %d, got %d", turnLines[1], app.viewport.YOffset())
	}
	// Alt+[ jumps back to turn 0.
	app.Update(tea.KeyPressMsg{Code: '[', Mod: tea.ModAlt})
	if app.viewport.YOffset() != turnLines[0] {
		t.Fatalf("expected Alt+[ to jump back to line %d, got %d", turnLines[0], app.viewport.YOffset())
	}

	// Monochrome left-bar prompt format is also detected.
	monoLines := findUserTurnLines("▌ › hello world\nplain line\n▌ › second prompt")
	if len(monoLines) != 2 || monoLines[0] != 0 || monoLines[1] != 2 {
		t.Fatalf("expected monochrome prompt lines [0 2], got %v", monoLines)
	}
}

func TestFuzzyPromptHistorySearch(t *testing.T) {
	cfg, err := config.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &stubEngine{cfg: cfg, events: make(chan core.Event, 4)}
	app := NewApp(eng)
	app.Update(tea.WindowSizeMsg{Width: 100, Height: 24})

	app.recordHistorySubmit("fix parser crash in markdown")
	app.recordHistorySubmit("refactor git worktree panel")
	app.recordHistorySubmit("fix parser crash in markdown") // duplicate should dedupe
	app.recordHistorySubmit("add unit tests for approval")

	app.Update(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
	if !app.searchOpen || app.searchMode != "history" {
		t.Fatalf("expected Ctrl+R to open history search")
	}
	if len(app.historyMatches) != 3 {
		t.Fatalf("expected 3 deduplicated history entries, got %+v", app.historyMatches)
	}

	// Fuzzy query "fpc" matches "fix parser crash in markdown".
	app.searchInput.SetValue("fpc")
	app.recomputeHistoryMatches()
	if len(app.historyMatches) == 0 || app.historyMatches[0].text != "fix parser crash in markdown" {
		t.Fatalf("expected fuzzy match 'fix parser crash in markdown', got %+v", app.historyMatches)
	}

	// Enter applies selected match into composer and closes search bar.
	app.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if app.searchOpen {
		t.Fatalf("expected Enter to close history search")
	}
	if app.composer.Value() != "fix parser crash in markdown" {
		t.Fatalf("expected composer loaded with matched prompt, got %q", app.composer.Value())
	}
}
