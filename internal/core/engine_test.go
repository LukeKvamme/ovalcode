package core

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"ovalcode/internal/config"
	"ovalcode/internal/llm"
	"ovalcode/internal/sandbox"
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

func TestEngineMultiStepToolLoopAndResume(t *testing.T) {
	ctx := context.Background()
	globalDir := t.TempDir()
	ws := t.TempDir()

	cfg, err := config.Load(globalDir, ws)
	if err != nil {
		t.Fatal(err)
	}

	mockSbx := sandbox.NewMockProvider()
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
		SandboxProvider: mockSbx,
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

	// Verify file written in Direct Mode workspace.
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
		SandboxProvider:   mockSbx,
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

	// Test SetAutoResume, SetUIPrefs, and SetSandboxLifecycle persistence.
	if err := eng.SetAutoResume(true); err != nil {
		t.Fatal(err)
	}
	if err := eng.SetUIPrefs(true, false); err != nil {
		t.Fatal(err)
	}
	if err := eng.SetSandboxLifecycle(config.LifecycleEphemeral); err != nil {
		t.Fatal(err)
	}

	reloaded3, err := config.Load(globalDir, ws)
	if err != nil {
		t.Fatal(err)
	}
	if !reloaded3.Settings.Sessions.AutoResume {
		t.Errorf("expected sessions.auto_resume=true")
	}
	if !reloaded3.Settings.UI.ShowThinking || reloaded3.Settings.UI.ShowTools {
		t.Errorf("unexpected persisted UI prefs: %+v", reloaded3.Settings.UI)
	}
	if reloaded3.Settings.Sandbox.Lifecycle != config.LifecycleEphemeral {
		t.Errorf("expected sandbox.lifecycle=ephemeral, got %q", reloaded3.Settings.Sandbox.Lifecycle)
	}
}
