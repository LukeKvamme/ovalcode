package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/LukeKvamme/ovalcode/internal/config"
)

// OllamaProvider implements the native Ollama HTTP API (/api/chat, /api/tags),
// supporting num_ctx, keep_alive, thinking tokens, tool calls, and local model discovery.
type OllamaProvider struct {
	name    string
	profile config.ModelProfile
	client  *http.Client
}

func NewOllamaProvider(name string, profile config.ModelProfile) *OllamaProvider {
	return &OllamaProvider{
		name:    name,
		profile: profile,
		client:  newStreamingHTTPClient(profile.EffectiveTimeouts()),
	}
}

func (p *OllamaProvider) Name() string                 { return p.name }
func (p *OllamaProvider) Profile() config.ModelProfile { return p.profile }

type ollamaChatRequest struct {
	Model     string          `json:"model"`
	Messages  []ollamaMessage `json:"messages"`
	Tools     []oaiTool       `json:"tools,omitempty"`
	Stream    bool            `json:"stream"`
	Think     any             `json:"think,omitempty"`
	KeepAlive string          `json:"keep_alive,omitempty"`
	Options   map[string]any  `json:"options,omitempty"`
}

type ollamaMessage struct {
	Role      string           `json:"role"`
	Content   string           `json:"content"`
	Thinking  string           `json:"thinking,omitempty"`
	ToolCalls []ollamaToolCall `json:"tool_calls,omitempty"`
	ToolName  string           `json:"tool_name,omitempty"`
}

type ollamaToolCall struct {
	ID       string             `json:"id,omitempty"`
	Function ollamaFunctionCall `json:"function"`
}

type ollamaFunctionCall struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

type ollamaStreamChunk struct {
	Message *struct {
		Role      string           `json:"role"`
		Content   string           `json:"content"`
		Thinking  string           `json:"thinking"`
		ToolCalls []ollamaToolCall `json:"tool_calls"`
	} `json:"message"`
	Done               bool   `json:"done"`
	DoneReason         string `json:"done_reason"`
	PromptEvalCount    int    `json:"prompt_eval_count"`
	PromptEvalDuration int64  `json:"prompt_eval_duration"`
	EvalCount          int    `json:"eval_count"`
	EvalDuration       int64  `json:"eval_duration"`
	Error              string `json:"error"`
}

func (p *OllamaProvider) endpoint(suffix string) string {
	base := strings.TrimRight(strings.TrimSpace(p.profile.BaseURL), "/")
	if base == "" {
		base = "http://localhost:11434"
	}
	return base + suffix
}

