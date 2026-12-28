package core

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LukeKvamme/ovalcode/internal/config"
	"github.com/LukeKvamme/ovalcode/internal/llm"
	"github.com/LukeKvamme/ovalcode/internal/sandbox"
	"github.com/LukeKvamme/ovalcode/internal/session"
	"github.com/LukeKvamme/ovalcode/internal/tools"
)

type scriptedProvider struct {
	mu      sync.Mutex
	profile config.ModelProfile
	turns   [][]llm.StreamEvent
	seen    []llm.ChatRequest
}

func (p *scriptedProvider) Name() string                 { return "scripted" }
func (p *scriptedProvider) Profile() config.ModelProfile { return p.profile }

func (p *scriptedProvider) Stream(_ context.Context, req llm.ChatRequest) (<-chan llm.StreamEvent, error) {
	p.mu.Lock()
	idx := len(p.seen)
	p.seen = append(p.seen, req)
	var script []llm.StreamEvent
	if idx < len(p.turns) {
		script = p.turns[idx]
	} else {
		script = []llm.StreamEvent{{Type: llm.EventTextDelta, Text: "Compacted summary."}, {Type: llm.EventDone, StopReason: "stop"}}
	}
	p.mu.Unlock()

	ch := make(chan llm.StreamEvent, len(script))
	for _, ev := range script {
		ch <- ev
	}
	close(ch)
	return ch, nil
}

