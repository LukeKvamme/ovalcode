package tui

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/LukeKvamme/ovalcode/internal/core"
)

// defaultRenderCooldown caps background render frequency during high-speed token bursts
// (~200 tok/s -> ~45-60 fps) so consecutive SSE deltas naturally batch into smooth frames.
const defaultRenderCooldown = 18 * time.Millisecond

// paneMask identifies which rendered viewports need a render pass.
type paneMask uint8

const (
	paneChat paneMask = 1 << iota
	paneThinking
	paneTools
	paneAll = paneChat | paneThinking | paneTools
)

// renderDoneMsg carries a completed off-thread render frame back to Bubble Tea Update().
type renderDoneMsg struct {
	version  uint64
	resetGen uint64
	themeGen int

	hasChat bool
	chatW   int
	chatOut string

	hasThinking bool
	thinkW      int
	thinkOut    string

	hasTools bool
	toolsW   int
	toolsOut string

	chatHits  []hitRegion
	toolsHits []hitRegion

	// Synced lightweight metadata for tile headers so View() never touches raw text buffers.
	toolCount      int
	toolRunning    bool
	toolElapsed    time.Duration
	streamingThink bool
	turnHasOutput  bool
}

// streamEntry is the lossless raw-text representation stored inside streamPipeline.
// Active streaming entries append to buf (O(1) amortized strings.Builder) instead of
// reallocating strings on every token.
type streamEntry struct {
	id        uint64
	rev       uint64
	kind      entryKind
	buf       strings.Builder
	callID    string
	toolName  string
	target    string
	args      string
	running   bool
	isError   bool
	exitCode  int
	startedAt time.Time
	duration  time.Duration
	truncated bool
}

func (e *streamEntry) appendText(s string) {
	if s == "" {
		return
	}
	e.buf.WriteString(s)
	e.rev++
}

// entrySnap is an immutable value snapshot of one streamEntry passed to the renderer.
type entrySnap struct {
	id        uint64
	rev       uint64
	kind      entryKind
	text      string
	callID    string
	toolName  string
	target    string
	args      string
	running   bool
	isError   bool
	exitCode  int
	startedAt time.Time
	duration  time.Duration
	truncated bool
}

// renderConfig captures layout & styling parameters used by the background renderer.
type renderConfig struct {
	ready              bool
	chatW              int // a.viewport.Width()
	thinkW             int // a.thinkingVP.Width()
	toolsW             int // a.toolsVP.Width()
	railOpen           bool
	showThinkingTile   bool
	showToolsTile      bool
	expandTools        bool
	expandOverrides    map[uint64]bool
	collapsedCode      map[string]bool
	compactDensity     bool
	turnActive         bool
	thinkingLevel      string
	theme              theme
	themeGen           int
	hideInlineThinking bool
	hideInlineTools    bool
}

type renderSnapshot struct {
	version uint64
	// resetGen increments on every entry-list reset so paneRenderer can drop stale cache.
	resetGen      uint64
	dirty         paneMask
	turnHasOutput bool
	now           time.Time
	cfg           renderConfig
	entries       []entrySnap
}

// entryCacheKey uniquely identifies a cached rendered block for one entry in one pane.
type entryCacheKey struct {
	id          uint64
	pane        paneMask
	width       int
	themeGen    int
	expandTools bool
	streaming   bool
	codeSig     string
}

// cachedBlock stores one finalized rendered block.
//
// Invalidation relies on `rev` alone: every raw-text/metadata mutation inside
// streamPipeline bumps the owning entry's revision under p.mu, and a render pass
// validates hits by comparing (cacheKey, rev). Hashing the entry text on every frame
// would walk the whole session's bytes per frame and restore O(N^2) work.
type cachedBlock struct {
	rev        uint64
	rendered   string
	codeBlocks []codeBlockMeta
}

// paneRenderer performs Markdown parsing, syntax highlighting, word wrapping, and
// per-entry caching completely off the Bubble Tea thread. Owned exclusively by the
// single-flight render goroutine in async mode (or App in synchronous unit-test mode).
type paneRenderer struct {
	cache    map[entryCacheKey]cachedBlock
	lastW    int
	lastThW  int
	lastTlW  int
	lastTGen int
	// lastResetGen tracks the pipeline entry-list generation. Any entry-list reset
	// (/new, /clear, session switch, workspace switch) hands out fresh entry IDs, so every
	// cached block belonging to the previous list is unreachable and must be dropped to keep
	// long-lived processes from retaining rendered blocks across many sessions.
	lastResetGen uint64
	// Metrics exposed for unit tests verifying O(1) cache reuse on finalized entries.
	cacheHits   uint64
	cacheMisses uint64
}

func newPaneRenderer() *paneRenderer {
	return &paneRenderer{
		cache: make(map[entryCacheKey]cachedBlock, 64),
	}
}

func (r *paneRenderer) invalidateAll() {
	clear(r.cache)
}

func (r *paneRenderer) invalidatePane(p paneMask) {
	for k := range r.cache {
		if k.pane == p {
			delete(r.cache, k)
		}
	}
}

// render computes the requested dirty panes for snap, reusing cached finalized entries
// so streaming turns are O(active_entry) instead of O(N²).
func (r *paneRenderer) render(snap renderSnapshot) renderDoneMsg {
	cfg := snap.cfg
	// Entry-list reset (new session/workspace, /new, /clear) mints fresh entry IDs, so every
	// cached block from the previous list is unreachable garbage. Drop the whole cache.
	if snap.resetGen != r.lastResetGen {
		r.invalidateAll()
		r.lastResetGen = snap.resetGen
		r.lastW, r.lastThW, r.lastTlW, r.lastTGen = 0, 0, 0, 0
	}
	if cfg.themeGen != r.lastTGen {
		r.invalidateAll()
		r.lastTGen = cfg.themeGen
	}
	if cfg.chatW != r.lastW {
		r.invalidatePane(paneChat)
		r.lastW = cfg.chatW
	}
	if cfg.thinkW != r.lastThW {
		r.invalidatePane(paneThinking)
		r.lastThW = cfg.thinkW
	}
	if cfg.toolsW != r.lastTlW {
		r.invalidatePane(paneTools)
		r.lastTlW = cfg.toolsW
	}

	snapNow := snap.now
	if snapNow.IsZero() {
		snapNow = time.Now()
	}
	toolCount := 0
	toolRunning := false
	var toolElapsed time.Duration
	for i := range snap.entries {
		if snap.entries[i].kind == entryTool {
			toolCount++
			if snap.entries[i].running {
				toolRunning = true
				if !snap.entries[i].startedAt.IsZero() {
					if d := snapNow.Sub(snap.entries[i].startedAt); d > toolElapsed {
						toolElapsed = d
					}
				}
			}
		}
	}

	msg := renderDoneMsg{
		version:        snap.version,
		resetGen:       snap.resetGen,
		themeGen:       cfg.themeGen,
		toolCount:      toolCount,
		toolRunning:    toolRunning,
		toolElapsed:    toolElapsed,
		streamingThink: cfg.turnActive && len(snap.entries) > 0 && snap.entries[len(snap.entries)-1].kind == entryThinking,
		turnHasOutput:  snap.turnHasOutput,
	}
	if !cfg.ready {
		return msg
	}

	if snap.dirty&paneChat != 0 {
		msg.hasChat = true
		msg.chatW = cfg.chatW
		msg.chatOut, msg.chatHits = r.renderChatPaneWithHits(snap.entries, cfg, snapNow)
	}
	if snap.dirty&paneThinking != 0 && cfg.showThinkingTile {
		msg.hasThinking = true
		msg.thinkW = cfg.thinkW
		msg.thinkOut = r.renderThinkingPane(snap.entries, cfg)
	}
	if snap.dirty&paneTools != 0 && cfg.showToolsTile {
		msg.hasTools = true
		msg.toolsW = cfg.toolsW
		msg.toolsOut, msg.toolsHits = r.renderToolsPaneWithHits(snap.entries, cfg, snapNow)
	}
	return msg
}

