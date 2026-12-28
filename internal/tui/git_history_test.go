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

func TestGitHistoryPgUpMovesMultipleCommitsAndSkipsConnectors(t *testing.T) {
	entries := []git.HistoryEntry{
		{Graph: "*", SHA: "aaa1111000000000", Subject: "commit 0"},
		{Graph: "|", SHA: ""},
		{Graph: "*", SHA: "bbb2222000000000", Subject: "commit 1"},
		{Graph: "|", SHA: ""},
		{Graph: "*", SHA: "ccc3333000000000", Subject: "commit 2"},
		{Graph: "|", SHA: ""},
		{Graph: "*", SHA: "ddd4444000000000", Subject: "commit 3"},
		{Graph: "|", SHA: ""},
		{Graph: "*", SHA: "eee5555000000000", Subject: "commit 4"},
	}
	app := &App{
		gitHistory:    entries,
		gitHistoryIdx: 8, // commit 4
	}
	app.moveGitHistoryCursor(-3)
	if app.gitHistoryIdx != 2 {
		t.Fatalf("expected moveGitHistoryCursor(-3) from index 8 to land on commit 1 (index 2), got %d", app.gitHistoryIdx)
	}
	// Moving past the top stops at the first valid commit row (index 0).
	app.moveGitHistoryCursor(-10)
	if app.gitHistoryIdx != 0 {
		t.Fatalf("expected moveGitHistoryCursor(-10) to clamp at index 0, got %d", app.gitHistoryIdx)
	}
}

func TestGitHistoryRefreshPreservesSelectedSHA(t *testing.T) {
	cfg, err := config.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &stubEngine{cfg: cfg, events: make(chan core.Event, 4)}
	app := NewApp(eng)
	app.gitHistory = []git.HistoryEntry{
		{Graph: "*", SHA: "aaa1111000000000", Subject: "first"},
		{Graph: "*", SHA: "bbb2222000000000", Subject: "second"},
	}
	app.gitHistoryIdx = 1

	// Refresh inserts a new commit at the top; selection should follow bbb2222.
	app.handleGitLoaded(gitStatusLoadedMsg{
		status: &git.StatusReport{Repo: git.RepoInfo{IsGitRepo: true, Branch: "main"}},
		history: []git.HistoryEntry{
			{Graph: "*", SHA: "0000000000000000", Subject: "newest"},
			{Graph: "*", SHA: "aaa1111000000000", Subject: "first"},
			{Graph: "*", SHA: "bbb2222000000000", Subject: "second"},
		},
	})
	if app.gitHistoryIdx != 2 {
		t.Fatalf("expected refresh to preserve SHA bbb2222 at index 2, got %d", app.gitHistoryIdx)
	}

	// If the previously selected SHA is gone, fall back to the first commit row.
	app.handleGitLoaded(gitStatusLoadedMsg{
		status: &git.StatusReport{Repo: git.RepoInfo{IsGitRepo: true, Branch: "main"}},
		history: []git.HistoryEntry{
			{Graph: "|", SHA: ""},
			{Graph: "*", SHA: "9999999000000000", Subject: "rewritten"},
		},
	})
	if app.gitHistoryIdx != 1 {
		t.Fatalf("expected missing SHA to reset to first commit row (index 1), got %d", app.gitHistoryIdx)
	}
}

func TestSelectedGitHistoryRowStylesWithoutNestedReset(t *testing.T) {
	cfg, err := config.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &stubEngine{cfg: cfg, events: make(chan core.Event, 4)}
	app := NewApp(eng)
	app.gitHistory = []git.HistoryEntry{
		{Graph: "*", SHA: "abcdef1234567890", Subject: "styled subject"},
	}
	app.gitHistoryIdx = 0

	row := app.renderGitHistoryRow(0, 60)
	afterCursor := strings.TrimPrefix(row, app.theme.suggestSel.Render("▸ "))
	if strings.Count(afterCursor, "\x1b[0m") > 1 {
		t.Errorf("expected selected history row body to have a single ANSI span (no nested resets), got %q", afterCursor)
	}
	if !strings.Contains(stripANSI(row), "styled subject") {
		t.Errorf("expected subject in rendered row, got %q", stripANSI(row))
	}
}
