package tui

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/LukeKvamme/ovalcode/internal/config"
	"github.com/LukeKvamme/ovalcode/internal/core"
	"github.com/LukeKvamme/ovalcode/internal/tools"
)

func newRendererTestApp(t *testing.T, width, height int) *App {
	t.Helper()
	cfg, err := config.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &stubEngine{cfg: cfg, events: make(chan core.Event, 2048), thinking: config.ThinkingAuto}
	app := NewApp(eng)
	app.Update(tea.WindowSizeMsg{Width: width, Height: height})
	return app
}

func rendererTestConfig(width int) renderConfig {
	return renderConfig{
		ready:            true,
		chatW:            width,
		thinkW:           36,
		toolsW:           36,
		railOpen:         true,
		showThinkingTile: true,
		showToolsTile:    true,
		theme:            defaultTheme(),
		themeGen:         1,
	}
}

func pipelineEntryText(entries []viewEntry, kind entryKind) string {
	var out strings.Builder
	for _, ent := range entries {
		if ent.kind == kind {
			out.WriteString(ent.text)
		}
	}
	return out.String()
}

func waitForRenderCondition(t *testing.T, timeout time.Duration, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("timed out waiting for render condition")
}

func TestStreamPipelineHighRateLosslessAndCoalesced(t *testing.T) {
	app := newRendererTestApp(t, 120, 32)
	app.showThinkingTile = true
	app.showToolsTile = true
	app.relayout()
	app.refreshViewport()
	app.pipeline.mu.Lock()
	app.pipeline.cooldown = 5 * time.Millisecond
	app.pipeline.mu.Unlock()

	const tokenCount = 500
	var wantThinking, wantText strings.Builder
	events := make(chan core.Event, tokenCount*2+4)
	messages := make(chan tea.Msg, 4096)
	stop := app.pipeline.start(context.Background(), events, func(msg tea.Msg) { messages <- msg })
	defer stop()

	events <- core.TurnStartedEvent{TurnID: 1}
	for i := 0; i < tokenCount; i++ {
		tok := fmt.Sprintf("T%04d ", i)
		wantThinking.WriteString(tok)
		events <- core.ThinkingDeltaEvent{Text: tok}
	}
	for i := 0; i < tokenCount; i++ {
		tok := fmt.Sprintf("W%04d ", i)
		wantText.WriteString(tok)
		events <- core.TextDeltaEvent{Text: tok}
	}
	events <- core.TurnFinishedEvent{TurnID: 1, StopReason: "stop"}

	var mu sync.Mutex
	frames := 0
	forwardedDeltas := 0
	sawTurnFinished := false
	consumerDone := make(chan struct{})
	go func() {
		defer close(consumerDone)
		for msg := range messages {
			mu.Lock()
			switch m := msg.(type) {
			case renderDoneMsg:
				frames++
				app.Update(m)
			case coreEventMsg:
				switch m.ev.(type) {
				case core.ThinkingDeltaEvent, core.TextDeltaEvent, core.ToolOutputChunkEvent:
					forwardedDeltas++
				}
				app.Update(m)
				if _, ok := m.ev.(core.TurnFinishedEvent); ok {
					sawTurnFinished = true
				}
			}
			mu.Unlock()
		}
	}()

	// TurnFinishedEvent and its final render frame travel on different workers. Wait until
	// the raw text is complete and at least one post-finish frame has been applied.
	waitForRenderCondition(t, 10*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		if !sawTurnFinished || frames == 0 {
			return false
		}
		entries := app.pipeline.snapshotViewEntries()
		return pipelineEntryText(entries, entryThinking) == wantThinking.String() &&
			pipelineEntryText(entries, entryAssistant) == wantText.String() &&
			strings.Contains(stripANSI(app.paneRaw["chat"]), "W0499") &&
			strings.Contains(stripANSI(app.paneRaw["thinking"]), "T0499")
	})
	close(events)
	stop()
	close(messages)
	<-consumerDone
	mu.Lock()
	defer mu.Unlock()

	entries := app.pipeline.snapshotViewEntries()
	if got := pipelineEntryText(entries, entryThinking); got != wantThinking.String() {
		t.Fatalf("thinking stream mismatch: got %d bytes, want %d", len(got), wantThinking.Len())
	}
	if got := pipelineEntryText(entries, entryAssistant); got != wantText.String() {
		t.Fatalf("assistant stream mismatch: got %d bytes, want %d", len(got), wantText.Len())
	}
	if forwardedDeltas != 0 {
		t.Fatalf("Bubble Tea received %d per-token delta messages; want zero", forwardedDeltas)
	}
	if frames == 0 || frames >= tokenCount*2 {
		t.Fatalf("render frames = %d; want batched frames below %d", frames, tokenCount*2)
	}
	plainChat := stripANSI(app.paneRaw["chat"])
	for _, token := range []string{"W0000", "W0250", "W0499"} {
		if !strings.Contains(plainChat, token) {
			t.Errorf("final chat frame is missing %s", token)
		}
	}
	plainThinking := stripANSI(app.paneRaw["thinking"])
	for _, token := range []string{"T0000", "T0250", "T0499"} {
		if !strings.Contains(plainThinking, token) {
			t.Errorf("final thinking frame is missing %s", token)
		}
	}
}