// fitPaneLines enforces the viewport's one-screen-row-per-document-line contract.
// Renderers pre-wrap their content; this final guard prevents labels or future entry types
// from silently overflowing now that viewport.SoftWrap is disabled.
func fitPaneLines(rendered string, width int) string {
	if width <= 0 {
		return rendered
	}
	lines := strings.Split(rendered, "\n")
	var out strings.Builder
	out.Grow(len(rendered))
	for i, line := range lines {
		if i > 0 {
			out.WriteByte('\n')
		}
		if lipgloss.Width(line) <= width {
			out.WriteString(line)
			continue
		}
		for j, wrapped := range wrapStyledLine(line, width) {
			if j > 0 {
				out.WriteByte('\n')
			}
			out.WriteString(wrapped)
		}
	}
	return out.String()
}

func (r *paneRenderer) renderChatPane(entries []entrySnap, cfg renderConfig) string {
	return r.renderChatPaneAt(entries, cfg, time.Now())
}

func (r *paneRenderer) renderChatPaneAt(entries []entrySnap, cfg renderConfig, snapNow time.Time) string {
	out, _ := r.renderChatPaneWithHits(entries, cfg, snapNow)
	return out
}

func (r *paneRenderer) renderChatPaneWithHits(entries []entrySnap, cfg renderConfig, snapNow time.Time) (string, []hitRegion) {
	w := max(20, cfg.chatW-1)

	type chatTurn struct {
		user     *entrySnap
		thinking []*entrySnap
		tools    []*entrySnap
		items    []*entrySnap // assistant, info, warning, error, compaction in order
		// Track which entry index in `entries` is the last entry so streaming detection stays exact.
		lastIdx  int
		itemIdxs []int
	}

	var turns []chatTurn
	cur := chatTurn{}
	hasCur := false
	flush := func() {
		if hasCur {
			turns = append(turns, cur)
			cur = chatTurn{}
			hasCur = false
		}
	}

	for i := range entries {
		ent := &entries[i]
		switch ent.kind {
		case entryUser:
			flush()
			hasCur = true
			cur.user = ent
			cur.lastIdx = i
		case entryCompaction:
			flush()
			hasCur = true
			cur.items = append(cur.items, ent)
			cur.itemIdxs = append(cur.itemIdxs, i)
			cur.lastIdx = i
		case entryThinking:
			if cfg.hideInlineThinking {
				continue
			}
			hasCur = true
			cur.thinking = append(cur.thinking, ent)
			cur.lastIdx = i
		case entryTool:
			if cfg.hideInlineTools {
				continue
			}
			hasCur = true
			cur.tools = append(cur.tools, ent)
			cur.lastIdx = i
		default:
			hasCur = true
			cur.items = append(cur.items, ent)
			cur.itemIdxs = append(cur.itemIdxs, i)
			cur.lastIdx = i
		}
	}
	flush()

	var blocks []string
	var hits []hitRegion
	sep := "\n\n"
	sepLines := 1
	if cfg.compactDensity {
		sep = "\n"
		sepLines = 0
	}
	curLine := 0
	lastIdx := len(entries) - 1
	for _, turn := range turns {
		var turnParts []string
		var turnHits []hitRegion
		turnLine := 0
		appendTurnPart := func(part string, partHits []hitRegion) {
			if len(turnParts) > 0 {
				turnLine += sepLines
			}
			for _, hr := range partHits {
				hr.pane = "chat"
				hr.line += turnLine
				turnHits = append(turnHits, hr)
			}
			turnParts = append(turnParts, part)
			turnLine += strings.Count(part, "\n") + 1
		}

		if turn.user != nil {
			appendTurnPart(renderUserPrompt(turn.user.text, w, cfg.theme), nil)
		}

		// Grouped activity block directly underneath the user prompt (Antigravity style):
		// compact 1-line thinking + 1-line latest tool when collapsed; per-entry expanded
		// thinking + latest-first tool list when expanded globally (Ctrl+O) or individually.
		if activity, actHits := renderTurnActivityWithHits(turn.thinking, turn.tools, w, cfg, turn.lastIdx == lastIdx, snapNow); activity != "" {
			appendTurnPart(activity, actHits)
		}

		assistantHeaderShown := false
		for j, ent := range turn.items {
			origIdx := turn.itemIdxs[j]
			isStreaming := cfg.turnActive && origIdx == lastIdx && ent.kind == entryAssistant
			rendered, codeBlocks := r.renderChatEntryCachedWithMeta(ent, w, cfg, isStreaming)
			headerLines := 0
			if ent.kind == entryAssistant {
				if !assistantHeaderShown {
					rendered = cfg.theme.assistantLabel.Render("ovalcode") + "\n" + rendered
					assistantHeaderShown = true
				} else {
					sep := cfg.theme.chatRoundSep.Render(strings.Repeat("─", min(w, 16)))
					rendered = sep + "\n" + rendered
				}
				headerLines = 1
			}
			var partHits []hitRegion
			for _, cb := range codeBlocks {
				for _, act := range cb.actions {
					partHits = append(partHits, hitRegion{
						pane:     "chat",
						line:     cb.line + headerLines,
						x0:       act.x0,
						x1:       act.x1,
						kind:     act.kind,
						entryID:  ent.id,
						blockKey: cb.key,
						lang:     cb.lang,
						code:     cb.code,
					})
				}
			}
			appendTurnPart(rendered, partHits)
		}

		if len(turnParts) > 0 {
			if len(blocks) > 0 {
				curLine += sepLines
			}
			for _, hr := range turnHits {
				hr.line += curLine
				hits = append(hits, hr)
			}
			joined := strings.Join(turnParts, sep)
			blocks = append(blocks, joined)
			curLine += strings.Count(joined, "\n") + 1
		}
	}
	return fitPaneLines(strings.Join(blocks, sep), cfg.chatW), hits
}

func renderUserPrompt(text string, w int, th theme) string {
	innerW := max(10, w-4) // pad/bar (2) + "› " (2) or right pad (1)
	var rows []string
	rawLines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	for _, raw := range rawLines {
		wrapped := lipgloss.NewStyle().Width(innerW).Render(raw)
		for _, wl := range strings.Split(wrapped, "\n") {
			padRight := max(0, innerW-lipgloss.Width(wl))
			prefix := "  "
			if len(rows) == 0 {
				prefix = "› "
			}
			line := th.userPromptPfx.Render(prefix) + th.userPromptText.Render(wl+strings.Repeat(" ", padRight))
			if th.hasUserPromptBG {
				rows = append(rows, th.userPromptPad.Render(" ")+line+th.userPromptPad.Render(" "))
			} else {
				rows = append(rows, th.userPromptPad.Render("▌ ")+line)
			}
		}
	}
	return strings.Join(rows, "\n")
}

