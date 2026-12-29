package tui

import (
	"fmt"
	"path/filepath"
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/LukeKvamme/ovalcode/internal/core"
	"github.com/LukeKvamme/ovalcode/internal/session"
	"github.com/LukeKvamme/ovalcode/internal/version"
)

var helpTabNames = []string{"Commands", "Keys", "Status", "Stats"}

func shouldRefreshHelpForEvent(ev core.Event) bool {
	switch ev.(type) {
	case core.SessionReadyEvent, core.SandboxStatusEvent, core.UsageUpdatedEvent,
		core.ModelSwitchedEvent, core.ThinkingChangedEvent, core.AgentSwitchedEvent,
		core.SessionSwitchedEvent, core.WorkspaceSwitchedEvent, core.TurnFinishedEvent:
		return true
	default:
		return false
	}
}
func (a *App) renderHelpDrawer(width, height int) string {
	var tabs []string
	for i, name := range helpTabNames {
		if i == a.helpTab {
			tabs = append(tabs, a.theme.helpTabActive.Render(name))
		} else {
			tabs = append(tabs, a.theme.helpTabIdle.Render(name))
		}
	}

	content := lipgloss.JoinVertical(
		lipgloss.Left,
		a.theme.helpTitle.Render("Help")+"  "+a.theme.metaMuted.Render(version.Short()+" • Tab/←/→ switch • Esc close"),
		strings.Join(tabs, " "),
		"",
		a.helpVP.View(),
	)

	return a.theme.helpBox.Width(width).Height(height).MaxHeight(height).Render(content)
}

