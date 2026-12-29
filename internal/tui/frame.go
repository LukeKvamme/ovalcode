package tui

import (
	"fmt"
	"strings"
	"time"

	"charm.land/lipgloss/v2"

	"github.com/LukeKvamme/ovalcode/internal/config"
	"github.com/LukeKvamme/ovalcode/internal/sandbox"
)

func (a *App) now() time.Time {
	if a.nowFn != nil {
		return a.nowFn()
	}
	return time.Now()
}

func formatElapsed(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	totalSec := int(d / time.Second)
	if totalSec < 60 {
		return fmt.Sprintf("%ds", totalSec)
	}
	mins := totalSec / 60
	secs := totalSec % 60
	if mins < 60 {
		return fmt.Sprintf("%dm%02ds", mins, secs)
	}
	hours := mins / 60
	mins %= 60
	return fmt.Sprintf("%dh%02dm", hours, mins)
}

func (a *App) renderHeader() string {
	innerW := max(1, a.width-2) // headerBar has Padding(0, 1)
	brand := a.theme.brand.Render("ovalcode")

	branchText := "no-git"
	if a.branch != "" {
		prefix := ""
		if a.isWorktree {
			prefix = "wt:"
		}
		branchText = prefix + a.branch
		if a.dirtyTree {
			branchText += "*"
		}
		if a.ahead > 0 {
			branchText += fmt.Sprintf(" ↑%d", a.ahead)
		}
		if a.behind > 0 {
			branchText += fmt.Sprintf(" ↓%d", a.behind)
		}
	}

	unsandboxed := a.sandboxBackend == sandbox.BackendNone || a.sandboxStatus == "unsandboxed"
	var sandboxFull, sandboxShort string
	switch {
	case unsandboxed:
		sandboxFull = a.theme.warnBanner.Render("⚠ UNSANDBOXED")
		sandboxShort = a.theme.warnBanner.Render("⚠ NO-SBX")
	case a.sandboxStatus == "running":
		backendLbl := string(a.sandboxBackend)
		if backendLbl == "" {
			backendLbl = "sandbox"
		}
		netTag := "offline"
		if a.networkMode == config.NetworkPolicyAllowAll {
			netTag = "online"
		}
		sandboxFull = a.theme.statusRunning.Render(fmt.Sprintf("● %s (%s)", backendLbl, netTag))
		sandboxShort = a.theme.statusRunning.Render("● " + backendLbl)
	default:
		sandboxFull = a.theme.statusStopped.Render("○ " + a.sandboxStatus)
		sandboxShort = sandboxFull
	}

	modelDisplay := a.modelName
	if modelDisplay == "" {
		modelDisplay = a.modelProfile
	}
	effortVal := a.thinkingLevel
	if effortVal == "" {
		effortVal = config.ThinkingAuto
	}
	effortPart := a.theme.effortPill.Render("effort:" + effortVal)
	sep := a.theme.metaMuted.Render(" │ ")

	joinHeader := func(parts ...string) string {
		return strings.Join(parts, sep)
	}
	modelEffort := func(maxModel int) string {
		if maxModel <= 0 || modelDisplay == "" {
			return effortPart
		}
		return a.theme.modelPill.Render(truncateDisplayWidth(modelDisplay, maxModel)) + " " + effortPart
	}
	gitPart := func(maxBranch int) string {
		return a.theme.metaMuted.Render("git:" + truncateDisplayWidth(branchText, maxBranch))
	}

	// Keep the existing priority order, but give the model all the columns left
	// after the higher-priority segments instead of imposing a fixed cap.
	type headerCandidate struct {
		branchWidth int
		sandbox     string
		minModel    int
	}
	candidates := []headerCandidate{
		{branchWidth: 24, sandbox: sandboxFull, minModel: 32},
		{branchWidth: 14, sandbox: sandboxFull, minModel: 22},
		{branchWidth: 10, sandbox: sandboxShort, minModel: 18},
		{branchWidth: 0, sandbox: sandboxShort, minModel: 24},
		{branchWidth: 0, sandbox: sandboxShort, minModel: 14},
	}
	if !unsandboxed {
		candidates = append(candidates,
			headerCandidate{sandbox: "", minModel: 24},
			headerCandidate{sandbox: "", minModel: 14},
		)
	}

	line := ""
	for _, candidate := range candidates {
		parts := []string{brand}
		if candidate.branchWidth > 0 {
			parts = append(parts, gitPart(candidate.branchWidth))
		}
		if candidate.sandbox != "" {
			parts = append(parts, candidate.sandbox)
		}

		if modelDisplay == "" {
			candidateLine := joinHeader(append(parts, effortPart)...)
			if lipgloss.Width(candidateLine) <= innerW {
				line = candidateLine
				break
			}
			continue
		}

		// modelEffort adds one space between the model and effort pill. The
		// remaining columns belong to the model, including when the full name
		// is shorter than the candidate's minimum.
		withEffort := joinHeader(append(parts, effortPart)...)
		available := innerW - lipgloss.Width(withEffort) - 1
		required := min(candidate.minModel, lipgloss.Width(modelDisplay))
		if available < required {
			continue
		}
		candidateLine := joinHeader(append(parts, modelEffort(available))...)
		if lipgloss.Width(candidateLine) <= innerW {
			line = candidateLine
			break
		}
	}
	if line == "" {
		// Ultra-narrow fallback: preserve effort pill and fit as much model name as possible.
		fixedW := lipgloss.Width(effortPart)
		if unsandboxed {
			fixedW += lipgloss.Width(sep) + lipgloss.Width(sandboxShort)
			if avail := innerW - fixedW - 1; avail >= 4 {
				line = joinHeader(sandboxShort, modelEffort(avail))
			} else {
				line = joinHeader(sandboxShort, effortPart)
			}
		} else if avail := innerW - fixedW - 1; avail >= 4 {
			line = modelEffort(avail)
		} else {
			line = effortPart
		}
	}
	// Do not pad the header to the terminal width. JoinVertical adds unstyled
	// spacing between panes, while a styled Width here paints the unused right
	// side with the header background and can make the pill appear to bleed.
	return a.theme.headerBar.MaxWidth(a.width).MaxHeight(1).Render(line)
}

