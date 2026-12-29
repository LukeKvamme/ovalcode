package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/LukeKvamme/ovalcode/internal/config"
)

func (a *App) handleRefreshCommand() tea.Cmd {
	if a.refreshPending {
		return nil
	}
	if a.pendingApproval != nil {
		a.appendLocalEntry(viewEntry{kind: entryWarning, text: "Resolve the pending tool approval before refreshing."})
		return nil
	}
	if a.turnActive && !a.refreshConfirm {
		a.eng.CancelTurn()
		a.refreshConfirm = true
		a.appendLocalEntry(viewEntry{
			kind: entryWarning,
			text: "Refresh requested during an active turn. Turn cancelled. Run /refresh again to confirm the restart, or /quit to exit normally.",
		})
		return nil
	}
	a.refreshConfirm = false
	if a.requestRestart == nil {
		a.appendLocalEntry(viewEntry{kind: entryError, text: "Refresh is unavailable in this frontend."})
		return nil
	}
	state := a.eng.RuntimeState()
	request := RestartRequest{
		WorkspaceDir: state.WorkspaceDir, GlobalDir: state.GlobalDir,
		ResumeSessionPath: state.ResumeSessionPath, ModelProfile: state.ModelProfile,
		ModelID: state.ModelID, AgentName: state.AgentName, ThinkingLevel: state.ThinkingLevel,
		NetworkMode: state.NetworkMode, SandboxBackend: state.SandboxBackend,
	}
	a.refreshPending = true
	cmd := a.requestRestart(request)
	if cmd == nil {
		a.refreshPending = false
		a.appendLocalEntry(viewEntry{kind: entryError, text: "Refresh could not be started."})
	}
	return cmd
}