func (a *App) refreshHelpContent() {
	if !a.helpOpen {
		return
	}
	innerW := max(1, a.helpVP.Width())
	row := func(k, desc string) string {
		return a.theme.helpKey.Width(innerW).Render(k) + "\n" +
			a.theme.helpDesc.PaddingLeft(2).Width(innerW).Render(desc)
	}

	var body string
	switch a.helpTab {
	case 0: // Commands (tight primary surface; preferences & defaults live in /settings)
		body = strings.Join([]string{
			row("/model [name]", "Open multi-provider model picker or switch model (session-only)"),
			row("/thinking [lvl] (alias: /effort)", "Set thinking/effort level (auto, off, low, medium, high, max)"),
			row("/sessions [query] (alias: /resume)", "Search & switch between past sessions for this project"),
			row("/settings", "Toggle Thinking/Tools tiles, auto-resume, defaults & sandbox network"),
			row("/git [changes|sync|branches|worktrees|history]", "Stage, diff, commit, sync, branches, worktrees & history graph"),
			row("/sandbox [status|net offline|net online]", "Inspect OS-native sandbox or toggle offline/online network"),
			row("/copy [code|all]", "Copy all assistant output since your last prompt (or last code block / transcript)"),
			row("/stats", "Cumulative Session / Project / Sandbox / Global cost & tokens"),
			row("/compact [N%|off]", "Compact now, or set auto-compact threshold checked at turn/tool boundaries (e.g. /compact 70%)"),
			row("/new (alias: /clear)", "Start a fresh session"),
			row("/thinking-box [on|off]", "Toggle the live Thinking side box (alias: /show-thinking)"),
			row("/tool-box [on|off]", "Toggle the live Tools side box (alias: /show-tools)"),
			row("/help", "Toggle this side guide"),
			row("/refresh (alias: /reload)", "Restart ovalcode and resume this session"),
			row("/quit (alias: /exit)", "Exit ovalcode cleanly"),
		}, "\n")
	case 1: // Keys
		body = strings.Join([]string{
			row("Enter", "Send message or run /command"),
			row("Shift+Enter  (or Ctrl+J)", "Insert newline"),
			row("Ctrl+O", "Expand / collapse all inline tool & thinking logs"),
			row("Ctrl+F  (or /find, alias: /search)", "Fuzzy search chat transcript (Enter/Ctrl+P next/prev)"),
			row("Ctrl+R", "Fuzzy reverse search prompt history"),
			row("Alt+[ / Alt+]", "Jump to previous / next user turn"),
			row("Alt+T / Alt+R  (or click)", "Toggle latest tool / thinking block individually"),
			row("Alt+, / Alt+.  •  Alt+- / Alt+=", "Resize right rail width • adjust Thinking/Tools split"),
			row("Mouse Wheel", "Scroll Chat, Thinking, Tools, or Help pane under cursor"),
			row("Click + Drag", "Highlight text within Chat, Thinking, Tools, or Help to auto-copy on release"),
			row("F2  (or click tile)", "Cycle keyboard scroll focus (Chat ↔ Thinking ↔ Tools)"),
			row("Alt+↑/↓ / Alt+PgUp/PgDn", "Scroll Thinking/Tools tile without leaving composer"),
			row("PgUp / PgDn / Alt+End", "Scroll focused pane; Alt+End (or End on empty composer) jumps to bottom"),
			row("Up / Down", "Input history, option picker, or focused tile scroll"),
			row("Tab / ←/→", "Switch Help/Git tabs; fill option"),
			row("Esc", "Close Help/Picker, exit tile scroll, or close popup"),
			row("Ctrl+C", "Cancel turn/compaction; twice when idle exits ovalcode"),
		}, "\n")
	case 2: // Status
		sessID, sessPath, msgCount := a.eng.SessionInfo()
		modelDisp := a.modelName
		if modelDisp == "" {
			modelDisp = a.modelProfile
		}
		kv := func(k, v string) string {
			return lipgloss.NewStyle().Width(innerW).Render(
				a.theme.helpKey.Render(fmt.Sprintf("%-10s", k+":")) + " " + a.theme.helpDesc.Render(v),
			)
		}
		tokensLine := fmt.Sprintf("in %s  out %s", formatK(a.totalInput), formatK(a.totalOutput))
		if a.totalCacheRead > 0 && a.totalInput > 0 {
			tokensLine += fmt.Sprintf("  cache %d%% (%s)", (a.totalCacheRead*100)/a.totalInput, formatK(a.totalCacheRead))
		}
		autoCompactPct := 0
		if cfg := a.eng.Config(); cfg != nil {
			autoCompactPct = cfg.Settings.Sessions.AutoCompactPercent
		}
		ctxLine := formatK(a.contextUsed)
		if a.contextLimit > 0 {
			ctxLine = fmt.Sprintf("%s / %s (%d%%)", formatK(a.contextUsed), formatCtxBadge(a.contextLimit), (a.contextUsed*100)/a.contextLimit)
		}
		if autoCompactPct > 0 {
			ctxLine += fmt.Sprintf("  •  auto-compact @ %d%%", autoCompactPct)
		}
		var perfParts []string
		if a.lastTTFT > 0 {
			perfParts = append(perfParts, "TTFT "+formatDurationShort(a.lastTTFT))
		}
		if a.lastGenTPS > 0 {
			perfParts = append(perfParts, fmt.Sprintf("gen %.1f t/s", a.lastGenTPS))
		}
		if a.lastPromptTPS > 0 {
			perfParts = append(perfParts, fmt.Sprintf("pp %.1f t/s", a.lastPromptTPS))
		}
		perfLine := "—"
		if len(perfParts) > 0 {
			perfLine = strings.Join(perfParts, "  •  ")
		}
		promptLine := "built-in"
		if cfg := a.eng.Config(); cfg != nil {
			promptLine = cfg.PromptSummary(a.agentName)
		}
		rows := []string{
			kv("Model", modelDisp),
			kv("Profile", a.modelProfile),
			kv("Effort", a.thinkingLevel),
			kv("Agent", a.agentName),
			kv("Prompt", promptLine),
			kv("Tokens", tokensLine),
			kv("Context", ctxLine),
			kv("Speed", perfLine),
		}
		if a.totalCostUSD > 0 {
			rows = append(rows, kv("Cost", formatCostUSD(a.totalCostUSD)))
		}
		rows = append(rows,
			kv("Workspace", a.workspace),
			kv("Sandbox", fmt.Sprintf("%s (%s, net=%s)", a.sandboxBackend, a.sandboxStatus, a.networkMode)),
			kv("Tiles", fmt.Sprintf("thinking:%s  tools:%s", onOff(a.showThinkingTile), onOff(a.showToolsTile))),
			kv("Session", fmt.Sprintf("%s (%d msgs)", sessID, msgCount)),
			kv("File", sessPath),
		)
		body = strings.Join(rows, "\n")

	case 3: // Stats (Session, Project/Sandbox, Global, Top Models)
		body = a.renderStatsTab(innerW)
	}

	a.setPaneContent("help", fitPaneLines(body, a.helpVP.Width()))
}

