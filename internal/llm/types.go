package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/LukeKvamme/ovalcode/internal/config"
)

type Role string

const (
	RoleSystem    Role = "system"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
)

// ToolCall represents an assistant request to execute a tool.
type ToolCall struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// Message is a provider-agnostic conversation message.
type Message struct {
	Role       Role
	Content    string
	Thinking   string
	ToolCalls  []ToolCall
	ToolCallID string
	ToolName   string
	IsError    bool
}

// ToolDefinition describes one tool schema exposed to an LLM.
type ToolDefinition struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

// ChatRequest is passed to Provider.Stream.
type ChatRequest struct {
	Model        string
	SystemPrompt string
	Messages     []Message
	Tools        []ToolDefinition
	MaxTokens    int
	Thinking     string // auto, off, low, medium, high, max
}

// Usage captures prompt/completion/cache token counts, API cost, and inference timings.
type Usage struct {
	PromptTokens     int
	CompletionTokens int
	CacheReadTokens  int
	CacheWriteTokens int
	CostUSD          float64
	TTFT             time.Duration
	PromptEvalRate   float64 // prompt processing tokens/sec (local engines when reported)
	GenRate          float64 // generation tokens/sec (reported or measured)
	Estimated        bool
}

type EventType string

const (
	EventTextDelta     EventType = "text_delta"
	EventThinkingDelta EventType = "thinking_delta"
	EventToolCall      EventType = "tool_call"
	EventUsage         EventType = "usage"
	EventDone          EventType = "done"
	EventError         EventType = "error"
)

// StreamEvent is emitted asynchronously by Provider.Stream.
type StreamEvent struct {
	Type       EventType
	Text       string
	Thinking   string
	ToolCall   *ToolCall
	Usage      *Usage
	StopReason string
	Err        error
}

// ModelInfo describes a model returned by a provider's discovery API.
type ModelInfo struct {
	ID            string
	OwnedBy       string
	ContextWindow int
}

// Provider streams completions from a single configured LLM backend.
type Provider interface {
	Name() string
	Profile() config.ModelProfile
	Stream(ctx context.Context, req ChatRequest) (<-chan StreamEvent, error)
}

// ModelDiscoverer is optionally implemented by providers that can list available models.
type ModelDiscoverer interface {
	ListModels(ctx context.Context) ([]ModelInfo, error)
}

// NewProvider instantiates the appropriate dialect provider for a configured model profile.
func NewProvider(profileName string, profile config.ModelProfile) (Provider, error) {
	switch profile.Dialect {
	case config.DialectOpenAICompat:
		return NewOpenAICompatProvider(profileName, profile), nil
	case config.DialectAnthropic:
		return NewAnthropicProvider(profileName, profile), nil
	case config.DialectOllama:
		return NewOllamaProvider(profileName, profile), nil
	default:
		return nil, fmt.Errorf("unsupported LLM dialect %q for profile %q", profile.Dialect, profileName)
	}
}

// EstimateTokens provides a lightweight character-based fallback estimate when local
// inference servers do not return exact token usage.
func EstimateTokens(text string) int {
	n := len(text)
	if n == 0 {
		return 0
	}
	return max(1, (n+3)/4)
}
