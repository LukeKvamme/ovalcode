package tui

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/LukeKvamme/ovalcode/internal/config"
	"github.com/LukeKvamme/ovalcode/internal/core"
)

func TestPromptHistoryPreservesDraftAndCaret(t *testing.T) {
	cfg, err := config.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &stubEngine{cfg: cfg, events: make(chan core.Event, 4)}
	app := NewApp(eng)
	app.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	app.recordHistorySubmit("first command")
	app.recordHistorySubmit("second command")

	// User is editing a multi-line draft with caret on line 0, col 4.
	app.composer.SetValue("fix foo\nkeep bar")
	app.syncComposerHeight()
	moveComposerCaret(&app.composer, 0, 4)
	if app.composer.Line() != 0 || app.composer.Column() != 4 {
		t.Fatalf("setup caret mismatch: line=%d col=%d", app.composer.Line(), app.composer.Column())
	}

	// First Up saves draft and recalls second command.
	if !app.navigateHistoryUp() {
		t.Fatal("expected navigateHistoryUp to recall second command")
	}
	if app.composer.Value() != "second command" {
		t.Fatalf("expected 'second command', got %q", app.composer.Value())
	}

	// Temporary edit on recalled entry survives navigating Up and back Down.
	app.composer.SetValue("second command edited")
	if !app.navigateHistoryUp() {
		t.Fatal("expected navigateHistoryUp to recall first command")
	}
	if app.composer.Value() != "first command" {
		t.Fatalf("expected 'first command', got %q", app.composer.Value())
	}
	if !app.navigateHistoryDown() {
		t.Fatal("expected navigateHistoryDown to return to edited second command")
	}
	if app.composer.Value() != "second command edited" {
		t.Fatalf("expected edited recall preserved, got %q", app.composer.Value())
	}

	// Moving Down past newest recalled prompt restores exact untouched draft and caret!
	if !app.navigateHistoryDown() {
		t.Fatal("expected navigateHistoryDown to restore draft")
	}
	if app.composer.Value() != "fix foo\nkeep bar" {
		t.Fatalf("expected original draft restored, got %q", app.composer.Value())
	}
	if app.composer.Line() != 0 || app.composer.Column() != 4 {
		t.Fatalf("expected restored caret (0,4), got (%d,%d)", app.composer.Line(), app.composer.Column())
	}
	if app.historyNav.active {
		t.Fatal("expected historyNav.active reset after returning to draft")
	}
}

func TestLongRunningToolFeedbackAndTickStopsWhenIdle(t *testing.T) {
	now := time.Date(2026, 12, 28, 20, 0, 0, 0, time.UTC)
	cfg := renderConfig{
		ready:  true,
		chatW:  90,
		thinkW: 40,
		toolsW: 48,
		theme:  defaultTheme(),
	}
	p := newStreamPipeline(cfg)
	p.nowFn = func() time.Time { return now }

	p.ingestCoreEvent(core.ToolCallStartedEvent{
		CallID:      "t1",
		Name:        "run_command",
		Target:      "sandbox",
		ArgsPreview: "make test",
	})
	now = now.Add(5 * time.Second)
	frame, ok := p.renderSync(paneChat | paneTools)
	if !ok {
		t.Fatal("expected render frame for running tool")
	}
	chatPlain := stripANSI(frame.chatOut)
	if !strings.Contains(chatPlain, "⋯ running 5s (waiting for output…)") {
		t.Fatalf("expected silent running tool indicator, got:\n%s", chatPlain)
	}
	if frame.toolElapsed != 5*time.Second {
		t.Fatalf("expected frame.toolElapsed=5s, got %s", frame.toolElapsed)
	}

	// Once output arrives, drop "(waiting for output…)" while keeping elapsed time.
	p.ingestCoreEvent(core.ToolOutputChunkEvent{CallID: "t1", Data: "ok pkg"})
	cfg.expandTools = true
	p.updateConfig(cfg, paneChat|paneTools)
	frame, ok = p.renderSync(paneChat | paneTools)
	if !ok {
		t.Fatal("expected render frame after output chunk")
	}
	if strings.Contains(stripANSI(frame.chatOut), "waiting for output") {
		t.Fatalf("did not expect waiting-for-output notice once output arrived:\n%s", stripANSI(frame.chatOut))
	}
	if !strings.Contains(stripANSI(frame.chatOut), "⋯ running 5s") {
		t.Fatalf("expected elapsed time retained while running:\n%s", stripANSI(frame.chatOut))
	}

	// Completing the tool clears toolRunning so toolTickMsg stops rescheduling.
	p.ingestCoreEvent(core.ToolCallFinishedEvent{CallID: "t1", Duration: 5200 * time.Millisecond})
	frame, ok = p.renderSync(paneChat | paneTools)
	if !ok || frame.toolRunning {
		t.Fatalf("expected toolRunning=false after finish, frame=%+v", frame)
	}

	appCfg, err := config.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &stubEngine{cfg: appCfg, events: make(chan core.Event, 4)}
	app := NewApp(eng)
	app.toolTickActive = true
	app.renderedToolRun = false
	_, cmd := app.Update(toolTickMsg{})
	if cmd != nil || app.toolTickActive {
		t.Fatalf("expected toolTickMsg to stop ticking when no tool is running (cmd=%v, active=%v)", cmd, app.toolTickActive)
	}
}

