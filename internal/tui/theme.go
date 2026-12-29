package tui

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"charm.land/lipgloss/v2"
)

// DefaultThemeName matches config.DefaultThemeName.
const DefaultThemeName = "tokyo-night"

// ThemeSpec is a pure-data CSS-like theme definition supporting variable tokens ($token),
// base theme inheritance (`extends`), border geometry, and per-selector overrides.
// Users may drop custom <name>.json files into global ~/.oval/themes/.
type ThemeSpec struct {
	Name        string               `json:"name"`
	Description string               `json:"description,omitempty"`
	Extends     string               `json:"extends,omitempty"`
	Border      string               `json:"border,omitempty"` // rounded | normal | thick | double | ascii
	Palette     map[string]string    `json:"palette,omitempty"`
	Overrides   map[string]StyleRule `json:"overrides,omitempty"`
}

// StyleRule mirrors a CSS declaration block for one semantic UI/Markdown/Syntax/Mermaid slot.
// Color strings may be hex ("#7aa2f7"), ANSI indices ("4", "12", "240"), "" (inherit default),
// or palette variable references ("$accent", "$fg_muted").
type StyleRule struct {
	FG        *string `json:"fg,omitempty"`
	BG        *string `json:"bg,omitempty"`
	BorderFG  *string `json:"border_fg,omitempty"`
	Bold      *bool   `json:"bold,omitempty"`
	Italic    *bool   `json:"italic,omitempty"`
	Underline *bool   `json:"underline,omitempty"`
	Faint     *bool   `json:"faint,omitempty"`
	Reverse   *bool   `json:"reverse,omitempty"`
}

// ThemeMeta summarizes one selectable theme for /settings.
type ThemeMeta struct {
	Name        string
	Description string
	Custom      bool
}

var builtinThemeOrder = []string{
	"tokyo-night",
	"tokyo-light",
	"catppuccin-mocha",
	"gruvbox-dark",
	"emacs-ansi",
	"monochrome",
	"high-contrast",
}