func formatToolRunningStatus(ent *entrySnap, snapNow time.Time) string {
	silent := strings.TrimSpace(ent.text) == ""
	if ent.startedAt.IsZero() {
		return "⋯ running"
	}
	elapsed := max(0, snapNow.Sub(ent.startedAt))
	if silent && elapsed >= 2*time.Second {
		return fmt.Sprintf("⋯ running %s (waiting for output…)", formatElapsed(elapsed))
	}
	return "⋯ running " + formatElapsed(elapsed)
}

func renderTurnActivity(thinking, tools []*entrySnap, w int, th theme, expanded, turnStreaming bool) string {
	return renderTurnActivityAt(thinking, tools, w, th, expanded, turnStreaming, time.Now())
}

func renderTurnActivityAt(thinking, tools []*entrySnap, w int, th theme, expanded, turnStreaming bool, snapNow time.Time) string {
	cfg := renderConfig{expandTools: expanded, turnActive: turnStreaming, theme: th}
	out, _ := renderTurnActivityWithHits(thinking, tools, w, cfg, turnStreaming, snapNow)
	return out
}

func renderTurnActivityWithHits(thinking, tools []*entrySnap, w int, cfg renderConfig, isLastTurn bool, snapNow time.Time) (string, []hitRegion) {
	if len(thinking) == 0 && len(tools) == 0 {
		return "", nil
	}
	th := cfg.theme
	turnStreaming := cfg.turnActive && isLastTurn

	anyThinkExpanded := false
	for _, ent := range thinking {
		if isEntryExpanded(ent.id, cfg) {
			anyThinkExpanded = true
			break
		}
	}
	anyToolExpanded := false
	for _, ent := range tools {
		if isEntryExpanded(ent.id, cfg) {
			anyToolExpanded = true
			break
		}
	}

	var sections []string
	var hits []hitRegion
	curLine := 0
	appendSection := func(sec string, secHits []hitRegion, sep string) {
		if len(sections) > 0 {
			curLine += strings.Count(sep, "\n") - 1
		}
		for _, hr := range secHits {
			hr.line += curLine
			hits = append(hits, hr)
		}
		sections = append(sections, sec)
		curLine += strings.Count(sec, "\n") + 1
	}

	// Thinking section: compact 1-line summary if all collapsed; individual toggles when any expanded.
	if len(thinking) > 0 {
		if !anyThinkExpanded {
			totalChars := 0
			for _, ent := range thinking {
				totalChars += len(ent.text)
			}
			lbl := fmt.Sprintf("▸ thinking: %d chars", totalChars)
			if len(thinking) > 1 {
				lbl = fmt.Sprintf("▸ thinking: %d chars (%d steps)", totalChars, len(thinking))
			}
			if turnStreaming && len(tools) == 0 {
				lbl += " · Ctrl+O to expand"
			} else if len(tools) == 0 {
				lbl += " · Ctrl+O"
			}
			targetID := thinking[len(thinking)-1].id
			appendSection(th.chatThinkSummary.Render(truncateDisplayWidth(lbl, w)), []hitRegion{
				{line: 0, x0: 0, x1: -1, kind: hitToggleEntry, entryID: targetID},
			}, "\n")
		} else if len(thinking) == 1 {
			ent := thinking[0]
			hdr := fmt.Sprintf("▾ thinking (%d chars)", len(ent.text))
			block := th.chatThinkSummary.Render(truncateDisplayWidth(hdr, w))
			if t := strings.TrimSpace(ent.text); t != "" {
				block += "\n" + th.thinkingBlock.Width(w).Render(t)
			}
			appendSection(block, []hitRegion{
				{line: 0, x0: 0, x1: -1, kind: hitToggleEntry, entryID: ent.id},
			}, "\n")
		} else {
			var lines []string
			var secHits []hitRegion
			secLine := 0
			for idx, ent := range thinking {
				exp := isEntryExpanded(ent.id, cfg)
				var block string
				if exp {
					hdr := fmt.Sprintf("▾ thinking step %d (%d chars)", idx+1, len(ent.text))
					block = th.chatThinkSummary.Render(truncateDisplayWidth(hdr, w))
					if t := strings.TrimSpace(ent.text); t != "" {
						block += "\n" + th.thinkingBlock.Width(w).Render(t)
					}
				} else {
					hdr := fmt.Sprintf("▸ thinking step %d: %d chars", idx+1, len(ent.text))
					block = th.chatThinkSummary.Render(truncateDisplayWidth(hdr, w))
				}
				secHits = append(secHits, hitRegion{line: secLine, x0: 0, x1: -1, kind: hitToggleEntry, entryID: ent.id})
				lines = append(lines, block)
				secLine += strings.Count(block, "\n") + 1
			}
			appendSection(strings.Join(lines, "\n"), secHits, "\n")
		}
	}

	// Tools section: compact 1-line latest tool summary if all collapsed; latest-first individual toggles when any expanded.
	if len(tools) > 0 {
		sep := "\n"
		if anyThinkExpanded {
			sep = "\n\n"
		}
		if !anyToolExpanded {
			latest := tools[len(tools)-1]
			status := fmt.Sprintf("✓ %s", latest.duration.Round(time.Millisecond))
			style := th.chatToolSummary
			if latest.running {
				status = formatToolRunningStatus(latest, snapNow)
			} else if latest.isError {
				status = fmt.Sprintf("✖ exit %d", latest.exitCode)
				style = th.toolHeaderErr
			}
			args := ""
			if latest.args != "" {
				args = "(" + truncateDisplayWidth(latest.args, max(12, w/3)) + ")"
			}
			var lbl string
			if len(tools) == 1 {
				lbl = fmt.Sprintf("▸ %s%s  %s", latest.toolName, args, status)
			} else {
				lbl = fmt.Sprintf("▸ %d tools · latest: %s%s  %s", len(tools), latest.toolName, args, status)
			}
			appendSection(style.Render(truncateDisplayWidth(lbl, w)), []hitRegion{
				{line: 0, x0: 0, x1: -1, kind: hitToggleEntry, entryID: latest.id},
			}, sep)
		} else {
			hdr := fmt.Sprintf("▾ tools (%d calls, latest first)", len(tools))
			if len(tools) == 1 {
				hdr = "▾ tool (1 call)"
			}
			lines := []string{th.chatToolSummary.Render(truncateDisplayWidth(hdr, w))}
			var secHits []hitRegion
			secLine := 1
			for i := len(tools) - 1; i >= 0; i-- {
				ent := tools[i]
				exp := isEntryExpanded(ent.id, cfg)
				card := renderToolEntryAtWidthAt(ent, w, th, exp, snapNow)
				secHits = append(secHits, hitRegion{line: secLine, x0: 0, x1: -1, kind: hitToggleEntry, entryID: ent.id})
				lines = append(lines, card)
				secLine += strings.Count(card, "\n") + 1
			}
			appendSection(strings.Join(lines, "\n"), secHits, sep)
		}
	}

	joinSep := "\n"
	if anyThinkExpanded && anyToolExpanded {
		joinSep = "\n\n"
	}
	return strings.Join(sections, joinSep), hits
}

func (r *paneRenderer) renderChatEntryCached(ent *entrySnap, w int, cfg renderConfig, streaming bool) string {
	out, _ := r.renderChatEntryCachedWithMeta(ent, w, cfg, streaming)
	return out
}

