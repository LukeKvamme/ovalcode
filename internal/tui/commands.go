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

func canonicalSlashCommand(cmd string) string {
	for _, command := range slashCommands {
		if cmd == command.name {
			return command.name
		}
		for _, alias := range command.aliases {
			if cmd == alias {
				return command.name
			}
		}
	}
	return cmd
}

func canonicalOption(input string, options []commandOption) string {
	normalized := strings.ToLower(strings.TrimSpace(input))
	for _, option := range options {
		if optionExactMatch(normalized, option) {
			return option.name
		}
	}
	return normalized
}

func (a *App) handleSlashCommand(raw string) tea.Cmd {
	cmd, arg := commandInvocation(raw)
	if cmd == "" {
		return nil
	}
	cmd = canonicalSlashCommand(cmd)

	switch cmd {
	case "/quit":
		return tea.Quit

	case "/refresh":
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
		sub := canonicalOption(arg, gitOptions)
		switch sub {
		case "":
			if a.gitOpen {
				a.closeGitPanel()
				return nil
			}
			return a.openGitPanel(0)
		case "changes":
			return a.openGitPanel(0)
		case "sync":
			return a.openGitPanel(1)
		case "branches":
			return a.openGitPanel(2)
		case "worktrees":
			return a.openGitPanel(3)
		case "history":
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

	case "/thinking-box":
		next, err := parseToggleArg(arg, a.showThinkingTile)
		if err != nil {
			a.appendLocalEntry(viewEntry{kind: entryError, text: "Usage: /thinking-box [on|off]"})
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

	case "/tool-box":
		next, err := parseToggleArg(arg, a.showToolsTile)
		if err != nil {
			a.appendLocalEntry(viewEntry{kind: entryError, text: "Usage: /tool-box [on|off]"})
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

	case "/thinking":
		if arg == "" {
			a.appendLocalEntry(viewEntry{
				kind: entryInfo,
				text: fmt.Sprintf("Current thinking/effort: %s\nUsage: /thinking <level> (alias: /effort)\nLevels: %s\n(Use /default thinking to save as default)",
					a.thinkingLevel, strings.Join(config.ThinkingLevels, ", ")),
			})
			return nil
		}
		if err := a.eng.SetThinking(arg); err != nil {
			a.appendLocalEntry(viewEntry{kind: entryError, text: err.Error()})
		}
		return nil

	case "/default":
		sub := canonicalOption(arg, defaultOptions)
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
			a.appendLocalEntry(viewEntry{kind: entryError, text: "Usage: /default [all|model|thinking]"})
		}
		return nil

	case "/model":
		if arg == "" {
			return a.openModelPicker()
		}
		if canonicalOption(arg, modelDefaultOptions) == "default" {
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
		sub = canonicalOption(parts[0], append(append([]commandOption{}, sandboxStatusOptions...), sandboxNetworkOptions...))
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
	case "net":
		var policy string
		policyOptions := append(append([]commandOption{}, sandboxOfflineOptions...), sandboxOnlineOptions...)
		switch canonicalOption(subArg, policyOptions) {
		case "offline":
			policy = config.NetworkPolicyDenyAll
		case "online":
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
