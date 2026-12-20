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

const anthropicAPIVersion = "2023-06-01"

// AnthropicProvider implements the native Anthropic Messages streaming API.
type AnthropicProvider struct {
	name    string
	profile config.ModelProfile
	client  *http.Client
}

func NewAnthropicProvider(name string, profile config.ModelProfile) *AnthropicProvider {
	return &AnthropicProvider{
		name:    name,
		profile: profile,
		client:  newStreamingHTTPClient(profile.EffectiveTimeouts()),
	}
}

func (p *AnthropicProvider) Name() string                 { return p.name }
func (p *AnthropicProvider) Profile() config.ModelProfile { return p.profile }

type anthropicRequest struct {
	Model     string             `json:"model"`
	MaxTokens int                `json:"max_tokens"`
	System    string             `json:"system,omitempty"`
	Messages  []anthropicMessage `json:"messages"`
	Tools     []anthropicTool    `json:"tools,omitempty"`
	Thinking  *anthropicThinking `json:"thinking,omitempty"`
	Stream    bool               `json:"stream"`
}

type anthropicThinking struct {
	Type         string `json:"type"`
	BudgetTokens int    `json:"budget_tokens,omitempty"`
}

type anthropicMessage struct {
	Role    string                  `json:"role"`
	Content []anthropicContentBlock `json:"content"`
}

type anthropicContentBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Content   string          `json:"content,omitempty"`
	IsError   bool            `json:"is_error,omitempty"`
}

type anthropicTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema"`
}

func (p *AnthropicProvider) messagesURL() string {
	base := strings.TrimRight(strings.TrimSpace(p.profile.BaseURL), "/")
	if base == "" {
		base = "https://api.anthropic.com"
	}
	if strings.HasSuffix(base, "/v1") {
		return base + "/messages"
	}
	return base + "/v1/messages"
}