func (a *App) handleSlashCommand(raw string) tea.Cmd {
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return nil
	}
	cmd := strings.ToLower(fields[0])
	arg := strings.TrimSpace(strings.TrimPrefix(raw, fields[0]))

	switch cmd {
	case "/quit", "/exit":
		return tea.Quit

	case "/refresh", "/reload":
		return a.handleRefreshCommand()

	case "/help":
		if a.helpOpen && a.helpTab == 0 {
			a.helpOpen = false
		} else {
			a.helpOpen = true
			a.helpTab = 0
			a.closeModelPicker()
			a.closeSettings()
			a.closeSessionPicker()
			a.closeGitPanel()
		}
		a.relayout()
		if a.helpOpen {
			a.helpVP.GotoTop()
			a.refreshHelpContent()
		}
		return nil

	case "/git":
		sub := strings.ToLower(strings.TrimSpace(arg))
		switch sub {
		case "":
			if a.gitOpen {
				a.closeGitPanel()
				return nil
			}
			return a.openGitPanel(0)
		case "changes", "status", "diff":
			return a.openGitPanel(0)
		case "sync", "remote", "push", "pull", "fetch":
			return a.openGitPanel(1)
		case "branches", "branch", "br":
			return a.openGitPanel(2)
		case "worktrees", "worktree", "wt":
			return a.openGitPanel(3)
		case "history", "log", "tree", "graph":
			return a.openGitPanel(4)
		default:
			a.appendLocalEntry(viewEntry{kind: entryError, text: "Usage: /git [changes|sync|branches|worktrees|history]"})
			return nil
		}

	case "/copy":
		return a.handleCopyCommand(arg)

	case "/find", "/search":
		a.openTranscriptSearch(arg)
		return nil

	case "/settings", "/set":
		if a.settingsOpen {
			a.closeSettings()
		} else {
			a.openSettings()
		}
		return nil

	case "/sessions", "/resume":
		if a.sessionPickerOpen && arg == "" {
			a.closeSessionPicker()
		} else {
			a.openSessionPicker(arg)
		}
		return nil

	case "/stats":
		if a.helpOpen && a.helpTab == 3 {
			a.helpOpen = false
		} else {
			a.helpOpen = true
			a.helpTab = 3
			a.closeModelPicker()
			a.closeSettings()
			a.closeSessionPicker()
			a.closeGitPanel()
		}
		a.relayout()
		if a.helpOpen {
			a.helpVP.GotoTop()
			a.refreshHelpContent()
		}
		return nil

	case "/show-thinking":
		next, err := parseToggleArg(arg, a.showThinkingTile)
		if err != nil {
			a.appendLocalEntry(viewEntry{kind: entryError, text: "Usage: /show-thinking [on|off]"})
			return nil
		}
		a.showThinkingTile = next
		if next {
			a.helpOpen = false
			a.closeModelPicker()
			a.followThinking = true
		} else if a.focusedTile == "thinking" {
			a.setTileFocus("")
		}
		a.relayout()
		return nil

	case "/show-tools":
		next, err := parseToggleArg(arg, a.showToolsTile)
		if err != nil {
			a.appendLocalEntry(viewEntry{kind: entryError, text: "Usage: /show-tools [on|off]"})
			return nil
		}
		a.showToolsTile = next
		if next {
			a.helpOpen = false
			a.closeModelPicker()
			a.followTools = true
		} else if a.focusedTile == "tools" {
			a.setTileFocus("")
		}
		a.relayout()
		return nil

	case "/thinking", "/effort":
		if arg == "" {
			a.appendLocalEntry(viewEntry{
				kind: entryInfo,
				text: fmt.Sprintf("Current thinking/effort: %s\nUsage: /thinking <level> or /effort <level>\nLevels: %s\n(Use /default effort to save as default)",
					a.thinkingLevel, strings.Join(config.ThinkingLevels, ", ")),
			})
			return nil
		}
		if err := a.eng.SetThinking(arg); err != nil {
			a.appendLocalEntry(viewEntry{kind: entryError, text: err.Error()})
		}
		return nil

	case "/default":
		sub := strings.ToLower(strings.TrimSpace(arg))
		switch sub {
		case "", "all":
			if _, err := a.eng.SaveDefaults(); err != nil {
				a.appendLocalEntry(viewEntry{kind: entryError, text: err.Error()})
			}
		case "model":
			if _, err := a.eng.SaveDefaultModel(); err != nil {
				a.appendLocalEntry(viewEntry{kind: entryError, text: err.Error()})
			}
		case "thinking", "effort":
			if _, err := a.eng.SaveDefaultThinking(); err != nil {
				a.appendLocalEntry(viewEntry{kind: entryError, text: err.Error()})
			}
		default:
			a.appendLocalEntry(viewEntry{kind: entryError, text: "Usage: /default [all|model|effort|thinking]"})
		}
		return nil

	case "/model":
		if arg == "" {
			return a.openModelPicker()
		}
		if strings.EqualFold(arg, "default") || strings.EqualFold(arg, "set-default") {
			if _, err := a.eng.SaveDefaultModel(); err != nil {
				a.appendLocalEntry(viewEntry{kind: entryError, text: err.Error()})
			}
			return nil
		}
		if err := a.eng.SwitchModel(arg); err != nil {
			a.appendLocalEntry(viewEntry{kind: entryError, text: err.Error()})
		}
		return nil

	case "/agent":
		if arg == "" {
			cfg := a.eng.Config()
			names := cfg.AgentNames()
			var lines []string
			lines = append(lines, fmt.Sprintf("Active agent: %s", a.agentName))
			for _, n := range names {
				ag, _ := cfg.Agent(n)
				line := "  - " + n
				if ag.Description != "" {
					line += ": " + ag.Description
				}
				lines = append(lines, line)
			}
			a.appendLocalEntry(viewEntry{kind: entryInfo, text: strings.Join(lines, "\n")})
			return nil
		}
		if err := a.eng.SwitchAgent(arg); err != nil {
			a.appendLocalEntry(viewEntry{kind: entryError, text: err.Error()})
		}
		return nil

	case "/sandbox":
		return a.handleSandboxSlashCommand(cmd, arg)

	case "/compact":
		if arg == "" {
			if a.turnActive || a.compactActive {
				a.appendLocalEntry(viewEntry{kind: entryError, text: "A turn or compaction is already in progress."})
				return nil
			}
			ctx, cancel := context.WithCancel(context.Background())
			a.compactCancel = cancel
			a.compactActive = true
			a.appendLocalEntry(viewEntry{kind: entryInfo, text: "Compacting conversation history... (Ctrl+C to cancel)"})
			return func() tea.Msg {
				defer cancel()
				if err := a.eng.CompactHistory(ctx); err != nil {
					return slashResultMsg{err: err, compaction: true}
				}
				return slashResultMsg{compaction: true}
			}
		}
		sub := strings.ToLower(strings.TrimSpace(arg))
		if sub == "auto" || sub == "status" {
			cur := 0
			if cfg := a.eng.Config(); cfg != nil {
				cur = cfg.Settings.Sessions.AutoCompactPercent
			}
			a.appendLocalEntry(viewEntry{
				kind: entryInfo,
				text: fmt.Sprintf("Auto-compact threshold: %s (set with /compact 70%%, /compact off, or /settings)", config.FormatAutoCompactPercent(cur)),
			})
			return nil
		}
		rawThreshold := strings.TrimSpace(strings.TrimPrefix(sub, "auto"))
		pct, err := config.ParseAutoCompactPercent(rawThreshold)
		if err != nil {
			a.appendLocalEntry(viewEntry{kind: entryError, text: err.Error()})
			return nil
		}
		if err := a.eng.SetAutoCompactPercent(pct); err != nil {
			a.appendLocalEntry(viewEntry{kind: entryError, text: err.Error()})
			return nil
		}
		if pct == 0 {
			a.appendLocalEntry(viewEntry{kind: entryInfo, text: "Auto-compact disabled (saved to ~/.oval/settings.json)."})
		} else {
			a.appendLocalEntry(viewEntry{kind: entryInfo, text: fmt.Sprintf("Auto-compact set to %d%% — conversation will auto-compact at a safe boundary when context reaches ≥%d%% (saved to ~/.oval/settings.json).", pct, pct)})
		}
		return nil

	case "/session":
		id, path, count := a.eng.SessionInfo()
		a.appendLocalEntry(viewEntry{
			kind: entryInfo,
			text: fmt.Sprintf("Session ID: %s\nTranscript: %s\nActive messages: %d", id, path, count),
		})
		return nil

	case "/new", "/clear":
		if err := a.eng.ClearHistory(); err != nil {
			a.appendLocalEntry(viewEntry{kind: entryError, text: err.Error()})
			return nil
		}
		a.clearLocalEntries()
		return nil

	default:
		a.appendLocalEntry(viewEntry{
			kind: entryError,
			text: fmt.Sprintf("Unknown command %q. Type /help for the side guide.", cmd),
		})
		return nil
	}
}

