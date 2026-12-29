package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/LukeKvamme/ovalcode/internal/config"
)

const settingsBaseRowCount = 13

func settingsTotalRows() int {
	return settingsBaseRowCount
}

func (a *App) openSettings() {
	a.helpOpen = false
	a.closeModelPicker()
	a.closeSessionPicker()
	a.closeGitPanel()
	a.setTileFocus("")
	a.composer.Blur()
	a.settingsOpen = true
	a.settingsMsg = ""
	a.relayout()
}

func (a *App) closeSettings() {
	if !a.settingsOpen {
		return
	}
	a.settingsOpen = false
	a.settingsMsg = ""
	a.composer.Focus()
	a.relayout()
}

func (a *App) updateSettingsKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc", "q", "ctrl+c":
		a.closeSettings()
		a.refreshViewport()
		return a, nil
	case "up", "k":
		total := settingsTotalRows()
		a.settingsIdx = (a.settingsIdx - 1 + total) % total
		return a, nil
	case "down", "j":
		total := settingsTotalRows()
		a.settingsIdx = (a.settingsIdx + 1) % total
		return a, nil
	case "left", "h":
		cmd := a.applySettingRow(a.settingsIdx, -1, false)
		a.refreshViewport()
		return a, cmd
	case "right", "l":
		cmd := a.applySettingRow(a.settingsIdx, 1, false)
		a.refreshViewport()
		return a, cmd
	case "space", "enter":
		cmd := a.applySettingRow(a.settingsIdx, 1, true)
		a.refreshViewport()
		return a, cmd
	}
	return a, nil
}

func (a *App) applySettingRow(row, dir int, activate bool) tea.Cmd {
	cfg := a.eng.Config()
	switch row {
	case 0: // Auto-resume last session
		next := true
		if cfg != nil {
			next = !cfg.Settings.Sessions.AutoResume
		}
		if err := a.eng.SetAutoResume(next); err != nil {
			a.settingsMsg = "✖ " + err.Error()
			return nil
		}
		a.settingsMsg = fmt.Sprintf("✓ Auto-resume %s (saved to ~/.oval/settings.json)", onOff(next))

	case 1: // Auto-compact threshold (off or preset %)
		cur := 0
		if cfg != nil {
			cur = cfg.Settings.Sessions.AutoCompactPercent
		}
		next := stepAutoCompactPreset(cur, dir)
		if err := a.eng.SetAutoCompactPercent(next); err != nil {
			a.settingsMsg = "✖ " + err.Error()
			return nil
		}
		if next == 0 {
			a.settingsMsg = "✓ Auto-compact turned off (saved to ~/.oval/settings.json)"
		} else {
			a.settingsMsg = fmt.Sprintf("✓ Auto-compact set to %d%% at safe boundaries (saved)", next)
		}

	case 2: // Thinking side tile
		a.showThinkingTile = !a.showThinkingTile
		a.followThinking = true
		if err := a.eng.SetUIPrefs(a.showThinkingTile, a.showToolsTile); err != nil {
			a.settingsMsg = "✖ " + err.Error()
			return nil
		}
		a.settingsMsg = fmt.Sprintf("✓ Thinking side tile %s (saved)", onOff(a.showThinkingTile))

	case 3: // Tools side tile
		a.showToolsTile = !a.showToolsTile
		a.followTools = true
		if err := a.eng.SetUIPrefs(a.showThinkingTile, a.showToolsTile); err != nil {
			a.settingsMsg = "✖ " + err.Error()
			return nil
		}
		a.settingsMsg = fmt.Sprintf("✓ Tools side tile %s (saved)", onOff(a.showToolsTile))

	case 4: // Default thinking / effort level
		levels := config.ThinkingLevels
		curIdx := 0
		for i, lvl := range levels {
			if lvl == a.thinkingLevel {
				curIdx = i
				break
			}
		}
		nextLvl := levels[(curIdx+dir+len(levels))%len(levels)]
		if err := a.eng.SetThinking(nextLvl); err != nil {
			a.settingsMsg = "✖ " + err.Error()
			return nil
		}
		a.thinkingLevel = nextLvl
		if _, err := a.eng.SaveDefaultThinking(); err != nil {
			a.settingsMsg = "✖ " + err.Error()
			return nil
		}
		a.settingsMsg = fmt.Sprintf("✓ Default effort set to %s (saved)", nextLvl)

	case 5: // Sandbox network policy (deny_all offline vs allow_all online)
		next := config.NetworkPolicyAllowAll
		if cfg != nil && cfg.Settings.Sandbox.Network.DefaultPolicy == config.NetworkPolicyAllowAll {
			next = config.NetworkPolicyDenyAll
		}
		if err := a.eng.SetSandboxNetwork(next); err != nil {
			a.settingsMsg = "✖ " + err.Error()
			return nil
		}
		a.networkMode = next
		a.settingsMsg = fmt.Sprintf("✓ Sandbox network set to %s (applied & saved)", next)

	case 6: // Save active model as default
		if _, err := a.eng.SaveDefaultModel(); err != nil {
			a.settingsMsg = "✖ " + err.Error()
			return nil
		}
		a.settingsMsg = fmt.Sprintf("✓ Default model saved (%s / %s)", a.modelProfile, a.modelName)

	case 7: // Agent persona
		if cfg == nil {
			return nil
		}
		names := cfg.AgentNames()
		if len(names) <= 1 {
			a.settingsMsg = "Only 1 agent defined in .oval/agents.json"
			return nil
		}
		curIdx := 0
		for i, n := range names {
			if n == a.agentName {
				curIdx = i
				break
			}
		}
		nextAgent := names[(curIdx+dir+len(names))%len(names)]
		if err := a.eng.SwitchAgent(nextAgent); err != nil {
			a.settingsMsg = "✖ " + err.Error()
			return nil
		}
		a.agentName = nextAgent
		a.settingsMsg = fmt.Sprintf("✓ Switched active agent to %s", nextAgent)

	case 8: // Edit global ~/.oval/SYSTEM_PROMPT.md
		if !activate {
			return nil
		}
		return a.launchPromptEditor("global")

	case 9: // Edit repo <workspace>/.oval/SYSTEM_PROMPT.md
		if !activate {
			return nil
		}
		return a.launchPromptEditor("repo")

	case 10: // UI Theme (built-in presets + ~/.oval/themes/*.json)
		globalDir := ""
		if cfg != nil {
			globalDir = cfg.GlobalDir
		}
		themes := AvailableThemes(globalDir)
		if len(themes) == 0 {
			return nil
		}
		curIdx := 0
		for i, tm := range themes {
			if tm.Name == a.themeName {
				curIdx = i
				break
			}
		}
		next := themes[(curIdx+dir+len(themes))%len(themes)]
		a.applyTheme(next.Name)
		if err := a.eng.SetUITheme(next.Name); err != nil {
			a.settingsMsg = "✖ " + err.Error()
			return nil
		}
		a.settingsMsg = fmt.Sprintf("✓ Theme set to %s (saved)", next.Name)

	case 11: // Reduced motion (static spinner & status glyphs)
		a.reducedMotion = !a.reducedMotion
		a.settingsMsg = fmt.Sprintf("✓ Reduced motion %s", onOff(a.reducedMotion))

	case 12: // Compact density (tighter spacing & 1-row minimum composer)
		a.compactDensity = !a.compactDensity
		a.relayout()
		a.settingsMsg = fmt.Sprintf("✓ Compact density %s", onOff(a.compactDensity))
	}
	return nil
}
func stepAutoCompactPreset(cur, dir int) int {
	presets := config.AutoCompactPresets
	if len(presets) == 0 {
		return 0
	}
	for i, p := range presets {
		if p == cur {
			return presets[(i+dir+len(presets))%len(presets)]
		}
	}
	if dir >= 0 {
		for _, p := range presets {
			if p > cur {
				return p
			}
		}
		return presets[0]
	}
	for i := len(presets) - 1; i >= 0; i-- {
		if presets[i] < cur {
			return presets[i]
		}
	}
	return presets[len(presets)-1]
}

