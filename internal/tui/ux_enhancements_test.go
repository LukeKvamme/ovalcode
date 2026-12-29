package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	uv "github.com/charmbracelet/ultraviolet"

	"github.com/LukeKvamme/ovalcode/internal/config"
	"github.com/LukeKvamme/ovalcode/internal/core"
	"github.com/LukeKvamme/ovalcode/internal/sandbox"
)

func TestFooterPrefillToGeneratingPhaseAndTimer(t *testing.T) {
	cfg, err := config.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &stubEngine{cfg: cfg, events: make(chan core.Event, 4)}
	app := NewApp(eng)
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	app.nowFn = func() time.Time { return now }
	app.Update(tea.WindowSizeMsg{Width: 140, Height: 30})

	app.handleCoreEvent(core.TurnStartedEvent{}, false)
	now = now.Add(14 * time.Second)
	footer := stripANSI(app.renderFooter())
	if !strings.Contains(footer, "Prefilling… 14s") {
		t.Fatalf("expected footer to show prefill phase & 14s elapsed, got %q", footer)
	}
	if !strings.Contains(footer, "Ctrl+C stop") {
		t.Fatalf("expected footer hint to lead with 'Ctrl+C stop' during active turn, got %q", footer)
	}

	// First token flips phase to Generating… and preserves elapsed timer.
	app.handleCoreEvent(core.ThinkingDeltaEvent{Text: "hmm"}, false)
	now = now.Add(61 * time.Second) // 75s total -> 1m15s
	footer = stripANSI(app.renderFooter())
	if !strings.Contains(footer, "Generating… 1m15s") {
		t.Fatalf("expected footer to show generating phase & 1m15s elapsed, got %q", footer)
	}

	// Turn finish resets back to Idle.
	app.handleCoreEvent(core.TurnFinishedEvent{}, false)
	footer = stripANSI(app.renderFooter())
	if !strings.Contains(footer, "Idle") || strings.Contains(footer, "Generating") || strings.Contains(footer, "Prefilling") {
		t.Fatalf("expected footer back to Idle after TurnFinishedEvent, got %q", footer)
	}
}

func TestStreamPipelinePropagatesTurnHasOutput(t *testing.T) {
	p := newStreamPipeline(renderConfig{
		ready:  true,
		chatW:  80,
		thinkW: 40,
		toolsW: 40,
		theme:  defaultTheme(),
	})

	p.ingestCoreEvent(core.TurnStartedEvent{})
	frame, ok := p.renderSync(0)
	if !ok {
		t.Fatal("expected initial render frame on TurnStartedEvent")
	}
	if frame.turnHasOutput {
		t.Fatal("expected turnHasOutput=false before first token")
	}

	p.ingestCoreEvent(core.TextDeltaEvent{Text: "hello"})
	frame, ok = p.renderSync(0)
	if !ok {
		t.Fatal("expected render frame on TextDeltaEvent")
	}
	if !frame.turnHasOutput {
		t.Fatal("expected turnHasOutput=true after first token")
	}

	p.ingestCoreEvent(core.TurnFinishedEvent{})
	frame, ok = p.renderSync(0)
	if !ok {
		t.Fatal("expected render frame on TurnFinishedEvent")
	}
	if frame.turnHasOutput {
		t.Fatal("expected turnHasOutput reset to false on TurnFinishedEvent")
	}
}