func (a *App) renderFooter() string {
	innerW := max(1, a.width-2) // footerBar has Padding(0, 1)
	sep := " │ "

	// 1. Cumulative session tokens + optional cache hit % + API cost ($)
	prefix := ""
	if a.usageEst {
		prefix = "~"
	}
	tokCore := fmt.Sprintf("↑%s%s ↓%s", prefix, formatK(a.totalInput), formatK(a.totalOutput))
	tokWithCache := tokCore
	if a.totalCacheRead > 0 && a.totalInput > 0 {
		cachePct := (a.totalCacheRead * 100) / a.totalInput
		tokWithCache += fmt.Sprintf(" R%d%%", cachePct)
	}
	if a.totalCostUSD > 0 {
		cost := " " + formatCostUSD(a.totalCostUSD)
		tokCore += cost
		tokWithCache += cost
	}

	// 2. Context window usage (% / limit) with pressure color coding for tight local ctx windows.
	ctxSeg := ""
	if a.contextLimit > 0 {
		pct := (a.contextUsed * 100) / a.contextLimit
		ctxPlain := fmt.Sprintf("%s/%s (%d%%)", formatK(a.contextUsed), formatCtxBadge(a.contextLimit), pct)
		autoCompactPct := 0
		if a.eng != nil && a.eng.Config() != nil {
			autoCompactPct = a.eng.Config().Settings.Sessions.AutoCompactPercent
		}
		switch {
		case pct >= 85 || (autoCompactPct > 0 && pct >= autoCompactPct):
			ctxSeg = a.theme.errBanner.Render(ctxPlain + "!!")
		case pct >= 70 || (autoCompactPct > 0 && pct >= autoCompactPct-10):
			ctxSeg = a.theme.warnBanner.Render(ctxPlain + "!")
		default:
			ctxSeg = ctxPlain
		}
	} else if a.contextUsed > 0 {
		ctxSeg = fmt.Sprintf("ctx:%s", formatK(a.contextUsed))
	}

	// 3. Speed telemetry (TTFT & generation tok/s)
	var speedParts []string
	if a.lastTTFT > 0 {
		speedParts = append(speedParts, formatDurationShort(a.lastTTFT))
	}
	if a.lastGenTPS > 0 {
		speedParts = append(speedParts, fmt.Sprintf("%.0ft/s", a.lastGenTPS))
	}
	speedSeg := strings.Join(speedParts, " ")

	// 4. Activity state (distinguish local Prefilling vs Generating + live elapsed timer).
	spinGlyph := a.spin.View()
	if a.reducedMotion {
		spinGlyph = "•"
	}
	state := "Idle"
	if a.turnActive {
		phase := "Prefilling…"
		if a.turnHasOutput {
			phase = "Generating…"
		}
		if !a.turnStartedAt.IsZero() {
			phase += " " + formatElapsed(a.now().Sub(a.turnStartedAt))
		}
		state = spinGlyph + " " + phase
	} else if a.compactActive {
		state = spinGlyph + " Compacting"
	}

	scrollSeg := ""
	chatDetached := !a.followBottom && a.viewport.TotalLineCount() > a.viewport.VisibleLineCount()
	if chatDetached {
		pct := int(a.viewport.ScrollPercent() * 100)
		label := fmt.Sprintf("↓ %d%%", pct)
		if a.turnActive {
			label = fmt.Sprintf("↓ live %d%%", pct)
		}
		scrollSeg = a.theme.warnBanner.Render(label)
	}

	// 5. Contextual key hint (or high-priority temporary copy/status toast)
	toastSeg := ""
	hintSeg := ""
	if a.toastMsg != "" {
		toastStyle := a.theme.statusRunning.Bold(true)
		if strings.HasPrefix(a.toastMsg, "✖") {
			toastStyle = a.theme.statusStopped.Bold(true)
		} else if !strings.HasPrefix(a.toastMsg, "✓") {
			toastStyle = a.theme.warnBanner
		}
		toastSeg = toastStyle.Render(a.toastMsg)
	} else {
		hint := "Ctrl+O tools • /copy • /settings • /help"
		switch {
		case a.sessionPickerOpen:
			hint = "Type search • Enter resume • Ctrl+R refresh • Esc close"
		case a.settingsOpen:
			hint = "↑/↓ move • Space/Enter toggle • Esc close"
		case a.modelPickerOpen:
			hint = "Enter swap • Ctrl+D default • Esc close"
		case a.helpOpen:
			hint = "Tab tab • Esc close help"
		case a.focusedTile != "":
			hint = fmt.Sprintf("[%s scroll] ↑/↓ PgUp/PgDn • Esc back", a.focusedTile)
		case chatDetached && a.turnActive:
			hint = "Alt+End bottom • Ctrl+C stop • /help"
		case chatDetached:
			hint = "Alt+End bottom • Ctrl+O tools • /help"
		case a.turnActive:
			hint = "Ctrl+C stop • Ctrl+O tools • /help"
		case a.showThinkingTile || a.showToolsTile:
			hint = "Drag to copy • /copy • F2/Alt+↑↓ tile • /help"
		}
		hintSeg = hint
	}

	build := func(tok, ctx, speed, s, scroll, tail string) string {
		var segs []string
		for _, part := range []string{tok, ctx, speed, s, scroll, tail} {
			if part != "" {
				segs = append(segs, part)
			}
		}
		return strings.Join(segs, sep)
	}

	var candidates []string
	if toastSeg != "" {
		// Toast outranks optional telemetry so copy confirmations/errors stay visible.
		candidates = []string{
			build(tokWithCache, ctxSeg, speedSeg, state, scrollSeg, toastSeg),
			build(tokCore, ctxSeg, speedSeg, state, scrollSeg, toastSeg),
			build(tokCore, ctxSeg, "", state, scrollSeg, toastSeg),
			build("", ctxSeg, "", state, scrollSeg, toastSeg),
			build("", "", "", state, scrollSeg, toastSeg),
			build("", "", "", state, "", toastSeg),
			toastSeg,
		}
	} else {
		// Shed idle hint first, then cache %, then speed, then tokens — keeping ctx, state & scroll cue longest.
		candidates = []string{
			build(tokWithCache, ctxSeg, speedSeg, state, scrollSeg, hintSeg),
			build(tokCore, ctxSeg, speedSeg, state, scrollSeg, hintSeg),
			build(tokWithCache, ctxSeg, speedSeg, state, scrollSeg, ""),
			build(tokCore, ctxSeg, speedSeg, state, scrollSeg, ""),
			build(tokCore, ctxSeg, "", state, scrollSeg, ""),
			build("", ctxSeg, "", state, scrollSeg, ""),
			build("", "", "", state, scrollSeg, ""),
			state,
		}
	}

	line := candidates[len(candidates)-1]
	for _, cand := range candidates {
		if lipgloss.Width(cand) <= innerW {
			line = cand
			break
		}
	}
	return a.theme.footerBar.Width(a.width).MaxWidth(a.width).MaxHeight(1).Render(line)
}
func (a *App) renderRightRail(width, height int) string {
	if a.gitOpen {
		return a.renderGitPanel(width, height)
	}
	if a.sessionPickerOpen {
		return a.renderSessionPicker(width, height)
	}
	if a.settingsOpen {
		return a.renderSettingsPanel(width, height)
	}
	if a.modelPickerOpen {
		return a.renderModelPicker(width, height)
	}
	if a.helpOpen {
		return a.renderHelpDrawer(width, height)
	}
	if a.showThinkingTile && a.showToolsTile {
		topH := a.thinkingTileHeight(height)
		botH := height - topH
		return lipgloss.JoinVertical(
			lipgloss.Left,
			a.renderThinkingTile(width, topH),
			a.renderToolsTile(width, botH),
		)
	}
	if a.showThinkingTile {
		return a.renderThinkingTile(width, height)
	}
	if a.showToolsTile {
		return a.renderToolsTile(width, height)
	}
	return ""
}

