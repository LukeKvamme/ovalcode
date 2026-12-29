package tui

import "charm.land/lipgloss/v2"

// theme holds all pre-compiled Lip Gloss styles and ANSI tokens derived from a ThemeSpec.
// Zero hardcoded hex literals should live in view/renderer code; everything reads from theme.
type theme struct {
	name    string
	isLight bool
	border  lipgloss.Border

	// Chrome / Header / Footer / Composer
	headerBar       lipgloss.Style
	brand           lipgloss.Style
	metaMuted       lipgloss.Style
	statusRunning   lipgloss.Style
	statusStopped   lipgloss.Style
	modelPill       lipgloss.Style
	effortPill      lipgloss.Style
	composerBox     lipgloss.Style
	composerFocus   lipgloss.Style
	composerPrompt  lipgloss.Style
	composerBlurPmt lipgloss.Style
	spinnerStyle    lipgloss.Style
	approvalBox     lipgloss.Style
	footerBar       lipgloss.Style

	// Help / Drawers / Side Tiles / Suggestions
	helpBox        lipgloss.Style
	modelPickerBox lipgloss.Style
	settingsBox    lipgloss.Style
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
	suggestBox     lipgloss.Style
	suggestItem    lipgloss.Style
	suggestSel     lipgloss.Style
	suggestActive  lipgloss.Style

	// Chat / Thinking / Tools / Banners / Selection
	userLabel        lipgloss.Style
	hasUserPromptBG  bool
	userPromptPad    lipgloss.Style
	userPromptPfx    lipgloss.Style
	userPromptText   lipgloss.Style
	assistantLabel   lipgloss.Style
	chatThinkSummary lipgloss.Style
	chatToolSummary  lipgloss.Style
	chatRoundSep     lipgloss.Style
	thinkingBlock    lipgloss.Style
	thinkingProse  lipgloss.Style
	toolHeader     lipgloss.Style
	toolHeaderErr  lipgloss.Style
	toolOutput     lipgloss.Style
	infoBanner     lipgloss.Style
	warnBanner     lipgloss.Style
	errBanner      lipgloss.Style
	selOpenANSI    string // Pre-baked ANSI SGR sequence for mouse drag selection highlight

	// Git Unified Diff
	diffAdd  lipgloss.Style
	diffDel  lipgloss.Style
	diffHunk lipgloss.Style
	diffHdr  lipgloss.Style
	diffCtx  lipgloss.Style

	// Rich Markdown & Tables
	mdH1           lipgloss.Style
	mdH2           lipgloss.Style
	mdH3           lipgloss.Style
	mdH4           lipgloss.Style
	mdHR           lipgloss.Style
	mdQuoteBar     lipgloss.Style
	mdQuoteText    lipgloss.Style
	mdBullet       lipgloss.Style
	mdCheckDone    lipgloss.Style
	mdCheckTodo    lipgloss.Style
	mdInlineCode   lipgloss.Style
	mdLinkText     lipgloss.Style
	mdLinkURL      lipgloss.Style
	mdBold         lipgloss.Style
	mdItalic       lipgloss.Style
	mdBoldItalic   lipgloss.Style
	mdStrike       lipgloss.Style
	mdCodeHeader   lipgloss.Style
	mdCodeBorder   lipgloss.Style
	mdTableBorder  lipgloss.Style
	mdTableHeader  lipgloss.Style
	mdTableCell    lipgloss.Style
	mdTableAltCell lipgloss.Style
	mdCardBorder   lipgloss.Style
	mdCardKey      lipgloss.Style

	// Syntax Highlighting
	synKeyword     lipgloss.Style
	synString      lipgloss.Style
	synNumber      lipgloss.Style
	synType        lipgloss.Style
	synFunc        lipgloss.Style
	synComment     lipgloss.Style
	synOperator    lipgloss.Style
	synKey         lipgloss.Style
	synPunctuation lipgloss.Style

	// Mermaid System Architecture Diagrams
	mmBorder         lipgloss.Style
	mmBoxText        lipgloss.Style
	mmDecisionBorder lipgloss.Style
	mmDBBorder       lipgloss.Style
	mmSubgraphBorder lipgloss.Style
	mmSubgraphTitle  lipgloss.Style
	mmEdge           lipgloss.Style
	mmEdgeLabel      lipgloss.Style
	mmLifeline       lipgloss.Style
	mmNoteBorder     lipgloss.Style
	mmNoteText       lipgloss.Style
	mmCaption        lipgloss.Style
}

func defaultTheme() theme {
	t, _ := LoadTheme("", DefaultThemeName)
	return t
}