func (a *App) renderSettingsPanel(width, height int) string {
	innerW := max(20, width-4)
	cfg := a.eng.Config()

	autoResume := false
	autoCompactPct := 0
	netPolicy := config.NetworkPolicyDenyAll
	isDefaultModel := false
	hasRepoPrompt := false
	hasAgentsMD := false
	if cfg != nil {
		autoResume = cfg.Settings.Sessions.AutoResume
		autoCompactPct = cfg.Settings.Sessions.AutoCompactPercent
		hasRepoPrompt = cfg.HasRepoSystemPrompt()
		hasAgentsMD = cfg.HasAgentsMD()
		if cfg.Settings.Sandbox.Network.DefaultPolicy != "" {
			netPolicy = cfg.Settings.Sandbox.Network.DefaultPolicy
		}
		if prof, ok := cfg.Model(cfg.Settings.DefaultModel); ok {
			isDefaultModel = cfg.Settings.DefaultModel == a.modelProfile && prof.Model == a.modelName
		}
	}

	badgeBool := func(v bool) string {
		if v {
			return a.theme.statusRunning.Render("[ ON  ]")
		}
		return a.theme.metaMuted.Render("[ OFF ]")
	}
	badgeVal := func(v string) string {
		return a.theme.effortPill.Render(v)
	}
	autoCompactVal := a.theme.metaMuted.Render("[ OFF ]")
	if autoCompactPct > 0 {
		autoCompactVal = badgeVal(config.FormatAutoCompactPercent(autoCompactPct))
	}
	repoPromptVal := a.theme.metaMuted.Render("inherit ↗")
	if hasRepoPrompt {
		repoPromptVal = a.theme.statusRunning.Render("[ override ]")
	}
	repoPromptDesc := "Edit .oval/SYSTEM_PROMPT.md in $EDITOR (overrides global)"
	if hasAgentsMD {
		repoPromptDesc = "Edit .oval/SYSTEM_PROMPT.md (AGENTS.md auto-detected)"
	}

	defaultModelVal := badgeVal("save active")
	if isDefaultModel {
		defaultModelVal = a.theme.statusRunning.Render("★ saved")
	}

	type settingRow struct {
		label string
		value string
		desc  string
	}
	rows := []settingRow{
		{
			label: "Auto-resume session",
			value: badgeBool(autoResume),
			desc:  "Resume latest workspace session on launch (`ov -n` starts fresh)",
		},
		{
			label: "Auto-compact",
			value: autoCompactVal,
			desc:  "Auto-compact at safe boundaries at >= % context (←/→ or /compact 70%)",
		},
		{
			label: "Thinking side tile",
			value: badgeBool(a.showThinkingTile),
			desc:  "Stream live model reasoning in right-side tile (persisted)",
		},
		{
			label: "Tools side tile",
			value: badgeBool(a.showToolsTile),
			desc:  "Stream live tool commands & output in right-side tile (persisted)",
		},
		{
			label: "Default effort",
			value: badgeVal(a.thinkingLevel),
			desc:  "Thinking/effort level saved on active profile (←/→ or Space)",
		},
		{
			label: "Sandbox network",
			value: badgeVal(netPolicy),
			desc:  "deny_all blocks outbound/LAN (offline); allow_all permits package installs",
		},
		{
			label: "Default model",
			value: defaultModelVal,
			desc:  fmt.Sprintf("Active: %s (Enter saves as default; /model picks)", truncatePlain(a.modelName, max(12, innerW-26))),
		},
		{
			label: "Agent persona",
			value: badgeVal(a.agentName),
			desc:  "Cycle personas from .oval/agents.json",
		},
		{
			label: "Global system prompt",
			value: badgeVal("edit ↗"),
			desc:  "Edit ~/.oval/SYSTEM_PROMPT.md in $EDITOR (live reload)",
		},
		{
			label: "Repo system prompt",
			value: repoPromptVal,
			desc:  repoPromptDesc,
		},
		{
			label: "Theme",
			value: badgeVal(a.themeName),
			desc:  "Live UI/Markdown/diagram theme (←/→ or ~/.oval/themes/*.json)",
		},
		{
			label: "Reduced motion",
			value: badgeBool(a.reducedMotion),
			desc:  "Disable spinner animation; keep static text & symbol status cues",
		},
		{
			label: "Compact density",
			value: badgeBool(a.compactDensity),
			desc:  "Tighter chat turn spacing and 1-row minimum composer height",
		},
	}

	// Window visible rows so small terminals never clip selected rows or the status footer.
	availLines := max(4, height-6) // border(2) + title(2) + status(2)
	rowsPerPage := max(2, availLines/2)
	if a.settingsIdx < a.settingsScrollTop {
		a.settingsScrollTop = a.settingsIdx
	}
	if a.settingsIdx >= a.settingsScrollTop+rowsPerPage {
		a.settingsScrollTop = a.settingsIdx - rowsPerPage + 1
	}
	maxTop := max(0, len(rows)-rowsPerPage)
	if a.settingsScrollTop > maxTop {
		a.settingsScrollTop = maxTop
	}
	endIdx := min(len(rows), a.settingsScrollTop+rowsPerPage)

	var rendered []string
	for i := a.settingsScrollTop; i < endIdx; i++ {
		r := rows[i]
		cursor := "  "
		lbl := a.theme.suggestItem.Render(fmt.Sprintf("%-21s", r.label))
		if i == a.settingsIdx {
			cursor = a.theme.suggestSel.Render("▸ ")
			lbl = a.theme.suggestSel.Render(fmt.Sprintf("%-21s", r.label))
		}
		rendered = append(rendered, cursor+lbl+" "+r.value)
		rendered = append(rendered, a.theme.metaMuted.PaddingLeft(4).Width(innerW).Render(truncatePlain(r.desc, max(12, innerW-4))))
	}

	scrollHint := ""
	if len(rows) > rowsPerPage {
		scrollHint = fmt.Sprintf("  (%d/%d)", a.settingsIdx+1, len(rows))
	}

	statusLine := a.theme.metaMuted.MaxHeight(1).Render(truncateDisplayWidth("Changes save automatically to ~/.oval/settings.json", innerW))
	if a.settingsMsg != "" {
		msg := truncateDisplayWidth(strings.ReplaceAll(a.settingsMsg, "\n", " "), innerW)
		if strings.HasPrefix(a.settingsMsg, "✖") {
			statusLine = a.theme.errBanner.MaxHeight(1).Render(msg)
		} else {
			statusLine = a.theme.statusRunning.MaxHeight(1).Render(msg)
		}
	}

	content := lipgloss.JoinVertical(
		lipgloss.Left,
		a.theme.helpTitle.Render("Settings")+a.theme.metaMuted.Render(scrollHint+"  ↑/↓ • Enter/Space • Esc"),
		"",
		strings.Join(rendered, "\n"),
		"",
		statusLine,
	)

	return a.theme.settingsBox.Width(width).Height(height).MaxHeight(height).Render(content)
}