func (a *App) renderThinkingTile(width, height int) string {
	status := a.theme.metaMuted.Render("effort:" + a.thinkingLevel)
	streamingThink := a.renderedThinkLive
	if a.pipeline == nil || !a.pipeline.isAsync() {
		streamingThink = a.turnActive && len(a.entries) > 0 && a.entries[len(a.entries)-1].kind == entryThinking
	}
	if !a.followThinking && a.thinkingVP.TotalLineCount() > a.thinkingVP.VisibleLineCount() {
		pct := int(a.thinkingVP.ScrollPercent() * 100)
		status = a.theme.warnBanner.Render(fmt.Sprintf("%d%% ↑", pct))
	} else if streamingThink {
		status = a.theme.statusRunning.Render("streaming…")
	}
	focusTag := ""
	boxStyle := a.theme.tileBox
	if a.focusedTile == "thinking" {
		boxStyle = a.theme.tileBoxFocus
		focusTag = "  " + a.theme.helpTitle.Render("[SCROLL]")
	}
	hdr := a.theme.tileTitleThink.Render("Thinking") + "  " + status + focusTag
	content := lipgloss.JoinVertical(lipgloss.Left, hdr, a.thinkingVP.View())
	return boxStyle.Width(width).Height(height).MaxHeight(height).Render(content)
}

