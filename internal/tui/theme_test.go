package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/LukeKvamme/ovalcode/internal/config"
	"github.com/LukeKvamme/ovalcode/internal/core"
)

func TestBuiltinThemesCompileCleanly(t *testing.T) {
	themes := AvailableThemes("")
	if len(themes) < 6 {
		t.Fatalf("expected at least 6 built-in themes, got %d", len(themes))
	}
	for _, tm := range themes {
		th, spec := LoadTheme("", tm.Name)
		if spec.Name != tm.Name {
			t.Errorf("LoadTheme(%q) returned spec.Name=%q", tm.Name, spec.Name)
		}
		if th.selOpenANSI == "" {
			t.Errorf("theme %q produced empty selOpenANSI", tm.Name)
		}
		// Spot-check chrome, markdown, syntax, and mermaid styles render cleanly.
		if th.brand.Render("ovalcode") == "" || th.mdH1.Render("Title") == "" || th.synKeyword.Render("func") == "" || th.mmBorder.Render("┌─┐") == "" {
			t.Errorf("theme %q failed rendering core styles", tm.Name)
		}
	}

	// Monochrome falls back to clean reverse video for selection.
	mono, _ := LoadTheme("", "monochrome")
	if mono.selOpenANSI != "\x1b[7m" {
		t.Errorf("expected monochrome selection ANSI reverse video \\x1b[7m, got %q", mono.selOpenANSI)
	}
	// Emacs ANSI uses ANSI-256/16 codes (48;5;4;38;5;15).
	emacs, _ := LoadTheme("", "emacs-ansi")
	if !strings.Contains(emacs.selOpenANSI, "48;5;4") {
		t.Errorf("expected emacs-ansi ANSI selection code, got %q", emacs.selOpenANSI)
	}
}

func TestCustomThemeInheritanceAndOverrides(t *testing.T) {
	globalDir := t.TempDir()
	themesDir := ThemesDir(globalDir)
	if err := os.MkdirAll(themesDir, 0o755); err != nil {
		t.Fatal(err)
	}

	customJSON := `{
		"name": "solar-custom",
		"description": "Custom solarized-inspired override",
		"extends": "gruvbox-dark",
		"border": "ascii",
		"palette": {
			"accent": "#268bd2",
			"bg_selection": "#073642",
			"fg_selection": "#fdf6e3"
		},
		"overrides": {
			"markdown.h1": { "fg": "$accent", "bold": true, "underline": true },
			"syntax.comment": { "italic": false }
		}
	}`
	if err := os.WriteFile(filepath.Join(themesDir, "solar-custom.json"), []byte(customJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	avail := AvailableThemes(globalDir)
	found := false
	for _, tm := range avail {
		if tm.Name == "solar-custom" && tm.Custom {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected solar-custom in AvailableThemes: %+v", avail)
	}

	th, spec := LoadTheme(globalDir, "solar-custom")
	if spec.Name != "solar-custom" {
		t.Fatalf("expected spec.Name=solar-custom, got %q", spec.Name)
	}
	if th.border != lipgloss.ASCIIBorder() {
		t.Fatalf("expected ASCII border from custom theme")
	}
	if !strings.Contains(th.selOpenANSI, "48;2;7;54;66") {
		t.Fatalf("expected custom selection RGB background in selOpenANSI, got %q", th.selOpenANSI)
	}
}

func TestSettingsThemeHotSwapAndPersist(t *testing.T) {
	globalDir := t.TempDir()
	cfg := &config.Resolved{
		GlobalDir:    globalDir,
		WorkspaceDir: t.TempDir(),
		Settings:     config.StarterSettings(),
	}
	eng := &stubEngine{cfg: cfg, events: make(chan core.Event, 4), thinking: config.ThinkingAuto}
	app := NewApp(eng)
	app.Update(tea.WindowSizeMsg{Width: 120, Height: 30})

	if app.themeName != "tokyo-night" {
		t.Fatalf("expected initial theme tokyo-night, got %q", app.themeName)
	}
	genBefore := app.themeGen

	// Open /settings, select Theme row (10), press Right to switch to tokyo-light!
	app.handleSlashCommand("/settings")
	app.settingsIdx = 10
	app.Update(tea.KeyPressMsg{Code: tea.KeyRight})

	if app.themeName != "tokyo-light" {
		t.Fatalf("expected theme hot-swapped to tokyo-light, got %q", app.themeName)
	}
	if eng.savedUITheme != "tokyo-light" {
		t.Fatalf("expected SetUITheme persisted tokyo-light, got %q", eng.savedUITheme)
	}
	if app.themeGen <= genBefore {
		t.Fatalf("expected themeGen incremented on hot-swap")
	}
}
