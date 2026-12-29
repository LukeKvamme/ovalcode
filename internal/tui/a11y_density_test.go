package tui

import (
	"strings"
	"testing"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/LukeKvamme/ovalcode/internal/config"
	"github.com/LukeKvamme/ovalcode/internal/core"
)

func TestHighContrastThemeAndNonColorStatusCues(t *testing.T) {
	th, spec := LoadTheme("", "high-contrast")
	if spec.Name != "high-contrast" {
		t.Fatalf("expected high-contrast theme loaded, got %q", spec.Name)
	}
	if th.border != lipgloss.ThickBorder() {
		t.Fatalf("expected thick borders on high-contrast theme")
	}
	found := false
	for _, tm := range AvailableThemes("") {
		if tm.Name == "high-contrast" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected high-contrast listed in AvailableThemes")
	}
	// Context pressure includes explicit text symbols ('!', '!!') in addition to color.
	cfg, err := config.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &stubEngine{cfg: cfg, events: make(chan core.Event, 4)}
	app := NewApp(eng)
	app.Update(tea.WindowSizeMsg{Width: 120, Height: 24})
	app.contextLimit = 10000
	app.contextUsed = 8800
	if !strings.Contains(stripANSI(app.renderFooter()), "(88%)!!") {
		t.Fatalf("expected non-color critical cue '!!' in footer: %q", stripANSI(app.renderFooter()))
	}
}

func TestReducedMotionStopsSpinnerAndUsesStaticGlyph(t *testing.T) {
	cfg, err := config.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &stubEngine{cfg: cfg, events: make(chan core.Event, 4)}
	app := NewApp(eng)
	app.Update(tea.WindowSizeMsg{Width: 120, Height: 24})

	// Toggle row 11 (Reduced motion) in /settings.
	app.handleSlashCommand("/settings")
	app.settingsIdx = 11
	app.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !app.reducedMotion {
		t.Fatal("expected settings row 11 to enable reducedMotion")
	}

	app.turnActive = true
	footer := stripANSI(app.renderFooter())
	if !strings.Contains(footer, "• Prefilling…") {
		t.Fatalf("expected static '•' glyph in reduced-motion footer, got %q", footer)
	}
	_, cmd := app.Update(spinner.TickMsg{})
	if cmd != nil {
		t.Fatal("expected spinner.TickMsg suppressed when reducedMotion is enabled")
	}
}

func TestCompactDensityTightensSpacingAndComposer(t *testing.T) {
	cfg, err := config.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &stubEngine{cfg: cfg, events: make(chan core.Event, 4)}
	app := NewApp(eng)
	app.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	app.entries = []viewEntry{
		{id: 1, kind: entryUser, text: "hello"},
		{id: 2, kind: entryAssistant, text: "world"},
	}
	app.refreshViewport()
	normalLines := strings.Count(app.paneRaw["chat"], "\n") + 1
	normalVP := app.viewport.Height()

	// Toggle row 12 (Compact density) in /settings.
	app.handleSlashCommand("/settings")
	app.settingsIdx = 12
	app.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	app.refreshViewport()
	if !app.compactDensity {
		t.Fatal("expected settings row 12 to enable compactDensity")
	}
	compactLines := strings.Count(app.paneRaw["chat"], "\n") + 1
	if compactLines >= normalLines {
		t.Fatalf("expected fewer lines in compact density (%d -> %d)", normalLines, compactLines)
	}
	if app.lastComposerHeight != 1 {
		t.Fatalf("expected compact density min composer height 1, got %d", app.lastComposerHeight)
	}
	if app.viewport.Height() != normalVP+2 {
		t.Fatalf("expected viewport height to gain 2 rows (%d -> %d)", normalVP, app.viewport.Height())
	}
}
