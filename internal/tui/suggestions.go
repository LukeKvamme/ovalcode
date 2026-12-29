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

type commandOption struct {
	name        string
	aliases     []string
	description string
}

type slashCmdMeta struct {
	name       string
	aliases    []string
	desc       string
	insertText string // optional trailing space when arg is expected
	primary    bool
}

var slashCommands = []slashCmdMeta{
	{name: "/model", desc: "open multi-provider model picker, switch model, or save default", insertText: "/model", primary: true},
	{name: "/thinking", aliases: []string{"/effort"}, desc: "set thinking level (alias: /effort)", insertText: "/thinking ", primary: true},
	{name: "/sessions", aliases: []string{"/resume"}, desc: "search & switch past sessions (alias: /resume)", insertText: "/sessions", primary: true},
	{name: "/settings", aliases: []string{"/set"}, desc: "toggle tiles, auto-resume, defaults & sandbox network (alias: /set)", insertText: "/settings", primary: true},
	{name: "/stats", desc: "cumulative session, project, sandbox & global cost/tokens", insertText: "/stats", primary: true},
	{name: "/git", desc: "stage, diff, commit, sync, branches, worktrees & history graph", insertText: "/git", primary: true},
	{name: "/sandbox", desc: "inspect sandbox status or toggle offline/online network", insertText: "/sandbox ", primary: true},
	{name: "/copy", desc: "copy the latest response, last code block, or full transcript", insertText: "/copy", primary: true},
	{name: "/find", aliases: []string{"/search"}, desc: "fuzzy search current chat transcript (alias: /search)", insertText: "/find ", primary: true},
	{name: "/compact", desc: "compact now, inspect status, or set auto-compact limit", insertText: "/compact", primary: true},
	{name: "/new", aliases: []string{"/clear"}, desc: "start a fresh session (alias: /clear)", insertText: "/new", primary: true},
	{name: "/help", desc: "toggle right-side help guide", insertText: "/help", primary: true},
	{name: "/refresh", aliases: []string{"/reload"}, desc: "restart & resume this session (alias: /reload)", insertText: "/refresh", primary: true},
	{name: "/quit", aliases: []string{"/exit"}, desc: "exit ovalcode cleanly (alias: /exit)", insertText: "/quit", primary: true},
	{name: "/thinking-box", aliases: []string{"/show-thinking"}, desc: "toggle live Thinking box (alias: /show-thinking)", insertText: "/thinking-box ", primary: true},
	{name: "/tool-box", aliases: []string{"/show-tools"}, desc: "toggle live Tools box (alias: /show-tools)", insertText: "/tool-box ", primary: true},
	{name: "/default", desc: "save active model and/or thinking as default", insertText: "/default ", primary: false},
	{name: "/agent", desc: "list or switch .oval/agents.json persona", insertText: "/agent ", primary: false},
	{name: "/session", desc: "print current JSONL session ID & file path", insertText: "/session", primary: false},
}

var thinkingOptions = func() []commandOption {
	out := make([]commandOption, 0, len(config.ThinkingLevels))
	for _, lvl := range config.ThinkingLevels {
		out = append(out, commandOption{
			name:    lvl,
			aliases: config.ThinkingLevelAliases[lvl],
		})
	}
	return out
}()

var toggleOptions = []commandOption{
	{name: "on", aliases: []string{"true", "1", "yes", "show"}, description: "show side tile"},
	{name: "off", aliases: []string{"false", "0", "no", "hide"}, description: "hide side tile"},
}

var defaultOptions = []commandOption{
	{name: "all", description: "save both active model & thinking as default"},
	{name: "model", description: "save active model as default in settings.json"},
	{name: "thinking", aliases: []string{"effort"}, description: "save active thinking/effort as default"},
}