func TestPaneRendererRevisionCachingAndReset(t *testing.T) {
	p := newStreamPipeline(rendererTestConfig(100))
	for turn := 0; turn < 10; turn++ {
		p.addEntry(viewEntry{kind: entryUser, text: fmt.Sprintf("question %d", turn)})
		p.addEntry(viewEntry{kind: entryThinking, text: fmt.Sprintf("reasoning %d", turn)})
		p.addEntry(viewEntry{kind: entryTool, callID: fmt.Sprintf("call-%d", turn), toolName: "read_file", target: "sandbox"})
		p.ingestCoreEvent(core.ToolCallFinishedEvent{CallID: fmt.Sprintf("call-%d", turn), Name: "read_file", Target: tools.TargetSandbox})
		p.addEntry(viewEntry{kind: entryAssistant, text: fmt.Sprintf("answer %d\n```go\nfmt.Println(%d)\n```", turn, turn)})
	}
	p.ingestCoreEvent(core.TurnStartedEvent{TurnID: 11})
	p.ingestCoreEvent(core.TextDeltaEvent{Text: "active answer"})

	render := func() renderDoneMsg {
		frame, ok := p.renderSync(paneAll)
		if !ok {
			t.Fatal("expected a render frame")
		}
		return frame
	}
	render() // Populate finalized-entry cache.

	for i := 0; i < 20; i++ {
		p.ingestCoreEvent(core.TextDeltaEvent{Text: fmt.Sprintf(" delta-%02d", i)})
		beforeHits := p.renderer.cacheHits
		beforeMisses := p.renderer.cacheMisses
		render()
		hits := p.renderer.cacheHits - beforeHits
		misses := p.renderer.cacheMisses - beforeMisses
		if hits == 0 {
			t.Fatalf("frame %d reused no finalized entries", i)
		}
		// Only the active assistant tail is streaming in chat. Finalized entries in all
		// visible panes must be cache hits rather than repeated Markdown rendering.
		if misses > 1 {
			t.Fatalf("frame %d had %d cache misses; want at most the active chat tail", i, misses)
		}
	}

	oldCacheSize := len(p.renderer.cache)
	cfg := rendererTestConfig(80)
	p.updateConfig(cfg, 0)
	render()
	if len(p.renderer.cache) == 0 {
		t.Fatal("expected cache to be repopulated at the new width")
	}

	p.clearEntries()
	render()
	if len(p.renderer.cache) != 0 {
		t.Fatalf("cache retained %d blocks after entry reset; previous size %d", len(p.renderer.cache), oldCacheSize)
	}
}

