package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/LukeKvamme/ovalcode/internal/config"
)

func TestOpenAICompatStreamAndModels(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"qwen2.5-coder","owned_by":"local"}]}`))
		case "/v1/chat/completions":
			var req map[string]any
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode request: %v", err)
			}
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			chunks := []string{
				`{"choices":[{"delta":{"reasoning_content":"Step 1. "}}]}`,
				`{"choices":[{"delta":{"content":"Hello "}}]}`,
				`{"choices":[{"delta":{"content":"world!"}}]}`,
				`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_abc","type":"function","function":{"name":"read_","arguments":"{\"path\":"}}]}}]}`,
				`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"file","arguments":"\"main.go\"}"}}]},"finish_reason":"tool_calls"}]}`,
				`{"choices":[],"usage":{"prompt_tokens":123,"completion_tokens":45}}`,
			}
			for _, c := range chunks {
				_, _ = fmt.Fprintf(w, "data: %s\n\n", c)
				if flusher != nil {
					flusher.Flush()
				}
			}
			_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	p := NewOpenAICompatProvider("local", config.ModelProfile{
		Dialect: config.DialectOpenAICompat,
		BaseURL: srv.URL + "/v1",
		Model:   "qwen2.5-coder",
	})

	models, err := p.ListModels(context.Background())
	if err != nil || len(models) != 1 || models[0].ID != "qwen2.5-coder" {
		t.Fatalf("ListModels = (%+v, %v)", models, err)
	}

	evCh, err := p.Stream(context.Background(), ChatRequest{
		SystemPrompt: "Be helpful",
		Messages:     []Message{{Role: RoleUser, Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("Stream error: %v", err)
	}

	var text, thinking string
	var calls []ToolCall
	var usage *Usage
	var stopReason string
	for ev := range evCh {
		switch ev.Type {
		case EventError:
			t.Fatalf("stream error: %v", ev.Err)
		case EventTextDelta:
			text += ev.Text
		case EventThinkingDelta:
			thinking += ev.Thinking
		case EventToolCall:
			calls = append(calls, *ev.ToolCall)
		case EventUsage:
			usage = ev.Usage
		case EventDone:
			stopReason = ev.StopReason
		}
	}

	if thinking != "Step 1. " || text != "Hello world!" {
		t.Errorf("got thinking=%q text=%q", thinking, text)
	}
	if len(calls) != 1 || calls[0].ID != "call_abc" || calls[0].Name != "read_file" || string(calls[0].Arguments) != `{"path":"main.go"}` {
		t.Errorf("unexpected tool calls: %+v", calls)
	}
	if usage == nil || usage.PromptTokens != 123 || usage.CompletionTokens != 45 {
		t.Errorf("unexpected usage: %+v", usage)
	}
	if stopReason != "tool_calls" {
		t.Errorf("stopReason = %q, want tool_calls", stopReason)
	}
}

func TestAnthropicStreamAndGroupedToolResults(t *testing.T) {
	var seenBody anthropicRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("x-api-key") != "test-key" {
			t.Errorf("missing x-api-key header")
		}
		if err := json.NewDecoder(r.Body).Decode(&seenBody); err != nil {
			t.Errorf("decode request: %v", err)
		}

		w.Header().Set("Content-Type", "text/event-stream")
		lines := []string{
			`event: message_start`,
			`data: {"type":"message_start","message":{"usage":{"input_tokens":200,"output_tokens":0}}}`,
			``,
			`event: content_block_start`,
			`data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking"}}`,
			``,
			`event: content_block_delta`,
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"Hmm..."}}`,
			``,
			`event: content_block_start`,
			`data: {"type":"content_block_start","index":1,"content_block":{"type":"text"}}`,
			``,
			`event: content_block_delta`,
			`data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"Checking file."}}`,
			``,
			`event: content_block_start`,
			`data: {"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"toolu_1","name":"bash"}}`,
			``,
			`event: content_block_delta`,
			`data: {"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"command\":\"ls\"}"}}`,
			``,
			`event: content_block_stop`,
			`data: {"type":"content_block_stop","index":2}`,
			``,
			`event: message_delta`,
			`data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":33}}`,
			``,
			`event: message_stop`,
			`data: {"type":"message_stop"}`,
			``,
		}
		_, _ = w.Write([]byte(strings.Join(lines, "\n")))
	}))
	defer srv.Close()

	p := NewAnthropicProvider("claude", config.ModelProfile{
		Dialect: config.DialectAnthropic,
		BaseURL: srv.URL,
		APIKey:  "test-key",
		Model:   "claude-sonnet-4-20250514",
	})

	evCh, err := p.Stream(context.Background(), ChatRequest{
		SystemPrompt: "System prompt",
		Messages: []Message{
			{Role: RoleUser, Content: "run two tools"},
			{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: "t1", Name: "read_file", Arguments: json.RawMessage(`{"path":"a"}`)}, {ID: "t2", Name: "read_file", Arguments: json.RawMessage(`{"path":"b"}`)}}},
			{Role: RoleTool, ToolCallID: "t1", ToolName: "read_file", Content: "A"},
			{Role: RoleTool, ToolCallID: "t2", ToolName: "read_file", Content: "B"},
		},
	})
	if err != nil {
		t.Fatalf("Stream error: %v", err)
	}

	var text, thinking string
	var calls []ToolCall
	var usage *Usage
	for ev := range evCh {
		switch ev.Type {
		case EventError:
			t.Fatalf("stream error: %v", ev.Err)
		case EventTextDelta:
			text += ev.Text
		case EventThinkingDelta:
			thinking += ev.Thinking
		case EventToolCall:
			calls = append(calls, *ev.ToolCall)
		case EventUsage:
			usage = ev.Usage
		}
	}

	// Verify consecutive tool results were grouped into one user message.
	if len(seenBody.Messages) != 3 || seenBody.Messages[2].Role != "user" || len(seenBody.Messages[2].Content) != 2 {
		t.Fatalf("expected 2 grouped tool_result blocks in final user message, got %+v", seenBody.Messages)
	}
	if thinking != "Hmm..." || text != "Checking file." {
		t.Errorf("got thinking=%q text=%q", thinking, text)
	}
	if len(calls) != 1 || calls[0].ID != "toolu_1" || calls[0].Name != "bash" {
		t.Errorf("unexpected tool calls: %+v", calls)
	}
	if usage == nil || usage.PromptTokens != 200 || usage.CompletionTokens != 33 {
		t.Errorf("unexpected usage: %+v", usage)
	}
}