var gitOptions = []commandOption{
	{name: "changes", aliases: []string{"status", "diff"}, description: "stage, unstage, diff, discard & commit local changes"},
	{name: "sync", aliases: []string{"remote", "push", "pull", "fetch"}, description: "fetch, pull --ff-only, push & recent commit log"},
	{name: "branches", aliases: []string{"branch", "br"}, description: "list, create, switch, diff, merge & delete local branches"},
	{name: "worktrees", aliases: []string{"worktree", "wt"}, description: "create, merge-check & manage ~/.oval/worktrees"},
	{name: "history", aliases: []string{"log", "tree", "graph"}, description: "read-only commit graph, refs & worktree labels"},
}

var copyOptions = []commandOption{
	{name: "turn", aliases: []string{"", "last"}, description: "copy all assistant output since your last prompt (default)"},
	{name: "code", aliases: []string{"block"}, description: "copy the last fenced code block from the latest turn"},
	{name: "all", aliases: []string{"session", "transcript"}, description: "copy the full session conversation transcript"},
}

var sandboxStatusOptions = []commandOption{
	{name: "status", description: "inspect active OS-native sandbox backend & network policy"},
}

var sandboxRootOptions = []commandOption{
	{name: "status", description: "inspect active OS-native sandbox backend & network policy"},
	{name: "net offline", description: "block outbound network (deny_all; recommended)"},
	{name: "net online", description: "allow outbound network (allow_all; package downloads)"},
}

var sandboxNetworkOptions = []commandOption{
	{name: "net", aliases: []string{"network"}, description: "change sandbox network policy"},
}

var sandboxOfflineOptions = []commandOption{
	{name: "offline", aliases: []string{"off", "deny", "deny_all", "deny-all"}, description: "block outbound network (deny_all; recommended)"},
}

var sandboxOnlineOptions = []commandOption{
	{name: "online", aliases: []string{"on", "allow", "allow_all", "allow-all"}, description: "allow outbound network (allow_all; package downloads)"},
}

var compactStatusOptions = []commandOption{
	{name: "status", aliases: []string{"auto"}, description: "inspect current auto-compact threshold"},
}

var compactOffOptions = []commandOption{
	{name: "off", aliases: []string{"none", "disabled", "0", "0%"}, description: "disable automatic compaction"},
}

var modelDefaultOptions = []commandOption{
	{name: "default", aliases: []string{"set-default"}, description: "save active model as default"},
}

func optionExactMatch(input string, option commandOption) bool {
	if option.name != "" && option.name == input {
		return true
	}
	for _, alias := range option.aliases {
		if alias != "" && alias == input {
			return true
		}
	}
	return false
}

// optionMatches reports whether the typed value starts with the canonical name
// or one of its aliases. A prefix match is required so partial input remains useful.
func optionMatches(input string, option commandOption) bool {
	if input == "" {
		return true
	}
	if option.name != "" && strings.HasPrefix(option.name, input) {
		return true
	}
	for _, alias := range option.aliases {
		if alias != "" && strings.HasPrefix(alias, input) {
			return true
		}
	}
	return false
}

func (a *App) popupHeight() int {
	if len(a.suggestions) == 0 {
		return 0
	}
	// Border popup (2) + header hint (1) + up to maxSuggestionRows option rows.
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

// commandInvocation splits a slash command into a lowercase command and its
// unmodified argument. Aliases share this parser with command dispatch.
func commandInvocation(raw string) (string, string) {
	cmd, arg := rawCommandInvocation(raw)
	return cmd, strings.TrimSpace(arg)
}

func rawCommandInvocation(raw string) (string, string) {
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return "", ""
	}
	cmd := strings.ToLower(fields[0])
	// Keep whitespace after the command for argument completion. In particular,
	// "/sandbox net " must be distinguishable from "/sandbox net".
	arg := strings.TrimPrefix(raw, fields[0])
	return cmd, arg
}

