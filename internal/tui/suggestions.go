package tui

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/LukeKvamme/ovalcode/internal/config"
)

type suggestion struct {
	label       string
	description string
	insertText  string
	active      bool
}

var thinkingOptionDescs = map[string]string{
	config.ThinkingAuto:   "model default",
	config.ThinkingOff:    "disable reasoning / thinking",
	config.ThinkingLow:    "light reasoning",
	config.ThinkingMedium: "balanced reasoning",
	config.ThinkingHigh:   "deep reasoning",
	config.ThinkingMax:    "maximum reasoning effort",
}

const maxSuggestionRows = 7

type slashCmdMeta struct {
	name       string
	desc       string
	insertText string // optional trailing space when arg is expected
	primary    bool
}

var slashCommands = []slashCmdMeta{
	{name: "/model", desc: "open multi-provider model picker or switch model", insertText: "/model", primary: true},
	{name: "/effort", desc: "set thinking/effort level (auto, off, low, med, high, max)", insertText: "/effort ", primary: true},
	{name: "/thinking", desc: "alias for /effort", insertText: "/thinking ", primary: false},
	{name: "/sessions", desc: "search & switch past sessions (alias: /resume)", insertText: "/sessions", primary: true},
	{name: "/resume", desc: "alias for /sessions", insertText: "/resume", primary: false},
	{name: "/settings", desc: "toggle tiles, auto-resume, defaults & sandbox network", insertText: "/settings", primary: true},
	{name: "/stats", desc: "cumulative session, project, sandbox & global cost/tokens", insertText: "/stats", primary: true},
	{name: "/git", desc: "stage, diff, commit, sync, branches, worktrees & history graph", insertText: "/git", primary: true},
	{name: "/sandbox", desc: "inspect sandbox status or toggle offline/online network", insertText: "/sandbox ", primary: true},
	{name: "/copy", desc: "copy last agent turn output (/copy, /copy code, /copy all)", insertText: "/copy", primary: true},
	{name: "/find", desc: "fuzzy search within current chat transcript (Ctrl+F)", insertText: "/find ", primary: true},
	{name: "/search", desc: "alias for /find", insertText: "/search ", primary: false},
	{name: "/compact", desc: "compact now, or set auto-compact limit (e.g. /compact 70%)", insertText: "/compact", primary: true},
	{name: "/new", desc: "start a fresh session", insertText: "/new", primary: true},
	{name: "/help", desc: "toggle right-side help guide", insertText: "/help", primary: true},
	{name: "/refresh", desc: "restart the oval process and resume this session (alias: /reload)", insertText: "/refresh", primary: true},
	{name: "/quit", desc: "exit ovalcode cleanly", insertText: "/quit", primary: true},
	{name: "/show-thinking", desc: "toggle right-side live Thinking tile", insertText: "/show-thinking ", primary: false},
	{name: "/show-tools", desc: "toggle right-side live Tools tile", insertText: "/show-tools ", primary: false},
	{name: "/default", desc: "save active model and/or effort as default", insertText: "/default ", primary: false},
	{name: "/agent", desc: "list or switch .oval/agents.json persona", insertText: "/agent ", primary: false},
	{name: "/clear", desc: "alias for /new", insertText: "/clear", primary: false},
	{name: "/session", desc: "print current JSONL session ID & file path", insertText: "/session", primary: false},
}

func (a *App) popupHeight() int {
	if len(a.suggestions) == 0 {
		return 0
	}
	// Border top+bottom (2) + header hint line (1) + up to maxSuggestionRows option rows.
	return 3 + min(len(a.suggestions), maxSuggestionRows)
}
func (a *App) syncSuggestions() {
	a.suggestions = a.computeSuggestions()
	if a.suggestIdx >= len(a.suggestions) {
		a.suggestIdx = 0
	}
	if a.popupHeight() != a.lastPopupHeight {
		a.relayout()
		a.refreshViewport()
	}
}

