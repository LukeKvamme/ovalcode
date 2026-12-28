package tui

import (
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/LukeKvamme/ovalcode/internal/config"
	"github.com/LukeKvamme/ovalcode/internal/core"
)

func TestRefreshAndReloadRequestRestart(t *testing.T) {
	eng := &stubEngine{cfg: &config.Resolved{WorkspaceDir: "/tmp/repo", GlobalDir: "/tmp/global"}, events: make(chan core.Event, 4)}
	app := NewApp(eng)
	app.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	var requested *RestartRequest
	app.requestRestart = func(request RestartRequest) tea.Cmd {
		requested = &request
		return tea.Quit
	}

	for _, command := range []string{"/refresh", "/reload"} {
		cmd := app.handleSlashCommand(command)
		if cmd == nil || requested == nil {
			t.Fatalf("%s did not request restart", command)
		}
		if requested.WorkspaceDir != "/tmp/repo" || requested.GlobalDir != "/tmp/global" || requested.ResumeSessionPath != "/tmp/sess-1.jsonl" || requested.ModelProfile != "test-profile" {
			t.Fatalf("%s restart request lost runtime state: %+v", command, requested)
		}
		if cmd := app.handleRefreshCommand(); cmd != nil {
			t.Fatal("duplicate refresh request should be ignored")
		}
		app.refreshPending = false
		requested = nil
	}
}

func TestRefreshBlockedByPendingApproval(t *testing.T) {
	eng := &stubEngine{cfg: &config.Resolved{WorkspaceDir: "/tmp/repo", GlobalDir: "/tmp/global"}, events: make(chan core.Event, 4)}
	app := NewApp(eng)
	app.turnActive = true
	app.pendingApproval = &core.ApprovalRequestedEvent{ID: "approval-1"}
	called := false
	app.requestRestart = func(RestartRequest) tea.Cmd {
		called = true
		return tea.Quit
	}
	if cmd := app.handleRefreshCommand(); cmd != nil || called {
		t.Fatal("refresh must be blocked while an approval is pending")
	}
	if eng.canceled {
		t.Fatal("pending approval must be resolved before cancelling the active turn")
	}
}

func TestRefreshDuringTurnRequiresConfirmation(t *testing.T) {
	eng := &stubEngine{cfg: &config.Resolved{WorkspaceDir: "/tmp/repo", GlobalDir: "/tmp/global"}, events: make(chan core.Event, 4)}
	app := NewApp(eng)
	app.turnActive = true
	called := false
	app.requestRestart = func(RestartRequest) tea.Cmd {
		called = true
		return tea.Quit
	}
	if cmd := app.handleRefreshCommand(); cmd != nil || called {
		t.Fatal("first refresh during active turn must request confirmation")
	}
	if !eng.canceled {
		t.Fatal("refresh during active turn should cancel the turn before shutdown")
	}
	if cmd := app.handleRefreshCommand(); cmd == nil || !called {
		t.Fatal("second refresh during active turn should confirm restart")
	}
}

func TestRefreshConfirmResetsOnNextTurn(t *testing.T) {
	eng := &stubEngine{cfg: &config.Resolved{WorkspaceDir: "/tmp/repo", GlobalDir: "/tmp/global"}, events: make(chan core.Event, 4)}
	app := NewApp(eng)
	app.turnActive = true
	called := false
	app.requestRestart = func(RestartRequest) tea.Cmd {
		called = true
		return tea.Quit
	}

	// First /refresh cancels Turn 1 and arms refreshConfirm.
	if cmd := app.handleRefreshCommand(); cmd != nil || called || !app.refreshConfirm {
		t.Fatalf("expected first /refresh to arm confirmation, got cmd=%v called=%v confirm=%v", cmd, called, app.refreshConfirm)
	}
	// Turn 1 ends and Turn 2 begins without confirming restart.
	app.Update(coreEventMsg{ev: core.TurnFinishedEvent{TurnID: 1, StopReason: "cancelled"}, ok: true})
	if app.refreshConfirm {
		t.Fatal("refreshConfirm must reset when turn finishes")
	}
	app.Update(coreEventMsg{ev: core.TurnStartedEvent{TurnID: 2}, ok: true})
	eng.canceled = false

	// /refresh during Turn 2 must cancel Turn 2 and require confirmation again.
	if cmd := app.handleRefreshCommand(); cmd != nil || called || !eng.canceled {
		t.Fatalf("expected /refresh in Turn 2 to cancel and require confirmation, got cmd=%v called=%v canceled=%v", cmd, called, eng.canceled)
	}
}
