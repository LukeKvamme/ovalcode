package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/LukeKvamme/ovalcode/internal/sandbox"
)

// RegisterBuiltinWarmTool registers the curated `sandbox_warm` tool, which temporarily
// opens narrow official package-registry egress to warm the persistent sandbox cache
// and immediately restores deny-all. It enforces PerCallApprovalTool so every
// invocation requires explicit user confirmation.
func RegisterBuiltinWarmTool(reg *Registry) error {
	return reg.Register(sandboxWarmTool{})
}

type sandboxWarmTool struct{}

func (sandboxWarmTool) Name() string { return "sandbox_warm" }
func (sandboxWarmTool) Description() string {
	return "Warm dependency caches inside the persistent sandbox (go mod download, npm ci --ignore-scripts, cargo fetch, uv sync) by temporarily allowing only curated official package registries and immediately restoring deny-all. Requires explicit per-call user approval."
}
func (sandboxWarmTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"ecosystem": {
				"type": "string",
				"enum": ["auto", "go", "node", "rust", "python"],
				"description": "Which dependency ecosystem to warm (default: auto-detect from workspace manifests)"
			}
		}
	}`)
}
func (sandboxWarmTool) Target() ExecutionTarget { return TargetSandbox }
func (sandboxWarmTool) ReadOnly() bool          { return false }
func (sandboxWarmTool) NeedsApproval() bool     { return true }
func (sandboxWarmTool) AlwaysPrompt() bool      { return true }

func (sandboxWarmTool) Execute(ctx context.Context, env ExecEnv, rawArgs json.RawMessage) Result {
	var args struct {
		Ecosystem string `json:"ecosystem"`
	}
	if len(rawArgs) > 0 {
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return Result{Content: fmt.Sprintf("error: invalid sandbox_warm arguments: %v", err), IsError: true}
		}
	}
	wsDir := strings.TrimSpace(env.WorkspaceDir)
	if wsDir == "" && env.Sandbox != nil {
		wsDir = env.Sandbox.WorkDir()
	}

	res, err := sandbox.WarmDependencies(ctx, env.Sandbox, wsDir, args.Ecosystem)
	if err != nil {
		return Result{Content: fmt.Sprintf("error: %v", err), IsError: true}
	}

	var b strings.Builder
	names := make([]string, 0, len(res.Plans))
	for _, p := range res.Plans {
		names = append(names, fmt.Sprintf("%s (%s)", p.Ecosystem, p.Manifest))
	}
	fmt.Fprintf(&b, "Warmed sandbox dependency cache: %s\n", strings.Join(names, ", "))
	if len(res.TemporaryHosts) > 0 {
		fmt.Fprintf(&b, "Temporary registry rules opened & revoked (deny-all restored): %s\n", strings.Join(res.TemporaryHosts, ", "))
	} else {
		b.WriteString("No temporary network rules needed.\n")
	}
	if res.Output != "" {
		b.WriteString("\n" + res.Output)
	}
	return Result{Content: strings.TrimSpace(b.String())}
}
