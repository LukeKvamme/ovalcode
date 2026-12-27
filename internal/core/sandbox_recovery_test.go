package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LukeKvamme/ovalcode/internal/config"
	"github.com/LukeKvamme/ovalcode/internal/llm"
	"github.com/LukeKvamme/ovalcode/internal/sandbox"
	"github.com/LukeKvamme/ovalcode/internal/session"
)

func newSandboxRecoveryTestEngine(t *testing.T, prov *sandbox.MockProvider) (*Engine, string, string) {
	t.Helper()
	globalDir := t.TempDir()
	workspace := t.TempDir()
	target := t.TempDir()
	settings := config.StarterSettings()
	settings.DefaultModel = "test-model"
	settings.Models = map[string]config.ModelProfile{
		"test-model": {Dialect: config.DialectOllama, BaseURL: "http://127.0.0.1:1", Model: "test-model"},
	}
	if _, err := config.SaveGlobalSettings(globalDir, settings); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(globalDir, workspace)
	if err != nil {
		t.Fatal(err)
	}
	scripted := &scriptedProvider{profile: settings.Models["test-model"]}
	eng, err := NewEngine(Options{
		Config:          cfg,
		SandboxProvider: prov,
		LLMFactory: func(string, config.ModelProfile) (llm.Provider, error) {
			return scripted, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	eng.processCheck = func(context.Context, repoScope) (bool, error) { return false, nil }
	if err := eng.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })
	return eng, workspace, target
}

func TestRestartSandboxDaemonReensuresActiveWorkspace(t *testing.T) {
	prov := sandbox.NewMockProvider()
	eng, workspace, _ := newSandboxRecoveryTestEngine(t, prov)

	eng.mu.Lock()
	eng.turnActive = true
	eng.mu.Unlock()
	if err := eng.RestartSandboxDaemon(context.Background()); !errors.Is(err, ErrTurnInProgress) {
		t.Fatalf("RestartSandboxDaemon during turn error = %v", err)
	}
	if prov.RestartCount != 0 {
		t.Fatal("daemon restarted during an active turn")
	}
	eng.mu.Lock()
	eng.turnActive = false
	eng.mu.Unlock()

	if err := eng.RestartSandboxDaemon(context.Background()); err != nil {
		t.Fatalf("RestartSandboxDaemon() error: %v", err)
	}
	if prov.RestartCount != 1 || prov.RetryCount != 1 {
		t.Fatalf("restart=%d retry=%d, want 1 each", prov.RestartCount, prov.RetryCount)
	}
	eng.mu.Lock()
	status := eng.sbx.Status()
	gotWorkspace := eng.cfg.WorkspaceDir
	eng.mu.Unlock()
	if status != "running" || gotWorkspace != workspace {
		t.Fatalf("active sandbox was not restored: status=%q workspace=%q", status, gotWorkspace)
	}
}

func TestResetSandboxFailureClearsDeletedActiveHandle(t *testing.T) {
	prov := sandbox.NewMockProvider()
	eng, _, _ := newSandboxRecoveryTestEngine(t, prov)
	prov.EnsureErrors = []error{errors.New("creation failed")}

	if err := eng.ResetSandbox(context.Background()); err == nil {
		t.Fatal("expected reset failure")
	}
	eng.mu.Lock()
	active := eng.sbx
	sbxErr := eng.sbxErr
	eng.mu.Unlock()
	if active != nil || sbxErr == nil {
		t.Fatalf("stale active handle survived failed reset: active=%v err=%v", active, sbxErr)
	}
	status, err := eng.SandboxStatus(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if status.State != "unavailable" {
		t.Fatalf("SandboxStatus state = %q, want unavailable", status.State)
	}
}

func TestSwitchWorkspaceRecoveryActions(t *testing.T) {
	tests := []struct {
		name         string
		action       SandboxRecoveryAction
		wantRetries  int
		wantResets   int
		wantRestarts int
	}{
		{name: "poll and retry", action: RecoveryPollRetry, wantRetries: 1},
		{name: "restart daemon", action: RecoveryRestartDaemon, wantRetries: 1, wantRestarts: 1},
		{name: "reset target", action: RecoveryResetTarget, wantResets: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			prov := sandbox.NewMockProvider()
			eng, _, target := newSandboxRecoveryTestEngine(t, prov)
			if err := eng.SwitchWorkspaceRecover(context.Background(), target, tt.action); err != nil {
				t.Fatalf("SwitchWorkspaceRecover() error: %v", err)
			}
			if prov.RetryCount != tt.wantRetries || prov.ResetCount != tt.wantResets || prov.RestartCount != tt.wantRestarts {
				t.Fatalf("recovery counts: retry=%d reset=%d restart=%d", prov.RetryCount, prov.ResetCount, prov.RestartCount)
			}
			if eng.Config().WorkspaceDir != target {
				t.Fatalf("workspace = %q, want %q", eng.Config().WorkspaceDir, target)
			}
		})
	}
}

func TestSwitchWorkspaceRestartDaemonRestoresPreviousOnFailure(t *testing.T) {
	prov := sandbox.NewMockProvider()
	eng, workspace, target := newSandboxRecoveryTestEngine(t, prov)
	timeout := func() error {
		return &sandbox.StartTimeoutError{SandboxName: "target", Err: context.DeadlineExceeded}
	}
	// Three failed target attempts are followed by a successful restore of
	// the previous workspace through EnsureWithRetry.
	prov.EnsureErrors = []error{timeout(), timeout(), timeout()}

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // Simulate the target retry exhausting the caller's deadline.
	err := eng.SwitchWorkspaceRecover(ctx, target, RecoveryRestartDaemon)
	if err == nil || !strings.Contains(err.Error(), "ensure sandbox for "+target) {
		t.Fatalf("expected target switch error, got %v", err)
	}
	if strings.Contains(err.Error(), "additionally failed") {
		t.Fatalf("previous workspace restoration failed: %v", err)
	}
	if prov.RestartCount != 1 || prov.RetryCount != 2 {
		t.Fatalf("restart=%d retry=%d, want 1 and 2", prov.RestartCount, prov.RetryCount)
	}
	eng.mu.Lock()
	gotWorkspace := eng.cfg.WorkspaceDir
	status := eng.sbx.Status()
	eng.mu.Unlock()
	if gotWorkspace != workspace || status != "running" {
		t.Fatalf("previous workspace not restored: workspace=%q status=%q", gotWorkspace, status)
	}
}

func TestSwitchWorkspaceRestartDaemonRestoresPreviousAfterSessionFailure(t *testing.T) {
	prov := sandbox.NewMockProvider()
	eng, workspace, target := newSandboxRecoveryTestEngine(t, prov)
	// A regular file where the target's session directory should be makes
	// session.New fail deterministically, even when tests run as root.
	blocker := session.SessionsDir(eng.Config().GlobalDir, target)
	if err := os.MkdirAll(filepath.Dir(blocker), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(blocker, []byte("block session directory"), 0o600); err != nil {
		t.Fatal(err)
	}

	err := eng.SwitchWorkspaceRecover(context.Background(), target, RecoveryRestartDaemon)
	if err == nil || !strings.Contains(err.Error(), "create session for "+target) {
		t.Fatalf("expected target session creation error, got %v", err)
	}
	if strings.Contains(err.Error(), "additionally failed") {
		t.Fatalf("previous workspace restoration failed: %v", err)
	}
	eng.mu.Lock()
	gotWorkspace := eng.cfg.WorkspaceDir
	status := eng.sbx.Status()
	eng.mu.Unlock()
	if gotWorkspace != workspace || status != "running" {
		t.Fatalf("previous workspace not restored: workspace=%q status=%q", gotWorkspace, status)
	}
}

func TestSwitchWorkspaceRejectsUnknownRecoveryAction(t *testing.T) {
	prov := sandbox.NewMockProvider()
	eng, workspace, target := newSandboxRecoveryTestEngine(t, prov)
	if err := eng.SwitchWorkspaceRecover(context.Background(), target, SandboxRecoveryAction("delete-everything")); err == nil {
		t.Fatal("expected unsupported recovery action error")
	}
	if eng.Config().WorkspaceDir != workspace || prov.ResetCount != 0 || prov.RestartCount != 0 {
		t.Fatal("unknown recovery action changed sandbox or workspace state")
	}
}
