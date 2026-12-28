package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/LukeKvamme/ovalcode/internal/config"
	"github.com/LukeKvamme/ovalcode/internal/core"
	"github.com/LukeKvamme/ovalcode/internal/git"
)

func TestGitPanelArrowKeysCycleTabs(t *testing.T) {
	cfg, err := config.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &stubEngine{
		cfg:    cfg,
		events: make(chan core.Event, 4),
		gitStatus: &git.StatusReport{
			Repo: git.RepoInfo{IsGitRepo: true, Branch: "main"},
		},
		gitWorktrees: []git.Worktree{
			{Path: "/tmp/repo", Branch: "main", IsMain: true},
			{Path: "/tmp/worktrees/feature", Branch: "feature"},
		},
	}
	app := NewApp(eng)
	app.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	app.openGitPanel(0)

	press := func(code rune) {
		t.Helper()
		m, _ := app.Update(tea.KeyPressMsg{Code: code})
		app = m.(*App)
	}

	for want := 1; want < len(gitTabNames); want++ {
		press(tea.KeyRight)
		if app.gitTab != want {
			t.Fatalf("Right arrow: got Git tab %d, want %d", app.gitTab, want)
		}
	}
	if got := stripANSI(app.View().Content); !strings.Contains(got, "History") {
		t.Fatalf("expected History tab to render after arrow navigation:\n%s", got)
	}

	// Right wraps to Changes; Left wraps back to History.
	press(tea.KeyRight)
	if app.gitTab != 0 {
		t.Fatalf("Right arrow should wrap to Changes, got tab %d", app.gitTab)
	}
	press(tea.KeyLeft)
	if app.gitTab != len(gitTabNames)-1 {
		t.Fatalf("Left arrow should wrap to History, got tab %d", app.gitTab)
	}

	// Existing Tab navigation remains available.
	m, _ := app.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	app = m.(*App)
	if app.gitTab != 0 {
		t.Fatalf("Tab should advance from History to Changes, got tab %d", app.gitTab)
	}
}

func TestGitPanelArrowKeysRemainTextEditingInInputModes(t *testing.T) {
	cfg, err := config.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &stubEngine{cfg: cfg, events: make(chan core.Event, 4)}
	app := NewApp(eng)
	app.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	app.openGitPanel(2)
	app.gitMode = "branch_add"
	app.gitInput.SetValue("feature")
	app.gitInput.Focus()
	app.gitInput.CursorEnd()

	for _, code := range []rune{tea.KeyLeft, tea.KeyRight} {
		m, _ := app.Update(tea.KeyPressMsg{Code: code})
		app = m.(*App)
		if app.gitTab != 2 {
			t.Fatalf("arrow key %v changed Git tab while editing: got %d", code, app.gitTab)
		}
		if got := app.gitInput.Value(); got != "feature" {
			t.Fatalf("arrow key %v changed input value: got %q", code, got)
		}
	}
}