func TestFooterContextPressureColorCoding(t *testing.T) {
	cfg, err := config.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Settings.Sessions.AutoCompactPercent = 0
	eng := &stubEngine{cfg: cfg, events: make(chan core.Event, 4)}
	app := NewApp(eng)
	app.Update(tea.WindowSizeMsg{Width: 140, Height: 30})
	app.contextLimit = 10000

	// Below 70%: plain (no warnBanner/errBanner wrapping around ctx text).
	app.contextUsed = 5000
	plain := app.renderFooter()
	ctxPlain := "5.0k/10k (50%)"
	if !strings.Contains(plain, ctxPlain) {
		t.Fatalf("expected unstyled context string %q in footer %q", ctxPlain, plain)
	}

	// 75%: yellow warnBanner + non-color '!' cue.
	app.contextUsed = 7500
	warn := app.renderFooter()
	wantWarn := app.theme.warnBanner.Render("7.5k/10k (75%)!")
	if !strings.Contains(warn, wantWarn) {
		t.Fatalf("expected warn-styled context string in footer %q", warn)
	}

	// 90%: red errBanner + non-color '!!' cue.
	app.contextUsed = 9000
	crit := app.renderFooter()
	wantCrit := app.theme.errBanner.Render("9.0k/10k (90%)!!")
	if !strings.Contains(crit, wantCrit) {
		t.Fatalf("expected err-styled context string in footer %q", crit)
	}

	// Custom auto-compact threshold (65%) shifts warn/err down accordingly.
	cfg.Settings.Sessions.AutoCompactPercent = 65
	app.contextUsed = 6000 // 60% >= 65-10 -> warn
	if !strings.Contains(app.renderFooter(), app.theme.warnBanner.Render("6.0k/10k (60%)!")) {
		t.Fatalf("expected warn-styled context string near auto-compact threshold")
	}
	app.contextUsed = 6500 // 65% >= 65 -> err
	if !strings.Contains(app.renderFooter(), app.theme.errBanner.Render("6.5k/10k (65%)!!")) {
		t.Fatalf("expected err-styled context string at auto-compact threshold")
	}
}

func TestHeaderPriorityTruncationPreservesModelAndEffort(t *testing.T) {
	cfg, err := config.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &stubEngine{cfg: cfg, events: make(chan core.Event, 4)}
	app := NewApp(eng)
	app.branch = "feat/very-long-branch-name-for-testing"
	app.ahead = 3
	app.behind = 2
	app.dirtyTree = true
	app.sandboxBackend = sandbox.BackendBwrap
	app.sandboxStatus = "running"
	app.networkMode = config.NetworkPolicyDenyAll
	app.modelName = "qwen2.5-coder-32b-instruct-q4_k_m"
	app.thinkingLevel = "high"
	app.Update(tea.WindowSizeMsg{Width: 80, Height: 24})

	hdr := app.renderHeader()
	plain := stripANSI(hdr)
	if !strings.Contains(plain, "effort:high") {
		t.Fatalf("expected effort pill preserved at 80 cols, got %q", plain)
	}
	if !strings.Contains(plain, "qwen2.5") {
		t.Fatalf("expected model name preserved at 80 cols, got %q", plain)
	}
	if lipgloss.Width(hdr) > 80 {
		t.Fatalf("expected header width <= 80, got %d (%q)", lipgloss.Width(hdr), plain)
	}

	// Unsandboxed warning must stay visible even when narrow.
	app.sandboxBackend = sandbox.BackendNone
	app.sandboxStatus = "unsandboxed"
	app.Update(tea.WindowSizeMsg{Width: 64, Height: 24})
	unsbxPlain := stripANSI(app.renderHeader())
	if !strings.Contains(unsbxPlain, "UNSANDBOXED") && !strings.Contains(unsbxPlain, "NO-SBX") {
		t.Fatalf("expected unsandboxed warning retained at 64 cols, got %q", unsbxPlain)
	}
	if !strings.Contains(unsbxPlain, "effort:high") {
		t.Fatalf("expected effort pill retained alongside unsandboxed warning at 64 cols, got %q", unsbxPlain)
	}
}