func (p *AnthropicProvider) Stream(ctx context.Context, req ChatRequest) (<-chan StreamEvent, error) {
	model := req.Model
	if model == "" {
		model = p.profile.Model
	}
	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = p.profile.EffectiveMaxTokens()
	}

	var thinkingCfg *anthropicThinking
	switch strings.ToLower(strings.TrimSpace(req.Thinking)) {
	case config.ThinkingOff:
		thinkingCfg = &anthropicThinking{Type: "disabled"}
	case config.ThinkingLow:
		thinkingCfg = &anthropicThinking{Type: "enabled", BudgetTokens: 2048}
	case config.ThinkingMedium:
		thinkingCfg = &anthropicThinking{Type: "enabled", BudgetTokens: 8192}
	case config.ThinkingHigh:
		thinkingCfg = &anthropicThinking{Type: "enabled", BudgetTokens: 16384}
	case config.ThinkingMax:
		thinkingCfg = &anthropicThinking{Type: "enabled", BudgetTokens: 32768}
	}
	if thinkingCfg != nil && thinkingCfg.BudgetTokens > 0 && maxTokens <= thinkingCfg.BudgetTokens {
		maxTokens = thinkingCfg.BudgetTokens + 8192
	}

	payload := anthropicRequest{
		Model:     model,
		MaxTokens: maxTokens,
		System:    strings.TrimSpace(req.SystemPrompt),
		Messages:  buildAnthropicMessages(req.Messages),
		Tools:     buildAnthropicTools(req.Tools),
		Thinking:  thinkingCfg,
		Stream:    true,
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal anthropic request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.messagesURL(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")
	httpReq.Header.Set("anthropic-version", anthropicAPIVersion)
	if apiKey := p.profile.ResolveAPIKey(); apiKey != "" {
		httpReq.Header.Set("x-api-key", apiKey)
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
		return nil, formatProviderHTTPError("anthropic", resp.StatusCode, snippet, hdrs)
	}

	events := make(chan StreamEvent, 32)
	idleTimeout := time.Duration(p.profile.EffectiveTimeouts().StreamIdleSeconds) * time.Second

	go func() {
		defer close(events)
		defer func() { _ = resp.Body.Close() }()

		type activeTool struct {
			id   string
			name string
			args strings.Builder
		}
		blocks := map[int]*activeTool{}
		var currentEvent string
		var usage Usage
		var stopReason string
		var firstTokenAt time.Time
		doneSent := false

		markFirstToken := func() {
			if firstTokenAt.IsZero() {
				firstTokenAt = time.Now()
			}
		}

		emitUsage := func() {
			if !firstTokenAt.IsZero() {
				usage.TTFT = firstTokenAt.Sub(reqStart)
				if usage.CompletionTokens > 0 {
					if genDur := time.Since(firstTokenAt); genDur >= 10*time.Millisecond {
						usage.GenRate = float64(usage.CompletionTokens) / genDur.Seconds()
					}
				}
			}
			if usage.PromptTokens > 0 || usage.CompletionTokens > 0 || usage.TTFT > 0 {
				u := usage
				sendEvent(ctx, events, StreamEvent{Type: EventUsage, Usage: &u})
			}
		}

		err := scanLinesWithIdleTimeout(ctx, resp.Body, idleTimeout, func(line string) error {
			line = strings.TrimSpace(line)
			if line == "" {
				currentEvent = ""
				return nil
			}
			if ev, ok := strings.CutPrefix(line, "event:"); ok {
				currentEvent = strings.TrimSpace(ev)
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

			var env struct {
				Type  string `json:"type"`
				Index int    `json:"index"`
				Error *struct {
					Type    string `json:"type"`
					Message string `json:"message"`
				} `json:"error"`
				Message *struct {
					Usage *struct {
						InputTokens              int `json:"input_tokens"`
						OutputTokens             int `json:"output_tokens"`
						CacheReadInputTokens     int `json:"cache_read_input_tokens"`
						CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
					} `json:"usage"`
				} `json:"message"`
				ContentBlock *struct {
					Type  string          `json:"type"`
					ID    string          `json:"id"`
					Name  string          `json:"name"`
					Input json.RawMessage `json:"input"`
				} `json:"content_block"`
				Delta *struct {
					Type        string `json:"type"`
					Text        string `json:"text"`
					Thinking    string `json:"thinking"`
					PartialJSON string `json:"partial_json"`
					StopReason  string `json:"stop_reason"`
				} `json:"delta"`
				Usage *struct {
					InputTokens              int `json:"input_tokens"`
					OutputTokens             int `json:"output_tokens"`
					CacheReadInputTokens     int `json:"cache_read_input_tokens"`
					CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
				} `json:"usage"`
			}
			if err := json.Unmarshal([]byte(data), &env); err != nil {
				return fmt.Errorf("decode anthropic SSE event (%s): %w", currentEvent, err)
			}

			evType := env.Type
			if evType == "" {
				evType = currentEvent
			}

			switch evType {
			case "error":
				detail := &providerErrorDetail{Message: "unknown error"}
				if env.Error != nil {
					detail.Type = env.Error.Type
					if env.Error.Message != "" {
						detail.Message = env.Error.Message
					}
				}
				return formatProviderStreamError("anthropic", detail)
			case "message_start":
				if env.Message != nil && env.Message.Usage != nil {
					u := env.Message.Usage
					usage.CacheReadTokens = u.CacheReadInputTokens
					usage.CacheWriteTokens = u.CacheCreationInputTokens
					// Normalize PromptTokens to total input tokens (uncached + cache_read + cache_write)
					// so CacheReadTokens / PromptTokens is a consistent 0-100% ratio across providers.
					usage.PromptTokens = u.InputTokens + u.CacheReadInputTokens + u.CacheCreationInputTokens
					usage.CompletionTokens = u.OutputTokens
				}
			case "content_block_start":
				if env.ContentBlock != nil && env.ContentBlock.Type == "tool_use" {
					markFirstToken()
					tb := &activeTool{
						id:   env.ContentBlock.ID,
						name: env.ContentBlock.Name,
					}
					if len(env.ContentBlock.Input) > 0 && string(env.ContentBlock.Input) != "{}" && string(env.ContentBlock.Input) != "null" {
						tb.args.Write(env.ContentBlock.Input)
					}
					blocks[env.Index] = tb
				}
			case "content_block_delta":
				if env.Delta == nil {
					return nil
				}
				switch env.Delta.Type {
				case "text_delta":
					if env.Delta.Text != "" {
						markFirstToken()
						sendEvent(ctx, events, StreamEvent{Type: EventTextDelta, Text: env.Delta.Text})
					}
				case "thinking_delta":
					if env.Delta.Thinking != "" {
						markFirstToken()
						sendEvent(ctx, events, StreamEvent{Type: EventThinkingDelta, Thinking: env.Delta.Thinking})
					}
				case "input_json_delta":
					if tb, ok := blocks[env.Index]; ok {
						tb.args.WriteString(env.Delta.PartialJSON)
					}
				}
			case "content_block_stop":
				if tb, ok := blocks[env.Index]; ok {
					delete(blocks, env.Index)
					rawArgs := strings.TrimSpace(tb.args.String())
					if rawArgs == "" {
						rawArgs = "{}"
					}
					id := tb.id
					if id == "" {
						id = fmt.Sprintf("toolu_%d", env.Index)
					}
					sendEvent(ctx, events, StreamEvent{
						Type: EventToolCall,
						ToolCall: &ToolCall{
							ID:        id,
							Name:      tb.name,
							Arguments: json.RawMessage(rawArgs),
						},
					})
				}
			case "message_delta":
				if env.Delta != nil && env.Delta.StopReason != "" {
					stopReason = env.Delta.StopReason
				}
				if env.Usage != nil {
					if env.Usage.CacheReadInputTokens > 0 {
						usage.CacheReadTokens = env.Usage.CacheReadInputTokens
					}
					if env.Usage.CacheCreationInputTokens > 0 {
						usage.CacheWriteTokens = env.Usage.CacheCreationInputTokens
					}
					if env.Usage.InputTokens > 0 {
						usage.PromptTokens = env.Usage.InputTokens + usage.CacheReadTokens + usage.CacheWriteTokens
					}
					if env.Usage.OutputTokens > 0 {
						usage.CompletionTokens = env.Usage.OutputTokens
					}
				}
			case "message_stop":
				emitUsage()
				doneSent = true
				sendEvent(ctx, events, StreamEvent{Type: EventDone, StopReason: stopReason})
			}
			return nil
		})

		if err != nil {
			sendEvent(ctx, events, StreamEvent{Type: EventError, Err: err})
			return
		}
		if !doneSent {
			emitUsage()
			sendEvent(ctx, events, StreamEvent{Type: EventDone, StopReason: stopReason})
		}
	}()

	return events, nil
}

func buildAnthropicMessages(msgs []Message) []anthropicMessage {
	var out []anthropicMessage
	for _, m := range msgs {
		switch m.Role {
		case RoleUser:
			block := anthropicContentBlock{Type: "text", Text: m.Content}
			if len(out) > 0 && out[len(out)-1].Role == "user" {
				out[len(out)-1].Content = append(out[len(out)-1].Content, block)
			} else {
				out = append(out, anthropicMessage{Role: "user", Content: []anthropicContentBlock{block}})
			}
		case RoleAssistant:
			var blocks []anthropicContentBlock
			if m.Content != "" {
				blocks = append(blocks, anthropicContentBlock{Type: "text", Text: m.Content})
			}
			for _, tc := range m.ToolCalls {
				input := tc.Arguments
				if !json.Valid(input) || len(bytes.TrimSpace(input)) == 0 {
					input = json.RawMessage(`{}`)
				}
				blocks = append(blocks, anthropicContentBlock{
					Type:  "tool_use",
					ID:    tc.ID,
					Name:  tc.Name,
					Input: input,
				})
			}
			if len(blocks) > 0 {
				out = append(out, anthropicMessage{Role: "assistant", Content: blocks})
			}
		case RoleTool:
			// Anthropic requires tool_result blocks inside a "user" turn, grouped if multiple.
			block := anthropicContentBlock{
				Type:      "tool_result",
				ToolUseID: m.ToolCallID,
				Content:   m.Content,
				IsError:   m.IsError,
			}
			if len(out) > 0 && out[len(out)-1].Role == "user" {
				out[len(out)-1].Content = append(out[len(out)-1].Content, block)
			} else {
				out = append(out, anthropicMessage{Role: "user", Content: []anthropicContentBlock{block}})
			}
		}
	}
	return out
}

func buildAnthropicTools(tools []ToolDefinition) []anthropicTool {
	if len(tools) == 0 {
		return nil
	}
	out := make([]anthropicTool, 0, len(tools))
	for _, t := range tools {
		schema := t.Parameters
		if len(schema) == 0 {
			schema = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		out = append(out, anthropicTool{
			Name:        t.Name,
			Description: t.Description,
			InputSchema: schema,
		})
	}
	return out
}
