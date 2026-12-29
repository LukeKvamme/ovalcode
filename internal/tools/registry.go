package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/LukeKvamme/ovalcode/internal/config"
	"github.com/LukeKvamme/ovalcode/internal/llm"
	"github.com/LukeKvamme/ovalcode/internal/sandbox"
)

type ExecutionTarget string

const (
	TargetSandbox ExecutionTarget = "sandbox"
	TargetHost    ExecutionTarget = "host"
)

var (
	ErrHostToolNotAllowed = errors.New("tools: host execution not allowlisted")
	ErrDuplicateTool      = errors.New("tools: duplicate tool name")
)

// ExecEnv provides execution capabilities and limits for a tool invocation.
type ExecEnv struct {
	Sandbox            sandbox.Instance
	WorkspaceDir       string   // Host workspace directory (used only by audited host-mediated tools such as git_*)
	GlobalDir          string   // Host ~/.oval directory (used only by audited read-only tools such as oval_docs)
	HostMakeWorkspaces []string // Trusted global allowlist of workspaces allowed to execute host_make
	SecretEnvNames     []string // Host env var names to strip before invoking audited host commands (e.g. host_make)
	MaxOutputBytes     int
	DefaultTimeout     time.Duration
	OnOutput           func(stream string, chunk []byte)
}

func (e ExecEnv) maxBytes() int {
	if e.MaxOutputBytes > 0 {
		return e.MaxOutputBytes
	}
	return config.DefaultMaxOutputBytes
}

func (e ExecEnv) defaultTimeout() time.Duration {
	if e.DefaultTimeout > 0 {
		return e.DefaultTimeout
	}
	return time.Duration(config.DefaultCmdTimeoutSec) * time.Second
}

// Result is returned by Tool.Execute.
type Result struct {
	Content   string
	ExitCode  int
	IsError   bool
	Truncated bool
}

// Tool is one callable agent capability.
type Tool interface {
	Name() string
	Description() string
	Parameters() json.RawMessage
	Target() ExecutionTarget
	ReadOnly() bool
	Execute(ctx context.Context, env ExecEnv, rawArgs json.RawMessage) Result
}

// ApprovalAwareTool is implemented by tools (such as host-mediated Git write tools) that
// require explicit user approval unless listed in the active global agent's approved_tools,
// even when global approval_policy is "auto".
type ApprovalAwareTool interface {
	NeedsApproval() bool
}

// PerCallApprovalTool is implemented by high-impact tools (such as git_branch_merge) that
// MUST prompt the user on every single invocation. Blanket bypasses (`[a] Allow for session`
// and global `approved_tools`) are ignored when AlwaysPrompt() returns true.
type PerCallApprovalTool interface {
	AlwaysPrompt() bool
}

// Registry stores available tools and enforces the sandbox-by-default / host-allowlist boundary.
type Registry struct {
	tools       map[string]Tool
	hostAllowed map[string]bool
}

// NewRegistry creates a Registry where only tools named in hostAllowlist may register with TargetHost.
func NewRegistry(hostAllowlist []string) *Registry {
	allowed := make(map[string]bool, len(hostAllowlist))
	for _, name := range hostAllowlist {
		if n := strings.TrimSpace(name); n != "" {
			allowed[n] = true
		}
	}
	return &Registry{
		tools:       make(map[string]Tool),
		hostAllowed: allowed,
	}
}

// Register validates and registers t. Any TargetHost tool not present in the trusted allowlist is rejected.
func (r *Registry) Register(t Tool) error {
	name := strings.TrimSpace(t.Name())
	if name == "" {
		return errors.New("tools: tool name must not be empty")
	}
	if _, exists := r.tools[name]; exists {
		return fmt.Errorf("%w: %q", ErrDuplicateTool, name)
	}

	target := normalizedTarget(t.Target())
	if target == TargetHost && !r.hostAllowed[name] {
		return fmt.Errorf("%w: tool %q requires explicit inclusion in global tools.host_allowlist", ErrHostToolNotAllowed, name)
	}
	if target != TargetSandbox && target != TargetHost {
		return fmt.Errorf("tools: invalid execution target %q for tool %q", target, name)
	}

	r.tools[name] = t
	return nil
}

// registerAuditedHostTool registers a built-in, tightly constrained host-mediated tool
// (such as internal/git operations) without opening the global host_allowlist to arbitrary host tools.
func (r *Registry) registerAuditedHostTool(t Tool) error {
	name := strings.TrimSpace(t.Name())
	if name == "" {
		return errors.New("tools: tool name must not be empty")
	}
	if _, exists := r.tools[name]; exists {
		return fmt.Errorf("%w: %q", ErrDuplicateTool, name)
	}
	r.tools[name] = t
	return nil
}