var builtinThemes = map[string]ThemeSpec{
	"tokyo-night": {
		Name:        "tokyo-night",
		Description: "Deep indigo dark theme (default)",
		Border:      "rounded",
		Palette: map[string]string{
			"bg_bar":       "#1a1b26",
			"bg_surface":   "#24283b",
			"bg_selection": "#364a82",
			"fg_primary":   "#c0caf5",
			"fg_secondary": "#a9b1d6",
			"fg_muted":     "#787c99",
			"fg_selection": "#e0e8ff",
			"border":       "#414868",
			"border_focus": "#7aa2f7",
			"accent":       "#7aa2f7",
			"accent_alt":   "#bb9af7",
			"cyan":         "#7dcfff",
			"green":        "#9ece6a",
			"green_bg":     "#1f3a2e",
			"yellow":       "#e0af68",
			"yellow_bg":    "#3b2e1e",
			"orange":       "#ff9e64",
			"red":          "#f7768e",
			"comment":      "#565f89",
		},
	},
	"tokyo-light": {
		Name:        "tokyo-light",
		Description: "Crisp high-contrast light mode",
		Border:      "rounded",
		Palette: map[string]string{
			"bg_bar":       "#d5d6db",
			"bg_surface":   "#e1e2e7",
			"bg_selection": "#b6bfe2",
			"fg_primary":   "#343b58",
			"fg_secondary": "#4c505e",
			"fg_muted":     "#6c7086",
			"fg_selection": "#1a1b26",
			"border":       "#9699a3",
			"border_focus": "#2e7de9",
			"accent":       "#2e7de9",
			"accent_alt":   "#7847bd",
			"cyan":         "#007197",
			"green":        "#485e30",
			"green_bg":     "#d5e3c8",
			"yellow":       "#8c6c3e",
			"yellow_bg":    "#efe2c6",
			"orange":       "#b15c00",
			"red":          "#c64343",
			"comment":      "#848cb5",
		},
	},
	"catppuccin-mocha": {
		Name:        "catppuccin-mocha",
		Description: "Warm dark pastel palette",
		Border:      "rounded",
		Palette: map[string]string{
			"bg_bar":       "#181825",
			"bg_surface":   "#313244",
			"bg_selection": "#45475a",
			"fg_primary":   "#cdd6f4",
			"fg_secondary": "#bac2de",
			"fg_muted":     "#7f849c",
			"fg_selection": "#cdd6f4",
			"border":       "#585b70",
			"border_focus": "#89b4fa",
			"accent":       "#89b4fa",
			"accent_alt":   "#cba6f7",
			"cyan":         "#89dceb",
			"green":        "#a6e3a1",
			"green_bg":     "#1f3328",
			"yellow":       "#f9e2af",
			"yellow_bg":    "#3b3222",
			"orange":       "#fab387",
			"red":          "#f38ba8",
			"comment":      "#6c7086",
		},
	},
	"gruvbox-dark": {
		Name:        "gruvbox-dark",
		Description: "Retro warm dark with crisp box borders",
		Border:      "normal",
		Palette: map[string]string{
			"bg_bar":       "#1d2021",
			"bg_surface":   "#3c3836",
			"bg_selection": "#504945",
			"fg_primary":   "#ebdbb2",
			"fg_secondary": "#d5c4a1",
			"fg_muted":     "#928374",
			"fg_selection": "#fbf1c7",
			"border":       "#665c54",
			"border_focus": "#83a598",
			"accent":       "#83a598",
			"accent_alt":   "#d3869b",
			"cyan":         "#8ec07c",
			"green":        "#b8bb26",
			"green_bg":     "#32361a",
			"yellow":       "#fabd2f",
			"yellow_bg":    "#423519",
			"orange":       "#fe8019",
			"red":          "#fb4934",
			"comment":      "#928374",
		},
	},
	"emacs-ansi": {
		Name:        "emacs-ansi",
		Description: "Classic ANSI-16 terminal/Emacs palette (adapts to terminal)",
		Border:      "normal",
		Palette: map[string]string{
			"bg_bar":       "0",
			"bg_surface":   "0",
			"bg_selection": "4",
			"fg_primary":   "15",
			"fg_secondary": "7",
			"fg_muted":     "8",
			"fg_selection": "15",
			"border":       "8",
			"border_focus": "12",
			"accent":       "12",
			"accent_alt":   "13",
			"cyan":         "14",
			"green":        "10",
			"green_bg":     "0",
			"yellow":       "11",
			"yellow_bg":    "0",
			"orange":       "3",
			"red":          "9",
			"comment":      "8",
		},
	},
	"monochrome": {
		Name:        "monochrome",
		Description: "Distraction-free high-contrast grayscale",
		Border:      "normal",
		Palette: map[string]string{
			"bg_bar":       "",
			"bg_surface":   "",
			"bg_selection": "",
			"fg_primary":   "",
			"fg_secondary": "",
			"fg_muted":     "8",
			"fg_selection": "",
			"border":       "8",
			"border_focus": "15",
			"accent":       "15",
			"accent_alt":   "15",
			"cyan":         "15",
			"green":        "15",
			"green_bg":     "",
			"yellow":       "15",
			"yellow_bg":    "",
			"orange":       "15",
			"red":          "15",
			"comment":      "8",
		},
	},
	"high-contrast": {
		Name:        "high-contrast",
		Description: "Maximum-contrast dark palette with thick focus borders",
		Border:      "thick",
		Palette: map[string]string{
			"bg_bar":       "#000000",
			"bg_surface":   "#161616",
			"bg_selection": "#ffffff",
			"fg_primary":   "#ffffff",
			"fg_secondary": "#e6e6e6",
			"fg_muted":     "#b8b8b8",
			"fg_selection": "#000000",
			"border":       "#9e9e9e",
			"border_focus": "#00e5ff",
			"accent":       "#00e5ff",
			"accent_alt":   "#ff80ff",
			"cyan":         "#5ce1ff",
			"green":        "#4dff88",
			"green_bg":     "#003314",
			"yellow":       "#ffe047",
			"yellow_bg":    "#332b00",
			"orange":       "#ffaa33",
			"red":          "#ff5c77",
			"comment":      "#b8b8b8",
		},
	},
}

