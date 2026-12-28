package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/LukeKvamme/ovalcode/internal/config"
	"github.com/LukeKvamme/ovalcode/internal/core"
	"github.com/LukeKvamme/ovalcode/internal/git"
)

func TestGitHistoryTabRendersGraphRefsAndWorktrees(t *testing.T) {
	cfg, err := config.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &stubEngine{
		cfg:    cfg,
		events: make(chan core.Event, 4),
		gitStatus: &git.StatusReport{Repo: git.RepoInfo{
			IsGitRepo: true,
			Branch:    "main",
		}},
		gitHistory: []git.HistoryEntry{
			{Graph: "*", SHA: "abcdef1234567890", Refs: []string{"feature", "origin/main"}, Author: "Test User", When: "2m ago", Subject: "feature work"},
			{Graph: "|\\", SHA: ""},
			{Graph: "*", SHA: "1234567890abcdef", Refs: []string{"main"}, Author: "Test User", When: "1h ago", Subject: "base commit"},
		},
		gitWorktrees: []git.Worktree{
			{Path: "/tmp/worktrees/feature", Branch: "feature", HeadSHA: "abcdef1", Dirty: true},
		},
	}
	app := NewApp(eng)
	app.Update(tea.WindowSizeMsg{Width: 120, Height: 34})

	cmd := app.handleSlashCommand("/git history")
	if !app.gitOpen || app.gitTab != 4 || cmd == nil {
		t.Fatalf("expected /git history to open History tab, open=%v tab=%d cmd=%v", app.gitOpen, app.gitTab, cmd)
	}
	m, _ := app.Update(cmd())
	app = m.(*App)

	view := stripANSI(app.View().Content)
	for _, want := range []string{"History", "feature work", "origin/main", "wt:feature*", "base commit"} {
		if !strings.Contains(view, want) {
			t.Errorf("expected History view to contain %q:\n%s", want, view)
		}
	}

	// Graph connector rows are not selectable; Down moves from the first commit to the last.
	m, _ = app.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	app = m.(*App)
	if app.gitHistoryIdx != 2 {
		t.Fatalf("expected Down to select next commit row, got index %d", app.gitHistoryIdx)
	}
}

func TestHistoryWorktreeLabelsMatchAbbreviatedSHA(t *testing.T) {
	app := &App{gitWorktrees: []git.Worktree{
		{Path: "/tmp/worktrees/feature", HeadSHA: "abcdef1"},
		{Path: "/tmp/other", HeadSHA: "1234567"},
	}}
	labels := app.gitHistoryRefLabels(git.HistoryEntry{SHA: "abcdef1234567890"})
	if len(labels) != 1 || labels[0] != "wt:feature" {
		t.Fatalf("expected matching worktree label, got %v", labels)
	}
}