func TestHeaderUsesAvailableModelWidthWithoutPaintingUnusedColumns(t *testing.T) {
	cfg, err := config.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	app := NewApp(&stubEngine{cfg: cfg, events: make(chan core.Event, 4)})
	app.theme, _ = LoadTheme("", "catppuccin-mocha")
	app.branch = "feat/very-long-branch-name-for-testing"
	app.sandboxBackend = sandbox.BackendBwrap
	app.sandboxStatus = "running"
	app.networkMode = config.NetworkPolicyDenyAll
	const model = "qwen2.5-coder-32b-instruct-q4_k_m"
	app.modelName = model
	app.thinkingLevel = "max"
	app.Update(tea.WindowSizeMsg{Width: 160, Height: 24})

	hdr := app.renderHeader()
	plain := stripANSI(hdr)
	if !strings.Contains(plain, model) {
		t.Fatalf("expected full model name at 160 cols, got %q", plain)
	}
	if !strings.Contains(plain, "effort:max") {
		t.Fatalf("expected effort pill preserved at 160 cols, got %q", plain)
	}
	if lipgloss.Width(hdr) > 160 {
		t.Fatalf("expected header width <= 160, got %d (%q)", lipgloss.Width(hdr), plain)
	}

	// The header must not paint its background over columns beyond its content.
	// This keeps the effort pill's background from appearing to bleed rightward.
	contentWidth := lipgloss.Width(hdr)
	buf := uv.NewScreenBuffer(160, 1)
	uv.NewStyledString(hdr).Draw(buf, buf.Bounds())
	pillBG := app.theme.effortPill.GetBackground()
	for x := contentWidth; x < buf.Width(); x++ {
		cell := buf.CellAt(x, 0)
		if cell != nil && cell.Style.Bg != nil {
			t.Fatalf("header painted unused column %d with background %v; content width=%d", x, cell.Style.Bg, contentWidth)
		}
	}
	pillStart := strings.Index(plain, "effort:max")
	if pillStart < 0 {
		t.Fatal("effort pill missing from plain header")
	}
	pillStart = lipgloss.Width(plain[:pillStart])
	for x := pillStart; x < pillStart+len("effort:max"); x++ {
		cell := buf.CellAt(x, 0)
		if cell == nil || cell.Style.Bg == nil {
			t.Fatalf("expected effort text cell %d to retain its background", x)
		}
		r1, g1, b1, _ := cell.Style.Bg.RGBA()
		r2, g2, b2, _ := pillBG.RGBA()
		if r1 != r2 || g1 != g2 || b1 != b2 {
			t.Fatalf("effort text cell %d has background %v, want %v", x, cell.Style.Bg, pillBG)
		}
	}
}

func TestFooterPriorityTruncationPreservesToastAndState(t *testing.T) {
	cfg, err := config.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &stubEngine{cfg: cfg, events: make(chan core.Event, 4)}
	app := NewApp(eng)
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	app.nowFn = func() time.Time { return now }
	app.totalInput = 123400
	app.totalOutput = 8400
	app.totalCacheRead = 50000
	app.contextUsed = 18000
	app.contextLimit = 32000
	app.lastTTFT = 12400 * time.Millisecond
	app.lastGenTPS = 24
	app.turnActive = true
	app.turnStartedAt = now.Add(-14 * time.Second)
	app.toastMsg = "✓ Copied 1.2k chars"
	app.Update(tea.WindowSizeMsg{Width: 72, Height: 24})

	ftr := app.renderFooter()
	plain := stripANSI(ftr)
	if !strings.Contains(plain, "✓ Copied 1.2k chars") {
		t.Fatalf("expected toast preserved at 72 cols, got %q", plain)
	}
	if !strings.Contains(plain, "Prefilling… 14s") {
		t.Fatalf("expected active phase/timer preserved at 72 cols, got %q", plain)
	}
	if lipgloss.Width(ftr) > 72 {
		t.Fatalf("expected footer width <= 72, got %d (%q)", lipgloss.Width(ftr), plain)
	}

	// Without toast at narrow width, idle hint drops before active phase or context %.
	app.toastMsg = ""
	app.Update(tea.WindowSizeMsg{Width: 64, Height: 24})
	plain = stripANSI(app.renderFooter())
	if !strings.Contains(plain, "Prefilling… 14s") {
		t.Fatalf("expected active phase/timer preserved without toast at 64 cols, got %q", plain)
	}
	if !strings.Contains(plain, "18.0k/32k (56%)") {
		t.Fatalf("expected context usage preserved without toast at 64 cols, got %q", plain)
	}
}

