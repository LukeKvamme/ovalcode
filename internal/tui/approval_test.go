package tui

import (
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/LukeKvamme/ovalcode/internal/config"
	"github.com/LukeKvamme/ovalcode/internal/core"
)

func TestApprovalReviewFullDiffScrollingAndStats(t *testing.T) {
	cfg, err := config.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &stubEngine{cfg: cfg, events: make(chan core.Event, 4)}
	app := NewApp(eng)
	app.Update(tea.WindowSizeMsg{Width: 100, Height: 24})

	var diffLines []string
	diffLines = append(diffLines,
		"diff --git a/a.go b/a.go",
		"--- a/a.go",
		"+++ b/a.go",
		"@@ -1,2 +1,40 @@",
	)
	for i := 1; i <= 40; i++ {
		diffLines = append(diffLines, fmt.Sprintf("+added line %02d", i))
	}
	diffLines = append(diffLines,
		"diff --git a/b.go b/b.go",
		"--- a/b.go",
		"+++ b/b.go",
		"@@ -1 +1 @@",
		"-old line",
		"+new line",
	)

	app.handleCoreEvent(core.ApprovalRequestedEvent{
		ID:       "ap-1",
		ToolName: "git_branch_merge",
		Target:   "host",
		Summary:  "Merge feat/x into main",
		Warning:  "Modifies 2 files",
		Diff:     strings.Join(diffLines, "\n"),
	}, false)

	banner := stripANSI(app.renderApprovalBanner())
	for _, want := range []string{"2 files  +41 -1", "Modifies 2 files", "press [v] to review full diff"} {
		if !strings.Contains(banner, want) {
			t.Errorf("expected compact approval banner to contain %q:\n%s", want, banner)
		}
	}

	// Open full-screen approval review with 'v'.
	m, _ := app.Update(tea.KeyPressMsg{Code: 'v', Text: "v"})
	app = m.(*App)
	if !app.approvalReviewOpen {
		t.Fatal("expected 'v' to open full approval review")
	}
	view := stripANSI(app.View().Content)
	if !strings.Contains(view, "Approval Review") || !strings.Contains(view, "2 files  +41 -1") {
		t.Fatalf("expected Approval Review header & stats:\n%s", view)
	}

	// Scroll to bottom and confirm final diff hunk is visible.
	m, _ = app.Update(tea.KeyPressMsg{Code: tea.KeyEnd})
	app = m.(*App)
	bottomView := stripANSI(app.View().Content)
	if !strings.Contains(bottomView, "+new line") {
		t.Fatalf("expected End to scroll to bottom of full diff:\n%s", bottomView)
	}

	// Esc exits full review back to compact banner without rejecting.
	m, _ = app.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	app = m.(*App)
	if app.approvalReviewOpen || app.pendingApproval == nil {
		t.Fatalf("expected Esc in review to return to compact banner without rejecting (review=%v, pending=%v)", app.approvalReviewOpen, app.pendingApproval != nil)
	}
}

func TestApprovalReviewEnforcesPerCallOnly(t *testing.T) {
	cfg, err := config.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &stubEngine{cfg: cfg, events: make(chan core.Event, 4)}
	app := NewApp(eng)
	app.Update(tea.WindowSizeMsg{Width: 100, Height: 24})

	app.handleCoreEvent(core.ApprovalRequestedEvent{
		ID:          "ap-per-call",
		ToolName:    "host_make",
		Target:      "host",
		Summary:     "Run make test",
		Warning:     "Runs on host",
		Diff:        "diff --git a/Makefile b/Makefile\n+++ b/Makefile\n+test:\n",
		PerCallOnly: true,
	}, false)

	// Enter full review and confirm [a] is hidden and ignored.
	m, _ := app.Update(tea.KeyPressMsg{Code: 'v', Text: "v"})
	app = m.(*App)
	reviewPlain := stripANSI(app.View().Content)
	if strings.Contains(reviewPlain, "Allow for session") {
		t.Fatalf("expected PerCallOnly review to hide '[a] Allow for session':\n%s", reviewPlain)
	}
	if !strings.Contains(reviewPlain, "per-call approval required") {
		t.Fatalf("expected PerCallOnly notice in review:\n%s", reviewPlain)
	}

	m, _ = app.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	app = m.(*App)
	if app.pendingApproval == nil {
		t.Fatal("expected 'a' to be ignored for PerCallOnly approval in review mode")
	}

	// 'y' approves once and clears review state.
	m, _ = app.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	app = m.(*App)
	if app.pendingApproval != nil || app.approvalReviewOpen {
		t.Fatal("expected 'y' to approve once and close approval review")
	}
	if eng.approvalDecision != core.ApprovalApprove {
		t.Fatalf("expected ApprovalApprove, got %v", eng.approvalDecision)
	}
}

func TestSummarizeUnifiedDiff(t *testing.T) {
	stats := summarizeUnifiedDiff("diff --git a/x.go b/x.go\n--- a/x.go\n+++ b/x.go\n+one\n+two\n-old\n")
	if stats.files != 1 || stats.added != 2 || stats.deleted != 1 {
		t.Fatalf("unexpected diff stats: %+v", stats)
	}
	if got := formatApprovalDiffStats(stats); got != "1 file  +2 -1" {
		t.Fatalf("unexpected formatted stats: %q", got)
	}
}