func (a *App) renderToolsTile(width, height int) string {
	count := a.renderedToolCount
	running := a.renderedToolRun
	if a.pipeline == nil || !a.pipeline.isAsync() {
		count = 0
		running = false
		for _, ent := range a.entries {
			if ent.kind == entryTool {
				count++
				if ent.running {
					running = true
				}
			}
		}
	}
	status := a.theme.metaMuted.Render(fmt.Sprintf("%d calls", count))
	if !a.followTools && a.toolsVP.TotalLineCount() > a.toolsVP.VisibleLineCount() {
		pct := int(a.toolsVP.ScrollPercent() * 100)
		status = a.theme.warnBanner.Render(fmt.Sprintf("%d%% ↑", pct))
	} else if running {
		lbl := "⋯ running"
		if a.renderedToolElapsed >= time.Second {
			lbl += " " + formatElapsed(a.renderedToolElapsed)
		}
		status = a.theme.toolHeader.Render(lbl)
	}
	focusTag := ""
	boxStyle := a.theme.tileBox
	if a.focusedTile == "tools" {
		boxStyle = a.theme.tileBoxFocus
		focusTag = "  " + a.theme.helpTitle.Render("[SCROLL]")
	}
	hdr := a.theme.tileTitleTools.Render("Tools") + "  " + status + focusTag
	content := lipgloss.JoinVertical(lipgloss.Left, hdr, a.toolsVP.View())
	return boxStyle.Width(width).Height(height).MaxHeight(height).Render(content)
}
func formatK(n int) string {
	if n >= 1000 {
		return fmt.Sprintf("%.1fk", float64(n)/1000.0)
	}
	return fmt.Sprintf("%d", n)
}
func formatCtxBadge(n int) string {
	if n >= 1_000_000 {
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000.0)
	}
	if n >= 1000 {
		return fmt.Sprintf("%dk", n/1000)
	}
	return fmt.Sprintf("%d", n)
}

func formatDurationShort(d time.Duration) string {
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	return fmt.Sprintf("%.1fs", d.Seconds())
}

func formatCostUSD(cost float64) string {
	if cost < 0.01 {
		return fmt.Sprintf("$%.4f", cost)
	}
	if cost < 1.0 {
		return fmt.Sprintf("$%.3f", cost)
	}
	return fmt.Sprintf("$%.2f", cost)
}