func TestOllamaStreamNumCtxAndTags(t *testing.T) {
	var seenReq ollamaChatRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			_, _ = w.Write([]byte(`{"models":[{"name":"qwen2.5-coder:14b"},{"name":"llama3.3:70b"}]}`))
		case "/api/chat":
			if err := json.NewDecoder(r.Body).Decode(&seenReq); err != nil {
				t.Errorf("decode request: %v", err)
			}
			lines := []string{
				`{"message":{"role":"assistant","thinking":"Plan...","content":""},"done":false}`,
				`{"message":{"role":"assistant","content":"Done!","tool_calls":[{"function":{"name":"list_files","arguments":{"path":"."}}}]},"done":false}`,
				`{"message":{"role":"assistant","content":""},"done":true,"done_reason":"stop","prompt_eval_count":512,"eval_count":64}`,
			}
			_, _ = w.Write([]byte(strings.Join(lines, "\n") + "\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	p := NewOllamaProvider("local-ollama", config.ModelProfile{
		Dialect: config.DialectOllama,
		BaseURL: srv.URL,
		Model:   "qwen2.5-coder:14b",
		Ollama:  &config.OllamaOptions{NumCtx: 65536, KeepAlive: "20m"},
	})

	models, err := p.ListModels(context.Background())
	if err != nil || len(models) != 2 {
		t.Fatalf("ListModels = (%+v, %v)", models, err)
	}

	evCh, err := p.Stream(context.Background(), ChatRequest{
		SystemPrompt: "Sys",
		Messages:     []Message{{Role: RoleUser, Content: "hello"}},
	})
	if err != nil {
		t.Fatalf("Stream error: %v", err)
	}

	var text, thinking string
	var calls []ToolCall
	var usage *Usage
	for ev := range evCh {
		switch ev.Type {
		case EventError:
			t.Fatalf("stream error: %v", ev.Err)
		case EventTextDelta:
			text += ev.Text
		case EventThinkingDelta:
			thinking += ev.Thinking
		case EventToolCall:
			calls = append(calls, *ev.ToolCall)
		case EventUsage:
			usage = ev.Usage
		}
	}

	if seenReq.KeepAlive != "20m" || seenReq.Options["num_ctx"] != float64(65536) {
		t.Errorf("expected keep_alive=20m & num_ctx=65536, got %+v", seenReq)
	}
	if thinking != "Plan..." || text != "Done!" || len(calls) != 1 || calls[0].Name != "list_files" {
		t.Errorf("unexpected stream output: thinking=%q text=%q calls=%+v", thinking, text, calls)
	}
	if usage == nil || usage.PromptTokens != 512 || usage.CompletionTokens != 64 {
		t.Errorf("unexpected usage: %+v", usage)
	}
}

