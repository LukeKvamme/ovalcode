package tui

import "charm.land/lipgloss/v2"

type theme struct {
	headerBar       lipgloss.Style
	brand           lipgloss.Style
	modeDirectBadge lipgloss.Style
	modeCloneBadge  lipgloss.Style
	metaMuted       lipgloss.Style
	statusRunning   lipgloss.Style
	statusStopped   lipgloss.Style
	modelPill       lipgloss.Style
	effortPill      lipgloss.Style

	helpBox        lipgloss.Style
	helpTitle      lipgloss.Style
	helpTabActive  lipgloss.Style
	helpTabIdle    lipgloss.Style
	helpKey        lipgloss.Style
	helpDesc       lipgloss.Style

	tileBox        lipgloss.Style
	tileBoxFocus   lipgloss.Style
	tileTitleThink lipgloss.Style
	tileTitleTools lipgloss.Style
	tileDivider    lipgloss.Style

	suggestBox    lipgloss.Style
	suggestItem   lipgloss.Style
	suggestSel    lipgloss.Style
	suggestActive lipgloss.Style

	userLabel      lipgloss.Style
	assistantLabel lipgloss.Style
	thinkingBlock  lipgloss.Style
	toolHeader     lipgloss.Style
	toolHeaderErr  lipgloss.Style
	toolOutput     lipgloss.Style
	infoBanner     lipgloss.Style
	warnBanner     lipgloss.Style
	errBanner      lipgloss.Style

	composerBox   lipgloss.Style
	composerFocus lipgloss.Style
	footerBar     lipgloss.Style
}

func defaultTheme() theme {
	return theme{
		headerBar: lipgloss.NewStyle().
			Background(lipgloss.Color("#1a1b26")).
			Foreground(lipgloss.Color("#c0caf5")).
			Padding(0, 1),
		brand: lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("#7aa2f7")),
		modeDirectBadge: lipgloss.NewStyle().
			Bold(true).
			Background(lipgloss.Color("#3b2e1e")).
			Foreground(lipgloss.Color("#e0af68")).
			Padding(0, 1),
		modeCloneBadge: lipgloss.NewStyle().
			Bold(true).
			Background(lipgloss.Color("#1f3a2e")).
			Foreground(lipgloss.Color("#9ece6a")).
			Padding(0, 1),
		metaMuted: lipgloss.NewStyle().
			Foreground(lipgloss.Color("#787c99")),
		statusRunning: lipgloss.NewStyle().
			Foreground(lipgloss.Color("#9ece6a")),
		statusStopped: lipgloss.NewStyle().
			Foreground(lipgloss.Color("#f7768e")),
		modelPill: lipgloss.NewStyle().
			Foreground(lipgloss.Color("#bb9af7")).
			Bold(true),
		effortPill: lipgloss.NewStyle().
			Background(lipgloss.Color("#24283b")).
			Foreground(lipgloss.Color("#7dcfff")).
			Padding(0, 1),

		helpBox: lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color("#7aa2f7")).
			Padding(0, 1),
		helpTitle: lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("#7aa2f7")),
		helpTabActive: lipgloss.NewStyle().
			Bold(true).
			Background(lipgloss.Color("#24283b")).
			Foreground(lipgloss.Color("#7dcfff")).
			Padding(0, 1),
		helpTabIdle: lipgloss.NewStyle().
			Foreground(lipgloss.Color("#787c99")).
			Padding(0, 1),
		helpKey: lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("#e0af68")),
		helpDesc: lipgloss.NewStyle().
			Foreground(lipgloss.Color("#a9b1d6")),

		tileBox: lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color("#414868")).
			Padding(0, 1),
		tileBoxFocus: lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color("#7aa2f7")).
			Padding(0, 1),
		tileTitleThink: lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("#bb9af7")),
		tileTitleTools: lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("#e0af68")),
		tileDivider: lipgloss.NewStyle().
			Foreground(lipgloss.Color("#414868")),

		suggestBox: lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color("#414868")).
			Padding(0, 1),
		suggestItem: lipgloss.NewStyle().
			Foreground(lipgloss.Color("#a9b1d6")),
		suggestSel: lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("#7dcfff")),
		suggestActive: lipgloss.NewStyle().
			Foreground(lipgloss.Color("#9ece6a")),

		userLabel: lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("#7dcfff")),
		assistantLabel: lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("#9ece6a")),
		thinkingBlock: lipgloss.NewStyle().
			Italic(true).
			Foreground(lipgloss.Color("#787c99")).
			BorderLeft(true).
			BorderStyle(lipgloss.NormalBorder()).
			BorderForeground(lipgloss.Color("#414868")).
			PaddingLeft(1),
		toolHeader: lipgloss.NewStyle().
			Foreground(lipgloss.Color("#e0af68")).
			Bold(true),
		toolHeaderErr: lipgloss.NewStyle().
			Foreground(lipgloss.Color("#f7768e")).
			Bold(true),
		toolOutput: lipgloss.NewStyle().
			Foreground(lipgloss.Color("#a9b1d6")).
			BorderLeft(true).
			BorderStyle(lipgloss.NormalBorder()).
			BorderForeground(lipgloss.Color("#414868")).
			PaddingLeft(1),
		infoBanner: lipgloss.NewStyle().
			Foreground(lipgloss.Color("#7dcfff")),
		warnBanner: lipgloss.NewStyle().
			Foreground(lipgloss.Color("#e0af68")).
			Bold(true),
		errBanner: lipgloss.NewStyle().
			Foreground(lipgloss.Color("#f7768e")).
			Bold(true),

		composerBox: lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color("#414868")).
			Padding(0, 1),
		composerFocus: lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color("#7aa2f7")).
			Padding(0, 1),
		footerBar: lipgloss.NewStyle().
			Foreground(lipgloss.Color("#787c99")).
			Padding(0, 1),
	}
}