func (r *paneRenderer) renderChatEntryCachedWithMeta(ent *entrySnap, w int, cfg renderConfig, streaming bool) (string, []codeBlockMeta) {
	exp := isEntryExpanded(ent.id, cfg)
	codeSig := ""
	if ent.kind == entryAssistant || ent.kind == entryCompaction {
		codeSig = entryCollapsedCodeSig(ent.id, cfg.collapsedCode)
	}
	key := entryCacheKey{
		id:          ent.id,
		pane:        paneChat,
		width:       w,
		themeGen:    cfg.themeGen,
		expandTools: exp,
		streaming:   streaming,
		codeSig:     codeSig,
	}
	if ent.id != 0 {
		if c, ok := r.cache[key]; ok && c.rev == ent.rev {
			r.cacheHits++
			return c.rendered, c.codeBlocks
		}
	}
	r.cacheMisses++
	rendered, codeBlocks := renderChatEntryWithMeta(ent, w, cfg.theme, exp, streaming, cfg.collapsedCode)
	if ent.id != 0 && !streaming {
		r.cache[key] = cachedBlock{rev: ent.rev, rendered: rendered, codeBlocks: codeBlocks}
	}
	return rendered, codeBlocks
}

func renderChatEntry(ent *entrySnap, w int, th theme, expandTools, streaming bool) string {
	out, _ := renderChatEntryWithMeta(ent, w, th, expandTools, streaming, nil)
	return out
}

func renderChatEntryWithMeta(ent *entrySnap, w int, th theme, expandTools, streaming bool, collapsedCode map[string]bool) (string, []codeBlockMeta) {
	wrapText := func(s string) string {
		return lipgloss.NewStyle().Width(w).Render(s)
	}
	switch ent.kind {
	case entryUser:
		return renderUserPrompt(ent.text, w, th), nil
	case entryThinking:
		// Keep a constant 1-line height in compact mode (both while streaming and after) to prevent viewport jumping.
		if !expandTools {
			return th.chatThinkSummary.Width(w).Render(fmt.Sprintf("▸ thinking: %d chars · Ctrl+O", len(ent.text))), nil
		}
		return th.thinkingBlock.Width(w).Render("thinking: " + strings.TrimSpace(ent.text)), nil
	case entryAssistant:
		return renderMarkdownWithMeta(ent.text, w, th, streaming, ent.id, collapsedCode)
	case entryTool:
		return renderToolEntryAtWidth(ent, w, th, expandTools), nil
	case entryCompaction:
		out, blocks := renderMarkdownWithMeta(ent.text, w, th, false, ent.id, collapsedCode)
		for i := range blocks {
			blocks[i].line++
		}
		return th.infoBanner.Width(w).Render("── Compaction Summary ──") + "\n" + out, blocks
	case entryTurnSummary:
		return th.metaMuted.MaxHeight(1).Render(truncateDisplayWidth(ent.text, w)), nil
	case entryInfo:
		return th.infoBanner.Width(w).Render("ℹ " + ent.text), nil
	case entryWarning:
		return th.warnBanner.Width(w).Render("⚠ " + ent.text), nil
	case entryError:
		return th.errBanner.Width(w).Render("✖ " + ent.text), nil
	default:
		return wrapText(ent.text), nil
	}
}

func renderToolEntryAtWidth(ent *entrySnap, w int, th theme, expanded bool) string {
	return renderToolEntryAtWidthAt(ent, w, th, expanded, time.Now())
}

func renderToolEntryAtWidthAt(ent *entrySnap, w int, th theme, expanded bool, snapNow time.Time) string {
	// Only expand when user toggled Ctrl+O so tools never jump up while running and snap back down on completion.
	arrow := "▸"
	if expanded {
		arrow = "▾"
	}

	status := ""
	if ent.running {
		status = formatToolRunningStatus(ent, snapNow)
	} else if ent.isError {
		status = fmt.Sprintf("✖ err (exit %d, %s)", ent.exitCode, ent.duration.Round(time.Millisecond))
	} else {
		status = fmt.Sprintf("✓ %s", ent.duration.Round(time.Millisecond))
	}

	args := ""
	if ent.args != "" {
		args = "(" + ent.args + ")"
	}
	hdrText := fmt.Sprintf("%s tool[%s]: %s%s  %s", arrow, ent.target, ent.toolName, args, status)
	hdrStyle := th.toolHeader
	if ent.isError {
		hdrStyle = th.toolHeaderErr
	}
	header := hdrStyle.Width(w).Render(hdrText)

	if !expanded || strings.TrimSpace(ent.text) == "" {
		return header
	}
	body := strings.TrimRight(ent.text, "\n")
	lines := strings.Split(body, "\n")
	if len(lines) > 20 && ent.running {
		lines = append([]string{fmt.Sprintf("... (%d earlier lines) ...", len(lines)-20)}, lines[len(lines)-20:]...)
		body = strings.Join(lines, "\n")
	}
	return header + "\n" + th.toolOutput.Width(w).Render(body)
}

func (r *paneRenderer) renderThinkingPane(entries []entrySnap, cfg renderConfig) string {
	innerW := max(12, cfg.thinkW)
	proseStyle := cfg.theme.thinkingProse.Width(innerW)

	var blocks []string
	step := 0
	for i := range entries {
		ent := &entries[i]
		if ent.kind != entryThinking || strings.TrimSpace(ent.text) == "" {
			continue
		}
		step++
		if step > 1 {
			blocks = append(blocks, cfg.theme.tileDivider.Render(strings.Repeat("─", min(innerW, 24))))
		}
		isStreaming := cfg.turnActive && i == len(entries)-1
		key := entryCacheKey{
			id:       ent.id,
			pane:     paneThinking,
			width:    innerW,
			themeGen: cfg.themeGen,
		}
		var rendered string
		cacheHit := false
		if ent.id != 0 {
			if c, ok := r.cache[key]; ok && c.rev == ent.rev {
				rendered = c.rendered
				cacheHit = true
				r.cacheHits++
			}
		}
		if !cacheHit {
			r.cacheMisses++
			rendered = proseStyle.Render(strings.TrimSpace(ent.text))
			if ent.id != 0 && !isStreaming {
				r.cache[key] = cachedBlock{rev: ent.rev, rendered: rendered}
			}
		}
		blocks = append(blocks, rendered)
	}
	if len(blocks) == 0 {
		return fitPaneLines(cfg.theme.metaMuted.Width(innerW).Render("Live model reasoning streams here.\n\nUse /effort high (or /thinking high) to increase reasoning."), cfg.thinkW)
	}
	return fitPaneLines(strings.Join(blocks, "\n"), cfg.thinkW)
}

func (r *paneRenderer) renderToolsPane(entries []entrySnap, cfg renderConfig) string {
	return r.renderToolsPaneAt(entries, cfg, time.Now())
}

func (r *paneRenderer) renderToolsPaneAt(entries []entrySnap, cfg renderConfig, snapNow time.Time) string {
	out, _ := r.renderToolsPaneWithHits(entries, cfg, snapNow)
	return out
}

