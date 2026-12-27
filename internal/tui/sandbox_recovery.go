package tui

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/LukeKvamme/ovalcode/internal/core"
	"github.com/LukeKvamme/ovalcode/internal/sandbox"
)

type sandboxRecoveryPrompt struct {
	targetDir    string
	targetBranch string
	timeout      *sandbox.StartTimeoutError
}

func (a *App) maybeOpenSandboxRecovery(err error, targetDir, targetBranch string) bool {
	var timeout *sandbox.StartTimeoutError
	if targetDir == "" || !errors.As(err, &timeout) {
		return false
	}
	cp := *timeout
	a.sandboxRecovery = &sandboxRecoveryPrompt{targetDir: targetDir, targetBranch: targetBranch, timeout: &cp}
	a.gitLoading = false
	a.gitMsg = ""
	a.suggestions = nil
	a.composer.Blur()
	a.relayout()
	a.refreshViewport()
	return true
}

func (a *App) updateSandboxRecoveryKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	prompt := a.sandboxRecovery
	if prompt == nil {
		return a, nil
	}
	var action core.SandboxRecoveryAction
	var progress string
	switch msg.String() {
	case "r", "R":
		action = core.RecoveryPollRetry
		progress = "Polling sandbox state and retrying start..."
	case "d", "D":
		action = core.RecoveryRestartDaemon
		progress = "Restarting sbx daemon and retrying workspace switch (all local sandboxes will stop)..."
	case "x", "X":
		action = core.RecoveryResetTarget
		progress = "Recreating only the target workspace sandbox..."
	case "esc", "ctrl+c", "n", "N":
		a.sandboxRecovery = nil
		a.gitMsg = "Sandbox recovery cancelled; stayed in the current workspace."
		a.relayout()
		a.refreshViewport()
		a.restoreFocusAfterApproval()
		return a, nil
	default:
		return a, nil
	}

	targetDir := prompt.targetDir
	targetBranch := prompt.targetBranch
	if targetBranch == "" {
		targetBranch = filepath.Base(targetDir)
	}
	a.sandboxRecovery = nil
	a.gitLoading = true
	a.gitMsg = progress
	a.relayout()
	a.refreshViewport()
	return a, func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		if err := a.eng.SwitchWorkspaceRecover(ctx, targetDir, action); err != nil {
			return gitActionResultMsg{err: err, targetDir: targetDir, targetBranch: targetBranch}
		}
		return gitActionResultMsg{msg: "✓ Switched to " + targetBranch, closePanel: true}
	}
}

func (a *App) sandboxRecoveryBannerHeight() int {
	if a.sandboxRecovery == nil {
		return 0
	}
	height := 9 // border(2) + title/target/summary(3) + four action rows(4)
	if a.sandboxRecovery.timeout.DaemonHint != "" {
		height++
	}
	return height
}

func (a *App) renderSandboxRecoveryBanner() string {
	prompt := a.sandboxRecovery
	if prompt == nil {
		return ""
	}
	innerW := max(24, a.width-4)
	title := "⚠ Sandbox start timed out"
	status := "start deadline exceeded — the original start may still be running"
	switch prompt.timeout.StatusCode {
	case 500:
		title = "⚠ Sandbox failed to start"
		status = "HTTP 500 internal error — daemon could not start this sandbox"
	case 0:
	default:
		status = fmt.Sprintf("HTTP %d; daemon outcome unknown — the original start may still be running", prompt.timeout.StatusCode)
	}
	branch := prompt.targetBranch
	if branch == "" {
		branch = filepath.Base(prompt.targetDir)
	}
	lines := []string{
		a.theme.warnBanner.Render(title),
		a.theme.helpDesc.Render(truncatePlain(fmt.Sprintf("Target: %s (%s)", branch, prompt.targetDir), innerW)),
		a.theme.errBanner.Render(truncatePlain(status, innerW)),
	}
	if prompt.timeout.DaemonHint != "" {
		lines = append(lines, a.theme.metaMuted.Render(truncatePlain(prompt.timeout.DaemonHint, innerW)))
	}
	lines = append(lines,
		a.theme.statusRunning.Render(truncatePlain("[r] Poll & retry (safe; check whether the VM finished starting)", innerW)),
		a.theme.warnBanner.Render(truncatePlain("[d] Restart sbx daemon & retry (stops ALL local sandboxes)", innerW)),
		a.theme.helpKey.Render(truncatePlain("[x] Recreate target sandbox (in-VM state only; host files safe)", innerW)),
		a.theme.errBanner.Render(truncatePlain("[Esc] Cancel (stay on current workspace)", innerW)),
	)
	return a.theme.approvalBox.Width(a.width).Render(strings.Join(lines, "\n"))
}