func TestStreamIdleTimeout(t *testing.T) {
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
		select {
		case <-block:
		case <-r.Context().Done():
		}
	}))
	defer func() {
		close(block)
		srv.Close()
	}()

	p := NewOpenAICompatProvider("slow", config.ModelProfile{
		Dialect: config.DialectOpenAICompat,
		BaseURL: srv.URL + "/v1",
		Model:   "slow-local",
		Timeouts: config.TimeoutsConfig{
			DialSeconds:       5,
			FirstTokenSeconds: 5,
			StreamIdleSeconds: 1,
		},
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	evCh, err := p.Stream(ctx, ChatRequest{Messages: []Message{{Role: RoleUser, Content: "hi"}}})
	if err != nil {
		t.Fatalf("Stream error: %v", err)
	}

	var gotErr error
	for ev := range evCh {
		if ev.Type == EventError {
			gotErr = ev.Err
		}
	}
	if gotErr == nil || !strings.Contains(gotErr.Error(), "idle timeout") {
		t.Fatalf("expected idle timeout error, got %v", gotErr)
	}
}

func TestThinkingEffortAcrossDialects(t *testing.T) {
	// 1. OpenAI-compat / OpenRouter reasoning_effort
	var oaiBody map[string]any
	oaiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&oaiBody)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer oaiSrv.Close()

	oai := NewOpenAICompatProvider("or", config.ModelProfile{
		Dialect: config.DialectOpenAICompat,
		BaseURL: oaiSrv.URL + "/v1",
		Model:   "meta/muse-ember-1.1",
	})
	ch, err := oai.Stream(context.Background(), ChatRequest{
		Messages: []Message{{Role: RoleUser, Content: "hi"}},
		Thinking: config.ThinkingHigh,
	})
	if err != nil {
		t.Fatal(err)
	}
	for range ch {
	}
	if oaiBody["reasoning_effort"] != "high" {
		t.Errorf("expected reasoning_effort=high, got %+v", oaiBody)
	}

	// 2. Anthropic thinking.budget_tokens + auto-bumped max_tokens
	var antBody anthropicRequest
	antSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&antBody)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"))
	}))
	defer antSrv.Close()

	ant := NewAnthropicProvider("claude", config.ModelProfile{
		Dialect: config.DialectAnthropic,
		BaseURL: antSrv.URL,
		Model:   "claude-sonnet-4-20250514",
	})
	ch, err = ant.Stream(context.Background(), ChatRequest{
		Messages:  []Message{{Role: RoleUser, Content: "hi"}},
		MaxTokens: 4096,
		Thinking:  config.ThinkingMedium,
	})
	if err != nil {
		t.Fatal(err)
	}
	for range ch {
	}
	if antBody.Thinking == nil || antBody.Thinking.Type != "enabled" || antBody.Thinking.BudgetTokens != 8192 || antBody.MaxTokens <= 8192 {
		t.Errorf("unexpected anthropic thinking payload: thinking=%+v max_tokens=%d", antBody.Thinking, antBody.MaxTokens)
	}

	// 3. Ollama think parameter
	var olBody ollamaChatRequest
	olSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&olBody)
		_, _ = w.Write([]byte(`{"message":{"role":"assistant","content":"ok"},"done":true}` + "\n"))
	}))
	defer olSrv.Close()

	ol := NewOllamaProvider("ol", config.ModelProfile{
		Dialect: config.DialectOllama,
		BaseURL: olSrv.URL,
		Model:   "qwen3:14b",
	})
	ch, err = ol.Stream(context.Background(), ChatRequest{
		Messages: []Message{{Role: RoleUser, Content: "hi"}},
		Thinking: config.ThinkingOff,
	})
	if err != nil {
		t.Fatal(err)
	}
	for range ch {
	}
	if olBody.Think != false {
		t.Errorf("expected ollama think=false for off, got %#v", olBody.Think)
	}
}