func (r *paneRenderer) renderToolsPaneWithHits(entries []entrySnap, cfg renderConfig, snapNow time.Time) (string, []hitRegion) {
	innerW := max(12, cfg.toolsW)
	var blocks []string
	var hits []hitRegion
	curLine := 0
	turnNum := 0
	lastToolTurn := -1
	sep := "\n"
	if cfg.expandTools {
		sep = "\n\n"
	}
	for i := range entries {
		ent := &entries[i]
		if ent.kind == entryUser {
			turnNum++
			continue
		}
		if ent.kind != entryTool {
			continue
		}
		if lastToolTurn != -1 && turnNum != lastToolTurn {
			div := cfg.theme.tileDivider.Render(strings.Repeat("─", min(innerW, 24)))
			if len(blocks) > 0 {
				curLine += strings.Count(sep, "\n") - 1
			}
			blocks = append(blocks, div)
			curLine++
		}
		exp := isEntryExpanded(ent.id, cfg)
		key := entryCacheKey{
			id:          ent.id,
			pane:        paneTools,
			width:       innerW,
			themeGen:    cfg.themeGen,
			expandTools: exp,
		}
		var rendered string
		cacheHit := false
		if ent.id != 0 {
			if c, ok := r.cache[key]; ok && c.rev == ent.rev {
				rendered = c.rendered
				cacheHit = true
				r.cacheHits++
			}
		}
		if !cacheHit {
			r.cacheMisses++
			rendered = renderToolTileCardAtWidthAt(ent, innerW, cfg.theme, exp, snapNow)
			if ent.id != 0 && !ent.running {
				r.cache[key] = cachedBlock{rev: ent.rev, rendered: rendered}
			}
		}
		if len(blocks) > 0 {
			curLine += strings.Count(sep, "\n") - 1
		}
		hits = append(hits, hitRegion{pane: "tools", line: curLine, x0: 0, x1: -1, kind: hitToggleEntry, entryID: ent.id})
		blocks = append(blocks, rendered)
		curLine += strings.Count(rendered, "\n") + 1
		lastToolTurn = turnNum
	}
	if len(blocks) == 0 {
		return fitPaneLines(cfg.theme.metaMuted.Width(innerW).Render("Live sandbox tool calls stream here.\n\nPress Ctrl+O to expand or collapse tool output."), cfg.toolsW), nil
	}
	return fitPaneLines(strings.Join(blocks, sep), cfg.toolsW), hits
}

func renderToolTileCardAtWidth(ent *entrySnap, innerW int, th theme, expandTools bool) string {
	return renderToolTileCardAtWidthAt(ent, innerW, th, expandTools, time.Now())
}

func renderToolTileCardAtWidthAt(ent *entrySnap, innerW int, th theme, expandTools bool, snapNow time.Time) string {
	arrow := "▸"
	if expandTools {
		arrow = "▾"
	}
	status := fmt.Sprintf("✓ %s", ent.duration.Round(time.Millisecond))
	hdrStyle := th.toolHeader
	if ent.running {
		status = formatToolRunningStatus(ent, snapNow)
	} else if ent.isError {
		status = fmt.Sprintf("✖ exit %d (%s)", ent.exitCode, ent.duration.Round(time.Millisecond))
		hdrStyle = th.toolHeaderErr
	}

	args := ""
	if ent.args != "" {
		args = "(" + truncatePlain(ent.args, max(20, innerW-22)) + ")"
	}
	header := hdrStyle.Width(innerW).Render(fmt.Sprintf("%s %s%s  %s", arrow, ent.toolName, args, status))
	if !expandTools || strings.TrimSpace(ent.text) == "" {
		return header
	}
	lines := strings.Split(strings.TrimRight(ent.text, "\n"), "\n")
	maxLines := 40
	if len(lines) > maxLines {
		lines = append([]string{fmt.Sprintf("… (%d earlier lines)", len(lines)-maxLines)}, lines[len(lines)-maxLines:]...)
	}
	return header + "\n" + th.toolOutput.Width(innerW).Render(strings.Join(lines, "\n"))
}

// streamPipeline coordinates the 3-layer decoupled rendering pipeline:
//  1. Lossless ingestion: drains engine.Events() on a dedicated goroutine, mutating the
//     mutex-protected entry slice (with O(1) strings.Builder buffers for streaming deltas)
//     strictly in order and poking a buffered size-1 trigger channel.
//  2. Single-flight background render worker: blocks on <-triggerCh, snapshots raw entries
//     and viewport widths under lock, runs Markdown/highlighting/wrapping with per-entry
//     caching completely off the Bubble Tea thread, and sends renderDoneMsg via prog.Send().
//  3. Thin Bubble Tea Update()/View(): receives renderDoneMsg, drops stale frames whose
//     widths or themeGen no longer match, and calls vp.SetContent() with SoftWrap=false.
type streamPipeline struct {
	mu            sync.Mutex
	nextEntryID   uint64
	version       uint64
	resetGen      uint64
	dirty         paneMask
	cfg           renderConfig
	entries       []*streamEntry
	toolIdxByID   map[string]int
	triggerCh     chan struct{}
	cooldown      time.Duration
	renderer      *paneRenderer
	asyncRunning  bool
	turnHasOutput bool
	nowFn         func() time.Time
	// heldMask names panes whose repaint is deferred because the user is mid mouse-drag
	// selection on them. App pushes updates via setHeldMask (never read cross-thread, so the
	// render goroutine never touches App fields). Raw buffers keep ingesting losslessly and
	// other panes keep rendering; only the held pane's paint is skipped, and it stays dirty
	// so releasing the drag repaints it immediately.
	heldMask paneMask
}

func newStreamPipeline(initialCfg renderConfig) *streamPipeline {
	return &streamPipeline{
		nextEntryID: 1,
		cfg:         initialCfg,
		toolIdxByID: make(map[string]int),
		triggerCh:   make(chan struct{}, 1),
		cooldown:    defaultRenderCooldown,
		renderer:    newPaneRenderer(),
	}
}

func (p *streamPipeline) now() time.Time {
	if p.nowFn != nil {
		return p.nowFn()
	}
	return time.Now()
}

func (p *streamPipeline) markRunningToolDirty() {
	p.mu.Lock()
	mask := dirtyForEntryKind(entryTool, p.cfg)
	p.dirty |= mask
	p.version++
	async := p.asyncRunning
	p.mu.Unlock()
	if async {
		p.poke()
	}
}

func (p *streamPipeline) poke() {
	select {
	case p.triggerCh <- struct{}{}:
	default:
		// A render pass is already queued; next pass picks up all newly appended tokens.
	}
}

// setHeldMask pushes the set of panes whose repaint must be deferred (mouse-drag selection in
// progress) from the Bubble Tea thread. Held panes stay dirty, so the pass immediately after
// the drag is released repaints them with the fully lossless accumulated text.
func (p *streamPipeline) setHeldMask(mask paneMask) {
	p.mu.Lock()
	prev := p.heldMask
	if prev == mask {
		p.mu.Unlock()
		return
	}
	p.heldMask = mask
	released := prev &^ mask
	if released != 0 {
		// A frame may already have been in flight when the drag began and rejected by App.
		// Mark released panes dirty so their newest lossless content is always repainted.
		p.dirty |= released
		p.version++
	}
	async := p.asyncRunning
	p.mu.Unlock()

	if released != 0 && async {
		p.poke()
	}
}

func (p *streamPipeline) isAsync() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.asyncRunning
}

func (p *streamPipeline) resetGeneration() uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.resetGen
}

