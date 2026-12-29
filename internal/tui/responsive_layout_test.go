package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/LukeKvamme/ovalcode/internal/config"
	"github.com/LukeKvamme/ovalcode/internal/core"
)

func TestNarrowTerminalFullWidthDrawerFallback(t *testing.T) {
	cfg, err := config.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &stubEngine{cfg: cfg, events: make(chan core.Event, 4)}
	app := NewApp(eng)
	app.Update(tea.WindowSizeMsg{Width: 58, Height: 24})

	// Open /settings below the 68-col rail threshold: renders full width instead of disappearing.
	app.handleSlashCommand("/settings")
	if !app.narrowDrawerActive() {
		t.Fatal("expected narrowDrawerActive=true at width 58 with settings open")
	}
	view := stripANSI(app.View().Content)
	if !strings.Contains(view, "Settings") {
		t.Fatalf("expected full-width Settings drawer visible at width 58:\n%s", view)
	}
	if got := app.hitTestRightRail(5, 4); got != "settings" {
		t.Fatalf("expected hitTestRightRail to map narrow body to 'settings', got %q", got)
	}
	if _, ok := app.selectablePaneRect("chat"); ok {
		t.Fatal("expected chat pane disabled while narrow drawer replaces body")
	}

	// Open /help below threshold: help selectable rect starts at x0=2.
	app.handleSlashCommand("/help")
	rect, ok := app.selectablePaneRect("help")
	if !ok || rect.x0 != 2 {
		t.Fatalf("expected narrow help selectablePaneRect at x0=2, got ok=%v rect=%+v", ok, rect)
	}
	if got := app.helpVP.Width(); got != 54 {
		t.Fatalf("expected narrow helpVP width 54 (58-4), got %d", got)
	}

	// Resizing back to wide restores side-by-side right rail.
	app.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	if app.narrowDrawerActive() || app.rightRailWidth() == 0 {
		t.Fatalf("expected wide side-by-side rail restored at width 120")
	}
}

func TestAdjustableRailWidthAndTileSplit(t *testing.T) {
	cfg, err := config.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &stubEngine{cfg: cfg, events: make(chan core.Event, 4)}
	app := NewApp(eng)
	app.showThinkingTile = true
	app.showToolsTile = true
	app.Update(tea.WindowSizeMsg{Width: 140, Height: 32})

	baseRail := app.rightRailWidth()
	app.Update(tea.KeyPressMsg{Code: '.', Mod: tea.ModAlt})
	if app.effectiveRailPct() != 49 {
		t.Fatalf("expected Alt+. to bump railPct to 49, got %d", app.effectiveRailPct())
	}
	if app.rightRailWidth() <= baseRail {
		t.Fatalf("expected rail width to grow (%d -> %d)", baseRail, app.rightRailWidth())
	}

	// Rail pct clamps cleanly at 25..65.
	for range 10 {
		app.Update(tea.KeyPressMsg{Code: ',', Mod: tea.ModAlt})
	}
	if app.effectiveRailPct() != 25 {
		t.Fatalf("expected railPct clamped at 25, got %d", app.effectiveRailPct())
	}

	// Thinking/Tools split adjusts cleanly and stays in sync with selectablePaneRect & hitTestRightRail.
	baseTop := app.thinkingTileHeight(app.viewport.Height())
	app.Update(tea.KeyPressMsg{Code: '=', Mod: tea.ModAlt})
	app.Update(tea.KeyPressMsg{Code: '=', Mod: tea.ModAlt})
	newTop := app.thinkingTileHeight(app.viewport.Height())
	if newTop <= baseTop {
		t.Fatalf("expected Alt+= to grow Thinking tile height (%d -> %d)", baseTop, newTop)
	}

	toolsRect, ok := app.selectablePaneRect("tools")
	if !ok || toolsRect.y0 != 1+newTop+2 {
		t.Fatalf("expected tools pane y0 synced with thinkingTileHeight (%d), got ok=%v rect=%+v", 1+newTop+2, ok, toolsRect)
	}
	railX := app.viewport.Width() + 4
	if got := app.hitTestRightRail(railX, 1+newTop-1); got != "thinking" {
		t.Fatalf("expected row above split to hit 'thinking', got %q", got)
	}
	if got := app.hitTestRightRail(railX, 1+newTop); got != "tools" {
		t.Fatalf("expected row at split to hit 'tools', got %q", got)
	}
}