// filteredOptions returns one canonical suggestion per option. Matching accepts
// aliases, while insertText always uses the canonical spelling.
func filteredOptions(input, prefix string, options []commandOption) []suggestion {
	// An exact canonical name or alias is unambiguous, even when another
	// option has the same prefix (for example, "status" versus "sync").
	exact := false
	for _, option := range options {
		if optionExactMatch(input, option) {
			exact = true
			break
		}
	}
	var out []suggestion
	for _, option := range options {
		if exact {
			if !optionExactMatch(input, option) {
				continue
			}
		} else if !optionMatches(input, option) {
			continue
		}
		description := option.description
		if description == "" {
			description = thinkingOptionDescs[option.name]
		}
		out = append(out, suggestion{
			label:       option.name,
			description: description,
			insertText:  strings.TrimSpace(prefix + " " + option.name),
		})
	}
	return out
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
	cmd, rawArg := rawCommandInvocation(lower)
	arg := strings.TrimSpace(rawArg)
	argPrefix := strings.ToLower(arg)

	// Every alias completes to the canonical command. Preserve canonical spacing
	// for option values while leaving free-form session and search queries alone.
	switch cmd {
	case "/thinking", "/effort":
		out := filteredOptions(argPrefix, "/thinking", thinkingOptions)
		for i := range out {
			out[i].active = out[i].label == a.thinkingLevel
		}
		return out
	case "/thinking-box", "/show-thinking":
		out := filteredOptions(argPrefix, "/thinking-box", toggleOptions)
		for i := range out {
			out[i].active = (out[i].label == "on") == a.showThinkingTile
		}
		return out
	case "/tool-box", "/show-tools":
		out := filteredOptions(argPrefix, "/tool-box", toggleOptions)
		for i := range out {
			out[i].active = (out[i].label == "on") == a.showToolsTile
		}
		return out
	case "/default":
		return filteredOptions(argPrefix, "/default", defaultOptions)
	case "/git":
		if !strings.Contains(lower, " ") {
			break
		}
		return filteredOptions(argPrefix, "/git", gitOptions)
	case "/copy":
		if !strings.Contains(lower, " ") {
			break
		}
		out := filteredOptions(argPrefix, "/copy", copyOptions)
		for i := range out {
			if out[i].label == "turn" {
				out[i].insertText = "/copy"
			}
		}
		return out
	case "/compact":
		if !strings.Contains(lower, " ") {
			break
		}
		return a.compactSuggestions(arg)
	case "/sandbox":
		return a.sandboxSuggestions(rawArg)
	case "/model":
		var options []suggestion
		if strings.Contains(lower, " ") && argPrefix != "" {
			options = filteredOptions(argPrefix, "/model", modelDefaultOptions)
		}
		models := a.modelSuggestions(argPrefix)
		if len(models) > 0 {
			return append(options, models...)
		}
		if strings.Contains(lower, " ") {
			return options
		}
		break
	case "/agent":
		return a.agentSuggestions(argPrefix)
	}

	// Free-form arguments open their picker directly; they do not need value suggestions.
	if (cmd == "/find" || cmd == "/search" || cmd == "/sessions" || cmd == "/resume") && strings.Contains(lower, " ") {
		return nil
	}

	// Top-level slash command prediction. Exact canonical and alias matches do
	// not produce a redundant popup; longer siblings still remain completable.
	if !strings.Contains(lower, " ") {
		var prefixMatches, subMatches []suggestion
		for _, c := range slashCommands {
			names := append([]string{c.name}, c.aliases...)
			matched := false
			prefixMatch := false
			for _, name := range names {
				if lower == name {
					matched = true
					break
				}
				if strings.HasPrefix(name, lower) {
					prefixMatch = true
				}
			}
			if matched {
				// A typed alias resolves to one canonical command. Canonical
				// commands keep their existing exact-match behavior.
				if lower != c.name {
					prefixMatches = append(prefixMatches, suggestion{label: c.name, description: c.desc, insertText: c.insertText})
				}
				continue
			}
			if lower == "/" {
				if c.primary {
					prefixMatches = append(prefixMatches, suggestion{label: c.name, description: c.desc, insertText: c.insertText})
				}
			} else if prefixMatch {
				prefixMatches = append(prefixMatches, suggestion{label: c.name, description: c.desc, insertText: c.insertText})
			} else if len(lower) >= 2 && strings.Contains(c.name, strings.TrimPrefix(lower, "/")) {
				subMatches = append(subMatches, suggestion{label: c.name, description: c.desc, insertText: c.insertText})
			}
		}
		return append(prefixMatches, subMatches...)
	}

	return nil
}