func (a *App) computeSuggestions() []suggestion {
	if a.suggestDismissed {
		return nil
	}
	val := a.composer.Value()
	if !strings.HasPrefix(val, "/") || strings.Contains(val, "\n") {
		return nil
	}

	lower := strings.ToLower(val)

	// /thinking or /effort -> show thinking/effort levels immediately!
	for _, prefix := range []string{"/thinking", "/effort"} {
		if lower == prefix || strings.HasPrefix(lower, prefix+" ") {
			argPrefix := strings.TrimSpace(strings.TrimPrefix(lower, prefix))
			var out []suggestion
			for _, lvl := range config.ThinkingLevels {
				if argPrefix == "" || strings.HasPrefix(lvl, argPrefix) {
					out = append(out, suggestion{
						label:       lvl,
						description: thinkingOptionDescs[lvl],
						insertText:  prefix + " " + lvl,
						active:      lvl == a.thinkingLevel,
					})
				}
			}
			return out
		}
	}

	// /show-thinking and /show-tools -> show on / off toggles
	for _, item := range []struct {
		prefix  string
		active  bool
		onDesc  string
		offDesc string
	}{
		{"/show-thinking", a.showThinkingTile, "stream live reasoning in right-side tile", "hide right-side thinking tile"},
		{"/show-tools", a.showToolsTile, "stream live tool output in right-side tile", "hide right-side tools tile"},
	} {
		if lower == item.prefix || strings.HasPrefix(lower, item.prefix+" ") {
			argPrefix := strings.TrimSpace(strings.TrimPrefix(lower, item.prefix))
			opts := []struct {
				val  string
				desc string
				on   bool
			}{
				{"on", item.onDesc, item.active},
				{"off", item.offDesc, !item.active},
			}
			var out []suggestion
			for _, o := range opts {
				if argPrefix == "" || strings.HasPrefix(o.val, argPrefix) {
					out = append(out, suggestion{
						label:       o.val,
						description: o.desc,
						insertText:  item.prefix + " " + o.val,
						active:      o.on,
					})
				}
			}
			return out
		}
	}

	// /default -> show what can be saved as default
	if lower == "/default" || strings.HasPrefix(lower, "/default ") {
		argPrefix := strings.TrimSpace(strings.TrimPrefix(lower, "/default"))
		subs := []struct{ name, desc string }{
			{"all", "save both active model & effort as default"},
			{"model", "save active model as default in settings.json"},
			{"effort", "save active thinking/effort as default"},
			{"thinking", "alias for effort"},
		}
		var out []suggestion
		for _, s := range subs {
			if argPrefix == "" || strings.HasPrefix(s.name, argPrefix) {
				out = append(out, suggestion{
					label:       s.name,
					description: s.desc,
					insertText:  "/default " + s.name,
				})
			}
		}
		return out
	}

	// /compact <arg> -> show auto-compact threshold presets (bare "/compact" runs compaction immediately)
	if strings.HasPrefix(lower, "/compact ") {
		argPrefix := strings.TrimSpace(strings.TrimPrefix(lower, "/compact"))
		argPrefix = strings.TrimSpace(strings.TrimPrefix(argPrefix, "auto"))
		curPct := 0
		if cfg := a.eng.Config(); cfg != nil {
			curPct = cfg.Settings.Sessions.AutoCompactPercent
		}
		var out []suggestion
		for _, pct := range config.AutoCompactPresets {
			lbl := config.FormatAutoCompactPercent(pct)
			desc := fmt.Sprintf("auto-compact at safe boundaries when context reaches ≥%d%%", pct)
			if pct == 0 {
				desc = "disable automatic compaction"
			}
			if argPrefix == "" || strings.HasPrefix(lbl, argPrefix) || strings.HasPrefix(strings.TrimSuffix(lbl, "%"), argPrefix) {
				out = append(out, suggestion{
					label:       lbl,
					description: desc,
					insertText:  "/compact " + lbl,
					active:      pct == curPct,
				})
			}
		}
		return out
	}

	// /git <subcommand> -> show Git panel tabs
	if strings.HasPrefix(lower, "/git ") {
		argPrefix := strings.TrimSpace(strings.TrimPrefix(lower, "/git"))
		subs := []struct{ name, desc string }{
			{"changes", "stage, unstage, diff, discard & commit local changes"},
			{"sync", "fetch, pull --ff-only, push & recent commit log"},
			{"branches", "list, create, switch, diff, merge & delete local branches"},
			{"worktrees", "create, merge-check & manage ~/.oval/worktrees"},
			{"history", "read-only commit graph, refs & worktree labels"},
		}
		var out []suggestion
		for _, s := range subs {
			if argPrefix == "" || strings.HasPrefix(s.name, argPrefix) {
				out = append(out, suggestion{
					label:       s.name,
					description: s.desc,
					insertText:  "/git " + s.name,
				})
			}
		}
		return out
	}

	// /refresh and /reload restart the process and resume the current session.
	for _, prefix := range []string{"/refresh", "/reload"} {
		if lower == prefix || strings.HasPrefix(lower, prefix+" ") {
			argPrefix := strings.TrimSpace(strings.TrimPrefix(lower, prefix))
			var out []suggestion
			for _, name := range []string{"/refresh", "/reload"} {
				if argPrefix == "" || strings.Contains(name, argPrefix) {
					out = append(out, suggestion{label: name, description: "restart ovalcode and resume this session", insertText: name})
				}
			}
			return out
		}
	}

	// /sandbox -> show subcommands.
	if lower == "/sandbox" || strings.HasPrefix(lower, "/sandbox ") {
		argPrefix := strings.TrimSpace(strings.TrimPrefix(lower, "/sandbox"))
		subs := []struct{ name, desc string }{
			{"status", "inspect active OS-native sandbox backend & network policy"},
			{"net offline", "block outbound network (deny_all; recommended)"},
			{"net online", "allow outbound network (allow_all) for package downloads"},
		}
		var out []suggestion
		for _, s := range subs {
			if argPrefix == "" || strings.HasPrefix(s.name, argPrefix) {
				out = append(out, suggestion{
					label:       s.name,
					description: s.desc,
					insertText:  "/sandbox " + s.name,
				})
			}
		}
		return out
	}

	// /model -> show configured model profiles
	if lower == "/model" || strings.HasPrefix(lower, "/model ") {
		argPrefix := strings.TrimSpace(strings.TrimPrefix(lower, "/model"))
		if cfg := a.eng.Config(); cfg != nil {
			var out []suggestion
			for _, name := range cfg.ModelNames() {
				if argPrefix == "" || strings.Contains(strings.ToLower(name), argPrefix) {
					prof, _ := cfg.Model(name)
					out = append(out, suggestion{
						label:       name,
						description: prof.Model + " (" + prof.Dialect + ")",
						insertText:  "/model " + name,
						active:      name == a.modelProfile,
					})
				}
			}
			return out
		}
	}

	// /copy -> show copy scopes when user adds a trailing space (pressing Enter on bare /copy copies last turn immediately).
	if strings.HasPrefix(lower, "/copy ") {
		argPrefix := strings.TrimSpace(strings.TrimPrefix(lower, "/copy"))
		copyOpts := []struct{ label, desc, insert string }{
			{"turn", "copy all assistant output since your last prompt (default)", "/copy"},
			{"code", "copy the last fenced code block from the latest turn", "/copy code"},
			{"all", "copy the full session conversation transcript", "/copy all"},
		}
		var out []suggestion
		for _, o := range copyOpts {
			if argPrefix == "" || strings.HasPrefix(o.label, argPrefix) {
				out = append(out, suggestion{
					label:       o.label,
					description: o.desc,
					insertText:  o.insert,
				})
			}
		}
		return out
	}

	// /agent -> show configured agent personas
	if lower == "/agent" || strings.HasPrefix(lower, "/agent ") {
		argPrefix := strings.TrimSpace(strings.TrimPrefix(lower, "/agent"))
		if cfg := a.eng.Config(); cfg != nil {
			var out []suggestion
			for _, name := range cfg.AgentNames() {
				if argPrefix == "" || strings.Contains(strings.ToLower(name), argPrefix) {
					ag, _ := cfg.Agent(name)
					out = append(out, suggestion{
						label:       name,
						description: ag.Description,
						insertText:  "/agent " + name,
						active:      name == a.agentName,
					})
				}
			}
			return out
		}
	}

	// Top-level slash command prediction (e.g. "/", "/s", "/sessio", "/st", "/co").
	if !strings.Contains(lower, " ") {
		var prefixMatches, subMatches []suggestion
		for _, c := range slashCommands {
			if lower == "/" {
				if c.primary {
					prefixMatches = append(prefixMatches, suggestion{
						label:       c.name,
						description: c.desc,
						insertText:  c.insertText,
					})
				}
				continue
			}
			if lower == c.name {
				// Exact match for a zero-arg command: keep showing it subtly only if there are longer siblings (e.g. /set -> /settings).
				continue
			}
			if strings.HasPrefix(c.name, lower) {
				prefixMatches = append(prefixMatches, suggestion{
					label:       c.name,
					description: c.desc,
					insertText:  c.insertText,
				})
			} else if len(lower) >= 2 && strings.Contains(c.name, strings.TrimPrefix(lower, "/")) {
				subMatches = append(subMatches, suggestion{
					label:       c.name,
					description: c.desc,
					insertText:  c.insertText,
				})
			}
		}
		return append(prefixMatches, subMatches...)
	}

	return nil
}