// updateConfig updates viewport dimensions/visibility/theme under lock and triggers a render
// for any affected panes.
func (p *streamPipeline) updateConfig(cfg renderConfig, forceDirty paneMask) {
	p.mu.Lock()
	// Ingested delta/lifecycle events update the lossless pipeline buffers immediately, so
	// turnActive must NOT be clobbered by a stale App.turnActive when an async pipeline is
	// running (unless the caller explicitly synced a turn state transition via updateTurnActive).
	prev := p.cfg
	if p.asyncRunning {
		cfg.turnActive = prev.turnActive
	}
	cfg.expandOverrides = cloneBoolMapUint64(cfg.expandOverrides)
	cfg.collapsedCode = cloneBoolMapString(cfg.collapsedCode)
	p.cfg = cfg

	dirty := forceDirty
	if cfg.ready && !prev.ready {
		dirty |= paneAll
	}
	if cfg.themeGen != prev.themeGen {
		dirty |= paneAll
	}
	if cfg.chatW != prev.chatW || cfg.hideInlineThinking != prev.hideInlineThinking || cfg.hideInlineTools != prev.hideInlineTools {
		dirty |= paneChat
	}
	if cfg.thinkW != prev.thinkW || cfg.showThinkingTile != prev.showThinkingTile {
		dirty |= paneThinking
	}
	if cfg.toolsW != prev.toolsW || cfg.showToolsTile != prev.showToolsTile {
		dirty |= paneTools
	}
	if cfg.expandTools != prev.expandTools || cfg.compactDensity != prev.compactDensity || !boolMapsEqualUint64(cfg.expandOverrides, prev.expandOverrides) {
		dirty |= paneChat | paneTools
	}
	if !boolMapsEqualString(cfg.collapsedCode, prev.collapsedCode) {
		dirty |= paneChat
	}
	if cfg.turnActive != prev.turnActive {
		// Transitioning out of streaming finalizes Markdown/Mermaid blocks cleanly.
		dirty |= paneChat
		if cfg.showThinkingTile {
			dirty |= paneThinking
		}
	}
	if dirty != 0 {
		p.dirty |= dirty
		p.version++
	}
	async := p.asyncRunning
	p.mu.Unlock()

	if dirty != 0 && async {
		p.poke()
	}
}

// ingestCoreEvent applies entry-mutating fields of any core.Event under p.mu in strict
// arrival order (called on the ingestion goroutine in live mode, or directly in unit tests).
// It returns true if the event also carries non-entry metadata/UI state that Bubble Tea
// Update() must process (everything except pure streaming text/thinking/tool deltas).
func (p *streamPipeline) ingestCoreEvent(ev core.Event) (forwardToUI bool) {
	p.mu.Lock()
	var dirty paneMask
	var resetEntries bool
	switch e := ev.(type) {
	case core.ThinkingDeltaEvent:
		if e.Text != "" {
			if p.cfg.turnActive {
				p.turnHasOutput = true
			}
			if n := len(p.entries); n > 0 && p.entries[n-1].kind == entryThinking {
				p.entries[n-1].appendText(e.Text)
			} else {
				ent := p.newEntryLocked(viewEntry{kind: entryThinking, text: e.Text})
				p.entries = append(p.entries, ent)
			}
			dirty = dirtyForEntryKind(entryThinking, p.cfg)
		}
		forwardToUI = false

	case core.TextDeltaEvent:
		if e.Text != "" {
			if p.cfg.turnActive {
				p.turnHasOutput = true
			}
			if n := len(p.entries); n > 0 && p.entries[n-1].kind == entryAssistant {
				p.entries[n-1].appendText(e.Text)
			} else {
				ent := p.newEntryLocked(viewEntry{kind: entryAssistant, text: e.Text})
				p.entries = append(p.entries, ent)
			}
			dirty = paneChat
		}
		forwardToUI = false

	case core.ToolOutputChunkEvent:
		if e.Data != "" {
			if idx, ok := p.toolIdxByID[e.CallID]; ok && idx < len(p.entries) {
				p.entries[idx].appendText(e.Data)
				if p.cfg.expandTools {
					dirty = dirtyForEntryKind(entryTool, p.cfg)
				}
			}
		}
		forwardToUI = false

	case core.TurnStartedEvent:
		p.cfg.turnActive = true
		p.turnHasOutput = false
		// The active tail switches into streaming mode, which changes Markdown/Mermaid
		// rendering and prevents the finalized cache from being reused for that entry.
		dirty = paneChat
		if p.cfg.showThinkingTile {
			dirty |= paneThinking
		}
		forwardToUI = true

	case core.TurnFinishedEvent:
		p.cfg.turnActive = false
		p.turnHasOutput = false
		dirty = paneChat
		if p.cfg.showThinkingTile {
			dirty |= paneThinking
		}
		forwardToUI = true

	case core.ToolCallStartedEvent:
		idx := len(p.entries)
		ent := p.newEntryLocked(viewEntry{
			kind:      entryTool,
			callID:    e.CallID,
			toolName:  e.Name,
			target:    string(e.Target),
			args:      e.ArgsPreview,
			running:   true,
			startedAt: p.now(),
		})
		p.entries = append(p.entries, ent)
		p.toolIdxByID[e.CallID] = idx
		dirty = dirtyForEntryKind(entryTool, p.cfg)
		forwardToUI = true

	case core.ToolCallFinishedEvent:
		if idx, ok := p.toolIdxByID[e.CallID]; ok && idx < len(p.entries) {
			ent := p.entries[idx]
			ent.running = false
			ent.isError = e.IsError
			ent.exitCode = e.ExitCode
			ent.duration = e.Duration
			ent.truncated = e.Truncated
			if strings.TrimSpace(ent.buf.String()) == "" && e.Summary != "" {
				ent.buf.Reset()
				ent.buf.WriteString(e.Summary)
			}
			ent.rev++
			dirty = dirtyForEntryKind(entryTool, p.cfg)
		}
		forwardToUI = true

	case core.SessionReadyEvent:
		if e.Thinking != "" {
			p.cfg.thinkingLevel = e.Thinking
		}
		if len(e.ResumedMessages) > 0 {
			p.appendEntryLocked(viewEntry{
				kind: entryInfo,
				text: fmt.Sprintf("Resumed session %s (%d restored entries)", e.SessionID, len(e.ResumedMessages)),
			})
			p.appendHistoryItemsLocked(e.ResumedMessages)
		} else {
			p.appendEntryLocked(viewEntry{
				kind: entryInfo,
				text: fmt.Sprintf("Session %s ready in %s. Type /help for the side guide.", e.SessionID, filepath.Base(e.Workspace)),
			})
		}
		dirty = paneAll
		forwardToUI = true

	case core.SandboxStatusEvent:
		if e.Message != "" {
			p.appendEntryLocked(viewEntry{kind: entryInfo, text: e.Message})
			dirty = paneChat
		}
		forwardToUI = true

	case core.ModelSwitchedEvent:
		if e.Thinking != "" {
			p.cfg.thinkingLevel = e.Thinking
		}
		effort := p.cfg.thinkingLevel
		if effort == "" {
			effort = "auto"
		}
		p.appendEntryLocked(viewEntry{
			kind: entryInfo,
			text: fmt.Sprintf("Switched model to %s (%s / %s, effort: %s)", e.ProfileName, e.Dialect, e.ModelName, effort),
		})
		dirty = paneChat
		forwardToUI = true

	case core.ThinkingChangedEvent:
		p.cfg.thinkingLevel = e.Level
		p.appendEntryLocked(viewEntry{
			kind: entryInfo,
			text: fmt.Sprintf("Thinking / effort set to %s", e.Level),
		})
		dirty = paneChat
		forwardToUI = true

	case core.AgentSwitchedEvent:
		msg := fmt.Sprintf("Switched agent to %s", e.AgentName)
		if e.Description != "" {
			msg += " — " + e.Description
		}
		p.appendEntryLocked(viewEntry{kind: entryInfo, text: msg})
		dirty = paneChat
		forwardToUI = true

	case core.CompactionEvent:
		msg := fmt.Sprintf("Compacted %d earlier messages:\n%s", e.DroppedCount, e.Summary)
		if e.Auto {
			msg = fmt.Sprintf("Auto-compacted %d earlier messages (context hit %d%% ≥ %d%%):\n%s", e.DroppedCount, e.TriggerPercent, e.ThresholdPercent, e.Summary)
		}
		p.appendEntryLocked(viewEntry{kind: entryCompaction, text: msg})
		dirty = paneChat
		forwardToUI = true

	case core.SessionSwitchedEvent:
		p.entries = nil
		p.toolIdxByID = make(map[string]int)
		p.cfg.turnActive = false
		p.turnHasOutput = false
		resetEntries = true
		p.appendEntryLocked(viewEntry{
			kind: entryInfo,
			text: fmt.Sprintf("Switched to session %s (%d entries)", e.SessionID, len(e.Messages)),
		})
		p.appendHistoryItemsLocked(e.Messages)
		dirty = paneAll
		forwardToUI = true

	case core.WorkspaceSwitchedEvent:
		p.entries = nil
		p.toolIdxByID = make(map[string]int)
		p.cfg.turnActive = false
		p.turnHasOutput = false
		resetEntries = true
		label := e.Branch
		if label == "" {
			label = filepath.Base(e.Workspace)
		}
		kindLabel := "workspace"
		if e.IsWorktree {
			kindLabel = "worktree"
		}
		p.appendEntryLocked(viewEntry{
			kind: entryInfo,
			text: fmt.Sprintf("Switched to %s %s (%s) — sandbox %s, session %s", kindLabel, label, e.Workspace, e.SandboxName, e.SessionID),
		})
		p.appendHistoryItemsLocked(e.Messages)
		dirty = paneAll
		forwardToUI = true

	case core.InfoEvent:
		p.appendEntryLocked(viewEntry{kind: entryInfo, text: e.Message})
		dirty = paneChat
		forwardToUI = true

	case core.WarningEvent:
		p.appendEntryLocked(viewEntry{kind: entryWarning, text: e.Message})
		dirty = paneChat
		forwardToUI = true

	case core.ErrorEvent:
		p.appendEntryLocked(viewEntry{kind: entryError, text: e.Message})
		dirty = paneChat
		forwardToUI = true

	default:
		// UsageUpdatedEvent, GitStatusEvent, ApprovalRequestedEvent, etc. do not mutate entries.
		forwardToUI = true
	}

	if resetEntries {
		// Version remains monotonic across entry-list generations. App tracks the accepted
		// (resetGen, version) pair so old sessions cannot overwrite new ones.
		p.resetGen++
	}
	if dirty != 0 {
		p.dirty |= dirty
		p.version++
	}
	async := p.asyncRunning
	p.mu.Unlock()

	if dirty != 0 && async {
		p.poke()
	}
	return forwardToUI
}