// Get retrieves a registered tool by name.
func (r *Registry) Get(name string) (Tool, bool) {
	t, ok := r.tools[name]
	return t, ok
}

// Definitions returns deterministic, name-sorted LLM tool schemas for all registered tools.
func (r *Registry) Definitions() []llm.ToolDefinition {
	return r.DefinitionsFor(true)
}

// DefinitionsFor returns deterministic, name-sorted LLM tool schemas.
// When sandboxReady is false, TargetSandbox tools are omitted so the model is not
// advertised file/shell tools while running in degraded chat-only mode.
func (r *Registry) DefinitionsFor(sandboxReady bool) []llm.ToolDefinition {
	names := make([]string, 0, len(r.tools))
	for name := range r.tools {
		names = append(names, name)
	}
	slices.Sort(names)

	defs := make([]llm.ToolDefinition, 0, len(names))
	for _, name := range names {
		t := r.tools[name]
		if !sandboxReady && normalizedTarget(t.Target()) == TargetSandbox {
			continue
		}
		defs = append(defs, llm.ToolDefinition{
			Name:        t.Name(),
			Description: t.Description(),
			Parameters:  withOptionalSummaryParam(t.Parameters()),
		})
	}
	return defs
}

// withOptionalSummaryParam injects an optional `summary` field into object tool schemas
// so models can provide a brief human-readable label in the same forward pass without
// requiring extra LLM calls or changing tool execution behavior.
func withOptionalSummaryParam(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	var schema map[string]any
	if err := json.Unmarshal(raw, &schema); err != nil {
		return raw
	}
	props, ok := schema["properties"].(map[string]any)
	if !ok {
		return raw
	}
	if _, exists := props["summary"]; exists {
		return raw
	}
	props["summary"] = map[string]any{
		"type":        "string",
		"description": "Optional brief 3-8 word label describing what this call does for UI display.",
	}
	out, err := json.Marshal(schema)
	if err != nil {
		return raw
	}
	return out
}

// Execute invokes a registered tool by name, returning structured IsError results for unknown
// tools or malformed arguments so local and cloud models can self-correct.
func (r *Registry) Execute(ctx context.Context, env ExecEnv, name string, rawArgs json.RawMessage) (Result, ExecutionTarget) {
	t, ok := r.tools[name]
	if !ok {
		return Result{
			Content: fmt.Sprintf("error: unknown tool %q. Available tools: %s", name, strings.Join(r.Names(), ", ")),
			IsError: true,
		}, TargetSandbox
	}
	target := normalizedTarget(t.Target())
	if target == TargetSandbox && env.Sandbox == nil {
		return Result{
			Content: "error: sandbox is unavailable (running in chat-only mode; run `oval doctor` or launch with `--no-sandbox` to restore workspace file and shell tools)",
			IsError: true,
		}, target
	}
	if len(rawArgs) == 0 {
		rawArgs = json.RawMessage(`{}`)
	}
	if !json.Valid(rawArgs) {
		return Result{
			Content: fmt.Sprintf("error: invalid JSON arguments for tool %q: %s", name, string(rawArgs)),
			IsError: true,
		}, target
	}

	res := t.Execute(ctx, env, rawArgs)
	if truncated, didTruncate := TruncateOutput(res.Content, env.maxBytes()); didTruncate {
		res.Content = truncated
		res.Truncated = true
	}
	return res, target
}

// Names returns sorted registered tool names.
func (r *Registry) Names() []string {
	names := make([]string, 0, len(r.tools))
	for k := range r.tools {
		names = append(names, k)
	}
	slices.Sort(names)
	return names
}

func normalizedTarget(t ExecutionTarget) ExecutionTarget {
	if t == "" {
		return TargetSandbox
	}
	return t
}

// TruncateOutput bounds output to maxBytes while keeping both the beginning and the tail
// (where compiler errors and test failure summaries usually appear).
func TruncateOutput(s string, maxBytes int) (string, bool) {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s, false
	}
	markerReserve := 96
	if maxBytes <= markerReserve {
		return s[:maxBytes], true
	}
	budget := maxBytes - markerReserve
	headLen := (budget * 60) / 100
	tailLen := budget - headLen
	omitted := len(s) - headLen - tailLen
	return fmt.Sprintf("%s\n... [truncated %d bytes of output] ...\n%s", s[:headLen], omitted, s[len(s)-tailLen:]), true
}
