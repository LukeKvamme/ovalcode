package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/LukeKvamme/ovalcode/internal/config"
)

// OpenAICompatProvider talks to any OpenAI Chat Completions compatible server
// (OpenAI, OpenRouter, llama-server, vLLM, LM Studio, Docker Model Runner, etc.).
type OpenAICompatProvider struct {
	name    string
	profile config.ModelProfile
	client  *http.Client
}

func NewOpenAICompatProvider(name string, profile config.ModelProfile) *OpenAICompatProvider {
	return &OpenAICompatProvider{
		name:    name,
		profile: profile,
		client:  newStreamingHTTPClient(profile.EffectiveTimeouts()),
	}
}

func (p *OpenAICompatProvider) Name() string                 { return p.name }
func (p *OpenAICompatProvider) Profile() config.ModelProfile { return p.profile }

type oaiChatRequest struct {
	Model           string            `json:"model"`
	Messages        []oaiMessage      `json:"messages"`
	Tools           []oaiTool         `json:"tools,omitempty"`
	Stream          bool              `json:"stream"`
	StreamOptions   *oaiStreamOptions `json:"stream_options,omitempty"`
	MaxTokens       int               `json:"max_tokens,omitempty"`
	ReasoningEffort string            `json:"reasoning_effort,omitempty"`
}

type oaiStreamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

type oaiMessage struct {
	Role       string        `json:"role"`
	Content    any           `json:"content,omitempty"`
	ToolCalls  []oaiToolCall `json:"tool_calls,omitempty"`
	ToolCallID string        `json:"tool_call_id,omitempty"`
	Name       string        `json:"name,omitempty"`
}

type oaiTool struct {
	Type     string      `json:"type"`
	Function oaiFunction `json:"function"`
}

type oaiFunction struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

type oaiToolCall struct {
	Index    *int            `json:"index,omitempty"`
	ID       string          `json:"id,omitempty"`
	Type     string          `json:"type,omitempty"`
	Function oaiFunctionCall `json:"function"`
}

type oaiFunctionCall struct {
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
}

type oaiStreamChunk struct {
	Choices []struct {
		Delta struct {
			Content          string        `json:"content"`
			ReasoningContent string        `json:"reasoning_content"`
			Reasoning        string        `json:"reasoning"`
			ToolCalls        []oaiToolCall `json:"tool_calls"`
		} `json:"delta"`
		FinishReason       *string `json:"finish_reason"`
		NativeFinishReason *string `json:"native_finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens        int     `json:"prompt_tokens"`
		CompletionTokens    int     `json:"completion_tokens"`
		Cost                float64 `json:"cost"`
		PromptTokensDetails *struct {
			CachedTokens int `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
	} `json:"usage"`
	Timings *struct {
		PromptPerSecond    float64 `json:"prompt_per_second"`
		PredictedPerSecond float64 `json:"predicted_per_second"`
	} `json:"timings"`
	Error *providerErrorDetail `json:"error"`
}

func (p *OpenAICompatProvider) endpoint(suffix string) string {
	base := strings.TrimRight(strings.TrimSpace(p.profile.BaseURL), "/")
	if base == "" {
		base = "https://api.openai.com/v1"
	}
	return base + suffix
}