func (p *OllamaProvider) Stream(ctx context.Context, req ChatRequest) (<-chan StreamEvent, error) {
	model := req.Model
	if model == "" {
		model = p.profile.Model
	}

	opts := map[string]any{}
	if p.profile.Ollama != nil && p.profile.Ollama.NumCtx > 0 {
		opts["num_ctx"] = p.profile.Ollama.NumCtx
	} else if p.profile.ContextWindow > 0 {
		opts["num_ctx"] = p.profile.ContextWindow
	}
	if req.MaxTokens > 0 {
		opts["num_predict"] = req.MaxTokens
	} else if p.profile.MaxTokens > 0 {
		opts["num_predict"] = p.profile.MaxTokens
	}

	var keepAlive string
	if p.profile.Ollama != nil {
		keepAlive = p.profile.Ollama.KeepAlive
	}

	var thinkVal any
	switch strings.ToLower(strings.TrimSpace(req.Thinking)) {
	case config.ThinkingOff:
		thinkVal = false
	case config.ThinkingLow, config.ThinkingMedium, config.ThinkingHigh, config.ThinkingMax:
		thinkVal = strings.ToLower(strings.TrimSpace(req.Thinking))
	}

	payload := ollamaChatRequest{
		Model:     model,
		Messages:  buildOllamaMessages(req.SystemPrompt, req.Messages),
		Tools:     buildOAITools(req.Tools),
		Stream:    true,
		Think:     thinkVal,
		KeepAlive: keepAlive,
	}
	if len(opts) > 0 {
		payload.Options = opts
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal ollama request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint("/api/chat"), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if apiKey := p.profile.ResolveAPIKey(); apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+apiKey)
	}
	applyExtraHeaders(httpReq, p.profile.Headers)

	reqStart := time.Now()
	resp, err := p.client.Do(httpReq)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := readErrorSnippet(resp.Body)
		hdrs := resp.Header.Clone()
		_ = resp.Body.Close()
		return nil, formatProviderHTTPError("ollama", resp.StatusCode, snippet, hdrs)
	}

	events := make(chan StreamEvent, 32)
	idleTimeout := time.Duration(p.profile.EffectiveTimeouts().StreamIdleSeconds) * time.Second

	go func() {
		defer close(events)
		defer func() { _ = resp.Body.Close() }()

		callSeq := 0
		doneSent := false
		var firstTokenAt time.Time

		markFirstToken := func() {
			if firstTokenAt.IsZero() {
				firstTokenAt = time.Now()
			}
		}

		err := scanLinesWithIdleTimeout(ctx, resp.Body, idleTimeout, func(line string) error {
			line = strings.TrimSpace(line)
			if line == "" {
				return nil
			}
			var chunk ollamaStreamChunk
			if err := json.Unmarshal([]byte(line), &chunk); err != nil {
				return fmt.Errorf("decode ollama NDJSON chunk: %w", err)
			}
			if chunk.Error != "" {
				return fmt.Errorf("ollama error: %s", chunk.Error)
			}
			if chunk.Message != nil {
				if chunk.Message.Thinking != "" {
					markFirstToken()
					sendEvent(ctx, events, StreamEvent{
						Type:     EventThinkingDelta,
						Thinking: chunk.Message.Thinking,
					})
				}
				if chunk.Message.Content != "" {
					markFirstToken()
					sendEvent(ctx, events, StreamEvent{
						Type: EventTextDelta,
						Text: chunk.Message.Content,
					})
				}
				for _, tc := range chunk.Message.ToolCalls {
					markFirstToken()
					callSeq++
					id := tc.ID
					if id == "" {
						id = fmt.Sprintf("ollama_call_%d", callSeq)
					}
					args := tc.Function.Arguments
					if len(bytes.TrimSpace(args)) == 0 {
						args = json.RawMessage(`{}`)
					}
					sendEvent(ctx, events, StreamEvent{
						Type: EventToolCall,
						ToolCall: &ToolCall{
							ID:        id,
							Name:      tc.Function.Name,
							Arguments: args,
						},
					})
				}
			}
			if chunk.Done {
				if chunk.PromptEvalCount > 0 || chunk.EvalCount > 0 || !firstTokenAt.IsZero() {
					u := &Usage{
						PromptTokens:     chunk.PromptEvalCount,
						CompletionTokens: chunk.EvalCount,
					}
					if !firstTokenAt.IsZero() {
						u.TTFT = firstTokenAt.Sub(reqStart)
					}
					if chunk.PromptEvalCount > 0 && chunk.PromptEvalDuration > 0 {
						u.PromptEvalRate = float64(chunk.PromptEvalCount) / (float64(chunk.PromptEvalDuration) / 1e9)
					}
					if chunk.EvalCount > 0 && chunk.EvalDuration > 0 {
						u.GenRate = float64(chunk.EvalCount) / (float64(chunk.EvalDuration) / 1e9)
					} else if chunk.EvalCount > 0 && !firstTokenAt.IsZero() {
						if genDur := time.Since(firstTokenAt); genDur >= 10*time.Millisecond {
							u.GenRate = float64(chunk.EvalCount) / genDur.Seconds()
						}
					}
					sendEvent(ctx, events, StreamEvent{Type: EventUsage, Usage: u})
				}
				doneSent = true
				sendEvent(ctx, events, StreamEvent{
					Type:       EventDone,
					StopReason: chunk.DoneReason,
				})
			}
			return nil
		})

		if err != nil {
			sendEvent(ctx, events, StreamEvent{Type: EventError, Err: err})
			return
		}
		if !doneSent {
			sendEvent(ctx, events, StreamEvent{Type: EventDone})
		}
	}()

	return events, nil
}

func (p *OllamaProvider) ListModels(ctx context.Context) ([]ModelInfo, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, p.endpoint("/api/tags"), nil)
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
		return nil, fmt.Errorf("ollama /api/tags HTTP %d: %s", resp.StatusCode, readErrorSnippet(resp.Body))
	}

	var parsed struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, fmt.Errorf("decode ollama tags: %w", err)
	}

	out := make([]ModelInfo, 0, len(parsed.Models))
	for _, m := range parsed.Models {
		out = append(out, ModelInfo{ID: m.Name, OwnedBy: "ollama"})
	}
	return out, nil
}

func buildOllamaMessages(systemPrompt string, msgs []Message) []ollamaMessage {
	out := make([]ollamaMessage, 0, len(msgs)+1)
	if strings.TrimSpace(systemPrompt) != "" {
		out = append(out, ollamaMessage{Role: "system", Content: systemPrompt})
	}
	for _, m := range msgs {
		switch m.Role {
		case RoleSystem:
			out = append(out, ollamaMessage{Role: "system", Content: m.Content})
		case RoleUser:
			out = append(out, ollamaMessage{Role: "user", Content: m.Content})
		case RoleAssistant:
			msg := ollamaMessage{
				Role:     "assistant",
				Content:  m.Content,
				Thinking: m.Thinking,
			}
			for _, tc := range m.ToolCalls {
				args := tc.Arguments
				if !json.Valid(args) || len(bytes.TrimSpace(args)) == 0 {
					args = json.RawMessage(`{}`)
				}
				msg.ToolCalls = append(msg.ToolCalls, ollamaToolCall{
					ID: tc.ID,
					Function: ollamaFunctionCall{
						Name:      tc.Name,
						Arguments: args,
					},
				})
			}
			out = append(out, msg)
		case RoleTool:
			out = append(out, ollamaMessage{
				Role:     "tool",
				ToolName: m.ToolName,
				Content:  m.Content,
			})
		}
	}
	return out
}