func (a *App) renderSuggestionsPopup() string {
	w := max(10, a.width)
	innerW := max(6, w-4)
	var lines []string
	total := len(a.suggestions)
	hdr := "Options  (↑/↓ pick • Tab fill • Enter apply • Esc close)"
	if total > maxSuggestionRows {
		hdr = fmt.Sprintf("Options (%d matches — ↑/↓ scroll • Tab fill • Enter apply • Esc close)", total)
	}
	lines = append(lines, a.theme.metaMuted.Render(truncateDisplayWidth(hdr, innerW)))

	shown := min(total, maxSuggestionRows)
	start := 0
	if a.suggestPicked && a.suggestIdx >= shown {
		start = a.suggestIdx - shown + 1
	}
	if start+shown > total {
		start = max(0, total-shown)
	}

	for i := start; i < start+shown; i++ {
		s := a.suggestions[i]
		marker := "  "
		if s.active {
			marker = a.theme.suggestActive.Render("● ")
		}
		cursor := "  "
		rawLbl := fmt.Sprintf("%-15s", s.label)
		maxLblW := max(1, innerW-4)
		if lipgloss.Width(rawLbl) > maxLblW {
			rawLbl = truncateDisplayWidth(rawLbl, maxLblW)
		}
		lbl := a.theme.suggestItem.Render(rawLbl)
		if a.suggestPicked && i == a.suggestIdx {
			cursor = a.theme.suggestSel.Render("▸ ")
			lbl = a.theme.suggestSel.Render(rawLbl)
		}
		descW := innerW - 4 - lipgloss.Width(rawLbl) - 1
		if descW > 0 && s.description != "" {
			lines = append(lines, cursor+marker+lbl+" "+a.theme.metaMuted.Render(truncateDisplayWidth(s.description, descW)))
		} else {
			lines = append(lines, cursor+marker+lbl)
		}
	}
	return a.theme.suggestBox.Width(w).Render(strings.Join(lines, "\n"))
}