func (p *OpenAICompatProvider) Stream(ctx context.Context, req ChatRequest) (<-chan StreamEvent, error) {
	model := req.Model
	if model == "" {
		model = p.profile.Model
	}
	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = p.profile.MaxTokens
	}

	payload := oaiChatRequest{
		Model:           model,
		Messages:        buildOAIMessages(req.SystemPrompt, req.Messages),
		Tools:           buildOAITools(req.Tools),
		Stream:          true,
		StreamOptions:   &oaiStreamOptions{IncludeUsage: true},
		MaxTokens:       maxTokens,
		ReasoningEffort: mapOAIReasoningEffort(req.Thinking, p.profile.BaseURL),
	}

	reqStart := time.Now()
	resp, err := p.doChatRequest(ctx, payload)
	if err != nil {
		return nil, err
	}

	// Some local or older OpenAI-compatible servers reject stream_options or reasoning_effort with HTTP 400; retry cleanly without them.
	for attempt := 0; attempt < 2 && resp.StatusCode == http.StatusBadRequest; attempt++ {
		snippet := readErrorSnippet(resp.Body)
		_ = resp.Body.Close()
		lower := strings.ToLower(snippet)
		retried := false
		if payload.StreamOptions != nil && strings.Contains(lower, "stream_options") {
			payload.StreamOptions = nil
			retried = true
		}
		if payload.ReasoningEffort != "" && (strings.Contains(lower, "reasoning_effort") || strings.Contains(lower, "reasoning")) {
			payload.ReasoningEffort = ""
			retried = true
		}
		if !retried {
			return nil, formatProviderHTTPError("openai_compat", resp.StatusCode, snippet, resp.Header)
		}
		resp, err = p.doChatRequest(ctx, payload)
		if err != nil {
			return nil, err
		}
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := readErrorSnippet(resp.Body)
		hdrs := resp.Header.Clone()
		_ = resp.Body.Close()
		return nil, formatProviderHTTPError("openai_compat", resp.StatusCode, snippet, hdrs)
	}

	events := make(chan StreamEvent, 32)
	idleTimeout := time.Duration(p.profile.EffectiveTimeouts().StreamIdleSeconds) * time.Second

	go func() {
		defer close(events)
		defer func() { _ = resp.Body.Close() }()

		type accToolCall struct {
			id   string
			name string
			args strings.Builder
		}
		acc := map[int]*accToolCall{}
		var stopReason string
		var nativeStopReason string
		doneSent := false
		var firstTokenAt time.Time
		var lastUsage *Usage
		var promptTPS, genTPS float64

		markFirstToken := func() {
			if firstTokenAt.IsZero() {
				firstTokenAt = time.Now()
			}
		}

		flushToolsAndDone := func() {
			if doneSent {
				return
			}
			doneSent = true
			indices := make([]int, 0, len(acc))
			for idx := range acc {
				indices = append(indices, idx)
			}
			slices.Sort(indices)
			for _, idx := range indices {
				tc := acc[idx]
				id := tc.id
				if id == "" {
					id = fmt.Sprintf("call_%d", idx)
				}
				rawArgs := strings.TrimSpace(tc.args.String())
				if rawArgs == "" {
					rawArgs = "{}"
				}
				sendEvent(ctx, events, StreamEvent{
					Type: EventToolCall,
					ToolCall: &ToolCall{
						ID:        id,
						Name:      tc.name,
						Arguments: json.RawMessage(rawArgs),
					},
				})
			}

			// Emit enriched usage + timing metrics right before EventDone.
			var ttft time.Duration
			if !firstTokenAt.IsZero() {
				ttft = firstTokenAt.Sub(reqStart)
			}
			if lastUsage != nil || ttft > 0 || genTPS > 0 || promptTPS > 0 {
				u := Usage{
					TTFT:           ttft,
					PromptEvalRate: promptTPS,
					GenRate:        genTPS,
				}
				if lastUsage != nil {
					u.PromptTokens = lastUsage.PromptTokens
					u.CompletionTokens = lastUsage.CompletionTokens
					u.CacheReadTokens = lastUsage.CacheReadTokens
					u.CostUSD = lastUsage.CostUSD
				}
				if u.GenRate == 0 && u.CompletionTokens > 0 && !firstTokenAt.IsZero() {
					if genDur := time.Since(firstTokenAt); genDur >= 10*time.Millisecond {
						u.GenRate = float64(u.CompletionTokens) / genDur.Seconds()
					}
				}
				sendEvent(ctx, events, StreamEvent{Type: EventUsage, Usage: &u})
			}

			if stopReason == "error" {
				detail := "upstream provider returned finish_reason=error"
				if nativeStopReason != "" && nativeStopReason != "error" {
					detail = fmt.Sprintf("upstream provider returned finish_reason=error (native: %s)", nativeStopReason)
				}
				sendEvent(ctx, events, StreamEvent{
					Type: EventError,
					Err:  fmt.Errorf("LLM stream error: %s", detail),
				})
				return
			}

			sendEvent(ctx, events, StreamEvent{
				Type:       EventDone,
				StopReason: stopReason,
			})
		}

		err := scanLinesWithIdleTimeout(ctx, resp.Body, idleTimeout, func(line string) error {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, ":") {
				return nil
			}
			data, ok := strings.CutPrefix(line, "data:")
			if !ok {
				return nil
			}
			data = strings.TrimSpace(data)
			if data == "" {
				return nil
			}
			if data == "[DONE]" {
				flushToolsAndDone()
				return nil
			}

			var chunk oaiStreamChunk
			if err := json.Unmarshal([]byte(data), &chunk); err != nil {
				return fmt.Errorf("decode openai_compat SSE chunk: %w", err)
			}
			if chunk.Error != nil && (chunk.Error.Message != "" || len(chunk.Error.Code) > 0) {
				return formatProviderStreamError("openai_compat", chunk.Error)
			}

			if chunk.Timings != nil {
				if chunk.Timings.PromptPerSecond > 0 {
					promptTPS = chunk.Timings.PromptPerSecond
				}
				if chunk.Timings.PredictedPerSecond > 0 {
					genTPS = chunk.Timings.PredictedPerSecond
				}
			}

			if chunk.Usage != nil && (chunk.Usage.PromptTokens > 0 || chunk.Usage.CompletionTokens > 0 || chunk.Usage.Cost > 0) {
				u := &Usage{
					PromptTokens:     chunk.Usage.PromptTokens,
					CompletionTokens: chunk.Usage.CompletionTokens,
					CostUSD:          chunk.Usage.Cost,
				}
				if chunk.Usage.PromptTokensDetails != nil {
					u.CacheReadTokens = chunk.Usage.PromptTokensDetails.CachedTokens
				}
				lastUsage = u
			}

			for _, ch := range chunk.Choices {
				reasoning := ch.Delta.ReasoningContent
				if reasoning == "" {
					reasoning = ch.Delta.Reasoning
				}
				if reasoning != "" {
					markFirstToken()
					sendEvent(ctx, events, StreamEvent{
						Type:     EventThinkingDelta,
						Thinking: reasoning,
					})
				}
				if ch.Delta.Content != "" {
					markFirstToken()
					sendEvent(ctx, events, StreamEvent{
						Type: EventTextDelta,
						Text: ch.Delta.Content,
					})
				}
				for i, tc := range ch.Delta.ToolCalls {
					markFirstToken()
					idx := i
					if tc.Index != nil {
						idx = *tc.Index
					}
					entry, ok := acc[idx]
					if !ok {
						entry = &accToolCall{}
						acc[idx] = entry
					}
					if tc.ID != "" {
						entry.id = tc.ID
					}
					if tc.Function.Name != "" {
						entry.name += tc.Function.Name
					}
					if tc.Function.Arguments != "" {
						entry.args.WriteString(tc.Function.Arguments)
					}
				}
				if ch.FinishReason != nil && *ch.FinishReason != "" {
					stopReason = *ch.FinishReason
				}
				if ch.NativeFinishReason != nil && *ch.NativeFinishReason != "" {
					nativeStopReason = *ch.NativeFinishReason
				}
			}
			return nil
		})

		if err != nil {
			sendEvent(ctx, events, StreamEvent{Type: EventError, Err: err})
			return
		}
		flushToolsAndDone()
	}()

	return events, nil
}