func TestFooterChatScrollIndicatorAndJumpToBottom(t *testing.T) {
	cfg, err := config.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &stubEngine{cfg: cfg, events: make(chan core.Event, 4)}
	app := NewApp(eng)
	app.Update(tea.WindowSizeMsg{Width: 120, Height: 20})

	var lines []string
	for i := range 80 {
		lines = append(lines, strings.Repeat("x", 10)+" line "+string(rune('0'+i%10)))
	}
	app.setPaneContent("chat", strings.Join(lines, "\n"))
	app.viewport.GotoTop()
	app.followBottom = false

	// Idle scrolled-up shows percent badge and Alt+End hint.
	plain := stripANSI(app.renderFooter())
	if !strings.Contains(plain, "↓ ") || !strings.Contains(plain, "%") {
		t.Fatalf("expected scrolled-up indicator in footer, got %q", plain)
	}
	if !strings.Contains(plain, "Alt+End bottom") {
		t.Fatalf("expected Alt+End bottom hint when scrolled up, got %q", plain)
	}

	// While streaming, badge switches to "↓ live %".
	app.turnActive = true
	plain = stripANSI(app.renderFooter())
	if !strings.Contains(plain, "↓ live ") {
		t.Fatalf("expected '↓ live' indicator while streaming off bottom, got %q", plain)
	}

	// Alt+End snaps to bottom and clears detached badge even when composer has draft text.
	app.composer.SetValue("draft prompt")
	app.Update(tea.KeyPressMsg{Code: tea.KeyEnd, Mod: tea.ModAlt})
	if !app.followBottom || !app.viewport.AtBottom() {
		t.Fatalf("expected Alt+End to jump to bottom and re-enable followBottom")
	}
	plain = stripANSI(app.renderFooter())
	if strings.Contains(plain, "↓ live") || strings.Contains(plain, "Alt+End bottom") {
		t.Fatalf("expected detached indicator cleared at bottom, got %q", plain)
	}

	// Plain End jumps to bottom only when composer is empty.
	app.viewport.GotoTop()
	app.followBottom = false
	app.composer.SetValue("keep editing")
	app.Update(tea.KeyPressMsg{Code: tea.KeyEnd})
	if app.followBottom {
		t.Fatalf("expected plain End not to hijack chat scroll when composer is non-empty")
	}
	app.composer.Reset()
	app.Update(tea.KeyPressMsg{Code: tea.KeyEnd})
	if !app.followBottom || !app.viewport.AtBottom() {
		t.Fatalf("expected plain End on empty composer to jump to bottom")
	}
}

func TestGitTabBarFitsSingleLineAtNarrowWidths(t *testing.T) {
	cfg, err := config.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &stubEngine{cfg: cfg, events: make(chan core.Event, 4)}
	app := NewApp(eng)

	for _, innerW := range []int{60, 44, 36, 26} {
		bar := app.renderGitTabBar(innerW)
		if h := lipgloss.Height(bar); h != 1 {
			t.Errorf("innerW=%d: expected 1-line git tab bar, got height %d (%q)", innerW, h, stripANSI(bar))
		}
		if w := lipgloss.Width(bar); w > innerW {
			t.Errorf("innerW=%d: expected git tab bar width <= %d, got %d (%q)", innerW, innerW, w, stripANSI(bar))
		}
	}

	wide := stripANSI(app.renderGitTabBar(48))
	if !strings.Contains(wide, "Worktrees") || !strings.Contains(wide, "History") {
		t.Errorf("expected full tab labels at innerW=48, got %q", wide)
	}
	narrow := stripANSI(app.renderGitTabBar(36))
	if !strings.Contains(narrow, "Chg") || !strings.Contains(narrow, "Hist") {
		t.Errorf("expected compact tab labels at innerW=36, got %q", narrow)
	}
}