func TestUpdateRejectsStaleRenderFrames(t *testing.T) {
	app := newRendererTestApp(t, 120, 30)
	app.setPaneContent("chat", "CURRENT")
	currentWidth := app.viewport.Width()
	currentVersion := app.lastRenderVersion

	app.applyRenderFrame(renderDoneMsg{
		version:  currentVersion + 10,
		themeGen: app.themeGen,
		hasChat:  true,
		chatW:    currentWidth - 1,
		chatOut:  "STALE_WIDE_FRAME",
	})
	if got := app.paneRaw["chat"]; got != "CURRENT" {
		t.Fatalf("stale-width frame replaced chat: %q", got)
	}

	app.applyRenderFrame(renderDoneMsg{
		version:  currentVersion + 20,
		themeGen: app.themeGen,
		hasChat:  true,
		chatW:    currentWidth,
		chatOut:  "CURRENT_VERSION",
	})
	app.applyRenderFrame(renderDoneMsg{
		version:  currentVersion + 19,
		themeGen: app.themeGen,
		hasChat:  true,
		chatW:    currentWidth,
		chatOut:  "STALE_VERSION",
	})
	app.applyRenderFrame(renderDoneMsg{
		version:  currentVersion + 21,
		themeGen: app.themeGen - 1,
		hasChat:  true,
		chatW:    currentWidth,
		chatOut:  "STALE_THEME",
	})
	if got := app.paneRaw["chat"]; got != "CURRENT_VERSION" {
		t.Fatalf("stale frame replaced chat: %q", got)
	}

	app.pipeline.clearEntries()
	newGeneration := app.pipeline.resetGeneration()
	app.applyRenderFrame(renderDoneMsg{
		version:  1,
		resetGen: newGeneration,
		themeGen: app.themeGen,
		hasChat:  true,
		chatW:    currentWidth,
		chatOut:  "NEW_SESSION",
	})
	app.applyRenderFrame(renderDoneMsg{
		version:  999,
		resetGen: newGeneration - 1,
		themeGen: app.themeGen,
		hasChat:  true,
		chatW:    currentWidth,
		chatOut:  "OLD_SESSION",
	})
	if got := app.paneRaw["chat"]; got != "NEW_SESSION" {
		t.Fatalf("old session frame replaced new session: %q", got)
	}
}

func TestDirtyPaneIsolationAndInlineThinkingCounter(t *testing.T) {
	t.Run("thinking tile visible", func(t *testing.T) {
		p := newStreamPipeline(rendererTestConfig(100))
		p.cfg.hideInlineThinking = true
		p.ingestCoreEvent(core.ThinkingDeltaEvent{Text: "reasoning"})
		frame, ok := p.renderSync(0)
		if !ok {
			t.Fatal("expected thinking frame")
		}
		if !frame.hasThinking || frame.hasChat || frame.hasTools {
			t.Fatalf("unexpected dirty panes: chat=%v thinking=%v tools=%v", frame.hasChat, frame.hasThinking, frame.hasTools)
		}

		p.ingestCoreEvent(core.TextDeltaEvent{Text: "answer"})
		frame, ok = p.renderSync(0)
		if !ok {
			t.Fatal("expected chat frame")
		}
		if !frame.hasChat || frame.hasThinking || frame.hasTools {
			t.Fatalf("unexpected dirty panes: chat=%v thinking=%v tools=%v", frame.hasChat, frame.hasThinking, frame.hasTools)
		}
	})

	t.Run("inline thinking counter remains live", func(t *testing.T) {
		cfg := rendererTestConfig(100)
		cfg.railOpen = false
		cfg.showThinkingTile = false
		cfg.showToolsTile = false
		p := newStreamPipeline(cfg)
		p.ingestCoreEvent(core.ThinkingDeltaEvent{Text: "abc"})
		first, ok := p.renderSync(0)
		if !ok || !first.hasChat || first.hasThinking {
			t.Fatalf("inline thinking should dirty chat only: %+v", first)
		}
		if !strings.Contains(stripANSI(first.chatOut), "thinking: 3 chars") {
			t.Fatalf("missing initial inline counter: %q", stripANSI(first.chatOut))
		}
		p.ingestCoreEvent(core.ThinkingDeltaEvent{Text: "defgh"})
		second, ok := p.renderSync(0)
		if !ok || !strings.Contains(stripANSI(second.chatOut), "thinking: 8 chars") {
			t.Fatalf("inline counter did not advance: %q", stripANSI(second.chatOut))
		}
	})
}