func (p *OpenAICompatProvider) doChatRequest(ctx context.Context, payload oaiChatRequest) (*http.Response, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal openai_compat request: %w", err)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint("/chat/completions"), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")
	if apiKey := p.profile.ResolveAPIKey(); apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+apiKey)
	}
	applyExtraHeaders(httpReq, p.profile.Headers)
	return p.client.Do(httpReq)
}

func (p *OpenAICompatProvider) ListModels(ctx context.Context) ([]ModelInfo, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, p.endpoint("/models"), nil)
	if err != nil {
		return nil, err
	}
	if apiKey := p.profile.ResolveAPIKey(); apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+apiKey)
	}
	applyExtraHeaders(httpReq, p.profile.Headers)

	resp, err := p.client.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("list models HTTP %d: %s", resp.StatusCode, readErrorSnippet(resp.Body))
	}

	var parsed struct {
		Data []struct {
			ID            string `json:"id"`
			OwnedBy       string `json:"owned_by"`
			ContextLength int    `json:"context_length"`
			TopProvider   *struct {
				ContextLength int `json:"context_length"`
			} `json:"top_provider"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, fmt.Errorf("decode models list: %w", err)
	}

	out := make([]ModelInfo, 0, len(parsed.Data))
	for _, m := range parsed.Data {
		ctxLen := m.ContextLength
		if ctxLen == 0 && m.TopProvider != nil {
			ctxLen = m.TopProvider.ContextLength
		}
		out = append(out, ModelInfo{
			ID:            m.ID,
			OwnedBy:       m.OwnedBy,
			ContextWindow: ctxLen,
		})
	}
	return out, nil
}

func buildOAIMessages(systemPrompt string, msgs []Message) []oaiMessage {
	out := make([]oaiMessage, 0, len(msgs)+1)
	if strings.TrimSpace(systemPrompt) != "" {
		out = append(out, oaiMessage{Role: "system", Content: systemPrompt})
	}
	for _, m := range msgs {
		switch m.Role {
		case RoleSystem:
			out = append(out, oaiMessage{Role: "system", Content: m.Content})
		case RoleUser:
			out = append(out, oaiMessage{Role: "user", Content: m.Content})
		case RoleAssistant:
			msg := oaiMessage{Role: "assistant"}
			if m.Content != "" {
				msg.Content = m.Content
			}
			for _, tc := range m.ToolCalls {
				args := strings.TrimSpace(string(tc.Arguments))
				if args == "" {
					args = "{}"
				}
				msg.ToolCalls = append(msg.ToolCalls, oaiToolCall{
					ID:   tc.ID,
					Type: "function",
					Function: oaiFunctionCall{
						Name:      tc.Name,
						Arguments: args,
					},
				})
			}
			out = append(out, msg)
		case RoleTool:
			out = append(out, oaiMessage{
				Role:       "tool",
				ToolCallID: m.ToolCallID,
				Name:       m.ToolName,
				Content:    m.Content,
			})
		}
	}
	return out
}

func mapOAIReasoningEffort(level, baseURL string) string {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "", config.ThinkingAuto:
		return ""
	case config.ThinkingOff:
		return "none"
	case config.ThinkingLow:
		return "low"
	case config.ThinkingMedium:
		return "medium"
	case config.ThinkingHigh:
		return "high"
	case config.ThinkingMax:
		if strings.Contains(strings.ToLower(baseURL), "openrouter.ai") {
			return "xhigh"
		}
		return "high"
	default:
		return ""
	}
}

func buildOAITools(tools []ToolDefinition) []oaiTool {
	if len(tools) == 0 {
		return nil
	}
	out := make([]oaiTool, 0, len(tools))
	for _, t := range tools {
		params := t.Parameters
		if len(params) == 0 {
			params = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		out = append(out, oaiTool{
			Type: "function",
			Function: oaiFunction{
				Name:        t.Name,
				Description: t.Description,
				Parameters:  params,
			},
		})
	}
	return out
}