func (a *App) compactSuggestions(arg string) []suggestion {
	lowerArg := strings.ToLower(arg)
	if lowerArg != "" {
		if options := filteredOptions(lowerArg, "/compact", compactStatusOptions); len(options) > 0 {
			return options
		}
		if options := filteredOptions(lowerArg, "/compact", compactOffOptions); len(options) > 0 {
			return options
		}
	}

	// Keep the existing "auto" prefix for thresholds, but always insert the
	// simpler canonical "/compact N%" form.
	rawThreshold := strings.TrimSpace(strings.TrimPrefix(lowerArg, "auto"))
	curPct := 0
	if cfg := a.eng.Config(); cfg != nil {
		curPct = cfg.Settings.Sessions.AutoCompactPercent
	}
	var out []suggestion
	for _, pct := range config.AutoCompactPresets {
		label := config.FormatAutoCompactPercent(pct)
		if rawThreshold != "" && !strings.HasPrefix(label, rawThreshold) && !strings.HasPrefix(strings.TrimSuffix(label, "%"), rawThreshold) {
			continue
		}
		description := fmt.Sprintf("auto-compact at safe boundaries when context reaches ≥%d%%", pct)
		if pct == 0 {
			description = "disable automatic compaction"
		}
		out = append(out, suggestion{
			label:       label,
			description: description,
			insertText:  "/compact " + label,
			active:      pct == curPct,
		})
	}
	return out
}

func (a *App) sandboxSuggestions(rawArg string) []suggestion {
	lowerArg := strings.ToLower(rawArg)
	trimmedArg := strings.TrimSpace(lowerArg)
	fields := strings.Fields(trimmedArg)
	if len(fields) == 0 {
		return filteredOptions("", "/sandbox", sandboxRootOptions)
	}
	if len(fields) == 1 && !strings.HasSuffix(lowerArg, " ") {
		input := fields[0]
		if canonicalOption(input, sandboxNetworkOptions) == "net" {
			// Exact "net"/"network" input still shows the policy choices; a
			// partial "n" continues to show the root command options.
			if input == "net" || input == "network" {
				return a.sandboxPolicySuggestions("")
			}
			return filteredOptions(input, "/sandbox", sandboxNetworkOptions)
		}
		return filteredOptions(input, "/sandbox", sandboxRootOptions)
	}

	// Match exact "net" or its "network" alias, then complete offline/online values.
	if canonicalOption(fields[0], sandboxNetworkOptions) != "net" {
		return nil
	}
	policyInput := strings.TrimSpace(strings.TrimPrefix(trimmedArg, fields[0]))
	return a.sandboxPolicySuggestions(policyInput)
}

func (a *App) sandboxPolicySuggestions(input string) []suggestion {
	options := append([]commandOption{}, sandboxOfflineOptions...)
	options = append(options, sandboxOnlineOptions...)
	return filteredOptions(input, "/sandbox net", options)
}

func (a *App) agentSuggestions(argPrefix string) []suggestion {
	if cfg := a.eng.Config(); cfg != nil {
		var out []suggestion
		for _, name := range cfg.AgentNames() {
			if argPrefix != "" && !strings.Contains(strings.ToLower(name), argPrefix) {
				continue
			}
			agent, _ := cfg.Agent(name)
			out = append(out, suggestion{
				label:       name,
				description: agent.Description,
				insertText:  "/agent " + name,
				active:      name == a.agentName,
			})
		}
		return out
	}
	return nil
}

func (a *App) modelSuggestions(argPrefix string) []suggestion {
	if cfg := a.eng.Config(); cfg != nil {
		var out []suggestion
		for _, name := range cfg.ModelNames() {
			if argPrefix != "" && !strings.Contains(strings.ToLower(name), argPrefix) {
				continue
			}
			prof, _ := cfg.Model(name)
			out = append(out, suggestion{
				label:       name,
				description: prof.Model + " (" + prof.Dialect + ")",
				insertText:  "/model " + name,
				active:      name == a.modelProfile,
			})
		}
		return out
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