func (a *App) handleSandboxSlashCommand(_, arg string) tea.Cmd {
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
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			st, err := a.eng.SandboxStatus(ctx)
			if err != nil {
				return slashResultMsg{err: err}
			}
			extra := ""
			if st.Message != "" {
				extra = " — " + st.Message
			}
			return slashResultMsg{output: fmt.Sprintf("Sandbox: backend=%s, state=%s, network=%s (id=%s)%s",
				st.Backend, st.State, st.NetworkMode, st.DisplayName, extra)}
		}
	case "net", "network":
		var policy string
		switch subArg {
		case "offline", "off", "deny", "deny_all", "deny-all":
			policy = config.NetworkPolicyDenyAll
		case "online", "on", "allow", "allow_all", "allow-all":
			policy = config.NetworkPolicyAllowAll
		default:
			a.appendLocalEntry(viewEntry{
				kind: entryInfo,
				text: fmt.Sprintf("Current sandbox network policy: %s\nUsage: /sandbox net <offline|online>", a.networkMode),
			})
			return nil
		}
		if err := a.eng.SetSandboxNetwork(policy); err != nil {
			a.appendLocalEntry(viewEntry{kind: entryError, text: err.Error()})
			return nil
		}
		a.networkMode = policy
		a.appendLocalEntry(viewEntry{kind: entryInfo, text: fmt.Sprintf("Sandbox network policy set to %s (saved to ~/.oval/settings.json).", policy)})
		return nil
	default:
		a.appendLocalEntry(viewEntry{
			kind: entryError,
			text: "Usage: /sandbox [status | net offline | net online]",
		})
		return nil
	}
}