func (a *App) handleSandboxSlashCommand(cmd, arg string) tea.Cmd {
	parts := strings.Fields(strings.ToLower(strings.TrimSpace(arg)))
	sub := ""
	subArg := ""
	if len(parts) > 0 {
		sub = parts[0]
	}
	if len(parts) > 1 {
		subArg = parts[1]
	}
	switch sub {
	case "", "status":
		return func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			st, err := a.eng.SandboxStatus(ctx)
			if err != nil {
				return slashResultMsg{err: err}
			}
			return slashResultMsg{output: fmt.Sprintf("Sandbox: %s (id=%s, state=%s, mode=%s, network=%s)",
				st.DisplayName, st.SandboxID, st.State, a.mode, st.NetworkMode)}
		}
	case "warm":
		eco := subArg
		if eco == "" {
			eco = "auto"
		}
		a.appendLocalEntry(viewEntry{kind: entryInfo, text: fmt.Sprintf("Warming sandbox dependency cache (%s)...", eco)})
		return func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
			defer cancel()
			res, err := a.eng.WarmSandbox(ctx, eco)
			if err != nil {
				return slashResultMsg{err: err}
			}
			names := make([]string, 0, len(res.Plans))
			for _, p := range res.Plans {
				names = append(names, p.Ecosystem)
			}
			msg := fmt.Sprintf("✓ Warmed %s cache inside sandbox (deny-all restored).", strings.Join(names, ", "))
			if len(res.TemporaryHosts) > 0 {
				msg += fmt.Sprintf("\n  Temporary rules opened & revoked: %s", strings.Join(res.TemporaryHosts, ", "))
			}
			return slashResultMsg{output: msg}
		}
	case "reset":
		a.appendLocalEntry(viewEntry{kind: entryInfo, text: "Resetting workspace sandbox..."})
		return func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
			defer cancel()
			if err := a.eng.ResetSandbox(ctx); err != nil {
				return slashResultMsg{err: err}
			}
			return slashResultMsg{output: "Workspace sandbox reset requested."}
		}
	case "stop":
		return func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if err := a.eng.StopSandbox(ctx); err != nil {
				return slashResultMsg{err: err}
			}
			return slashResultMsg{output: "Workspace sandbox stop requested."}
		}
	case "restart", "restart-daemon":
		a.sbxRestartConfirm = true
		a.suggestions = nil
		a.composer.Blur()
		a.relayout()
		a.refreshViewport()
		return nil
	default:
		a.appendLocalEntry(viewEntry{kind: entryError, text: fmt.Sprintf("Usage: %s [status|warm [auto|go|node|rust|python]|reset|stop|restart-daemon]", cmd)})
		return nil
	}
}

func (a *App) updateSBXRestartConfirmKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "y", "Y", "enter":
		a.sbxRestartConfirm = false
		a.relayout()
		a.refreshViewport()
		a.restoreFocusAfterApproval()
		return a, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()
			if err := a.eng.RestartSandboxDaemon(ctx); err != nil {
				return slashResultMsg{err: err}
			}
			return slashResultMsg{output: "✓ sbx daemon restarted; active workspace sandbox restored."}
		}
	case "n", "N", "esc", "ctrl+c":
		a.sbxRestartConfirm = false
		a.appendLocalEntry(viewEntry{kind: entryInfo, text: "sbx daemon restart cancelled."})
		a.relayout()
		a.refreshViewport()
		a.restoreFocusAfterApproval()
	}
	return a, nil
}

func (a *App) sbxRestartBannerHeight() int {
	if !a.sbxRestartConfirm {
		return 0
	}
	return 6 // border(2) + title/warning/detail/actions(4)
}

func (a *App) renderSBXRestartBanner() string {
	if !a.sbxRestartConfirm {
		return ""
	}
	innerW := max(24, a.width-4)
	lines := []string{
		a.theme.warnBanner.Render("⚠ Restart sbx daemon?"),
		a.theme.errBanner.Render(truncatePlain("This stops ALL running local sandboxes on the host, not just this workspace.", innerW)),
		a.theme.helpDesc.Render(truncatePlain("Ovalcode will then re-ensure the active workspace sandbox. Other workspaces must be restarted separately.", innerW)),
		a.theme.statusRunning.Render(truncatePlain("[y / Enter] Restart & restore  •  [n / Esc] Cancel", innerW)),
	}
	return a.theme.approvalBox.Width(a.width).Render(strings.Join(lines, "\n"))
}