func TestPerTurnTelemetrySummaryAndCompactionGuard(t *testing.T) {
	cfg, err := config.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &stubEngine{cfg: cfg, events: make(chan core.Event, 4)}
	app := NewApp(eng)
	now := time.Date(2026, 12, 28, 20, 0, 0, 0, time.UTC)
	app.nowFn = func() time.Time { return now }
	app.modelName = "qwen2.5-coder:14b"
	app.thinkingLevel = "high"
	app.totalInput = 1000
	app.totalOutput = 200
	app.totalCacheRead = 200
	app.totalCostUSD = 0.01
	app.Update(tea.WindowSizeMsg{Width: 120, Height: 30})

	app.handleCoreEvent(core.TurnStartedEvent{}, false)
	app.handleCoreEvent(core.ToolCallStartedEvent{CallID: "c1", Name: "read_file", Target: "sandbox"}, false)
	app.handleCoreEvent(core.ToolCallStartedEvent{CallID: "c2", Name: "edit_file", Target: "sandbox"}, false)
	app.handleCoreEvent(core.UsageUpdatedEvent{
		TotalInputTokens:  3400,
		TotalOutputTokens: 840,
		TotalCacheRead:    1200,
		TotalCostUSD:      0.0142,
		Estimated:         true,
	}, false)
	now = now.Add(14 * time.Second)
	app.handleCoreEvent(core.TurnFinishedEvent{}, false)

	var summary string
	for _, ent := range app.currentEntriesSnapshot() {
		if ent.kind == entryTurnSummary {
			summary = ent.text
		}
	}
	for _, want := range []string{"14s", "qwen2.5-coder:14b", "effort:high", "2 tools", "↑~2.4k ↓640", "R41%", "~$0.0042"} {
		if !strings.Contains(summary, want) {
			t.Errorf("expected turn summary to contain %q, got %q", want, summary)
		}
	}
	// /copy helpers ignore entryTurnSummary.
	if got := extractFullTranscript(app.currentEntriesSnapshot()); strings.Contains(got, "qwen2.5-coder:14b") {
		t.Errorf("expected extractFullTranscript to omit turn summary, got %q", got)
	}

	// Compaction/reset mid-turn clamps negative deltas to zero.
	app.handleCoreEvent(core.TurnStartedEvent{}, false)
	app.handleCoreEvent(core.UsageUpdatedEvent{
		TotalInputTokens:  0,
		TotalOutputTokens: 0,
		TotalCacheRead:    0,
		TotalCostUSD:      0,
	}, false)
	now = now.Add(2 * time.Second)
	app.handleCoreEvent(core.TurnFinishedEvent{}, false)
	entries := app.currentEntriesSnapshot()
	last := entries[len(entries)-1]
	if last.kind != entryTurnSummary || strings.Contains(last.text, "↑") || strings.Contains(last.text, "$") {
		t.Fatalf("expected zeroed token/cost deltas after mid-turn reset, got %+v", last)
	}
}