func TestSelectionDragDefersOnlyHeldPane(t *testing.T) {
	app := newRendererTestApp(t, 120, 30)
	app.setPaneContent("chat", "FROZEN_CHAT")
	app.setPaneContent("thinking", "FROZEN_THINKING")
	app.sel = textSelection{pane: "chat", active: true, dragged: true}
	app.syncPipelineSelectionHold()

	version := app.lastRenderVersion + 1
	app.applyRenderFrame(renderDoneMsg{
		version:     version,
		resetGen:    app.pipeline.resetGeneration(),
		themeGen:    app.themeGen,
		hasChat:     true,
		chatW:       app.viewport.Width(),
		chatOut:     "MOVING_CHAT",
		hasThinking: true,
		thinkW:      app.thinkingVP.Width(),
		thinkOut:    "UPDATED_THINKING",
	})
	app.showThinkingTile = true
	// Apply once more now that the tile is visible; chat must remain frozen in both cases.
	app.applyRenderFrame(renderDoneMsg{
		version:     version + 1,
		resetGen:    app.pipeline.resetGeneration(),
		themeGen:    app.themeGen,
		hasChat:     true,
		chatW:       app.viewport.Width(),
		chatOut:     "MOVING_CHAT_AGAIN",
		hasThinking: true,
		thinkW:      app.thinkingVP.Width(),
		thinkOut:    "UPDATED_THINKING",
	})
	if got := app.paneRaw["chat"]; got != "FROZEN_CHAT" {
		t.Fatalf("dragged chat content moved: %q", got)
	}
	if got := app.paneRaw["thinking"]; got != "UPDATED_THINKING" {
		t.Fatalf("unheld thinking pane did not update: %q", got)
	}

	app.sel = textSelection{}
	app.syncPipelineSelectionHold()
	frame, ok := app.pipeline.renderSync(0)
	if !ok || !frame.hasChat {
		t.Fatalf("release did not schedule deferred chat repaint: %+v, ok=%v", frame, ok)
	}
}

func TestSoftWrapDisabledAndPaneLinesFitWidth(t *testing.T) {
	app := newRendererTestApp(t, 100, 30)
	if app.viewport.SoftWrap || app.thinkingVP.SoftWrap || app.toolsVP.SoftWrap || app.helpVP.SoftWrap {
		t.Fatal("all streaming viewports must disable SoftWrap")
	}

	longWord := strings.Repeat("X", 180)
	app.entries = []viewEntry{
		{kind: entryUser, text: "A user prompt with " + longWord},
		{kind: entryThinking, text: "thinking prose " + strings.Repeat("word ", 50)},
		{kind: entryTool, toolName: "bash", target: "sandbox", args: longWord, text: "tool output " + longWord, running: true},
		{kind: entryAssistant, text: "# Heading\n\nProse " + longWord + "\n\n```go\n" + longWord + "\n```\n\n| A | B |\n|---|---|\n| " + longWord + " | cell |"},
		{kind: entryInfo, text: longWord},
		{kind: entryWarning, text: longWord},
		{kind: entryError, text: longWord},
	}
	app.expandTools = true
	app.showThinkingTile = true
	app.showToolsTile = true
	app.relayout()
	app.refreshViewport()

	assertPaneWidth := func(name, content string, width int) {
		t.Helper()
		for i, line := range strings.Split(content, "\n") {
			if got := lipgloss.Width(line); got > width {
				t.Errorf("%s line %d width %d exceeds viewport %d: %q", name, i, got, width, stripANSI(line))
			}
		}
	}
	assertPaneWidth("chat", app.paneRaw["chat"], app.viewport.Width())
	assertPaneWidth("thinking", app.paneRaw["thinking"], app.thinkingVP.Width())
	assertPaneWidth("tools", app.paneRaw["tools"], app.toolsVP.Width())

	for tab := range helpTabNames {
		app.helpOpen = true
		app.helpTab = tab
		app.relayout()
		app.refreshHelpContent()
		assertPaneWidth(fmt.Sprintf("help tab %d", tab), app.paneRaw["help"], app.helpVP.Width())
	}
}

func TestRelayoutUpdatesPipelineWidth(t *testing.T) {
	app := newRendererTestApp(t, 120, 30)
	app.showThinkingTile = true
	app.refreshViewport()
	before := app.pipeline.cfg.chatW
	app.openSettings()
	if app.pipeline.cfg.chatW != app.viewport.Width() {
		t.Fatalf("pipeline chat width %d does not match viewport %d after openSettings", app.pipeline.cfg.chatW, app.viewport.Width())
	}
	if app.pipeline.cfg.chatW == before {
		t.Fatal("test layout did not change chat width")
	}
	app.closeSettings()
	if app.pipeline.cfg.chatW != app.viewport.Width() {
		t.Fatalf("pipeline chat width %d does not match viewport %d after closeSettings", app.pipeline.cfg.chatW, app.viewport.Width())
	}
}