func TestComposerAutoGrowsAndShrinks(t *testing.T) {
	cfg, err := config.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &stubEngine{cfg: cfg, events: make(chan core.Event, 4)}
	app := NewApp(eng)
	app.Update(tea.WindowSizeMsg{Width: 100, Height: 32})

	baseVP := app.viewport.Height()
	if app.lastComposerHeight != 3 {
		t.Fatalf("expected initial composer height 3, got %d", app.lastComposerHeight)
	}

	// 6 lines grows composer to 6 rows and shrinks viewport by 3 rows.
	app.composer.SetValue("l1\nl2\nl3\nl4\nl5\nl6")
	app.syncComposerHeight()
	if app.lastComposerHeight != 6 {
		t.Fatalf("expected composer height 6 for 6 lines, got %d", app.lastComposerHeight)
	}
	if app.viewport.Height() != baseVP-3 {
		t.Fatalf("expected viewport height %d after growing composer, got %d", baseVP-3, app.viewport.Height())
	}

	// 20 lines caps at min(8, 32/4) == 8.
	app.composer.SetValue(strings.Repeat("line\n", 20))
	app.syncComposerHeight()
	if app.lastComposerHeight != 8 {
		t.Fatalf("expected composer height capped at 8, got %d", app.lastComposerHeight)
	}

	// Resetting shrinks back to 3 rows and restores viewport height.
	app.composer.Reset()
	app.syncComposerHeight()
	if app.lastComposerHeight != 3 || app.viewport.Height() != baseVP {
		t.Fatalf("expected composer height 3 & vp %d after reset, got %d & %d", baseVP, app.lastComposerHeight, app.viewport.Height())
	}
}

func TestGitDiffRerendersOnResize(t *testing.T) {
	cfg, err := config.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &stubEngine{cfg: cfg, events: make(chan core.Event, 4)}
	app := NewApp(eng)
	app.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	app.gitOpen = true
	app.relayout()

	longDiff := "diff --git a/a.go b/a.go\n+ " + strings.Repeat("word ", 25) + "\n"
	m, _ := app.Update(gitDiffLoadedMsg{title: "a.go", diff: longDiff})
	app = m.(*App)
	origW := app.gitDiffWidth
	origView := app.gitDiffVP.View()

	app.Update(tea.WindowSizeMsg{Width: 80, Height: 30})
	if app.gitDiffWidth >= origW {
		t.Fatalf("expected gitDiffWidth to shrink on resize (was %d, now %d)", origW, app.gitDiffWidth)
	}
	if app.gitDiffVP.View() == origView {
		t.Fatalf("expected open git diff content to re-render at new width %d", app.gitDiffWidth)
	}
}

func TestSettingsStatusCapsHeightAndCustomBoxSelectors(t *testing.T) {
	globalDir := t.TempDir()
	themesDir := ThemesDir(globalDir)
	if err := os.MkdirAll(themesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	custom := `{
		"name": "box-split",
		"extends": "tokyo-night",
		"overrides": {
			"models.box": { "border_fg": "#00ff00" },
			"settings.box": { "border_fg": "#ff0000" }
		}
	}`
	if err := os.WriteFile(filepath.Join(themesDir, "box-split.json"), []byte(custom), 0o644); err != nil {
		t.Fatal(err)
	}

	th, _ := LoadTheme(globalDir, "box-split")
	if th.modelPickerBox.GetBorderTopForeground() == th.helpBox.GetBorderTopForeground() {
		t.Errorf("expected models.box override to differ from help.box")
	}
	if th.settingsBox.GetBorderTopForeground() == th.helpBox.GetBorderTopForeground() {
		t.Errorf("expected settings.box override to differ from help.box")
	}

	cfg := &config.Resolved{
		GlobalDir:    globalDir,
		WorkspaceDir: t.TempDir(),
		Settings:     config.StarterSettings(),
	}
	eng := &stubEngine{cfg: cfg, events: make(chan core.Event, 4)}
	app := NewApp(eng)
	app.Update(tea.WindowSizeMsg{Width: 96, Height: 22})
	app.openSettings()
	app.settingsMsg = "✖ " + strings.Repeat("very long error message\nwith newlines ", 6)
	panel := app.renderSettingsPanel(app.rightRailWidth(), app.viewport.Height())
	if lipgloss.Height(panel) > app.viewport.Height() {
		t.Fatalf("expected settings panel height <= %d even with long statusMsg, got %d", app.viewport.Height(), lipgloss.Height(panel))
	}
}
