package tui

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/LukeKvamme/ovalcode/internal/config"
	"github.com/LukeKvamme/ovalcode/internal/core"
	"github.com/LukeKvamme/ovalcode/internal/sandbox"
)

func newSandboxRecoveryTestApp(t *testing.T) (*App, *stubEngine) {
	t.Helper()
	cfg, err := config.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &stubEngine{cfg: cfg, events: make(chan core.Event, 16), thinking: config.ThinkingAuto}
	app := NewApp(eng)
	model, _ := app.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	return model.(*App), eng
}

func TestSBXCommandAliasAutocompleteAndRestartConfirmation(t *testing.T) {
	for _, prefix := range []string{"/sbx", "/sandbox"} {
		t.Run(prefix, func(t *testing.T) {
			app, eng := newSandboxRecoveryTestApp(t)
			app.composer.SetValue(prefix + " ")
			suggestions := app.computeSuggestions()
			var foundRestart bool
			for _, suggestion := range suggestions {
				if !strings.HasPrefix(suggestion.insertText, prefix+" ") {
					t.Fatalf("suggestion %q did not preserve command alias", suggestion.insertText)
				}
				if suggestion.label == "restart-daemon" {
					foundRestart = true
				}
			}
			if !foundRestart {
				t.Fatalf("restart-daemon missing from %s suggestions: %+v", prefix, suggestions)
			}

			app.handleSlashCommand(prefix + " restart-daemon")
			if !app.sbxRestartConfirm || !strings.Contains(app.View().Content, "ALL running local sandboxes") {
				t.Fatalf("expected explicit daemon restart confirmation: %s", app.View().Content)
			}
			model, cmd := app.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
			app = model.(*App)
			if cmd != nil || app.sbxRestartConfirm || eng.restartDaemonCalls != 0 {
				t.Fatal("Escape did not cancel daemon restart cleanly")
			}

			app.handleSlashCommand(prefix + " restart")
			model, cmd = app.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
			app = model.(*App)
			if cmd == nil {
				t.Fatal("confirmed restart did not return a command")
			}
			model, _ = app.Update(cmd())
			app = model.(*App)
			if eng.restartDaemonCalls != 1 {
				t.Fatalf("restart calls = %d, want 1", eng.restartDaemonCalls)
			}
		})
	}
}

func TestSandboxRecoveryPopupActions(t *testing.T) {
	tests := []struct {
		key    string
		action core.SandboxRecoveryAction
	}{
		{key: "r", action: core.RecoveryPollRetry},
		{key: "d", action: core.RecoveryRestartDaemon},
		{key: "x", action: core.RecoveryResetTarget},
	}
	for _, tt := range tests {
		t.Run(string(tt.action), func(t *testing.T) {
			app, eng := newSandboxRecoveryTestApp(t)
			app.gitOpen = true
			timeout := &sandbox.StartTimeoutError{
				SandboxName:  "ovalcode-ui-tweaks-direct-test",
				WorkspaceDir: "/tmp/ui-tweaks",
				StatusCode:   http.StatusGatewayTimeout,
				DaemonHint:   "daemon.log: ProxyCAInstallUnconfirmed",
				Err:          context.DeadlineExceeded,
			}
			model, _ := app.Update(gitActionResultMsg{
				err:          fmt.Errorf("ensure sandbox: %w", timeout),
				targetDir:    "/tmp/ui-tweaks",
				targetBranch: "ui-tweaks",
			})
			app = model.(*App)
			if app.sandboxRecovery == nil {
				t.Fatal("typed start timeout did not open recovery popup")
			}
			view := app.View().Content
			for _, want := range []string{"HTTP 504", "ProxyCAInstallUnconfirmed", "[r] Poll & retry", "[d] Restart sbx daemon", "[x] Recreate target sandbox", "[Esc] Cancel"} {
				if !strings.Contains(view, want) {
					t.Errorf("recovery view missing %q:\n%s", want, view)
				}
			}
			if got, want := lipgloss.Height(app.renderSandboxRecoveryBanner()), app.sandboxRecoveryBannerHeight(); got != want {
				t.Fatalf("rendered banner height=%d, layout height=%d", got, want)
			}

			model, cmd := app.Update(tea.KeyPressMsg{Code: rune(tt.key[0]), Text: tt.key})
			app = model.(*App)
			if cmd == nil || app.sandboxRecovery != nil {
				t.Fatal("recovery key did not dismiss popup and start an action")
			}
			model, _ = app.Update(cmd())
			app = model.(*App)
			if eng.recoveryAction != tt.action || eng.switchedWorkspace != "/tmp/ui-tweaks" {
				t.Fatalf("recovery action=%q workspace=%q", eng.recoveryAction, eng.switchedWorkspace)
			}
		})
	}
}

func TestSandboxRecoveryCancelAndRepeatedTimeout(t *testing.T) {
	app, eng := newSandboxRecoveryTestApp(t)
	newTimeout := func() error {
		return &sandbox.StartTimeoutError{SandboxName: "target", StatusCode: http.StatusGatewayTimeout, Err: context.DeadlineExceeded}
	}
	model, _ := app.Update(gitActionResultMsg{err: newTimeout(), targetDir: "/tmp/target", targetBranch: "target"})
	app = model.(*App)
	model, cmd := app.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	app = model.(*App)
	if cmd != nil || app.sandboxRecovery != nil || eng.recoveryAction != "" {
		t.Fatal("Escape did not cancel recovery without calling the engine")
	}

	eng.switchWorkspaceRecErr = newTimeout()
	model, _ = app.Update(gitActionResultMsg{err: newTimeout(), targetDir: "/tmp/target", targetBranch: "target"})
	app = model.(*App)
	model, cmd = app.Update(tea.KeyPressMsg{Code: 'r', Text: "r"})
	app = model.(*App)
	model, _ = app.Update(cmd())
	app = model.(*App)
	if app.sandboxRecovery == nil {
		t.Fatal("repeated typed timeout should reopen recovery popup")
	}

	// HTTP 500 internal error from a wedged sandbox also opens the recovery popup.
	app2, _ := newSandboxRecoveryTestApp(t)
	err500 := &sandbox.StartTimeoutError{
		SandboxName: "ovalcode-ui-tweaks-direct-test",
		StatusCode:  http.StatusInternalServerError,
		DaemonHint:  "daemon.log: CapabilityFatal",
		Err:         fmt.Errorf("HTTP 500 internal: request could not be completed"),
	}
	model, _ = app2.Update(gitActionResultMsg{err: err500, targetDir: "/tmp/ui-tweaks", targetBranch: "ui-tweaks"})
	app2 = model.(*App)
	if app2.sandboxRecovery == nil || !strings.Contains(app2.View().Content, "HTTP 500 internal error") {
		t.Fatalf("expected HTTP 500 to open recovery popup:\n%s", app2.View().Content)
	}
}
