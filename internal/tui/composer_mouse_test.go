package tui

import (
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/LukeKvamme/ovalcode/internal/config"
	"github.com/LukeKvamme/ovalcode/internal/core"
)

func TestComposerMouseClickSingleAndMultiline(t *testing.T) {
	cfg, err := config.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &stubEngine{cfg: cfg, events: make(chan core.Event, 4)}
	app := NewApp(eng)
	app.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	app.composer.SetValue("hello world\nsecond line\nthird")
	app.syncComposerHeight()

	rect := app.composerRect()
	// Click inside line 0 at "world" (col 6).
	if !app.handleComposerClick(tea.MouseClickMsg{X: rect.textX0 + 6, Y: rect.y0, Button: tea.MouseLeft}) {
		t.Fatal("expected composer click on line 0 handled")
	}
	if app.composer.Line() != 0 || app.composer.Column() != 6 {
		t.Fatalf("expected caret (0,6), got (%d,%d)", app.composer.Line(), app.composer.Column())
	}

	// Click inside line 1 at col 3.
	app.handleComposerClick(tea.MouseClickMsg{X: rect.textX0 + 3, Y: rect.y0 + 1, Button: tea.MouseLeft})
	if app.composer.Line() != 1 || app.composer.Column() != 3 {
		t.Fatalf("expected caret (1,3), got (%d,%d)", app.composer.Line(), app.composer.Column())
	}

	// Clicking past end of line 2 clamps to end of "third" (col 5).
	app.handleComposerClick(tea.MouseClickMsg{X: rect.textX0 + 40, Y: rect.y0 + 2, Button: tea.MouseLeft})
	if app.composer.Line() != 2 || app.composer.Column() != 5 {
		t.Fatalf("expected caret clamped to (2,5), got (%d,%d)", app.composer.Line(), app.composer.Column())
	}

	// Clicking left prompt snaps to col 0 of that line.
	app.handleComposerClick(tea.MouseClickMsg{X: rect.x0, Y: rect.y0 + 1, Button: tea.MouseLeft})
	if app.composer.Line() != 1 || app.composer.Column() != 0 {
		t.Fatalf("expected prompt click to place caret at (1,0), got (%d,%d)", app.composer.Line(), app.composer.Column())
	}
}

func TestComposerMouseClickWrappedAndNarrowInput(t *testing.T) {
	cfg, err := config.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &stubEngine{cfg: cfg, events: make(chan core.Event, 4)}
	app := NewApp(eng)
	app.Update(tea.WindowSizeMsg{Width: 22, Height: 24}) // textW = 16
	app.composer.SetValue("alpha beta gamma delta")
	app.syncComposerHeight()

	rect := app.composerRect()
	rows := buildComposerVisualRows(app.composer.Value(), rect.textW)
	if len(rows) < 2 {
		t.Fatalf("expected wrapped visual rows at width 22 (textW=%d), got %+v", rect.textW, rows)
	}

	// Click on the second visual row at offset 2.
	app.handleComposerClick(tea.MouseClickMsg{X: rect.textX0 + 2, Y: rect.y0 + 1, Button: tea.MouseLeft})
	wantCol := rows[1].runeStart + 2
	if app.composer.Line() != 0 || app.composer.Column() != wantCol {
		t.Fatalf("expected wrapped caret (0,%d), got (%d,%d) (rows=%+v)", wantCol, app.composer.Line(), app.composer.Column(), rows)
	}
}

func TestComposerMouseClickWideRunesAndFocusRestore(t *testing.T) {
	// Each CJK rune occupies 2 terminal columns.
	if got := runeOffsetAtDisplayCol([]rune("日本語"), 0); got != 0 {
		t.Fatalf("expected offset 0 at col 0, got %d", got)
	}
	if got := runeOffsetAtDisplayCol([]rune("日本語"), 2); got != 1 {
		t.Fatalf("expected offset 1 at col 2, got %d", got)
	}
	if got := runeOffsetAtDisplayCol([]rune("日本語"), 4); got != 2 {
		t.Fatalf("expected offset 2 at col 4, got %d", got)
	}

	cfg, err := config.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &stubEngine{cfg: cfg, events: make(chan core.Event, 4)}
	app := NewApp(eng)
	app.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	app.showToolsTile = true
	app.relayout()
	app.setTileFocus("tools")
	app.composer.SetValue("abcdef")
	rect := app.composerRect()

	// Clicking composer restores focus from side tile and moves caret cleanly.
	app.Update(tea.MouseClickMsg{X: rect.textX0 + 3, Y: rect.y0, Button: tea.MouseLeft})
	if app.focusedTile != "" {
		t.Fatalf("expected composer click to clear focusedTile, got %q", app.focusedTile)
	}
	if app.composer.Column() != 3 {
		t.Fatalf("expected caret at col 3, got %d", app.composer.Column())
	}
}
