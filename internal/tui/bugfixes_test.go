package tui

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/LukeKvamme/ovalcode/internal/config"
	"github.com/LukeKvamme/ovalcode/internal/core"
	"github.com/LukeKvamme/ovalcode/internal/git"
)

func TestTruncatePlainPreservesValidUTF8AndDisplayWidth(t *testing.T) {
	cases := []struct {
		in   string
		maxW int
	}{
		{"feat/café-résumé-branch", 12},
		{"日本語テスト文字列", 7},
		{"prefix — em dash — suffix", 11},
		{"short", 10},
		{"ab", 1},
	}
	for _, tc := range cases {
		got := truncatePlain(tc.in, tc.maxW)
		if !utf8.ValidString(got) {
			t.Errorf("truncatePlain(%q, %d) produced invalid UTF-8: %q", tc.in, tc.maxW, got)
		}
		if lipgloss.Width(got) > tc.maxW {
			t.Errorf("truncatePlain(%q, %d) exceeded width: got %d (%q)", tc.in, tc.maxW, lipgloss.Width(got), got)
		}
	}
}

func TestSuggestionsPopupNeverExceedsReservedHeight(t *testing.T) {
	cfg, err := config.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &stubEngine{cfg: cfg, events: make(chan core.Event, 4)}
	app := NewApp(eng)
	app.Update(tea.WindowSizeMsg{Width: 46, Height: 24})

	app.composer.SetValue("/")
	app.syncSuggestions()
	if len(app.suggestions) == 0 {
		t.Fatal("expected slash suggestions for '/'")
	}
	wantH := app.popupHeight()
	rendered := app.renderSuggestionsPopup()
	gotH := lipgloss.Height(rendered)
	if gotH != wantH {
		t.Fatalf("expected suggestions popup height %d at width 46, got %d:\n%s", wantH, gotH, stripANSI(rendered))
	}
}

func TestGitAutocompleteIncludesHistory(t *testing.T) {
	cfg, err := config.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &stubEngine{cfg: cfg, events: make(chan core.Event, 4)}
	app := NewApp(eng)
	app.composer.SetValue("/git ")
	app.syncSuggestions()

	found := false
	for _, s := range app.suggestions {
		if s.label == "history" && s.insertText == "/git history" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected '/git ' suggestions to include history, got %+v", app.suggestions)
	}
}

func TestGitBranchAddModesForwardPasteMessages(t *testing.T) {
	cfg, err := config.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"branch_add", "branch_add_base"} {
		eng := &stubEngine{cfg: cfg, events: make(chan core.Event, 4)}
		app := NewApp(eng)
		app.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
		app.gitOpen = true
		app.gitMode = mode
		app.gitInput.SetValue("")
		app.gitInput.Focus()

		m, _ := app.Update(tea.PasteMsg{Content: "feat/pasted-branch"})
		app = m.(*App)
		if app.gitInput.Value() != "feat/pasted-branch" {
			t.Errorf("mode %s: expected PasteMsg to update gitInput, got %q", mode, app.gitInput.Value())
		}
	}
}

func TestGitWorktreesTabScrollsWithCursor(t *testing.T) {
	cfg, err := config.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &stubEngine{cfg: cfg, events: make(chan core.Event, 4)}
	app := NewApp(eng)
	app.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	for i := range 10 {
		app.gitWorktrees = append(app.gitWorktrees, git.Worktree{
			Branch: fmt.Sprintf("feat/wt-%02d", i),
			Path:   fmt.Sprintf("/tmp/wt-%02d", i),
		})
	}
	app.gitWTIdx = 9
	rendered := stripANSI(app.renderGitWorktreesTab(40, 12))
	if !strings.Contains(rendered, "feat/wt-09") {
		t.Fatalf("expected worktrees tab to scroll to selected feat/wt-09:\n%s", rendered)
	}
	if app.gitWTScroll == 0 {
		t.Fatalf("expected gitWTScroll > 0 when selected item is at end of list")
	}
}

func TestSettingsPanelHitTestAndMouseWheel(t *testing.T) {
	cfg, err := config.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &stubEngine{cfg: cfg, events: make(chan core.Event, 4)}
	app := NewApp(eng)
	app.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	app.openSettings()

	railX := app.viewport.Width() + 2
	if got := app.hitTestRightRail(railX, 5); got != "settings" {
		t.Fatalf("expected hitTestRightRail to return 'settings', got %q", got)
	}

	app.settingsIdx = 2
	app.Update(tea.MouseWheelMsg{X: railX, Y: 5, Button: tea.MouseWheelDown})
	if app.settingsIdx != 3 {
		t.Fatalf("expected mouse wheel down on settings to advance settingsIdx to 3, got %d", app.settingsIdx)
	}
	app.Update(tea.MouseWheelMsg{X: railX, Y: 5, Button: tea.MouseWheelUp})
	if app.settingsIdx != 2 {
		t.Fatalf("expected mouse wheel up on settings to decrement settingsIdx to 2, got %d", app.settingsIdx)
	}
}

func TestThemeLightDetectionAndComposerStyles(t *testing.T) {
	dark, _ := LoadTheme("", "tokyo-night")
	light, _ := LoadTheme("", "tokyo-light")
	mono, _ := LoadTheme("", "monochrome")

	if dark.isLight {
		t.Errorf("expected tokyo-night to be detected as dark")
	}
	if !light.isLight {
		t.Errorf("expected tokyo-light to be detected as light")
	}
	if mono.isLight {
		t.Errorf("expected monochrome (empty bg) to default to dark")
	}

	cfg := &config.Resolved{
		GlobalDir:    t.TempDir(),
		WorkspaceDir: t.TempDir(),
		Settings:     config.StarterSettings(),
	}
	eng := &stubEngine{cfg: cfg, events: make(chan core.Event, 4)}
	app := NewApp(eng)
	app.applyTheme("tokyo-light")
	if !app.theme.isLight {
		t.Fatalf("expected app.theme.isLight after applyTheme(tokyo-light)")
	}
}