func TestEngineUnlimitedToolStepsByDefault(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	globalDir := t.TempDir()
	ws := t.TempDir()
	s := config.StarterSettings()
	s.DefaultModel = "test-model"
	s.Models = map[string]config.ModelProfile{
		"test-model": {
			Dialect:       config.DialectOpenAICompat,
			BaseURL:       "http://localhost:9999/v1",
			Model:         "test-llm",
			ContextWindow: 1000000,
		},
	}
	if _, err := config.SaveGlobalSettings(globalDir, s); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(globalDir, ws)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Settings.Tools.MaxStepsPerTurn != 0 {
		t.Fatalf("default MaxStepsPerTurn = %d, want 0 (unlimited)", cfg.Settings.Tools.MaxStepsPerTurn)
	}

	const toolSteps = 40 // Must pass the old hard-coded limit of 32.
	turns := make([][]llm.StreamEvent, 0, toolSteps+1)
	for i := 0; i < toolSteps; i++ {
		turns = append(turns, []llm.StreamEvent{
			{Type: llm.EventToolCall, ToolCall: &llm.ToolCall{
				ID:        fmt.Sprintf("call-%d", i),
				Name:      "bash",
				Arguments: json.RawMessage(`{"command":"true"}`),
			}},
			{Type: llm.EventDone, StopReason: "tool_calls"},
		})
	}
	turns = append(turns, []llm.StreamEvent{
		{Type: llm.EventTextDelta, Text: "Finished all tool steps."},
		{Type: llm.EventDone, StopReason: "stop"},
	})
	scripted := &scriptedProvider{profile: cfg.Settings.Models["test-model"], turns: turns}
	eng, err := NewEngine(Options{
		Config:          cfg,
		SandboxProvider: sandbox.NewMockProvider(),
		LLMFactory: func(string, config.ModelProfile) (llm.Provider, error) {
			return scripted, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if eng.opts.MaxStepsPerTurn != 0 {
		t.Fatalf("engine MaxStepsPerTurn = %d, want unlimited", eng.opts.MaxStepsPerTurn)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()
	<-eng.Events() // SessionReadyEvent

	if err := eng.SendMessage("Run more than 32 tool steps"); err != nil {
		t.Fatal(err)
	}
	toolsFinished := 0
	for ev := range eng.Events() {
		switch e := ev.(type) {
		case ToolCallFinishedEvent:
			toolsFinished++
		case WarningEvent:
			if e.Code == "max_steps" {
				t.Fatalf("unexpected max_steps cutoff: %s", e.Message)
			}
		case TurnFinishedEvent:
			if e.StopReason != "stop" {
				t.Fatalf("StopReason = %q, want stop", e.StopReason)
			}
			goto done
		}
	}
done:
	if toolsFinished != toolSteps {
		t.Fatalf("executed %d tool calls, want %d", toolsFinished, toolSteps)
	}
	if len(scripted.seen) != toolSteps+1 {
		t.Fatalf("LLM calls = %d, want %d", len(scripted.seen), toolSteps+1)
	}
}

func TestEngineConfiguredMaxStepsStillStopsTurn(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	globalDir := t.TempDir()
	ws := t.TempDir()
	s := config.StarterSettings()
	s.DefaultModel = "test-model"
	s.Tools.MaxStepsPerTurn = 2
	s.Models = map[string]config.ModelProfile{
		"test-model": {Dialect: config.DialectOpenAICompat, BaseURL: "http://localhost:9999/v1", Model: "test-llm"},
	}
	if _, err := config.SaveGlobalSettings(globalDir, s); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(globalDir, ws)
	if err != nil {
		t.Fatal(err)
	}
	toolTurn := []llm.StreamEvent{
		{Type: llm.EventToolCall, ToolCall: &llm.ToolCall{ID: "call", Name: "bash", Arguments: json.RawMessage(`{"command":"true"}`)}},
		{Type: llm.EventDone, StopReason: "tool_calls"},
	}
	scripted := &scriptedProvider{
		profile: cfg.Settings.Models["test-model"],
		turns:   [][]llm.StreamEvent{toolTurn, toolTurn},
	}
	eng, err := NewEngine(Options{
		Config:          cfg,
		SandboxProvider: sandbox.NewMockProvider(),
		LLMFactory: func(string, config.ModelProfile) (llm.Provider, error) {
			return scripted, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if eng.opts.MaxStepsPerTurn != 2 {
		t.Fatalf("engine MaxStepsPerTurn = %d, want configured limit 2", eng.opts.MaxStepsPerTurn)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()
	<-eng.Events()
	if err := eng.SendMessage("stop at configured cap"); err != nil {
		t.Fatal(err)
	}
	for ev := range eng.Events() {
		if e, ok := ev.(TurnFinishedEvent); ok {
			if e.StopReason != "max_steps" {
				t.Fatalf("StopReason = %q, want max_steps", e.StopReason)
			}
			return
		}
	}
	t.Fatal("turn did not finish")
}

func TestEngineMultiStepToolLoopAndResume(t *testing.T) {
	ctx := context.Background()
	globalDir := t.TempDir()
	ws := t.TempDir()

	cfg, err := config.Load(globalDir, ws)
	if err != nil {
		t.Fatal(err)
	}

	mockSandbox := sandbox.NewMockProvider()
	scripted := &scriptedProvider{
		profile: config.ModelProfile{
			Dialect:       config.DialectOllama,
			Model:         "test-model",
			ContextWindow: 16384,
		},
		turns: [][]llm.StreamEvent{
			// Turn 1, Step 1: emit thinking, write a file, AND make a malformed unknown tool call to test self-correction.
			{
				{Type: llm.EventThinkingDelta, Thinking: "Writing greeting.txt..."},
				{Type: llm.EventToolCall, ToolCall: &llm.ToolCall{
					ID:        "tc1",
					Name:      "write_file",
					Arguments: json.RawMessage(`{"path":"greeting.txt","content":"hello from ovalcode\n"}`),
				}},
				{Type: llm.EventToolCall, ToolCall: &llm.ToolCall{
					ID:        "tc2",
					Name:      "nonexistent_tool",
					Arguments: json.RawMessage(`{}`),
				}},
				{Type: llm.EventUsage, Usage: &llm.Usage{PromptTokens: 150, CompletionTokens: 40}},
				{Type: llm.EventDone, StopReason: "tool_calls"},
			},
			// Turn 1, Step 2: verify file via bash and answer user.
			{
				{Type: llm.EventToolCall, ToolCall: &llm.ToolCall{
					ID:        "tc3",
					Name:      "bash",
					Arguments: json.RawMessage(`{"command":"cat greeting.txt"}`),
				}},
				{Type: llm.EventDone, StopReason: "tool_calls"},
			},
			// Turn 1, Step 3: final response.
			{
				{Type: llm.EventTextDelta, Text: "Created and verified greeting.txt!"},
				{Type: llm.EventUsage, Usage: &llm.Usage{PromptTokens: 250, CompletionTokens: 12}},
				{Type: llm.EventDone, StopReason: "stop"},
			},
		},
	}

	eng, err := NewEngine(Options{
		Config:          cfg,
		SandboxProvider: mockSandbox,
		LLMFactory: func(string, config.ModelProfile) (llm.Provider, error) {
			return scripted, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}

	if err := eng.SendMessage("Create greeting.txt and verify it"); err != nil {
		t.Fatal(err)
	}

	var (
		readySeen     bool
		assistantText strings.Builder
		toolFinished  int
		sawToolChunk  bool
		sawErrorTool  bool
		turnDone      bool
	)

	timeout := time.After(5 * time.Second)
	for !turnDone {
		select {
		case ev := <-eng.Events():
			switch e := ev.(type) {
			case SessionReadyEvent:
				readySeen = true
			case TextDeltaEvent:
				assistantText.WriteString(e.Text)
			case ToolOutputChunkEvent:
				if strings.Contains(e.Data, "hello from ovalcode") {
					sawToolChunk = true
				}
			case ToolCallFinishedEvent:
				toolFinished++
				if e.Name == "nonexistent_tool" && e.IsError {
					sawErrorTool = true
				}
			case TurnFinishedEvent:
				turnDone = true
			case ErrorEvent:
				t.Fatalf("unexpected engine ErrorEvent: %s", e.Message)
			}
		case <-timeout:
			t.Fatal("timed out waiting for TurnFinishedEvent")
		}
	}

	if !readySeen {
		t.Error("did not receive SessionReadyEvent")
	}
	if toolFinished != 3 {
		t.Errorf("toolFinished = %d, want 3", toolFinished)
	}
	if !sawToolChunk {
		t.Error("expected streaming ToolOutputChunkEvent from bash")
	}
	if !sawErrorTool {
		t.Error("expected graceful IsError result for unknown tool")
	}
	if assistantText.String() != "Created and verified greeting.txt!" {
		t.Errorf("assistantText = %q", assistantText.String())
	}

	// Verify file written in the active workspace.
	gotBytes, err := os.ReadFile(filepath.Join(ws, "greeting.txt"))
	if err != nil || strings.TrimSpace(string(gotBytes)) != "hello from ovalcode" {
		t.Fatalf("greeting.txt = (%q, %v)", string(gotBytes), err)
	}

	// Test Compaction.
	if err := eng.CompactHistory(ctx); err != nil {
		t.Fatalf("CompactHistory() error: %v", err)
	}

	_, sessionPath, _ := eng.SessionInfo()
	if err := eng.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown() error: %v", err)
	}

	// Resume from the JSONL file and verify compaction replay works.
	eng2, err := NewEngine(Options{
		Config:            cfg,
		SandboxProvider:   mockSandbox,
		ResumeSessionPath: sessionPath,
		LLMFactory: func(string, config.ModelProfile) (llm.Provider, error) {
			return scripted, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng2.Start(ctx); err != nil {
		t.Fatal(err)
	}
	ev := <-eng2.Events()
	ready, ok := ev.(SessionReadyEvent)
	if !ok {
		t.Fatalf("expected SessionReadyEvent first, got %T", ev)
	}
	if len(ready.ResumedMessages) == 0 || ready.ResumedMessages[0].Kind != "compaction" {
		t.Fatalf("expected compacted history item on resume, got %+v", ready.ResumedMessages)
	}

	// Verify ListSessions & live SwitchSession (creating a fresh session then switching back to sessionPath).
	if err := eng2.ClearHistory(); err != nil {
		t.Fatal(err)
	}
	sessions, err := eng2.ListSessions()
	if err != nil || len(sessions) < 2 {
		t.Fatalf("expected >= 2 sessions after ClearHistory, got %d err=%v", len(sessions), err)
	}
	if err := eng2.SwitchSession(sessionPath); err != nil {
		t.Fatalf("SwitchSession() error: %v", err)
	}
	var switched *SessionSwitchedEvent
	deadline := time.After(2 * time.Second)
	for switched == nil {
		select {
		case ev := <-eng2.Events():
			if s, ok := ev.(SessionSwitchedEvent); ok {
				switched = &s
			}
		case <-deadline:
			t.Fatal("timed out waiting for SessionSwitchedEvent")
		}
	}
	if switched.SessionPath != sessionPath || switched.Totals.InputTokens == 0 {
		t.Fatalf("unexpected SessionSwitchedEvent: %+v", switched)
	}

	if err := eng2.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestEngineMultiProviderDiscoveryAndDefaults(t *testing.T) {
	ctx := context.Background()
	globalDir := t.TempDir()
	ws := t.TempDir()

	// Mock cloud API (OpenRouter) + mock local inference server (oMLX)
	orSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/models" {
			_, _ = w.Write([]byte(`{"data":[{"id":"meta/muse-ember-1.1","context_length":1000000},{"id":"anthropic/claude-sonnet-4","context_length":200000}]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer orSrv.Close()

	omlxSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"data":[{"id":"qwen3-coder-30b-mlx","context_length":65536},{"id":"gemma-4-27b-mlx"}]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer omlxSrv.Close()

	settings := config.StarterSettings()
	settings.DefaultModel = "openrouter"
	settings.Models = map[string]config.ModelProfile{
		"openrouter": {
			Dialect: config.DialectOpenAICompat,
			BaseURL: orSrv.URL + "/api/v1",
			APIKey:  "sk-or-test",
			Model:   "meta/muse-ember-1.1",
		},
		"local-omlx": {
			Dialect:       config.DialectOpenAICompat,
			BaseURL:       omlxSrv.URL + "/v1",
			Model:         "qwen3-coder-30b-mlx",
			ContextWindow: 65536,
		},
	}
	if _, err := config.SaveGlobalSettings(globalDir, settings); err != nil {
		t.Fatal(err)
	}

	cfg, err := config.Load(globalDir, ws)
	if err != nil {
		t.Fatal(err)
	}
	eng, err := NewEngine(Options{
		Config:          cfg,
		SandboxProvider: sandbox.NewMockProvider(),
	})
	if err != nil {
		t.Fatal(err)
	}

	cat, err := eng.DiscoverAllModels(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(cat.Entries) != 4 {
		t.Fatalf("expected 4 combined models across openrouter + local-omlx, got %d: %+v", len(cat.Entries), cat.Entries)
	}

	// Session-only model switch must NOT modify settings.json!
	if err := eng.SelectModel("local-omlx", "gemma-4-27b-mlx"); err != nil {
		t.Fatal(err)
	}
	reloaded, err := config.Load(globalDir, ws)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Settings.DefaultModel != "openrouter" {
		t.Fatalf("SelectModel unexpectedly changed saved default_model to %q", reloaded.Settings.DefaultModel)
	}

	// Explicitly saving default model + default effort writes to ~/.oval/settings.json!
	if err := eng.SetThinking(config.ThinkingHigh); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.SaveDefaults(); err != nil {
		t.Fatal(err)
	}

	reloaded2, err := config.Load(globalDir, ws)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded2.Settings.DefaultModel != "local-omlx" {
		t.Fatalf("expected default_model=local-omlx, got %q", reloaded2.Settings.DefaultModel)
	}
	p, ok := reloaded2.Model("local-omlx")
	if !ok || p.Model != "gemma-4-27b-mlx" || p.Thinking != config.ThinkingHigh {
		t.Fatalf("unexpected persisted defaults on local-omlx: %+v", p)
	}

	// Test SetAutoResume, SetAutoCompactPercent, SetUIPrefs, and SetSandboxNetwork persistence.
	if err := eng.SetAutoResume(true); err != nil {
		t.Fatal(err)
	}
	if err := eng.SetAutoCompactPercent(70); err != nil {
		t.Fatal(err)
	}
	if err := eng.SetAutoCompactPercent(5); err == nil {
		t.Fatal("expected SetAutoCompactPercent(5) to fail validation")
	}
	if err := eng.SetUIPrefs(true, false); err != nil {
		t.Fatal(err)
	}
	if err := eng.SetSandboxNetwork(config.NetworkPolicyAllowAll); err != nil {
		t.Fatal(err)
	}

	reloaded3, err := config.Load(globalDir, ws)
	if err != nil {
		t.Fatal(err)
	}
	if !reloaded3.Settings.Sessions.AutoResume {
		t.Errorf("expected sessions.auto_resume=true")
	}
	if reloaded3.Settings.Sessions.AutoCompactPercent != 70 {
		t.Errorf("expected sessions.auto_compact_percent=70, got %d", reloaded3.Settings.Sessions.AutoCompactPercent)
	}
	if !reloaded3.Settings.UI.ShowThinking || reloaded3.Settings.UI.ShowTools {
		t.Errorf("unexpected persisted UI prefs: %+v", reloaded3.Settings.UI)
	}
	if reloaded3.Settings.Sandbox.Network.DefaultPolicy != config.NetworkPolicyAllowAll {
		t.Errorf("expected sandbox.network.default_policy=allow_all, got %q", reloaded3.Settings.Sandbox.Network.DefaultPolicy)
	}
}

func TestEngineAutoCompactAfterTurn(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	globalDir := t.TempDir()
	ws := t.TempDir()

	s := config.StarterSettings()
	s.DefaultModel = "test-model"
	s.Models = map[string]config.ModelProfile{
		"test-model": {
			Dialect:       config.DialectOpenAICompat,
			BaseURL:       "http://localhost:9999/v1",
			Model:         "test-llm",
			ContextWindow: 1000,
		},
	}
	s.Sessions.AutoCompactPercent = 70
	if _, err := config.SaveGlobalSettings(globalDir, s); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(globalDir, ws)
	if err != nil {
		t.Fatal(err)
	}

	scripted := &scriptedProvider{
		profile: cfg.Settings.Models["test-model"],
		turns: [][]llm.StreamEvent{
			// Turn 1: 600 / 1000 (60% < 70%) -> should NOT auto-compact.
			{
				{Type: llm.EventTextDelta, Text: "First answer."},
				{Type: llm.EventUsage, Usage: &llm.Usage{PromptTokens: 500, CompletionTokens: 100}},
				{Type: llm.EventDone, StopReason: "stop"},
			},
			// Turn 2: 750 / 1000 (75% >= 70%) -> SHOULD auto-compact right after turn ends!
			{
				{Type: llm.EventTextDelta, Text: "Second answer pushing context over 70%."},
				{Type: llm.EventUsage, Usage: &llm.Usage{PromptTokens: 650, CompletionTokens: 100}},
				{Type: llm.EventDone, StopReason: "stop"},
			},
			// Step 3 (triggered automatically by auto-compact): summarization response.
			{
				{Type: llm.EventTextDelta, Text: "Concise auto-compacted summary."},
				{Type: llm.EventUsage, Usage: &llm.Usage{PromptTokens: 200, CompletionTokens: 40}},
				{Type: llm.EventDone, StopReason: "stop"},
			},
		},
	}

	eng, err := NewEngine(Options{
		Config:          cfg,
		SandboxProvider: sandbox.NewMockProvider(),
		LLMFactory: func(string, config.ModelProfile) (llm.Provider, error) {
			return scripted, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(ctx) }()

	// Drain SessionReadyEvent.
	if ev := <-eng.Events(); ev == nil {
		t.Fatal("expected SessionReadyEvent")
	}

	// Turn 1: below 70% threshold.
	if err := eng.SendMessage("Hello turn 1"); err != nil {
		t.Fatal(err)
	}
	for ev := range eng.Events() {
		if ce, ok := ev.(CompactionEvent); ok {
			t.Fatalf("unexpected auto-compaction on Turn 1 below threshold: %+v", ce)
		}
		if _, ok := ev.(TurnFinishedEvent); ok {
			break
		}
	}

	// Turn 2: 75% >= 70% threshold -> expect automatic CompactionEvent before TurnFinishedEvent.
	if err := eng.SendMessage("Now push context past 70%"); err != nil {
		t.Fatal(err)
	}
	var gotComp *CompactionEvent
	var lastUsage *UsageUpdatedEvent
	for ev := range eng.Events() {
		switch e := ev.(type) {
		case CompactionEvent:
			cp := e
			gotComp = &cp
		case UsageUpdatedEvent:
			u := e
			lastUsage = &u
		case TurnFinishedEvent:
			goto doneTurn2
		}
	}
doneTurn2:
	if gotComp == nil {
		t.Fatal("expected automatic CompactionEvent after Turn 2 hit 75% >= 70%")
	}
	if !gotComp.Auto || gotComp.TriggerPercent != 75 || gotComp.ThresholdPercent != 70 {
		t.Errorf("unexpected auto CompactionEvent metadata: %+v", *gotComp)
	}
	if !strings.Contains(gotComp.Summary, "Concise auto-compacted summary.") {
		t.Errorf("unexpected summary text: %q", gotComp.Summary)
	}
	if lastUsage == nil || lastUsage.ContextUsed >= 750 {
		t.Errorf("expected post-compaction UsageUpdatedEvent with reduced context, got %+v", lastUsage)
	}

	// Verify compaction record was persisted to JSONL.
	_, sessionPath, _ := eng.SessionInfo()
	recs, err := session.ReadAll(sessionPath)
	if err != nil {
		t.Fatal(err)
	}
	foundComp := false
	for _, r := range recs {
		if r.Type == session.TypeCompaction && strings.Contains(r.Summary, "Concise auto-compacted summary.") {
			foundComp = true
		}
	}
	if !foundComp {
		t.Errorf("expected TypeCompaction record in JSONL transcript")
	}
}

func TestEngineAutoCompactAfterToolOutput(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	globalDir := t.TempDir()
	ws := t.TempDir()
	s := config.StarterSettings()
	s.DefaultModel = "test-model"
	s.Sessions.AutoCompactPercent = 85
	s.Models = map[string]config.ModelProfile{
		"test-model": {
			Dialect: config.DialectOpenAICompat, BaseURL: "http://localhost:9999/v1",
			Model: "test-llm", ContextWindow: 1000,
		},
	}
	if _, err := config.SaveGlobalSettings(globalDir, s); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(globalDir, ws)
	if err != nil {
		t.Fatal(err)
	}

	// The provider reports 80%, then the tool returns enough output to reach 92%.
	// Compaction must happen before the next agent request, not only after the turn.
	scripted := &scriptedProvider{
		profile: cfg.Settings.Models["test-model"],
		turns: [][]llm.StreamEvent{
			{
				{Type: llm.EventToolCall, ToolCall: &llm.ToolCall{
					ID: "large-output", Name: "bash", Arguments: json.RawMessage(`{"command":"printf '%0480d' 0"}`),
				}},
				{Type: llm.EventUsage, Usage: &llm.Usage{PromptTokens: 790, CompletionTokens: 10}},
				{Type: llm.EventDone, StopReason: "tool_calls"},
			},
			{
				{Type: llm.EventTextDelta, Text: "Summary after large tool output."},
				{Type: llm.EventDone, StopReason: "stop"},
			},
			{
				{Type: llm.EventTextDelta, Text: "Continued after compaction."},
				{Type: llm.EventDone, StopReason: "stop"},
			},
		},
	}
	eng, err := NewEngine(Options{
		Config: cfg, SandboxProvider: sandbox.NewMockProvider(),
		LLMFactory: func(string, config.ModelProfile) (llm.Provider, error) { return scripted, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()
	<-eng.Events()

	// 480 bytes / 4 = 120 estimated tokens: 800 + 120 = 920 / 1000 = 92%.

	if err := eng.SendMessage("produce a large tool result"); err != nil {
		t.Fatal(err)
	}
	var compaction *CompactionEvent
	for ev := range eng.Events() {
		switch e := ev.(type) {
		case CompactionEvent:
			cp := e
			compaction = &cp
		case WarningEvent:
			if e.Code == "auto_compact_failed" {
				t.Fatalf("auto-compaction failed: %s", e.Message)
			}
		case TurnFinishedEvent:
			goto finished
		}
	}
finished:
	if compaction == nil {
		t.Fatal("expected auto-compaction after tool output reached 92% with an 85% threshold")
	}
	if compaction.TriggerPercent < 85 || compaction.ThresholdPercent != 85 {
		t.Fatalf("unexpected compaction metadata: %+v", *compaction)
	}
	if len(scripted.seen) != 3 {
		t.Fatalf("LLM requests = %d, want tool step + compaction + continued step", len(scripted.seen))
	}
	compReq := scripted.seen[1]
	if compReq.Thinking != config.ThinkingOff {
		t.Errorf("compaction Thinking = %q, want off", compReq.Thinking)
	}
	wantBudget := compactionOutputBudget(1000, 920, compactionMaxTokens)
	if compReq.MaxTokens != wantBudget {
		t.Errorf("compaction MaxTokens = %d, want context-bounded %d", compReq.MaxTokens, wantBudget)
	}
	continued := scripted.seen[2]
	if len(continued.Messages) == 0 || !strings.HasPrefix(continued.Messages[0].Content, "[Earlier conversation summary]") {
		t.Fatalf("continued request did not start with compaction summary: %+v", continued.Messages)
	}
	for _, msg := range continued.Messages {
		if msg.Role == llm.RoleTool {
			t.Fatalf("retained orphaned tool result after mid-turn compaction: %+v", continued.Messages)
		}
	}

	// Reopening the JSONL session must reconstruct the same compacted history.
	_, sessionPath, _ := eng.SessionInfo()
	records, err := session.ReadAll(sessionPath)
	if err != nil {
		t.Fatal(err)
	}
	replayed, _ := replayRecords(records)
	eng.mu.Lock()
	live := append([]llm.Message(nil), eng.messages...)
	eng.mu.Unlock()
	if len(replayed) != len(live) {
		t.Fatalf("replayed message count = %d, live = %d\nreplayed: %+v\nlive: %+v", len(replayed), len(live), replayed, live)
	}
	for i := range live {
		if replayed[i].Role != live[i].Role || replayed[i].Content != live[i].Content {
			t.Fatalf("replayed message %d differs:\nreplayed: %+v\nlive: %+v", i, replayed[i], live[i])
		}
	}
}

func TestCompactHistoryDisablesThinkingAndRetriesTruncation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	globalDir := t.TempDir()
	ws := t.TempDir()
	s := config.StarterSettings()
	s.DefaultModel = "test-model"
	s.Models = map[string]config.ModelProfile{
		"test-model": {
			Dialect: config.DialectOpenAICompat, BaseURL: "http://localhost:9999/v1",
			Model: "reasoning-model", ContextWindow: 20000,
		},
	}
	if _, err := config.SaveGlobalSettings(globalDir, s); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(globalDir, ws)
	if err != nil {
		t.Fatal(err)
	}
	scripted := &scriptedProvider{
		profile: cfg.Settings.Models["test-model"],
		turns: [][]llm.StreamEvent{
			{
				{Type: llm.EventThinkingDelta, Thinking: "reasoning consumed the output budget"},
				{Type: llm.EventUsage, Usage: &llm.Usage{PromptTokens: 100, CompletionTokens: 50, CostUSD: 0.01}},
				{Type: llm.EventDone, StopReason: "length"},
			},
			{
				{Type: llm.EventTextDelta, Text: "Visible summary after retry."},
				{Type: llm.EventUsage, Usage: &llm.Usage{PromptTokens: 200, CompletionTokens: 25, CostUSD: 0.02}},
				{Type: llm.EventDone, StopReason: "stop"},
			},
		},
	}
	eng, err := NewEngine(Options{
		Config: cfg, SandboxProvider: sandbox.NewMockProvider(),
		LLMFactory: func(string, config.ModelProfile) (llm.Provider, error) { return scripted, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()
	<-eng.Events()
	eng.mu.Lock()
	eng.messages = []llm.Message{
		{Role: llm.RoleUser, Content: "first request"},
		{Role: llm.RoleAssistant, Content: "first answer"},
	}
	eng.mu.Unlock()

	if err := eng.CompactHistory(ctx); err != nil {
		t.Fatalf("CompactHistory() error after truncated first response: %v", err)
	}
	if len(scripted.seen) != 2 {
		t.Fatalf("compaction requests = %d, want initial request + retry", len(scripted.seen))
	}
	for i, req := range scripted.seen {
		if req.Thinking != config.ThinkingOff {
			t.Errorf("request %d Thinking = %q, want off", i, req.Thinking)
		}
		if len(req.Tools) != 0 {
			t.Errorf("request %d unexpectedly exposed tools to compaction", i)
		}
	}
	if scripted.seen[0].MaxTokens != compactionMaxTokens || scripted.seen[1].MaxTokens != compactionMaxTokens*2 {
		t.Fatalf("unexpected compaction token budgets: %d then %d", scripted.seen[0].MaxTokens, scripted.seen[1].MaxTokens)
	}
	eng.mu.Lock()
	messages := append([]llm.Message(nil), eng.messages...)
	eng.mu.Unlock()
	if len(messages) != 1 || !strings.Contains(messages[0].Content, "Visible summary after retry.") {
		t.Fatalf("compaction did not install retry summary: %+v", messages)
	}
	eng.mu.Lock()
	totalInput, totalOutput, totalCost := eng.totalInput, eng.totalOutput, eng.totalCostUSD
	eng.mu.Unlock()
	if totalInput != 300 || totalOutput != 75 || totalCost != 0.03 {
		t.Fatalf("retry usage not fully accounted: input=%d output=%d cost=%f", totalInput, totalOutput, totalCost)
	}
}

func TestCompactionOutputBudgetReservesContext(t *testing.T) {
	if got := compactionOutputBudget(0, 0, compactionMaxTokens); got != compactionMaxTokens {
		t.Fatalf("unbounded context budget = %d, want %d", got, compactionMaxTokens)
	}
	if got := compactionOutputBudget(10000, 4000, compactionMaxTokens); got != compactionMaxTokens {
		t.Fatalf("available context budget = %d, want %d", got, compactionMaxTokens)
	}
	if got := compactionOutputBudget(10000, 5000, compactionMaxTokens); got != 3976 {
		t.Fatalf("reserved context budget = %d, want 3976", got)
	}
	if got := compactionOutputBudget(10000, 8000, compactionMaxTokens); got != 976 {
		t.Fatalf("remaining context budget = %d, want 976", got)
	}
	if got := compactionOutputBudget(1000, 1000, compactionMaxTokens); got != 1 {
		t.Fatalf("full context budget = %d, want minimum 1", got)
	}
}

func TestReplayRecordsPreservesCompactionTail(t *testing.T) {
	records := []session.Record{
		{Type: session.TypeMessage, Role: "user", Content: "old request"},
		{Type: session.TypeMessage, Role: "assistant", Content: "old answer"},
		{Type: session.TypeMessage, Role: "user", Content: "current request"},
		{Type: session.TypeMessage, Role: "assistant", ToolCalls: []session.ToolCallRecord{{ID: "c1", Name: "bash"}}},
		{Type: session.TypeToolResult, CallID: "c1", Name: "bash", Content: "large result"},
		{Type: session.TypeCompaction, Summary: "mid-turn summary"},
		{Type: session.TypeMessage, Role: "assistant", Content: "continued answer"},
	}
	msgs, items := replayRecords(records)
	if len(msgs) != 2 || !strings.Contains(msgs[0].Content, "mid-turn summary") || msgs[1].Content != "continued answer" {
		t.Fatalf("unexpected replayed messages: %+v", msgs)
	}
	if len(items) != 2 || items[0].Kind != "compaction" || items[1].Text != "continued answer" {
		t.Fatalf("unexpected replayed display items: %+v", items)
	}

	// A retained tail must also survive replay, not just a fully summarized history.
	records = []session.Record{
		{Type: session.TypeMessage, Role: "user", Content: strings.Repeat("first request ", 100)},
		{Type: session.TypeMessage, Role: "assistant", Content: strings.Repeat("first answer ", 100)},
		{Type: session.TypeMessage, Role: "user", Content: strings.Repeat("second request ", 100)},
		{Type: session.TypeMessage, Role: "assistant", Content: strings.Repeat("second answer ", 100)},
		{Type: session.TypeMessage, Role: "user", Content: "keep this request"},
		{Type: session.TypeMessage, Role: "assistant", Content: "keep this answer"},
		{Type: session.TypeCompaction, Summary: "first turn summary"},
	}
	msgs, items = replayRecords(records)
	if len(msgs) != 3 || msgs[1].Content != "keep this request" || msgs[2].Content != "keep this answer" {
		t.Fatalf("retained tail was lost during replay: %+v", msgs)
	}
	if len(items) != 3 || items[1].Text != "keep this request" || items[2].Text != "keep this answer" {
		t.Fatalf("retained display tail was lost during replay: %+v", items)
	}

	// Repeated compactions must compose in record order. Compare replay with the
	// exact split produced from the same live messages at the second checkpoint.
	liveBeforeSecond := append([]llm.Message(nil), msgs...)
	liveBeforeSecond = append(liveBeforeSecond,
		llm.Message{Role: llm.RoleUser, Content: strings.Repeat("later request ", 100)},
		llm.Message{Role: llm.RoleAssistant, Content: strings.Repeat("later answer ", 100)},
	)
	_, wantTail := chooseCompactionSplit(liveBeforeSecond)
	records = append(records,
		session.Record{Type: session.TypeMessage, Role: "user", Content: strings.Repeat("later request ", 100)},
		session.Record{Type: session.TypeMessage, Role: "assistant", Content: strings.Repeat("later answer ", 100)},
		session.Record{Type: session.TypeCompaction, Summary: "second summary"},
		session.Record{Type: session.TypeMessage, Role: "assistant", Content: "final answer"},
	)
	msgs, items = replayRecords(records)
	wantLen := 1 + len(wantTail) + 1
	if len(msgs) != wantLen || !strings.Contains(msgs[0].Content, "second summary") || msgs[len(msgs)-1].Content != "final answer" {
		t.Fatalf("unexpected messages after repeated compaction: got %+v, want tail %+v", msgs, wantTail)
	}
	for i := range wantTail {
		if msgs[i+1].Role != wantTail[i].Role || msgs[i+1].Content != wantTail[i].Content {
			t.Fatalf("repeated compaction tail mismatch at %d: got %+v want %+v", i, msgs[i+1], wantTail[i])
		}
	}
	if len(items) == 0 || items[len(items)-1].Text != "final answer" {
		t.Fatalf("unexpected display items after repeated compaction: %+v", items)
	}
}

func TestChooseCompactionSplitNeverOrphansToolRole(t *testing.T) {
	msgs := []llm.Message{
		{Role: llm.RoleUser, Content: "inspect repo"},
		{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: "c1", Name: "bash"}}},
		{Role: llm.RoleTool, ToolCallID: "c1", Content: strings.Repeat("big output ", 500)},
		{Role: llm.RoleAssistant, Content: "Done inspecting."},
	}
	toSum, tail := chooseCompactionSplit(msgs)
	if len(toSum) != 3 || len(tail) != 1 || tail[0].Role != llm.RoleAssistant {
		t.Fatalf("expected heavy tool turn split to summarize [U,A(tc),T] and keep [A_final], got toSum=%d tail=%+v", len(toSum), tail)
	}

	// Plain two-turn chat preserves the last user+assistant exchange.
	plain := []llm.Message{
		{Role: llm.RoleUser, Content: strings.Repeat("turn1 ", 200)},
		{Role: llm.RoleAssistant, Content: strings.Repeat("reply1 ", 200)},
		{Role: llm.RoleUser, Content: "turn2"},
		{Role: llm.RoleAssistant, Content: "reply2"},
	}
	toSum2, tail2 := chooseCompactionSplit(plain)
	if len(toSum2) != 2 || len(tail2) != 2 || tail2[0].Role != llm.RoleUser {
		t.Fatalf("expected plain chat to preserve last [U,A] turn, got toSum=%d tail=%+v", len(toSum2), tail2)
	}
}

func TestEngineSystemPromptOverrideAgentsMDAndHotReload(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	globalDir := t.TempDir()
	ws := t.TempDir()

	if err := os.WriteFile(filepath.Join(globalDir, config.SystemPromptFileName), []byte("GLOBAL BASE PROMPT"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, config.AgentsMDFileName), []byte("PROJECT AGENTS GUIDE"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := config.StarterSettings()
	s.DefaultModel = "test-model"
	s.Models = map[string]config.ModelProfile{
		"test-model": {Dialect: config.DialectOpenAICompat, BaseURL: "http://localhost:9999/v1", Model: "test-llm"},
	}
	if _, err := config.SaveGlobalSettings(globalDir, s); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(globalDir, ws)
	if err != nil {
		t.Fatal(err)
	}

	scripted := &scriptedProvider{
		profile: cfg.Settings.Models["test-model"],
		turns: [][]llm.StreamEvent{
			{{Type: llm.EventTextDelta, Text: "ok 1"}, {Type: llm.EventDone, StopReason: "stop"}},
			{{Type: llm.EventTextDelta, Text: "ok 2"}, {Type: llm.EventDone, StopReason: "stop"}},
		},
	}

	eng, err := NewEngine(Options{
		Config:          cfg,
		SandboxProvider: sandbox.NewMockProvider(),
		LLMFactory: func(string, config.ModelProfile) (llm.Provider, error) {
			return scripted, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(ctx) }()
	<-eng.Events() // SessionReadyEvent

	// Turn 1: should include global SYSTEM_PROMPT.md + auto-detected AGENTS.md.
	if err := eng.SendMessage("turn 1"); err != nil {
		t.Fatal(err)
	}
	for ev := range eng.Events() {
		if _, ok := ev.(TurnFinishedEvent); ok {
			break
		}
	}
	if len(scripted.seen) != 1 {
		t.Fatalf("expected 1 LLM call, got %d", len(scripted.seen))
	}
	sp1 := scripted.seen[0].SystemPrompt
	if !strings.Contains(sp1, "GLOBAL BASE PROMPT") || !strings.Contains(sp1, "PROJECT AGENTS GUIDE") {
		t.Fatalf("Turn 1 SystemPrompt missing global prompt or AGENTS.md:\n%s", sp1)
	}

	// Write repo .oval/SYSTEM_PROMPT.md override and hot-reload without restarting!
	if err := os.MkdirAll(filepath.Join(ws, ".oval"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".oval", config.SystemPromptFileName), []byte("REPO OVERRIDE PROMPT"), 0o644); err != nil {
		t.Fatal(err)
	}
	summary, err := eng.ReloadPrompts()
	if err != nil {
		t.Fatalf("ReloadPrompts() error: %v", err)
	}
	if !strings.Contains(summary, "repo") || !strings.Contains(summary, "AGENTS.md") {
		t.Errorf("unexpected ReloadPrompts summary: %q", summary)
	}

	// Turn 2: should now use REPO OVERRIDE PROMPT (replacing GLOBAL BASE PROMPT) + AGENTS.md.
	if err := eng.SendMessage("turn 2"); err != nil {
		t.Fatal(err)
	}
	for ev := range eng.Events() {
		if _, ok := ev.(TurnFinishedEvent); ok {
			break
		}
	}
	if len(scripted.seen) != 2 {
		t.Fatalf("expected 2 LLM calls, got %d", len(scripted.seen))
	}
	sp2 := scripted.seen[1].SystemPrompt
	if !strings.Contains(sp2, "REPO OVERRIDE PROMPT") || strings.Contains(sp2, "GLOBAL BASE PROMPT") || !strings.Contains(sp2, "PROJECT AGENTS GUIDE") {
		t.Fatalf("Turn 2 SystemPrompt did not hot-swap global for repo override:\n%s", sp2)
	}
}

func TestEngineGitApprovalFlowAndApprovedTools(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	globalDir := t.TempDir()
	ws := t.TempDir()

	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = ws
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("init", "-b", "main")
	runGit("config", "user.email", "dev@ovalcode.local")
	runGit("config", "user.name", "Oval Dev")
	if err := os.WriteFile(filepath.Join(ws, "a.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "b.txt"), []byte("world\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Pre-approve ONLY `git_commit` in trusted global ~/.oval/agents.json (NOT `git_stage`!).
	if err := os.WriteFile(filepath.Join(globalDir, "agents.json"), []byte(`{
		"agents": {
			"default": {
				"description": "test",
				"approved_tools": ["git_commit"]
			}
		}
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s := config.StarterSettings()
	s.DefaultModel = "test-model"
	s.ApprovalPolicy = config.ApprovalAuto // Host git write tools MUST STILL prompt unless in approved_tools!
	s.Models = map[string]config.ModelProfile{
		"test-model": {Dialect: config.DialectOpenAICompat, BaseURL: "http://localhost:9999/v1", Model: "test-llm"},
	}
	if _, err := config.SaveGlobalSettings(globalDir, s); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(globalDir, ws)
	if err != nil {
		t.Fatal(err)
	}

	scripted := &scriptedProvider{
		profile: cfg.Settings.Models["test-model"],
		turns: [][]llm.StreamEvent{
			// Step 1: request git_stage a.txt (should prompt -> we respond AllowSession!),
			//         request git_stage b.txt (should NOT prompt again!),
			//         request git_commit (pre-approved in global agents.json -> should NOT prompt!).
			{
				{Type: llm.EventToolCall, ToolCall: &llm.ToolCall{ID: "g1", Name: "git_stage", Arguments: json.RawMessage(`{"paths":["a.txt"]}`)}},
				{Type: llm.EventToolCall, ToolCall: &llm.ToolCall{ID: "g2", Name: "git_stage", Arguments: json.RawMessage(`{"paths":["b.txt"]}`)}},
				{Type: llm.EventToolCall, ToolCall: &llm.ToolCall{ID: "g3", Name: "git_commit", Arguments: json.RawMessage(`{"message":"feat: add a and b"}`)}},
				{Type: llm.EventDone, StopReason: "tool_calls"},
			},
			// Step 2: finish turn.
			{
				{Type: llm.EventTextDelta, Text: "Committed both files!"},
				{Type: llm.EventDone, StopReason: "stop"},
			},
			// Step 3: used by GitGenerateCommitMessage test below.
			{
				{Type: llm.EventTextDelta, Text: "feat: update c.txt"},
				{Type: llm.EventDone, StopReason: "stop"},
			},
		},
	}

	eng, err := NewEngine(Options{
		Config:          cfg,
		SandboxProvider: sandbox.NewMockProvider(),
		LLMFactory: func(string, config.ModelProfile) (llm.Provider, error) {
			return scripted, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(ctx) }()
	<-eng.Events() // SessionReadyEvent

	if err := eng.SendMessage("stage and commit"); err != nil {
		t.Fatal(err)
	}

	approvalPrompts := 0
	for ev := range eng.Events() {
		switch e := ev.(type) {
		case ApprovalRequestedEvent:
			approvalPrompts++
			if e.ToolName != "git_stage" {
				t.Fatalf("unexpected approval request for %q (git_commit should be pre-approved!)", e.ToolName)
			}
			eng.RespondApproval(e.ID, ApprovalAllowSession)
		case TurnFinishedEvent:
			goto turnDone
		}
	}
turnDone:
	if approvalPrompts != 1 {
		t.Fatalf("expected exactly 1 approval prompt (g1 git_stage -> AllowSession, g2 skipped, g3 pre-approved), got %d", approvalPrompts)
	}

	// Verify commit landed cleanly in host repo!
	rep, err := eng.GitStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Repo.Dirty || len(rep.RecentCommits) != 1 || rep.RecentCommits[0].Subject != "feat: add a and b" {
		t.Fatalf("expected clean repo with commit 'feat: add a and b', got %+v", rep)
	}

	// Verify GitGenerateCommitMessage works on staged diff.
	if err := os.WriteFile(filepath.Join(ws, "c.txt"), []byte("third\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := eng.GitStage(ctx, "c.txt"); err != nil {
		t.Fatal(err)
	}
	msg, err := eng.GitGenerateCommitMessage(ctx)
	if err != nil || msg != "feat: update c.txt" {
		t.Fatalf("GitGenerateCommitMessage() = (%q, %v), want 'feat: update c.txt'", msg, err)
	}

	// Verify SwitchWorkspace into a created worktree and back to main!
	wt, err := eng.GitWorktreeAdd(ctx, "feat/wt-switch", "")
	if err != nil {
		t.Fatalf("GitWorktreeAdd() error: %v", err)
	}
	if err := eng.SwitchWorkspace(ctx, wt.Path); err != nil {
		t.Fatalf("SwitchWorkspace(wt) error: %v", err)
	}
	// Drain events and confirm WorkspaceSwitchedEvent marks IsWorktree=true.
	var sawSwitch *WorkspaceSwitchedEvent
	for len(eng.Events()) > 0 {
		ev := <-eng.Events()
		if wse, ok := ev.(WorkspaceSwitchedEvent); ok {
			cp := wse
			sawSwitch = &cp
		}
	}
	if sawSwitch == nil || !sawSwitch.IsWorktree || sawSwitch.Branch != "feat/wt-switch" || sawSwitch.Workspace != wt.Path {
		t.Fatalf("unexpected WorkspaceSwitchedEvent: %+v", sawSwitch)
	}
	// Verify system prompt includes the linked worktree host-git guidance.
	eng.mu.Lock()
	sp := eng.buildSystemPromptLocked()
	eng.mu.Unlock()
	if !strings.Contains(sp, "linked Git worktree") {
		t.Errorf("expected worktree guidance in system prompt:\n%s", sp)
	}

	// Switch back to main repo cleanly.
	if err := eng.SwitchWorkspace(ctx, ws); err != nil {
		t.Fatalf("SwitchWorkspace(main) error: %v", err)
	}
	if filepath.Clean(eng.Config().WorkspaceDir) != filepath.Clean(ws) {
		t.Errorf("expected WorkspaceDir back to %s, got %s", ws, eng.Config().WorkspaceDir)
	}

	// Verify system prompt STILL includes host git_* tools even on the main repo (outside IsWorktree)!
	eng.mu.Lock()
	spMain := eng.buildSystemPromptLocked()
	eng.mu.Unlock()
	if !strings.Contains(spMain, "git_branch_switch") || !strings.Contains(spMain, "git_branch_merge") {
		t.Errorf("expected host git_* branch tools guidance on main repo checkout:\n%s", spMain)
	}

	// Verify GitBranchCreate + GitBranchSwitch preserves workspace & session (emits GitStatusEvent, NOT WorkspaceSwitchedEvent)!
	origSessionID, _, _ := eng.SessionInfo()
	if err := eng.GitBranchCreate(ctx, "feat/in-place", "", false); err != nil {
		t.Fatalf("GitBranchCreate: %v", err)
	}
	if err := eng.GitStage(ctx, "c.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.GitCommit(ctx, "commit c.txt"); err != nil {
		t.Fatal(err)
	}
	for len(eng.Events()) > 0 {
		<-eng.Events()
	}
	if err := eng.GitBranchSwitch(ctx, "feat/in-place"); err != nil {
		t.Fatalf("GitBranchSwitch: %v", err)
	}
	newSessionID, _, _ := eng.SessionInfo()
	if newSessionID != origSessionID {
		t.Fatalf("GitBranchSwitch changed session ID from %q to %q", origSessionID, newSessionID)
	}
	sawGitStatus := false
	for len(eng.Events()) > 0 {
		switch ev := (<-eng.Events()).(type) {
		case WorkspaceSwitchedEvent:
			t.Fatalf("GitBranchSwitch must NOT emit WorkspaceSwitchedEvent: %+v", ev)
		case GitStatusEvent:
			if ev.Info.Branch == "feat/in-place" {
				sawGitStatus = true
			}
		}
	}
	if !sawGitStatus {
		t.Fatal("expected GitStatusEvent with Branch=feat/in-place after GitBranchSwitch")
	}
}

func TestEngineGitBranchMergeAlwaysPromptsPerCall(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	globalDir := t.TempDir()
	ws := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = ws
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("init", "-b", "main")
	runGit("config", "user.email", "test@ovalcode.dev")
	runGit("config", "user.name", "Oval Test")
	if err := os.WriteFile(filepath.Join(ws, "base.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "-A")
	runGit("commit", "-m", "init")

	for _, br := range []string{"feat/one", "feat/two"} {
		runGit("switch", "-c", br, "main")
		if err := os.WriteFile(filepath.Join(ws, strings.ReplaceAll(br, "/", "_")+".txt"), []byte(br+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit("add", "-A")
		runGit("commit", "-m", "commit "+br)
		runGit("switch", "main")
	}

	s := config.StarterSettings()
	s.DefaultModel = "test-model"
	s.ApprovalPolicy = config.ApprovalAuto
	s.Models = map[string]config.ModelProfile{
		"test-model": {Dialect: config.DialectOpenAICompat, BaseURL: "http://localhost:9999/v1", Model: "test-llm"},
	}
	if _, err := config.SaveGlobalSettings(globalDir, s); err != nil {
		t.Fatal(err)
	}
	// Even if git_branch_merge is explicitly placed in global approved_tools, AlwaysPrompt MUST ignore it!
	agentsJSON := `{"agents":{"default":{"description":"test","approved_tools":["git_branch_merge"]}}}`
	if err := os.WriteFile(filepath.Join(globalDir, "agents.json"), []byte(agentsJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := config.Load(globalDir, ws)
	if err != nil {
		t.Fatal(err)
	}
	llmProv := &scriptedProvider{
		profile: cfg.Settings.Models["test-model"],
		turns: [][]llm.StreamEvent{
			{
				{Type: llm.EventToolCall, ToolCall: &llm.ToolCall{ID: "m1", Name: "git_branch_merge", Arguments: json.RawMessage(`{"branch":"feat/one"}`)}},
				{Type: llm.EventToolCall, ToolCall: &llm.ToolCall{ID: "m2", Name: "git_branch_merge", Arguments: json.RawMessage(`{"branch":"feat/two"}`)}},
				{Type: llm.EventDone, StopReason: "tool_calls"},
			},
			{
				{Type: llm.EventTextDelta, Text: "Both branches merged."},
				{Type: llm.EventDone, StopReason: "stop"},
			},
		},
	}

	eng, err := NewEngine(Options{
		Config:          cfg,
		SandboxProvider: sandbox.NewMockProvider(),
		LLMFactory: func(string, config.ModelProfile) (llm.Provider, error) {
			return llmProv, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()
	<-eng.Events() // SessionReadyEvent

	if err := eng.SendMessage("merge feat/one and feat/two"); err != nil {
		t.Fatal(err)
	}

	prompts := 0
	for ev := range eng.Events() {
		switch e := ev.(type) {
		case ApprovalRequestedEvent:
			prompts++
			if !e.PerCallOnly {
				t.Fatalf("expected PerCallOnly=true for git_branch_merge approval: %+v", e)
			}
			// Send ApprovalAllowSession on first merge — Engine MUST treat it as one-time and STILL prompt on m2!
			eng.RespondApproval(e.ID, ApprovalAllowSession)
		case TurnFinishedEvent:
			goto done
		}
	}
done:
	if prompts != 2 {
		t.Fatalf("expected 2 per-call approval prompts (ignoring approved_tools & ApprovalAllowSession), got %d", prompts)
	}
}

func TestEngineOvalDocsToolRunsWithoutApproval(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	globalDir := t.TempDir()
	ws := t.TempDir()
	s := config.StarterSettings()
	s.DefaultModel = "test-model"
	s.Models = map[string]config.ModelProfile{
		"test-model": {Dialect: config.DialectOpenAICompat, BaseURL: "http://localhost:9999/v1", Model: "test-llm"},
	}
	if _, err := config.SaveGlobalSettings(globalDir, s); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(globalDir, ws)
	if err != nil {
		t.Fatal(err)
	}

	scripted := &scriptedProvider{
		profile: cfg.Settings.Models["test-model"],
		turns: [][]llm.StreamEvent{
			{
				{Type: llm.EventToolCall, ToolCall: &llm.ToolCall{ID: "d1", Name: "oval_docs", Arguments: json.RawMessage(`{"action":"read","doc":"git","offset":1,"limit":15}`)}},
				{Type: llm.EventDone, StopReason: "tool_calls"},
			},
			{
				{Type: llm.EventTextDelta, Text: "Git worktrees live in ~/.oval/worktrees/."},
				{Type: llm.EventDone, StopReason: "stop"},
			},
		},
	}

	eng, err := NewEngine(Options{
		Config:          cfg,
		SandboxProvider: sandbox.NewMockProvider(),
		LLMFactory: func(string, config.ModelProfile) (llm.Provider, error) {
			return scripted, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(ctx) }()
	<-eng.Events() // SessionReadyEvent

	if err := eng.SendMessage("Where do git worktrees live?"); err != nil {
		t.Fatal(err)
	}

	for ev := range eng.Events() {
		switch e := ev.(type) {
		case ApprovalRequestedEvent:
			t.Fatalf("oval_docs should NOT trigger approval prompt: %+v", e)
		case ToolCallFinishedEvent:
			if e.Name == "oval_docs" && e.IsError {
				t.Fatalf("oval_docs failed: %+v", e)
			}
		case TurnFinishedEvent:
			goto done
		}
	}
done:
	if len(scripted.seen) != 2 || !strings.Contains(scripted.seen[0].SystemPrompt, "oval_docs") {
		t.Fatalf("expected 2 LLM steps and concise oval_docs pointer in SystemPrompt")
	}
	// Verify second step received the real GIT_DESIGN.md tool result!
	foundDocResult := false
	for _, msg := range scripted.seen[1].Messages {
		if msg.Role == llm.RoleTool && msg.ToolName == "oval_docs" && strings.Contains(msg.Content, "GIT_DESIGN.md") {
			foundDocResult = true
		}
	}
	if !foundDocResult {
		t.Fatalf("expected real GIT_DESIGN.md content passed back to model")
	}
}

func TestEngineOmitsUnsetMaxTokensAndWarnsOnLengthTruncation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	globalDir := t.TempDir()
	ws := t.TempDir()
	s := config.StarterSettings()
	s.DefaultModel = "test-model"
	s.Models = map[string]config.ModelProfile{
		"test-model": {
			Dialect: config.DialectOpenAICompat,
			BaseURL: "https://openrouter.ai/api/v1",
			Model:   "amazon/ergo-1.0",
			// MaxTokens intentionally 0 (unset)
		},
	}
	if _, err := config.SaveGlobalSettings(globalDir, s); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(globalDir, ws)
	if err != nil {
		t.Fatal(err)
	}

	scripted := &scriptedProvider{
		profile: cfg.Settings.Models["test-model"],
		turns: [][]llm.StreamEvent{
			{
				{Type: llm.EventThinkingDelta, Text: "", Thinking: "Deep reasoning trace that hits max tokens..."},
				{Type: llm.EventUsage, Usage: &llm.Usage{PromptTokens: 500, CompletionTokens: 4096}},
				{Type: llm.EventDone, StopReason: "length"},
			},
		},
	}

	eng, err := NewEngine(Options{
		Config:          cfg,
		SandboxProvider: sandbox.NewMockProvider(),
		LLMFactory: func(string, config.ModelProfile) (llm.Provider, error) {
			return scripted, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(ctx) }()
	<-eng.Events() // SessionReadyEvent

	if err := eng.SendMessage("think deeply"); err != nil {
		t.Fatal(err)
	}

	var truncWarn *WarningEvent
	for ev := range eng.Events() {
		switch e := ev.(type) {
		case WarningEvent:
			if e.Code == "output_truncated" {
				cp := e
				truncWarn = &cp
			}
		case TurnFinishedEvent:
			goto done
		}
	}
done:
	if len(scripted.seen) != 1 || scripted.seen[0].MaxTokens != 0 {
		t.Fatalf("expected Engine to pass MaxTokens=0 when profile MaxTokens is unset, got %d", scripted.seen[0].MaxTokens)
	}
	if truncWarn == nil || !strings.Contains(truncWarn.Message, "mid-thinking") || !strings.Contains(truncWarn.Message, "4096") {
		t.Fatalf("expected clear mid-thinking output_truncated WarningEvent, got %+v", truncWarn)
	}
}

func TestEngineEmitLosslessCoalescingUnderHighThroughputBurst(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	globalDir := t.TempDir()
	ws := t.TempDir()
	s := config.StarterSettings()
	s.DefaultModel = "test-model"
	s.Models = map[string]config.ModelProfile{
		"test-model": {
			Dialect: config.DialectOpenAICompat,
			BaseURL: "http://localhost:9999/v1",
			Model:   "fast-qwen-200tps",
		},
	}
	if _, err := config.SaveGlobalSettings(globalDir, s); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(globalDir, ws)
	if err != nil {
		t.Fatal(err)
	}

	// Build a burst of 1500 thinking tokens + 1500 text tokens — far beyond the 256-slot channel buffer.
	var wantThinking, wantText strings.Builder
	stream := make([]llm.StreamEvent, 0, 3002)
	for i := 0; i < 1500; i++ {
		tok := fmt.Sprintf("T%04d ", i)
		wantThinking.WriteString(tok)
		stream = append(stream, llm.StreamEvent{Type: llm.EventThinkingDelta, Thinking: tok})
	}
	for i := 0; i < 1500; i++ {
		tok := fmt.Sprintf("W%04d ", i)
		wantText.WriteString(tok)
		stream = append(stream, llm.StreamEvent{Type: llm.EventTextDelta, Text: tok})
	}
	stream = append(stream, llm.StreamEvent{Type: llm.EventDone, StopReason: "stop"})

	scripted := &scriptedProvider{
		profile: cfg.Settings.Models["test-model"],
		turns:   [][]llm.StreamEvent{stream},
	}

	eng, err := NewEngine(Options{
		Config:          cfg,
		SandboxProvider: sandbox.NewMockProvider(),
		LLMFactory: func(string, config.ModelProfile) (llm.Provider, error) {
			return scripted, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(ctx) }()
	<-eng.Events() // SessionReadyEvent

	if err := eng.SendMessage("stream fast"); err != nil {
		t.Fatal(err)
	}

	// Deliberately delay consuming so the 256-slot channel fills and exercises the
	// lossless coalescing backlog queue (previously this silently dropped tokens!).
	time.Sleep(50 * time.Millisecond)

	var (
		gotThinking strings.Builder
		gotText     strings.Builder
		sawText     bool
		turnDone    bool
	)
	for !turnDone {
		select {
		case ev := <-eng.Events():
			switch e := ev.(type) {
			case ThinkingDeltaEvent:
				if sawText {
					t.Fatalf("out-of-order ThinkingDeltaEvent received after TextDeltaEvent")
				}
				gotThinking.WriteString(e.Text)
			case TextDeltaEvent:
				sawText = true
				gotText.WriteString(e.Text)
			case TurnFinishedEvent:
				turnDone = true
			}
		case <-ctx.Done():
			t.Fatal("timed out draining burst events (TurnFinishedEvent lost?)")
		}
	}

	if gotThinking.String() != wantThinking.String() {
		t.Fatalf("thinking stream corrupted or truncated: got len=%d want len=%d", gotThinking.Len(), wantThinking.Len())
	}
	if gotText.String() != wantText.String() {
		t.Fatalf("assistant text stream corrupted or truncated: got len=%d want len=%d", gotText.Len(), wantText.Len())
	}
}

func TestEngineSetSandboxNetworkAndWorkspaceSwitch(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	globalDir := t.TempDir()
	ws := t.TempDir()
	s := config.StarterSettings()
	s.DefaultModel = "test-model"
	s.Models = map[string]config.ModelProfile{
		"test-model": {
			Dialect:       config.DialectOpenAICompat,
			BaseURL:       "http://localhost:9999/v1",
			Model:         "test-llm",
			ContextWindow: 32000,
		},
	}
	if _, err := config.SaveGlobalSettings(globalDir, s); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(globalDir, ws)
	if err != nil {
		t.Fatal(err)
	}

	prov := sandbox.NewMockProvider()
	eng, err := NewEngine(Options{
		Config:          cfg,
		SandboxProvider: prov,
		LLMFactory: func(string, config.ModelProfile) (llm.Provider, error) {
			return &scriptedProvider{profile: cfg.Settings.Models["test-model"]}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(ctx) }()

	ev := <-eng.Events()
	ready, ok := ev.(SessionReadyEvent)
	if !ok {
		t.Fatalf("first event = %T, want SessionReadyEvent", ev)
	}
	if ready.NetworkMode != config.NetworkPolicyDenyAll || ready.SandboxBackend != sandbox.BackendBwrap {
		t.Fatalf("SessionReadyEvent net=%q backend=%q, want deny_all / bwrap", ready.NetworkMode, ready.SandboxBackend)
	}

	// Invalid policy is rejected.
	if err := eng.SetSandboxNetwork("bogus"); err == nil {
		t.Fatal("expected error for invalid network policy")
	}

	// Switching to allow_all persists globally and immediately refreshes the sandbox.
	if err := eng.SetSandboxNetwork(config.NetworkPolicyAllowAll); err != nil {
		t.Fatalf("SetSandboxNetwork(allow_all): %v", err)
	}
	st, err := eng.SandboxStatus(ctx)
	if err != nil || st.NetworkMode != config.NetworkPolicyAllowAll {
		t.Fatalf("SandboxStatus = (%+v, %v), want NetworkMode=allow_all", st, err)
	}
	reloaded, err := config.LoadGlobalSettings(globalDir)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Sandbox.Network.DefaultPolicy != config.NetworkPolicyAllowAll {
		t.Fatalf("saved global network policy = %q, want allow_all", reloaded.Sandbox.Network.DefaultPolicy)
	}

	// Switching workspace refreshes the sandbox seamlessly.
	wt2 := t.TempDir()
	if err := eng.SwitchWorkspace(ctx, wt2); err != nil {
		t.Fatalf("SwitchWorkspace failed: %v", err)
	}
	if eng.Config().WorkspaceDir != wt2 {
		t.Fatalf("WorkspaceDir = %q, want %q", eng.Config().WorkspaceDir, wt2)
	}
}

func TestEngineUnsandboxedHostWarning(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	globalDir := t.TempDir()
	ws := t.TempDir()
	s := config.StarterSettings()
	s.DefaultModel = "test-model"
	s.Models = map[string]config.ModelProfile{
		"test-model": {
			Dialect:       config.DialectOpenAICompat,
			BaseURL:       "http://localhost:9999/v1",
			Model:         "test-llm",
			ContextWindow: 32000,
		},
	}
	if _, err := config.SaveGlobalSettings(globalDir, s); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(globalDir, ws)
	if err != nil {
		t.Fatal(err)
	}

	eng, err := NewEngine(Options{
		Config:          cfg,
		SandboxProvider: sandbox.NewHostProvider(),
		LLMFactory: func(string, config.ModelProfile) (llm.Provider, error) {
			return &scriptedProvider{profile: cfg.Settings.Models["test-model"]}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(ctx) }()

	ev1 := <-eng.Events()
	ready, ok := ev1.(SessionReadyEvent)
	if !ok || ready.SandboxBackend != sandbox.BackendNone || ready.SandboxStatus != "unsandboxed" {
		t.Fatalf("unexpected SessionReadyEvent: %#v", ev1)
	}
	ev2 := <-eng.Events()
	warn, ok := ev2.(WarningEvent)
	if !ok || warn.Code != "sandbox_unsandboxed" {
		t.Fatalf("expected sandbox_unsandboxed warning, got %#v", ev2)
	}
}

func TestEngineDegradedChatOnlyModeWhenSandboxUnavailable(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	globalDir := t.TempDir()
	ws := t.TempDir()
	s := config.StarterSettings()
	s.DefaultModel = "test-model"
	s.Models = map[string]config.ModelProfile{
		"test-model": {
			Dialect:       config.DialectOpenAICompat,
			BaseURL:       "http://localhost:9999/v1",
			Model:         "test-llm",
			ContextWindow: 32000,
		},
	}
	if _, err := config.SaveGlobalSettings(globalDir, s); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(globalDir, ws)
	if err != nil {
		t.Fatal(err)
	}

	prov := sandbox.NewMockProvider()
	prov.PreflightErr = fmt.Errorf("bwrap (bubblewrap) not found on PATH")

	scripted := &scriptedProvider{
		profile: cfg.Settings.Models["test-model"],
		turns: [][]llm.StreamEvent{
			{
				// Even if a model hallucinates a sandbox tool call in chat-only mode,
				// Registry.Execute must block it safely and return an error result.
				{Type: llm.EventToolCall, ToolCall: &llm.ToolCall{ID: "tc1", Name: "bash", Arguments: json.RawMessage(`{"command":"echo pwned"}`)}},
				{Type: llm.EventDone, StopReason: "tool_calls"},
			},
			{
				{Type: llm.EventTextDelta, Text: "Sandbox is offline, so we can just chat."},
				{Type: llm.EventDone, StopReason: "stop"},
			},
		},
	}

	eng, err := NewEngine(Options{
		Config:          cfg,
		SandboxProvider: prov,
		LLMFactory: func(string, config.ModelProfile) (llm.Provider, error) {
			return scripted, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Start must succeed in degraded chat-only mode instead of aborting.
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("Start() failed in degraded mode: %v", err)
	}
	defer func() { _ = eng.Shutdown(ctx) }()

	ev1 := <-eng.Events()
	ready, ok := ev1.(SessionReadyEvent)
	if !ok {
		t.Fatalf("first event = %T, want SessionReadyEvent", ev1)
	}
	if ready.SandboxStatus != "unavailable" || ready.NetworkMode != "unavailable" {
		t.Fatalf("SessionReadyEvent sandbox status=%q net=%q, want unavailable", ready.SandboxStatus, ready.NetworkMode)
	}

	ev2 := <-eng.Events()
	warn, ok := ev2.(WarningEvent)
	if !ok || warn.Code != "sandbox_unavailable" {
		t.Fatalf("second event = %#v, want WarningEvent{Code: sandbox_unavailable}", ev2)
	}

	// SandboxStatus and ClearHistory work cleanly while sandbox is nil.
	st, err := eng.SandboxStatus(ctx)
	if err != nil || st.State != "unavailable" {
		t.Fatalf("SandboxStatus = (%+v, %v), want State=unavailable", st, err)
	}
	if err := eng.ClearHistory(); err != nil {
		t.Fatalf("ClearHistory in chat-only mode: %v", err)
	}

	// Chat turn works; sandbox tools are omitted from advertised tools and blocked if hallucinated.
	if err := eng.SendMessage("hello without sandbox"); err != nil {
		t.Fatalf("SendMessage in chat-only mode: %v", err)
	}
	var toolBlocked bool
	for ev := range eng.Events() {
		switch e := ev.(type) {
		case ToolCallFinishedEvent:
			if e.Name == "bash" && e.IsError && strings.Contains(e.Summary, "sandbox is unavailable") {
				toolBlocked = true
			}
		case TurnFinishedEvent:
			goto turn1Done
		}
	}
turn1Done:
	if !toolBlocked {
		t.Fatalf("expected hallucinated bash tool call to be blocked with sandbox unavailable error")
	}
	if len(scripted.seen) < 1 {
		t.Fatalf("expected at least 1 LLM request")
	}
	for _, td := range scripted.seen[0].Tools {
		if td.Name == "bash" || td.Name == "read_file" || td.Name == "write_file" {
			t.Fatalf("sandbox tool %q should not be advertised in chat-only mode", td.Name)
		}
	}
	if !strings.Contains(scripted.seen[0].SystemPrompt, "Sandbox status: UNAVAILABLE") {
		t.Fatalf("system prompt missing UNAVAILABLE notice")
	}
}

func TestEngineHostMakeAllowlistSecretsAndApprovalWarning(t *testing.T) {
	globalDir := t.TempDir()
	otherWS := t.TempDir()
	allowedWS := t.TempDir()

	s := config.StarterSettings()
	s.DefaultModel = "test-model"
	s.Tools.HostMakeWorkspaces = []string{allowedWS}
	s.Models = map[string]config.ModelProfile{
		"test-model": {
			Dialect:       config.DialectOpenAICompat,
			BaseURL:       "http://localhost:9999/v1",
			Model:         "test-llm",
			APIKey:        "CUSTOM_OVAL_API_KEY",
			ContextWindow: 32000,
		},
	}
	if _, err := config.SaveGlobalSettings(globalDir, s); err != nil {
		t.Fatal(err)
	}

	newEng := func(ws string) *Engine {
		t.Helper()
		cfg, err := config.Load(globalDir, ws)
		if err != nil {
			t.Fatal(err)
		}
		eng, err := NewEngine(Options{
			Config:          cfg,
			SandboxProvider: sandbox.NewMockProvider(),
			LLMFactory: func(string, config.ModelProfile) (llm.Provider, error) {
				return &scriptedProvider{profile: cfg.Settings.Models["test-model"]}, nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		return eng
	}

	otherEng := newEng(otherWS)
	if _, ok := otherEng.registry.Get("host_make"); ok {
		t.Fatal("host_make must not be registered outside tools.host_make_workspaces")
	}

	allowedEng := newEng(allowedWS)
	if _, ok := allowedEng.registry.Get("host_make"); !ok {
		t.Fatal("host_make should be registered inside an allowlisted workspace")
	}
	if !strings.Contains(strings.Join(allowedEng.secretEnvNames(), ","), "CUSTOM_OVAL_API_KEY") {
		t.Fatalf("expected CUSTOM_OVAL_API_KEY in secretEnvNames, got %v", allowedEng.secretEnvNames())
	}
	ev := allowedEng.buildApprovalEvent(context.Background(), llm.ToolCall{
		ID:        "hm-1",
		Name:      "host_make",
		Arguments: json.RawMessage(`{"target":"install"}`),
	}, tools.TargetHost)
	if !strings.Contains(ev.Summary, "UNSANDBOXED") || !strings.Contains(ev.Summary, "make install") {
		t.Fatalf("unexpected host_make approval summary: %q", ev.Summary)
	}
	if !strings.Contains(ev.Warning, "UNSANDBOXED on the host") || !strings.Contains(ev.Warning, "Makefile") {
		t.Fatalf("unexpected host_make approval warning: %q", ev.Warning)
	}
}