func (a *App) renderStatsTab(innerW int) string {
	section := func(title string) string {
		return a.theme.helpTitle.Render(title)
	}
	fmtTotals := func(t session.Totals) string {
		line := fmt.Sprintf("↑%s  ↓%s", formatK(t.InputTokens), formatK(t.OutputTokens))
		if pct := t.CacheHitPercent(); pct > 0 {
			line += fmt.Sprintf("  R%d%%", pct)
		}
		if t.CostUSD > 0 {
			line += "  " + formatCostUSD(t.CostUSD)
		}
		if t.Sessions > 0 || t.Turns > 0 {
			line += fmt.Sprintf("  (%ds / %dt)", t.Sessions, t.Turns)
		}
		return line
	}

	var parts []string

	// 1. Current Session
	sessTotals := session.Totals{
		Sessions:         1,
		InputTokens:      a.totalInput,
		OutputTokens:     a.totalOutput,
		CacheReadTokens:  a.totalCacheRead,
		CacheWriteTokens: a.totalCacheWrite,
		CostUSD:          a.totalCostUSD,
	}
	parts = append(parts, section("This Session"), "  "+a.theme.helpDesc.Render(fmtTotals(sessTotals)))

	// 2. This Project / Sandbox
	if wsRep, err := a.eng.WorkspaceStats(); err == nil && wsRep != nil {
		parts = append(parts, "", section("This Project ("+filepath.Base(a.workspace)+")"))
		parts = append(parts, "  "+a.theme.helpDesc.Render(fmtTotals(wsRep.Totals)))
		if len(wsRep.Sandboxes) > 0 {
			for _, sb := range wsRep.Sandboxes {
				parts = append(parts, "  "+a.theme.metaMuted.Render("sandbox: "+truncatePlain(sb.Key, max(12, innerW-12))))
				parts = append(parts, "    "+a.theme.helpDesc.Render(fmtTotals(sb.Totals)))
			}
		}
	}

	// 3. All-Time Global + Top Projects + Top Models
	if glRep, err := a.eng.GlobalStats(); err == nil && glRep != nil {
		parts = append(parts, "", section("All Projects (Global)"))
		parts = append(parts, "  "+a.theme.helpDesc.Render(fmtTotals(glRep.Totals)))

		if len(glRep.Projects) > 0 {
			parts = append(parts, "", section("By Project"))
			for i, p := range glRep.Projects {
				if i >= 6 {
					parts = append(parts, "  "+a.theme.metaMuted.Render(fmt.Sprintf("… +%d more (run `oval stats --all`)", len(glRep.Projects)-6)))
					break
				}
				name := filepath.Base(p.Key)
				parts = append(parts, "  "+a.theme.helpKey.Render(truncatePlain(name, max(12, innerW-4))))
				parts = append(parts, "    "+a.theme.helpDesc.Render(fmtTotals(p.Totals)))
			}
		}

		if len(glRep.Models) > 0 {
			parts = append(parts, "", section("By Model"))
			for i, m := range glRep.Models {
				if i >= 6 {
					break
				}
				parts = append(parts, "  "+a.theme.helpKey.Render(truncatePlain(m.Key, max(12, innerW-4))))
				parts = append(parts, "    "+a.theme.helpDesc.Render(fmtTotals(m.Totals)))
			}
		}
	}

	parts = append(parts, "", a.theme.metaMuted.Width(innerW).Render("CLI: `oval stats` (project) or `oval stats --all` (global)"))
	return lipgloss.NewStyle().Width(innerW).Render(strings.Join(parts, "\n"))
}
