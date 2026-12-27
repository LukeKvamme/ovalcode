package core

import (
	"time"

	"github.com/LukeKvamme/ovalcode/internal/git"
	"github.com/LukeKvamme/ovalcode/internal/sandbox"
	"github.com/LukeKvamme/ovalcode/internal/session"
	"github.com/LukeKvamme/ovalcode/internal/tools"
)

// Event is the marker interface for all typed engine -> frontend events.
type Event interface {
	isCoreEvent()
}

// ApprovalDecision represents a frontend user's answer to an ApprovalRequestedEvent.
type ApprovalDecision string

const (
	ApprovalApprove      ApprovalDecision = "approve"
	ApprovalAllowSession ApprovalDecision = "allow_session"
	ApprovalReject       ApprovalDecision = "reject"
	ApprovalRevise       ApprovalDecision = "revise"
)

// HistoryItem represents a reconstructed turn item for UI display when resuming a session.
type HistoryItem struct {
	Kind      string // "user", "assistant", "thinking", "tool", "compaction"
	Text      string
	ToolName  string
	Args      string
	Target    string
	IsError   bool
	Duration  time.Duration
	Truncated bool
}

// ModelCatalogEntry represents one selectable model across any configured provider profile.
type ModelCatalogEntry struct {
	ProfileName   string
	Dialect       string
	ModelID       string
	ContextWindow int
	IsConfigured  bool
	IsActive      bool
	IsDefault     bool
}

// ProviderProbeStatus reports discovery health for one configured model profile.
type ProviderProbeStatus struct {
	ProfileName string
	Dialect     string
	BaseURL     string
	Reachable   bool
	ModelCount  int
	Err         string
}

// ModelCatalog aggregates models across all configured cloud and local providers.
type ModelCatalog struct {
	Entries   []ModelCatalogEntry
	Providers []ProviderProbeStatus
}

type SessionReadyEvent struct {
	SessionID       string
	SessionPath     string
	Workspace       string
	Mode            sandbox.Mode
	Branch          string
	Upstream        string
	Ahead           int
	Behind          int
	IsWorktree      bool
	DirtyTree       bool
	DirtyCount      int
	ModelProfile    string
	ModelName       string
	Dialect         string
	Thinking        string
	AgentName       string
	SandboxID       string
	SandboxName     string
	SandboxBackend  sandbox.Backend
	SandboxStatus   string
	NetworkMode     string
	ContextLimit    int
	ResumedMessages []HistoryItem
}

type SandboxStatusEvent struct {
	State       string
	Backend     sandbox.Backend
	SandboxID   string
	DisplayName string
	NetworkMode string
	Message     string
}

type TurnStartedEvent struct {
	TurnID int
}

type ThinkingDeltaEvent struct {
	Text string
}

type TextDeltaEvent struct {
	Text string
}

type ToolCallStartedEvent struct {
	CallID      string
	Name        string
	Target      tools.ExecutionTarget
	ArgsPreview string
}

type ToolOutputChunkEvent struct {
	CallID string
	Stream string
	Data   string
}

type ToolCallFinishedEvent struct {
	CallID    string
	Name      string
	Target    tools.ExecutionTarget
	ExitCode  int
	Duration  time.Duration
	Truncated bool
	IsError   bool
	Summary   string
}

type UsageUpdatedEvent struct {
	// Per-step metrics
	PromptTokens     int
	CompletionTokens int
	CacheReadTokens  int
	CacheWriteTokens int
	CostUSD          float64
	TTFT             time.Duration
	PromptTPS        float64
	GenTPS           float64

	// Cumulative session totals
	TotalInputTokens  int
	TotalOutputTokens int
	TotalCacheRead    int
	TotalCacheWrite   int
	TotalCostUSD      float64

	// Current context window utilization
	ContextUsed  int
	ContextLimit int
	Estimated    bool
}

type ApprovalRequestedEvent struct {
	ID          string
	Kind        string
	ToolName    string
	Target      tools.ExecutionTarget
	Summary     string
	Warning     string
	Diff        string
	PerCallOnly bool // true = must confirm every invocation (hides/disables [a] Allow for session)
}

type GitStatusEvent struct {
	Info git.RepoInfo
}

type TurnFinishedEvent struct {
	TurnID     int
	StopReason string
}

type ModelSwitchedEvent struct {
	ProfileName  string
	ModelName    string
	Dialect      string
	Thinking     string
	ContextLimit int
}

type ThinkingChangedEvent struct {
	Level string
}

type AgentSwitchedEvent struct {
	AgentName   string
	Description string
}

type CompactionEvent struct {
	DroppedCount     int
	Summary          string
	Auto             bool
	TriggerPercent   int
	ThresholdPercent int
}

type SessionSwitchedEvent struct {
	SessionID    string
	SessionPath  string
	Messages     []HistoryItem
	Totals       session.Totals
	ContextUsed  int
	ContextLimit int
}

type WorkspaceSwitchedEvent struct {
	Workspace     string
	Branch        string
	Upstream      string
	Ahead         int
	Behind        int
	IsWorktree    bool
	DirtyTree     bool
	SandboxID      string
	SandboxName    string
	SandboxBackend sandbox.Backend
	SandboxStatus  string
	NetworkMode    string
	SessionID      string
	SessionPath   string
	Messages      []HistoryItem
	Totals        session.Totals
	ContextUsed   int
	ContextLimit  int
}

type InfoEvent struct {
	Message string
}

type WarningEvent struct {
	Code    string
	Message string
}

type ErrorEvent struct {
	Message string
	Fatal   bool
}

func (SessionReadyEvent) isCoreEvent()      {}
func (SandboxStatusEvent) isCoreEvent()     {}
func (TurnStartedEvent) isCoreEvent()       {}
func (ThinkingDeltaEvent) isCoreEvent()     {}
func (TextDeltaEvent) isCoreEvent()         {}
func (ToolCallStartedEvent) isCoreEvent()   {}
func (ToolOutputChunkEvent) isCoreEvent()   {}
func (ToolCallFinishedEvent) isCoreEvent()  {}
func (UsageUpdatedEvent) isCoreEvent()      {}
func (ApprovalRequestedEvent) isCoreEvent() {}
func (GitStatusEvent) isCoreEvent()         {}
func (TurnFinishedEvent) isCoreEvent()      {}
func (ModelSwitchedEvent) isCoreEvent()     {}
func (ThinkingChangedEvent) isCoreEvent()   {}
func (AgentSwitchedEvent) isCoreEvent()     {}
func (CompactionEvent) isCoreEvent()        {}
func (SessionSwitchedEvent) isCoreEvent()   {}
func (WorkspaceSwitchedEvent) isCoreEvent() {}
func (InfoEvent) isCoreEvent()              {}
func (WarningEvent) isCoreEvent()           {}
func (ErrorEvent) isCoreEvent()             {}