func TestTelemetryCacheCostAndTimings(t *testing.T) {
	// 1. OpenAI-compat / OpenRouter cost + cached_tokens + llama.cpp timings
	oaiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(
			"data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n" +
				"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":1000,\"completion_tokens\":200,\"cost\":0.0042,\"prompt_tokens_details\":{\"cached_tokens\":600}},\"timings\":{\"prompt_per_second\":420.5,\"predicted_per_second\":68.2}}\n\n" +
				"data: [DONE]\n\n",
		))
	}))
	defer oaiSrv.Close()

	oai := NewOpenAICompatProvider("or", config.ModelProfile{
		Dialect: config.DialectOpenAICompat,
		BaseURL: oaiSrv.URL + "/v1",
		Model:   "test",
	})
	ch, err := oai.Stream(context.Background(), ChatRequest{Messages: []Message{{Role: RoleUser, Content: "hi"}}})
	if err != nil {
		t.Fatal(err)
	}
	var got *Usage
	for ev := range ch {
		if ev.Type == EventUsage {
			got = ev.Usage
		}
	}
	if got == nil || got.CacheReadTokens != 600 || got.CostUSD != 0.0042 || got.PromptEvalRate != 420.5 || got.GenRate != 68.2 {
		t.Fatalf("unexpected OpenAI-compat telemetry: %+v", got)
	}

	// 2. Ollama nanosecond prompt_eval_duration & eval_duration -> exact TPS
	olSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(
			`{"message":{"role":"assistant","content":"ok"},"done":false}` + "\n" +
				`{"message":{"role":"assistant","content":""},"done":true,"prompt_eval_count":500,"prompt_eval_duration":500000000,"eval_count":100,"eval_duration":2000000000}` + "\n",
		))
	}))
	defer olSrv.Close()

	ol := NewOllamaProvider("ol", config.ModelProfile{
		Dialect: config.DialectOllama,
		BaseURL: olSrv.URL,
		Model:   "qwen",
	})
	ch, err = ol.Stream(context.Background(), ChatRequest{Messages: []Message{{Role: RoleUser, Content: "hi"}}})
	if err != nil {
		t.Fatal(err)
	}
	got = nil
	for ev := range ch {
		if ev.Type == EventUsage {
			got = ev.Usage
		}
	}
	if got == nil || got.PromptEvalRate < 999 || got.PromptEvalRate > 1001 || got.GenRate < 49.9 || got.GenRate > 50.1 {
		t.Fatalf("unexpected Ollama TPS telemetry: %+v", got)
	}
}