func (p *streamPipeline) newEntryLocked(ent viewEntry) *streamEntry {
	id := ent.id
	if id == 0 {
		id = p.nextEntryID
		p.nextEntryID++
	}
	se := &streamEntry{
		id:        id,
		rev:       1,
		kind:      ent.kind,
		callID:    ent.callID,
		toolName:  ent.toolName,
		target:    ent.target,
		args:      ent.args,
		running:   ent.running,
		isError:   ent.isError,
		exitCode:  ent.exitCode,
		startedAt: ent.startedAt,
		duration:  ent.duration,
		truncated: ent.truncated,
	}
	se.buf.WriteString(ent.text)
	return se
}

func (p *streamPipeline) appendEntryLocked(ent viewEntry) uint64 {
	se := p.newEntryLocked(ent)
	idx := len(p.entries)
	p.entries = append(p.entries, se)
	if se.kind == entryTool && se.callID != "" {
		p.toolIdxByID[se.callID] = idx
	}
	return se.id
}

func (p *streamPipeline) appendHistoryItemsLocked(items []core.HistoryItem) {
	for _, item := range items {
		switch item.Kind {
		case "user":
			p.appendEntryLocked(viewEntry{kind: entryUser, text: item.Text})
		case "thinking":
			p.appendEntryLocked(viewEntry{kind: entryThinking, text: item.Text})
		case "assistant":
			p.appendEntryLocked(viewEntry{kind: entryAssistant, text: item.Text})
		case "compaction":
			p.appendEntryLocked(viewEntry{kind: entryCompaction, text: item.Text})
		case "tool":
			p.appendEntryLocked(viewEntry{
				kind:      entryTool,
				toolName:  item.ToolName,
				target:    item.Target,
				text:      item.Text,
				isError:   item.IsError,
				duration:  item.Duration,
				truncated: item.Truncated,
			})
		}
	}
}

// addEntry appends a UI-originated entry (user prompt, local slash command info/error, etc.).
func (p *streamPipeline) addEntry(ent viewEntry) uint64 {
	p.mu.Lock()
	id := p.appendEntryLocked(ent)
	p.dirty |= dirtyForEntryKind(ent.kind, p.cfg)
	p.version++
	async := p.asyncRunning
	p.mu.Unlock()

	if async {
		p.poke()
	}
	return id
}

// clearEntries clears all buffered entries (e.g. /new or /clear).
func (p *streamPipeline) clearEntries() {
	p.mu.Lock()
	p.entries = nil
	p.toolIdxByID = make(map[string]int)
	p.cfg.turnActive = false
	p.turnHasOutput = false
	p.resetGen++
	p.dirty |= paneAll
	p.version++
	async := p.asyncRunning
	p.mu.Unlock()

	if async {
		p.poke()
	}
}

// snapshotViewEntries returns a lossless []viewEntry copy for /copy commands or tests.
func (p *streamPipeline) snapshotViewEntries() []viewEntry {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]viewEntry, len(p.entries))
	for i, e := range p.entries {
		out[i] = viewEntry{
			id:        e.id,
			kind:      e.kind,
			text:      strings.Clone(e.buf.String()),
			callID:    e.callID,
			toolName:  e.toolName,
			target:    e.target,
			args:      e.args,
			running:   e.running,
			isError:   e.isError,
			exitCode:  e.exitCode,
			startedAt: e.startedAt,
			duration:  e.duration,
			truncated: e.truncated,
		}
	}
	return out
}