// ThemesDir returns <globalDir>/themes (e.g. ~/.oval/themes).
func ThemesDir(globalDir string) string {
	return filepath.Join(globalDir, "themes")
}

// AvailableThemes returns built-in themes in curated order followed by any custom
// JSON themes placed in global ~/.oval/themes/.
func AvailableThemes(globalDir string) []ThemeMeta {
	out := make([]ThemeMeta, 0, len(builtinThemeOrder))
	seen := make(map[string]int, len(builtinThemeOrder))
	for _, name := range builtinThemeOrder {
		sp := builtinThemes[name]
		seen[name] = len(out)
		out = append(out, ThemeMeta{
			Name:        sp.Name,
			Description: sp.Description,
			Custom:      false,
		})
	}

	if strings.TrimSpace(globalDir) == "" {
		return out
	}
	entries, err := os.ReadDir(ThemesDir(globalDir))
	if err != nil {
		return out
	}
	var custom []ThemeMeta
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(strings.ToLower(ent.Name()), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(ThemesDir(globalDir), ent.Name()))
		if err != nil {
			continue
		}
		var sp ThemeSpec
		if err := json.Unmarshal(raw, &sp); err != nil {
			continue
		}
		name := strings.TrimSpace(sp.Name)
		if name == "" {
			name = strings.TrimSuffix(ent.Name(), filepath.Ext(ent.Name()))
		}
		desc := strings.TrimSpace(sp.Description)
		if desc == "" {
			desc = "Custom theme (~/.oval/themes/" + ent.Name() + ")"
		}
		if idx, exists := seen[name]; exists {
			out[idx].Description = desc + " (overridden)"
			out[idx].Custom = true
			continue
		}
		custom = append(custom, ThemeMeta{Name: name, Description: desc, Custom: true})
	}
	slices.SortFunc(custom, func(a, b ThemeMeta) int {
		return strings.Compare(a.Name, b.Name)
	})
	return append(out, custom...)
}

// LoadTheme resolves name from ~/.oval/themes/<name>.json (if present) or built-in presets,
// applying any `extends` chain and compiling all semantic styles. Falls back safely to
// tokyo-night if the requested theme does not exist or has invalid JSON.
func LoadTheme(globalDir, name string) (theme, ThemeSpec) {
	spec := resolveThemeSpec(globalDir, name, 0)
	return compileTheme(spec), spec
}

func resolveThemeSpec(globalDir, name string, depth int) ThemeSpec {
	if depth > 6 {
		return cloneThemeSpec(builtinThemes[DefaultThemeName])
	}
	key := strings.ToLower(strings.TrimSpace(name))
	if key == "" {
		key = DefaultThemeName
	}

	// Prefer trusted global custom theme file ~/.oval/themes/<name>.json when present.
	if sp, ok := loadCustomThemeFile(globalDir, key); ok {
		baseName := sp.Extends
		if baseName == "" {
			if _, isBuiltin := builtinThemes[key]; isBuiltin {
				baseName = "" // full override or inherits default below
			} else {
				baseName = DefaultThemeName
			}
		}
		base := cloneThemeSpec(builtinThemes[DefaultThemeName])
		if baseName != "" && strings.ToLower(strings.TrimSpace(baseName)) != key {
			base = resolveThemeSpec(globalDir, baseName, depth+1)
		}
		merged := mergeThemeSpecs(base, sp)
		if merged.Name == "" {
			merged.Name = key
		}
		return merged
	}

	if bi, ok := builtinThemes[key]; ok {
		return cloneThemeSpec(bi)
	}
	return cloneThemeSpec(builtinThemes[DefaultThemeName])
}