func TestRunAsyncCopyCommandIsLossless(t *testing.T) {
	app := newRendererTestApp(t, 120, 30)
	events := make(chan core.Event, 16)
	messages := make(chan tea.Msg, 64)
	consumerDone := make(chan struct{})
	go func() {
		defer close(consumerDone)
		for range messages {
		}
	}()
	stop := app.pipeline.start(context.Background(), events, func(msg tea.Msg) { messages <- msg })
	defer stop()

	const markdown = "Before:\n```go\nfmt.Println(\"exact\")\n```\nAfter."
	events <- core.TurnStartedEvent{TurnID: 1}
	for _, part := range []string{"Before:", "\n```go\n", "fmt.Println(", "\"exact\")", "\n```", "\nAfter."} {
		events <- core.TextDeltaEvent{Text: part}
	}
	events <- core.TurnFinishedEvent{TurnID: 1, StopReason: "stop"}

	waitForRenderCondition(t, 5*time.Second, func() bool {
		entries := app.pipeline.snapshotViewEntries()
		return pipelineEntryText(entries, entryAssistant) == markdown
	})

	var copied string
	app.clipboardFn = func(s string) error { copied = s; return nil }
	app.handleCopyCommand("")
	if copied != markdown {
		t.Fatalf("/copy mismatch:\n got %q\nwant %q", copied, markdown)
	}
	app.handleCopyCommand("code")
	if copied != "fmt.Println(\"exact\")" {
		t.Fatalf("/copy code mismatch: %q", copied)
	}

	// Keep the message channel drained until shutdown so direct ordered sends cannot block.
	stop()
	close(messages)
	select {
	case <-consumerDone:
	case <-time.After(2 * time.Second):
		t.Fatal("pipeline shutdown blocked")
	}
}

func TestAsyncConfigUsesCurrentUIThinkingLevel(t *testing.T) {
	p := newStreamPipeline(rendererTestConfig(100))
	messages := make(chan tea.Msg, 16)
	stop := p.start(context.Background(), nil, func(msg tea.Msg) { messages <- msg })
	defer stop()

	p.ingestCoreEvent(core.ThinkingChangedEvent{Level: config.ThinkingHigh})
	cfg := rendererTestConfig(100)
	cfg.thinkingLevel = config.ThinkingLow
	p.updateConfig(cfg, 0)
	if got := p.cfg.thinkingLevel; got != config.ThinkingLow {
		t.Fatalf("stale ingestion state overwrote current UI thinking level: got %q", got)
	}
}

func TestPipelineStopIsIdempotent(t *testing.T) {
	p := newStreamPipeline(rendererTestConfig(80))
	events := make(chan core.Event)
	stop := p.start(context.Background(), events, func(tea.Msg) {})
	stop()
	stop()
}

func TestHeadlessBubbleTeaPipelineStartupAndShutdown(t *testing.T) {
	app := newRendererTestApp(t, 100, 30)
	events := make(chan core.Event, 16)
	prog := tea.NewProgram(app, tea.WithInput(nil), tea.WithOutput(io.Discard), tea.WithoutRenderer())
	app.pipelineEvents = events
	app.pipelineSend = prog.Send

	runDone := make(chan error, 1)
	go func() {
		defer app.stopRenderPipeline()
		_, err := prog.Run()
		runDone <- err
	}()

	events <- core.SessionReadyEvent{SessionID: "headless", Workspace: t.TempDir(), Mode: "direct"}
	events <- core.TurnStartedEvent{TurnID: 1}
	events <- core.TextDeltaEvent{Text: "headless answer"}
	events <- core.TurnFinishedEvent{TurnID: 1, StopReason: "stop"}
	waitForRenderCondition(t, 5*time.Second, func() bool {
		return pipelineEntryText(app.pipeline.snapshotViewEntries(), entryAssistant) == "headless answer"
	})
	prog.Send(tea.Quit())

	select {
	case err := <-runDone:
		if err != nil {
			t.Fatalf("headless program failed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("headless Bubble Tea program deadlocked during startup or shutdown")
	}
}

func TestPipelineConcurrentConfigAndIngest(t *testing.T) {
	p := newStreamPipeline(rendererTestConfig(100))
	messages := make(chan tea.Msg, 128)
	consumerDone := make(chan struct{})
	go func() {
		defer close(consumerDone)
		for range messages {
		}
	}()
	events := make(chan core.Event, 128)
	stop := p.start(context.Background(), events, func(msg tea.Msg) { messages <- msg })

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			events <- core.TextDeltaEvent{Text: fmt.Sprintf("token-%03d ", i)}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			cfg := rendererTestConfig(80 + i%40)
			p.updateConfig(cfg, 0)
		}
	}()
	wg.Wait()
	close(events)
	stop()
	close(messages)
	<-consumerDone
}