// syncFromLegacyEntries synchronizes test-mutated App.entries into the pipeline in
// non-async unit test mode so legacy tests that assign `app.entries = ...` directly
// continue to work identically.
func (p *streamPipeline) syncFromLegacyEntries(legacy []viewEntry) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.asyncRunning {
		return
	}
	rebuilt := make([]*streamEntry, len(legacy))
	p.toolIdxByID = make(map[string]int)
	for i := range legacy {
		ent := &legacy[i]
		id := ent.id
		if id == 0 {
			id = p.nextEntryID
			p.nextEntryID++
			ent.id = id
		}
		var rev uint64 = 1
		if i < len(p.entries) && p.entries[i].id == id {
			rev = p.entries[i].rev
			if p.entries[i].buf.String() != ent.text ||
				p.entries[i].kind != ent.kind ||
				p.entries[i].callID != ent.callID ||
				p.entries[i].toolName != ent.toolName ||
				p.entries[i].target != ent.target ||
				p.entries[i].running != ent.running ||
				p.entries[i].isError != ent.isError ||
				p.entries[i].exitCode != ent.exitCode ||
				p.entries[i].startedAt != ent.startedAt ||
				p.entries[i].duration != ent.duration ||
				p.entries[i].truncated != ent.truncated ||
				p.entries[i].args != ent.args {
				rev++
			}
		}
		se := &streamEntry{
			id:        id,
			rev:       rev,
			kind:      ent.kind,
			callID:    ent.callID,
			toolName:  ent.toolName,
			target:    ent.target,
			args:      ent.args,
			running:   ent.running,
			isError:   ent.isError,
			exitCode:  ent.exitCode,
			duration:  ent.duration,
			truncated: ent.truncated,
		}
		se.buf.WriteString(ent.text)
		rebuilt[i] = se
		if se.kind == entryTool && se.callID != "" {
			p.toolIdxByID[se.callID] = i
		}
	}
	p.entries = rebuilt
}

func dirtyForEntryKind(kind entryKind, cfg renderConfig) paneMask {
	switch kind {
	case entryThinking:
		if cfg.showThinkingTile && cfg.railOpen {
			return paneThinking
		}
		m := paneChat
		if cfg.showThinkingTile {
			m |= paneThinking
		}
		return m
	case entryTool:
		if cfg.showToolsTile && cfg.railOpen {
			return paneTools
		}
		m := paneChat
		if cfg.showToolsTile {
			m |= paneTools
		}
		return m
	case entryUser:
		// User turns affect turn dividers in Tools tile as well as Chat.
		m := paneChat
		if cfg.showToolsTile {
			m |= paneTools
		}
		return m
	default:
		return paneChat
	}
}

func (p *streamPipeline) takeSnapshot(forceDirty paneMask) (renderSnapshot, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	dirty := p.dirty | forceDirty
	if !p.cfg.ready || dirty == 0 {
		return renderSnapshot{}, false
	}
	// Freeze content for panes under an active mouse-drag selection: replacing their body
	// mid-drag shifts lines under the cursor and copies the wrong text. Deferred bits stay
	// dirty so the release repaints them; other panes render normally.
	deferred := p.heldMask & dirty
	dirty &^= deferred
	if dirty == 0 {
		return renderSnapshot{}, false
	}
	snaps := make([]entrySnap, len(p.entries))
	for i, e := range p.entries {
		snaps[i] = entrySnap{
			id:        e.id,
			rev:       e.rev,
			kind:      e.kind,
			text:      strings.Clone(e.buf.String()),
			callID:    e.callID,
			toolName:  e.toolName,
			target:    e.target,
			args:      e.args,
			running:   e.running,
			isError:   e.isError,
			exitCode:  e.exitCode,
			startedAt: e.startedAt,
			duration:  e.duration,
			truncated: e.truncated,
		}
	}
	snap := renderSnapshot{
		version:       p.version,
		resetGen:      p.resetGen,
		dirty:         dirty,
		turnHasOutput: p.turnHasOutput,
		now:           p.now(),
		cfg:           p.cfg,
		entries:       snaps,
	}
	snap.cfg.expandOverrides = cloneBoolMapUint64(p.cfg.expandOverrides)
	snap.cfg.collapsedCode = cloneBoolMapString(p.cfg.collapsedCode)
	// Clear only the bits actually rendered this pass; deferred bits survive.
	p.dirty &^= dirty
	return snap, true
}

// renderSync runs a synchronous render pass in unit tests where no background worker is running.
func (p *streamPipeline) renderSync(forceDirty paneMask) (renderDoneMsg, bool) {
	snap, ok := p.takeSnapshot(forceDirty)
	if !ok {
		return renderDoneMsg{}, false
	}
	return p.renderer.render(snap), true
}

// cachedChatBlock returns the cached rendered chat block (if any) for an entry ID at the
// current width/theme/expand settings. Used only by unit-test sync mirroring.
func (r *paneRenderer) cachedChatBlock(id uint64, chatW, themeGen int, expandTools bool) (string, bool) {
	if id == 0 {
		return "", false
	}
	w := max(20, chatW-1)
	key := entryCacheKey{
		id:          id,
		pane:        paneChat,
		width:       w,
		themeGen:    themeGen,
		expandTools: expandTools,
		streaming:   false,
	}
	c, ok := r.cache[key]
	return c.rendered, ok
}

func boolMapsEqualUint64(a, b map[uint64]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

func boolMapsEqualString(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

// start launches the lossless event-ingestion goroutine and the single-flight background
// render worker. Call the returned stop func when the Bubble Tea program exits.
func (p *streamPipeline) start(ctx context.Context, events <-chan core.Event, send func(tea.Msg)) func() {
	runCtx, cancel := context.WithCancel(ctx)
	p.mu.Lock()
	p.asyncRunning = true
	p.mu.Unlock()

	// Send directly from each worker to preserve message order. Bubble Tea v2.4.1 Send
	// selects on its program context, so cancellation during Run teardown unblocks it.
	// start is called from App.Init, after the program event loop has been initialized;
	// starting it before Run would block on Bubble Tea's unbuffered message channel.
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		p.renderLoop(runCtx, send)
	}()

	if events != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p.ingestLoop(runCtx, events, send)
		}()
	}

	var stopOnce sync.Once
	return func() {
		stopOnce.Do(func() {
			cancel()
			wg.Wait()
			p.mu.Lock()
			p.asyncRunning = false
			p.mu.Unlock()
		})
	}
}

// ingestLoop drains core.Engine.Events() continuously without blocking on Bubble Tea
// rendering. Every incoming event updates the lossless mutex-protected raw buffers in strict
// order and pokes triggerCh; non-delta control events are also forwarded to Bubble Tea via send().
func (p *streamPipeline) ingestLoop(ctx context.Context, events <-chan core.Event, send func(tea.Msg)) {
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-events:
			if !ok {
				return
			}
			forward := p.ingestCoreEvent(ev)
			if !forward {
				continue
			}
			select {
			case <-ctx.Done():
				return
			default:
				send(coreEventMsg{ev: ev, ok: true, preIngested: true})
			}
		}
	}
}

// renderLoop is the single-flight background renderer. Exactly one goroutine renders and
// dispatches frames so frames can never complete out of order and overwrite newer text.
func (p *streamPipeline) renderLoop(ctx context.Context, send func(tea.Msg)) {
	var timer *time.Timer
	for {
		select {
		case <-ctx.Done():
			if timer != nil {
				timer.Stop()
			}
			return
		case <-p.triggerCh:
		}

		snap, ok := p.takeSnapshot(0)
		if !ok {
			continue
		}
		frame := p.renderer.render(snap)
		select {
		case <-ctx.Done():
			if timer != nil {
				timer.Stop()
			}
			return
		default:
			send(frame)
		}

		// Frame pacing during active streaming: brief cooldown batches ~200 tok/s bursts
		// into ~45-60 fps frames without delaying idle/finalized renders.
		if snap.cfg.turnActive && p.cooldown > 0 {
			if timer == nil {
				timer = time.NewTimer(p.cooldown)
			} else {
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				timer.Reset(p.cooldown)
			}
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}
}