func loadCustomThemeFile(globalDir, key string) (ThemeSpec, bool) {
	if strings.TrimSpace(globalDir) == "" || strings.ContainsAny(key, `/\`) || strings.Contains(key, "..") {
		return ThemeSpec{}, false
	}
	dir := ThemesDir(globalDir)
	p := filepath.Join(dir, key+".json")
	raw, err := os.ReadFile(p)
	if err != nil {
		return ThemeSpec{}, false
	}
	var sp ThemeSpec
	if err := json.Unmarshal(raw, &sp); err != nil {
		return ThemeSpec{}, false
	}
	if sp.Name == "" {
		sp.Name = key
	}
	return sp, true
}

func cloneThemeSpec(in ThemeSpec) ThemeSpec {
	out := in
	out.Palette = make(map[string]string, len(in.Palette))
	for k, v := range in.Palette {
		out.Palette[k] = v
	}
	out.Overrides = make(map[string]StyleRule, len(in.Overrides))
	for k, v := range in.Overrides {
		out.Overrides[k] = v
	}
	return out
}

func mergeThemeSpecs(base, overlay ThemeSpec) ThemeSpec {
	out := cloneThemeSpec(base)
	if overlay.Name != "" {
		out.Name = overlay.Name
	}
	if overlay.Description != "" {
		out.Description = overlay.Description
	}
	if overlay.Border != "" {
		out.Border = overlay.Border
	}
	for k, v := range overlay.Palette {
		out.Palette[k] = v
	}
	for k, v := range overlay.Overrides {
		out.Overrides[k] = v
	}
	return out
}

func resolveBorder(name string) lipgloss.Border {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "normal", "box":
		return lipgloss.NormalBorder()
	case "thick":
		return lipgloss.ThickBorder()
	case "double":
		return lipgloss.DoubleBorder()
	case "ascii":
		return lipgloss.ASCIIBorder()
	default:
		return lipgloss.RoundedBorder()
	}
}

func compileTheme(spec ThemeSpec) theme {
	pal := spec.Palette
	if len(pal) == 0 {
		pal = builtinThemes[DefaultThemeName].Palette
	}

	tok := func(key string) string {
		if v, ok := pal[key]; ok {
			return strings.TrimSpace(v)
		}
		return ""
	}
	resolveColorVal := func(raw string) string {
		raw = strings.TrimSpace(raw)
		if strings.HasPrefix(raw, "$") {
			return tok(strings.TrimPrefix(raw, "$"))
		}
		return raw
	}
	applyColorFG := func(st lipgloss.Style, c string) lipgloss.Style {
		if c != "" {
			return st.Foreground(lipgloss.Color(c))
		}
		return st
	}
	applyColorBG := func(st lipgloss.Style, c string) lipgloss.Style {
		if c != "" {
			return st.Background(lipgloss.Color(c))
		}
		return st
	}
	applyColorBorderFG := func(st lipgloss.Style, c string) lipgloss.Style {
		if c != "" {
			return st.BorderForeground(lipgloss.Color(c))
		}
		return st
	}

	// ov applies any CSS-like selector override from spec.Overrides on top of a compiled style.
	ov := func(selector string, base lipgloss.Style) lipgloss.Style {
		rule, ok := spec.Overrides[selector]
		if !ok {
			return base
		}
		st := base
		if rule.FG != nil {
			c := resolveColorVal(*rule.FG)
			if c == "" {
				st = st.UnsetForeground()
			} else {
				st = st.Foreground(lipgloss.Color(c))
			}
		}
		if rule.BG != nil {
			c := resolveColorVal(*rule.BG)
			if c == "" {
				st = st.UnsetBackground()
			} else {
				st = st.Background(lipgloss.Color(c))
			}
		}
		if rule.BorderFG != nil {
			c := resolveColorVal(*rule.BorderFG)
			if c != "" {
				st = st.BorderForeground(lipgloss.Color(c))
			}
		}
		if rule.Bold != nil {
			st = st.Bold(*rule.Bold)
		}
		if rule.Italic != nil {
			st = st.Italic(*rule.Italic)
		}
		if rule.Underline != nil {
			st = st.Underline(*rule.Underline)
		}
		if rule.Faint != nil {
			st = st.Faint(*rule.Faint)
		}
		if rule.Reverse != nil {
			st = st.Reverse(*rule.Reverse)
		}
		return st
	}

	border := resolveBorder(spec.Border)
	fg := func(token string) lipgloss.Style {
		return applyColorFG(lipgloss.NewStyle(), tok(token))
	}
	box := func(borderTok string) lipgloss.Style {
		return applyColorBorderFG(lipgloss.NewStyle().Border(border), tok(borderTok))
	}

	// Pre-bake ANSI SGR sequence for mouse drag selection highlight (honors overrides["selection"] too).
	selBG := tok("bg_selection")
	selFG := tok("fg_selection")
	if sr, ok := spec.Overrides["selection"]; ok {
		if sr.BG != nil {
			selBG = resolveColorVal(*sr.BG)
		}
		if sr.FG != nil {
			selFG = resolveColorVal(*sr.FG)
		}
	}

	t := theme{
		name:    spec.Name,
		isLight: isLightColor(tok("bg_bar"), tok("bg_surface")),
		border:  border,

		// Chrome
		headerBar:       ov("header", applyColorFG(applyColorBG(lipgloss.NewStyle(), tok("bg_bar")), tok("fg_primary")).Padding(0, 1)),
		brand:           ov("brand", fg("accent").Bold(true)),
		metaMuted:       ov("muted", fg("fg_muted")),
		statusRunning:   ov("status.running", fg("green")),
		statusStopped:   ov("status.stopped", fg("red")),
		modelPill:       ov("pill.model", fg("accent_alt").Bold(true)),
		effortPill:      ov("pill.effort", applyColorFG(applyColorBG(lipgloss.NewStyle(), tok("bg_surface")), tok("cyan")).Padding(0, 1)),
		composerBox:     ov("composer", box("border").Padding(0, 1)),
		composerFocus:   ov("composer.focus", box("border_focus").Padding(0, 1)),
		composerPrompt:  ov("composer.prompt", fg("accent").Bold(true)),
		composerBlurPmt: ov("composer.prompt.blur", fg("fg_muted")),
		spinnerStyle:    ov("spinner", fg("accent")),
		approvalBox:     ov("approval", box("yellow").Padding(0, 1)),
		footerBar:       ov("footer", fg("fg_muted").Padding(0, 1)),

		// Help / Tiles / Suggestions
		helpBox:        ov("help.box", box("border_focus").Padding(0, 1)),
		modelPickerBox: ov("models.box", box("border_focus").Padding(0, 1)),
		settingsBox:    ov("settings.box", box("border_focus").Padding(0, 1)),
		helpTitle:      ov("help.title", fg("accent").Bold(true)),
		helpTabActive:  ov("help.tab.active", applyColorFG(applyColorBG(lipgloss.NewStyle(), tok("bg_surface")), tok("cyan")).Bold(true).Padding(0, 1)),
		helpTabIdle:    ov("help.tab.idle", fg("fg_muted").Padding(0, 1)),
		helpKey:        ov("help.key", fg("yellow").Bold(true)),
		helpDesc:       ov("help.desc", fg("fg_secondary")),
		tileBox:        ov("tile.box", box("border").Padding(0, 1)),
		tileBoxFocus:   ov("tile.box.focus", box("border_focus").Padding(0, 1)),
		tileTitleThink: ov("tile.title.thinking", fg("accent_alt").Bold(true)),
		tileTitleTools: ov("tile.title.tools", fg("yellow").Bold(true)),
		tileDivider:    ov("tile.divider", fg("border")),
		suggestBox:     ov("suggest.box", box("border").Padding(0, 1)),
		suggestItem:    ov("suggest.item", fg("fg_secondary")),
		suggestSel:     ov("suggest.selected", fg("cyan").Bold(true)),
		suggestActive:  ov("suggest.active", fg("green").Bold(true)),

		// Chat / Thinking / Tools / Banners
		userLabel:      ov("chat.user", fg("cyan").Bold(true)),
		assistantLabel: ov("chat.assistant", fg("green").Bold(true)),
		chatThinkSummary: ov("chat.thinking.summary", fg("accent_alt")),
		chatToolSummary:  ov("chat.tool.summary", fg("orange")),
		chatRoundSep:     ov("chat.round.sep", fg("border")),
		thinkingBlock:  ov("chat.thinking", applyColorBorderFG(fg("fg_muted").Italic(true).Border(lipgloss.NormalBorder(), false, false, false, true).PaddingLeft(1), tok("border"))),
		thinkingProse:  ov("tile.thinking.prose", fg("fg_secondary").Italic(true)),
		toolHeader:     ov("tool.header", fg("yellow").Bold(true)),
		toolHeaderErr:  ov("tool.header.error", fg("red").Bold(true)),
		toolOutput:     ov("tool.output", applyColorBorderFG(fg("fg_secondary").Border(lipgloss.NormalBorder(), false, false, false, true).PaddingLeft(1), tok("border"))),
		infoBanner:     ov("banner.info", fg("cyan")),
		warnBanner:     ov("banner.warn", fg("yellow")),
		errBanner:      ov("banner.error", fg("red").Bold(true)),
		selOpenANSI:    buildSelectionANSI(selBG, selFG),

		// Git Unified Diff
		diffAdd:  ov("git.diff.add", fg("green")),
		diffDel:  ov("git.diff.del", fg("red")),
		diffHunk: ov("git.diff.hunk", fg("cyan").Bold(true)),
		diffHdr:  ov("git.diff.header", fg("accent_alt").Bold(true)),
		diffCtx:  ov("git.diff.context", fg("fg_secondary")),

		// Markdown & Tables
		mdH1:           ov("markdown.h1", fg("accent").Bold(true)),
		mdH2:           ov("markdown.h2", fg("accent_alt").Bold(true)),
		mdH3:           ov("markdown.h3", fg("cyan").Bold(true)),
		mdH4:           ov("markdown.h4", fg("yellow").Bold(true)),
		mdHR:           ov("markdown.hr", fg("border")),
		mdQuoteBar:     ov("markdown.blockquote.bar", fg("accent").Bold(true)),
		mdQuoteText:    ov("markdown.blockquote.text", fg("fg_secondary").Italic(true)),
		mdBullet:       ov("markdown.bullet", fg("cyan").Bold(true)),
		mdCheckDone:    ov("markdown.check.done", fg("green").Bold(true)),
		mdCheckTodo:    ov("markdown.check.todo", fg("fg_muted")),
		mdInlineCode:   ov("markdown.code.inline", applyColorFG(applyColorBG(lipgloss.NewStyle(), tok("bg_surface")), tok("cyan"))),
		mdLinkText:     ov("markdown.link.text", fg("accent").Underline(true)),
		mdLinkURL:      ov("markdown.link.url", fg("fg_muted")),
		mdBold:         ov("markdown.bold", fg("fg_primary").Bold(true)),
		mdItalic:       ov("markdown.italic", fg("fg_secondary").Italic(true)),
		mdBoldItalic:   ov("markdown.bold_italic", fg("fg_primary").Bold(true).Italic(true)),
		mdStrike:       ov("markdown.strike", fg("fg_muted").Strikethrough(true)),
		mdCodeHeader:   ov("markdown.code.header", fg("fg_muted").Bold(true)),
		mdCodeBorder:   ov("markdown.code.border", fg("border")),
		mdTableBorder:  ov("table.border", fg("border")),
		mdTableHeader:  ov("table.header", fg("accent").Bold(true)),
		mdTableCell:    ov("table.cell", fg("fg_primary")),
		mdTableAltCell: ov("table.cell.alt", fg("fg_secondary")),
		mdCardBorder:   ov("table.card.border", fg("border")),
		mdCardKey:      ov("table.card.key", fg("yellow").Bold(true)),

		// Syntax Highlighting
		synKeyword:     ov("syntax.keyword", fg("accent_alt").Bold(true)),
		synString:      ov("syntax.string", fg("green")),
		synNumber:      ov("syntax.number", fg("orange")),
		synType:        ov("syntax.type", fg("cyan")),
		synFunc:        ov("syntax.func", fg("accent")),
		synComment:     ov("syntax.comment", fg("comment").Italic(true)),
		synOperator:    ov("syntax.operator", fg("cyan")),
		synKey:         ov("syntax.key", fg("yellow")),
		synPunctuation: ov("syntax.punctuation", fg("fg_muted")),

		// Mermaid System Architecture Diagrams
		mmBorder:         ov("mermaid.border", fg("accent")),
		mmBoxText:        ov("mermaid.box.text", fg("fg_primary").Bold(true)),
		mmDecisionBorder: ov("mermaid.decision", fg("yellow")),
		mmDBBorder:       ov("mermaid.database", fg("green")),
		mmSubgraphBorder: ov("mermaid.subgraph.border", fg("accent_alt")),
		mmSubgraphTitle:  ov("mermaid.subgraph.title", fg("accent_alt").Bold(true)),
		mmEdge:           ov("mermaid.edge", fg("cyan")),
		mmEdgeLabel:      ov("mermaid.edge.label", fg("yellow")),
		mmLifeline:       ov("mermaid.lifeline", fg("border")),
		mmNoteBorder:     ov("mermaid.note.border", fg("yellow")),
		mmNoteText:       ov("mermaid.note.text", fg("fg_secondary").Italic(true)),
		mmCaption:        ov("mermaid.caption", fg("fg_muted").Italic(true)),
	}

	// Build cohesive user prompt band styles with zero ANSI-reset holes across the background.
	bgSurf := tok("bg_surface")
	if strings.HasPrefix(bgSurf, "#") {
		t.hasUserPromptBG = true
		t.userPromptPad = applyColorBG(lipgloss.NewStyle(), bgSurf)
		t.userPromptPfx = ov("chat.user.prefix", applyColorBG(fg("cyan").Bold(true), bgSurf))
		t.userPromptText = ov("chat.user.text", applyColorBG(fg("fg_primary"), bgSurf))
	} else {
		t.hasUserPromptBG = false
		t.userPromptPad = fg("cyan").Bold(true)
		t.userPromptPfx = ov("chat.user.prefix", fg("cyan").Bold(true))
		t.userPromptText = ov("chat.user.text", fg("fg_primary"))
	}
	return t
}

// buildSelectionANSI produces a clean ANSI SGR sequence for live mouse drag selection
// from hex ("#364a82"), ANSI-256/ANSI-16 ("4"), or reverse video ("\x1b[7m") for monochrome.
func buildSelectionANSI(bg, fg string) string {
	var parts []string
	if bgCode := colorTokenToSGR(bg, true); bgCode != "" {
		parts = append(parts, bgCode)
	}
	if fgCode := colorTokenToSGR(fg, false); fgCode != "" {
		parts = append(parts, fgCode)
	}
	if len(parts) == 0 {
		return "\x1b[7m" // reverse video fallback (monochrome / terminal-default themes)
	}
	return "\x1b[" + strings.Join(parts, ";") + "m"
}

func colorTokenToSGR(c string, isBG bool) string {
	c = strings.TrimSpace(c)
	if c == "" {
		return ""
	}
	if strings.HasPrefix(c, "#") && len(c) == 7 {
		r, err1 := strconv.ParseUint(c[1:3], 16, 8)
		g, err2 := strconv.ParseUint(c[3:5], 16, 8)
		b, err3 := strconv.ParseUint(c[5:7], 16, 8)
		if err1 == nil && err2 == nil && err3 == nil {
			if isBG {
				return fmt.Sprintf("48;2;%d;%d;%d", r, g, b)
			}
			return fmt.Sprintf("38;2;%d;%d;%d", r, g, b)
		}
	}
	if idx, err := strconv.Atoi(c); err == nil && idx >= 0 && idx <= 255 {
		if isBG {
			return fmt.Sprintf("48;5;%d", idx)
		}
		return fmt.Sprintf("38;5;%d", idx)
	}
	return ""
}

// isLightColor reports whether the theme's background color token has light luminance.
// Falls back to false (dark) for empty/terminal-default or ANSI-index tokens.
func isLightColor(candidates ...string) bool {
	for _, c := range candidates {
		c = strings.TrimSpace(c)
		if !strings.HasPrefix(c, "#") || len(c) != 7 {
			continue
		}
		r, err1 := strconv.ParseUint(c[1:3], 16, 8)
		g, err2 := strconv.ParseUint(c[3:5], 16, 8)
		b, err3 := strconv.ParseUint(c[5:7], 16, 8)
		if err1 != nil || err2 != nil || err3 != nil {
			continue
		}
		// ITU-R BT.709 perceived luminance on 0..255 scale.
		lum := 0.2126*float64(r) + 0.7152*float64(g) + 0.0722*float64(b)
		return lum > 128
	}
	return false
}