func TestOmitMaxTokensWhenUnsetAndFormatProviderErrors(t *testing.T) {
	// 1. OpenAI-compat / OpenRouter omits "max_tokens" completely when MaxTokens == 0!
	var rawBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&rawBody)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
	}))
	defer srv.Close()

	oai := NewOpenAICompatProvider("openrouter", config.ModelProfile{
		Dialect: config.DialectOpenAICompat,
		BaseURL: srv.URL + "/v1",
		Model:   "amazon/ergo-1.0",
		// MaxTokens intentionally 0 (unset)
	})
	ch, err := oai.Stream(context.Background(), ChatRequest{
		Messages: []Message{{Role: RoleUser, Content: "hi"}},
		Thinking: config.ThinkingMax,
	})
	if err != nil {
		t.Fatal(err)
	}
	for range ch {
	}
	if _, present := rawBody["max_tokens"]; present {
		t.Fatalf("expected max_tokens to be OMITTED when unset, got payload: %+v", rawBody)
	}

	// 2. OpenRouter HTTP 429 JSON error with nested metadata.raw + Retry-After formats cleanly!
	err429Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "5")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"code":429,"message":"Provider returned error","metadata":{"provider_name":"DeepInfra","raw":"{\"error\":{\"message\":\"Rate limit exceeded\"}}"}}}`))
	}))
	defer err429Srv.Close()

	oai429 := NewOpenAICompatProvider("openrouter", config.ModelProfile{
		Dialect: config.DialectOpenAICompat,
		BaseURL: err429Srv.URL + "/v1",
		Model:   "test",
	})
	_, err = oai429.Stream(context.Background(), ChatRequest{Messages: []Message{{Role: RoleUser, Content: "hi"}}})
	if err == nil {
		t.Fatal("expected HTTP 429 error")
	}
	for _, want := range []string{"429", "DeepInfra", "Rate limit exceeded", "retry after 5s"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("expected %q in formatted 429 error, got: %q", want, err.Error())
		}
	}

	// 3. OpenRouter mid-stream SSE error chunk preserves code, provider, and raw detail!
	sseErrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(`data: {"error":{"code":502,"message":"Provider returned error","metadata":{"provider_name":"Amazon","raw":"Upstream model timeout"}}}` + "\n\n"))
	}))
	defer sseErrSrv.Close()

	oaiSSE := NewOpenAICompatProvider("openrouter", config.ModelProfile{
		Dialect: config.DialectOpenAICompat,
		BaseURL: sseErrSrv.URL + "/v1",
		Model:   "test",
	})
	ch, err = oaiSSE.Stream(context.Background(), ChatRequest{Messages: []Message{{Role: RoleUser, Content: "hi"}}})
	if err != nil {
		t.Fatal(err)
	}
	var gotErr error
	for ev := range ch {
		if ev.Type == EventError {
			gotErr = ev.Err
		}
	}
	if gotErr == nil || !strings.Contains(gotErr.Error(), "502") || !strings.Contains(gotErr.Error(), "Amazon") || !strings.Contains(gotErr.Error(), "Upstream model timeout") {
		t.Fatalf("unexpected SSE stream error formatting: %v", gotErr)
	}

	// 4. OpenRouter finish_reason="error" followed by [DONE] emits EventError (NOT EventDone)!
	finErrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(
			`data: {"choices":[{"delta":{"reasoning":"thinking..."},"finish_reason":"error","native_finish_reason":"upstream_overloaded"}]}` + "\n\n" +
				"data: [DONE]\n\n",
		))
	}))
	defer finErrSrv.Close()

	oaiFinErr := NewOpenAICompatProvider("openrouter", config.ModelProfile{
		Dialect: config.DialectOpenAICompat,
		BaseURL: finErrSrv.URL + "/v1",
		Model:   "test",
	})
	ch, err = oaiFinErr.Stream(context.Background(), ChatRequest{Messages: []Message{{Role: RoleUser, Content: "hi"}}})
	if err != nil {
		t.Fatal(err)
	}
	gotErr = nil
	sawDone := false
	for ev := range ch {
		if ev.Type == EventError {
			gotErr = ev.Err
		}
		if ev.Type == EventDone {
			sawDone = true
		}
	}
	if sawDone || gotErr == nil || !strings.Contains(gotErr.Error(), "upstream_overloaded") {
		t.Fatalf("expected EventError (no EventDone) on finish_reason=error, sawDone=%v err=%v", sawDone, gotErr)
	}
}
