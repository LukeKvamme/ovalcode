package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	DialectOpenAICompat = "openai_compat"
	DialectAnthropic    = "anthropic"
	DialectOllama       = "ollama"

	ThinkingAuto   = "auto"
	ThinkingOff    = "off"
	ThinkingLow    = "low"
	ThinkingMedium = "medium"
	ThinkingHigh   = "high"
	ThinkingMax    = "max"

	ApprovalAuto   = "auto"
	ApprovalTiered = "tiered"
	ApprovalStrict = "strict"

	SandboxModeDirect = "direct"
	SandboxModeClone  = "clone"

	LifecyclePersist   = "persist"
	LifecycleEphemeral = "ephemeral"

	NetworkPolicyDenyAll  = "deny_all"
	NetworkPolicyAllowAll = "allow_all"

	DefaultKit             = "sbx/shell"
	DefaultAgentName       = "default"
	DefaultMaxOutputBytes  = 32 * 1024
	DefaultCmdTimeoutSec   = 120
	DefaultDialTimeoutSec  = 10
	DefaultFirstTokenSec   = 180
	DefaultStreamIdleSec   = 60
	DefaultContextWindow   = 32768
	DefaultMaxTokens       = 16384
	DefaultMaxStepsPerTurn = 0 // unlimited; set tools.max_steps_per_turn to a positive value to cap a turn

	MinAutoCompactPercent = 10
	MaxAutoCompactPercent = 95

	SystemPromptFileName = "SYSTEM_PROMPT.md"
	AgentsMDFileName     = "AGENTS.md"
)

const DefaultSystemPrompt = `You are ovalcode, a pragmatic software engineering assistant operating inside an isolated Docker Sandbox microVM.

Guidelines:
- Inspect files before editing them. Prefer edit_file for targeted changes and write_file for new files.
- Verify your work by running builds, tests, or linters with bash inside the sandbox.
- Keep responses concise and clearly reference file paths you inspect or modify.
- Never fabricate command outputs or test results.`

// Settings represents settings.json.
type Settings struct {
	DefaultModel   string                  `json:"default_model,omitempty"`
	DefaultAgent   string                  `json:"default_agent,omitempty"`
	ApprovalPolicy string                  `json:"approval_policy,omitempty"`
	Models         map[string]ModelProfile `json:"models,omitempty"`
	Sandbox        SandboxConfig           `json:"sandbox,omitzero"`
	Tools          ToolsConfig             `json:"tools,omitzero"`
	Sessions       SessionConfig           `json:"sessions,omitzero"`
	UI             UIConfig                `json:"ui,omitzero"`
}

// SessionConfig defines user preferences for JSONL session behavior.
type SessionConfig struct {
	AutoResume         bool `json:"auto_resume,omitempty"`
	AutoCompactPercent int  `json:"auto_compact_percent,omitempty"` // 0 = off; 10..95 = auto-compact at safe turn/tool boundaries when context >= %
}

// AutoCompactPresets lists the preset auto-compaction thresholds shown in /settings and popups (0 = off).
var AutoCompactPresets = []int{0, 50, 60, 70, 75, 80, 85, 90}

// ParseAutoCompactPercent parses user input like "off", "0", "70", or "70%" into a validated
// auto-compaction threshold (0 = disabled, or MinAutoCompactPercent..MaxAutoCompactPercent).
func ParseAutoCompactPercent(raw string) (int, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch s {
	case "off", "none", "disabled", "0", "0%":
		return 0, nil
	}
	s = strings.TrimSpace(strings.TrimSuffix(s, "%"))
	if s == "" {
		return 0, fmt.Errorf("invalid auto-compact threshold %q (use off or %d%%..%d%%)", raw, MinAutoCompactPercent, MaxAutoCompactPercent)
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("invalid auto-compact threshold %q (use off or %d%%..%d%%)", raw, MinAutoCompactPercent, MaxAutoCompactPercent)
	}
	if n == 0 {
		return 0, nil
	}
	if n < MinAutoCompactPercent || n > MaxAutoCompactPercent {
		return 0, fmt.Errorf("auto-compact threshold %d%% out of range (use off or %d%%..%d%%)", n, MinAutoCompactPercent, MaxAutoCompactPercent)
	}
	return n, nil
}

// FormatAutoCompactPercent returns "off" when disabled or "<N>%" when enabled.
func FormatAutoCompactPercent(pct int) string {
	if pct <= 0 {
		return "off"
	}
	return fmt.Sprintf("%d%%", pct)
}

// UIConfig defines persisted TUI workspace layout and theme preferences.
type UIConfig struct {
	Theme        string `json:"theme,omitempty"`
	ShowThinking bool   `json:"show_thinking,omitempty"`
	ShowTools    bool   `json:"show_tools,omitempty"`
}

// DefaultThemeName is the default TUI color/border theme.
const DefaultThemeName = "tokyo-night"

// ModelProfile configures one named LLM endpoint/model profile.
type ModelProfile struct {
	Dialect       string            `json:"dialect"`
	BaseURL       string            `json:"base_url"`
	APIKey        string            `json:"api_key,omitempty"`
	APIKeyEnv     string            `json:"api_key_env,omitempty"` // legacy alias; api_key accepts either an env var name or a literal key
	Model         string            `json:"model"`
	Thinking      string            `json:"thinking,omitempty"` // auto, off, low, medium, high, max
	MaxTokens     int               `json:"max_tokens,omitempty"`
	ContextWindow int               `json:"context_window,omitempty"`
	Headers       map[string]string `json:"headers,omitempty"`
	Ollama        *OllamaOptions    `json:"ollama,omitempty"`
	Timeouts      TimeoutsConfig    `json:"timeouts,omitzero"`
}

// ThinkingLevels lists the canonical supported thinking/effort levels.
var ThinkingLevels = []string{ThinkingAuto, ThinkingOff, ThinkingLow, ThinkingMedium, ThinkingHigh, ThinkingMax}

// NormalizeThinkingLevel validates and normalizes a user-supplied thinking/effort level.
func NormalizeThinkingLevel(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "auto", "default":
		return ThinkingAuto, nil
	case "off", "none", "disabled", "0":
		return ThinkingOff, nil
	case "low", "minimal":
		return ThinkingLow, nil
	case "medium", "med":
		return ThinkingMedium, nil
	case "high":
		return ThinkingHigh, nil
	case "max", "xhigh":
		return ThinkingMax, nil
	default:
		return "", fmt.Errorf("invalid thinking/effort level %q (choose: %s)", raw, strings.Join(ThinkingLevels, ", "))
	}
}

var envVarPattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

// LooksLikeEnvVar reports whether s looks like an environment variable name (e.g. OPENROUTER_API_KEY)
// rather than a literal API secret.
func LooksLikeEnvVar(s string) bool {
	s = strings.TrimSpace(s)
	return len(s) >= 2 && len(s) <= 64 && envVarPattern.MatchString(s)
}

// ResolveAPIKey resolves the API key strictly on the host from settings.json:
//   - If api_key is an environment variable name (e.g. "OPENROUTER_API_KEY"), reads os.Getenv(api_key).
//   - If api_key is a literal key (e.g. "sk-or-v1-..."), returns it directly.
//   - Falls back to legacy api_key_env if api_key is empty.
func (m ModelProfile) ResolveAPIKey() string {
	if raw := strings.TrimSpace(m.APIKey); raw != "" {
		if LooksLikeEnvVar(raw) {
			return strings.TrimSpace(os.Getenv(raw))
		}
		return raw
	}
	if envName := strings.TrimSpace(m.APIKeyEnv); envName != "" {
		if LooksLikeEnvVar(envName) {
			return strings.TrimSpace(os.Getenv(envName))
		}
		return envName
	}
	return ""
}

// ConfiguredEnvVar returns the env var name if the profile points to one (empty if literal or keyless).
func (m ModelProfile) ConfiguredEnvVar() string {
	if raw := strings.TrimSpace(m.APIKey); raw != "" {
		if LooksLikeEnvVar(raw) {
			return raw
		}
		return ""
	}
	if envName := strings.TrimSpace(m.APIKeyEnv); envName != "" && LooksLikeEnvVar(envName) {
		return envName
	}
	return ""
}

// APIKeySource describes where the active API key comes from for diagnostics (never exposes raw secrets).
func (m ModelProfile) APIKeySource() string {
	if raw := strings.TrimSpace(m.APIKey); raw != "" {
		if LooksLikeEnvVar(raw) {
			if strings.TrimSpace(os.Getenv(raw)) != "" {
				return "env:" + raw
			}
			return ""
		}
		return "settings.json (" + MaskSecret(raw) + ")"
	}
	if envName := strings.TrimSpace(m.APIKeyEnv); envName != "" {
		if LooksLikeEnvVar(envName) {
			if strings.TrimSpace(os.Getenv(envName)) != "" {
				return "env:" + envName
			}
			return ""
		}
		return "settings.json (" + MaskSecret(envName) + ")"
	}
	return ""
}

// MaskSecret returns a safe masked preview of an API key for UI display.
func MaskSecret(s string) string {
	s = strings.TrimSpace(s)
	if len(s) <= 8 {
		return "••••"
	}
	return s[:4] + "…" + s[len(s)-4:]
}

// EffectiveTimeouts fills zero values with local-LLM-friendly defaults.
func (m ModelProfile) EffectiveTimeouts() TimeoutsConfig {
	t := m.Timeouts
	if t.DialSeconds <= 0 {
		t.DialSeconds = DefaultDialTimeoutSec
	}
	if t.FirstTokenSeconds <= 0 {
		t.FirstTokenSeconds = DefaultFirstTokenSec
	}
	if t.StreamIdleSeconds <= 0 {
		t.StreamIdleSeconds = DefaultStreamIdleSec
	}
	return t
}

// EffectiveContextWindow returns the configured context window (or 0 if provider-managed / unspecified).
func (m ModelProfile) EffectiveContextWindow() int {
	if m.ContextWindow > 0 {
		return m.ContextWindow
	}
	if m.Ollama != nil && m.Ollama.NumCtx > 0 {
		return m.Ollama.NumCtx
	}
	return 0
}

// EffectiveMaxTokens returns the configured max output tokens or a safe fallback (16384)
// for dialects whose API requires an explicit max_tokens field (such as Anthropic).
// Dialects that accept an omitted max_tokens (OpenAI-compat/OpenRouter, Ollama) should check
// MaxTokens directly and omit it when 0 so reasoning models use their full native output limit.
func (m ModelProfile) EffectiveMaxTokens() int {
	if m.MaxTokens > 0 {
		return m.MaxTokens
	}
	return DefaultMaxTokens
}

// OllamaOptions configures Ollama-specific inference parameters.
type OllamaOptions struct {
	NumCtx    int    `json:"num_ctx,omitempty"`
	KeepAlive string `json:"keep_alive,omitempty"`
}

// TimeoutsConfig configures streaming-safe HTTP timeouts.
type TimeoutsConfig struct {
	DialSeconds       int `json:"dial_seconds,omitempty"`
	FirstTokenSeconds int `json:"first_token_seconds,omitempty"`
	StreamIdleSeconds int `json:"stream_idle_seconds,omitempty"`
}

// SandboxConfig configures Docker Sandbox execution.
type SandboxConfig struct {
	Mode       string        `json:"mode,omitempty"`
	Lifecycle  string        `json:"lifecycle,omitempty"`
	Kit        string        `json:"kit,omitempty"`
	Features   []string      `json:"features,omitempty"`
	SocketPath string        `json:"socket_path,omitempty"`
	CPUs       int           `json:"cpus,omitempty"`
	MemoryMiB  int           `json:"memory_mib,omitempty"`
	Network    NetworkConfig `json:"network,omitzero"`
}

// NetworkConfig defines sandbox egress policy.
type NetworkConfig struct {
	DefaultPolicy string   `json:"default_policy,omitempty"`
	AllowHosts    []string `json:"allow_hosts,omitempty"`
}

// ToolsConfig defines tool execution boundaries and limits.
type ToolsConfig struct {
	HostAllowlist                []string `json:"host_allowlist,omitempty"`
	MaxOutputBytes               int      `json:"max_output_bytes,omitempty"`
	DefaultCommandTimeoutSeconds int      `json:"default_command_timeout_seconds,omitempty"`
	MaxStepsPerTurn              int      `json:"max_steps_per_turn"` // 0 = unlimited; positive = maximum LLM/tool steps per turn
}

// AgentsFile represents agents.json.
type AgentsFile struct {
	Agents map[string]AgentConfig `json:"agents"`
}

// AgentConfig defines a named agent persona.
type AgentConfig struct {
	Description   string   `json:"description,omitempty"`
	Model         string   `json:"model,omitempty"`
	SystemPrompt  string   `json:"system_prompt"`
	ApprovedTools []string `json:"approved_tools,omitempty"` // global ~/.oval/agents.json ONLY; stripped from repo .oval/agents.json
}

// IsToolApproved reports whether toolName is explicitly listed in this agent's trusted ApprovedTools list.
func (a AgentConfig) IsToolApproved(toolName string) bool {
	target := strings.TrimSpace(toolName)
	if target == "" {
		return false
	}
	for _, allowed := range a.ApprovedTools {
		if strings.TrimSpace(allowed) == target {
			return true
		}
	}
	return false
}

// Resolved holds the merged effective configuration for a workspace.
type Resolved struct {
	Settings            Settings
	Agents              map[string]AgentConfig
	GlobalSystemPrompt  string
	RepoSystemPrompt    string
	AgentsMD            string
	ProjectInstructions string
	GlobalDir           string
	WorkspaceDir        string
	Warnings            []string
}

// GlobalSystemPromptPath returns ~/.oval/SYSTEM_PROMPT.md.
func (r *Resolved) GlobalSystemPromptPath() string {
	return filepath.Join(r.GlobalDir, SystemPromptFileName)
}

// RepoSystemPromptPath returns <workspace>/.oval/SYSTEM_PROMPT.md.
func (r *Resolved) RepoSystemPromptPath() string {
	return filepath.Join(r.WorkspaceDir, ".oval", SystemPromptFileName)
}

// AgentsMDPath returns <workspace>/AGENTS.md.
func (r *Resolved) AgentsMDPath() string {
	return filepath.Join(r.WorkspaceDir, AgentsMDFileName)
}

// HasRepoSystemPrompt reports whether a non-empty workspace .oval/SYSTEM_PROMPT.md override is loaded.
func (r *Resolved) HasRepoSystemPrompt() bool {
	return strings.TrimSpace(r.RepoSystemPrompt) != ""
}

// HasGlobalSystemPrompt reports whether a non-empty global ~/.oval/SYSTEM_PROMPT.md is loaded.
func (r *Resolved) HasGlobalSystemPrompt() bool {
	return strings.TrimSpace(r.GlobalSystemPrompt) != ""
}

// HasAgentsMD reports whether <workspace>/AGENTS.md was auto-detected.
func (r *Resolved) HasAgentsMD() bool {
	return strings.TrimSpace(r.AgentsMD) != ""
}

// EffectiveBaseSystemPrompt returns the active base system prompt text and a human-readable source label.
// Precedence for the default agent:
//  1. <workspace>/.oval/SYSTEM_PROMPT.md (project override)
//  2. ~/.oval/SYSTEM_PROMPT.md (global default)
//  3. agents.json "default" system_prompt
//  4. Built-in DefaultSystemPrompt
//
// Custom named agents (agentName != "default") continue to use their persona system_prompt from agents.json.
func (r *Resolved) EffectiveBaseSystemPrompt(agentName string) (prompt, source string) {
	if agentName != "" && agentName != DefaultAgentName {
		if ag, ok := r.Agents[agentName]; ok && strings.TrimSpace(ag.SystemPrompt) != "" {
			return strings.TrimSpace(ag.SystemPrompt), "agent:" + agentName
		}
	}
	if s := strings.TrimSpace(r.RepoSystemPrompt); s != "" {
		return s, "repo (.oval/" + SystemPromptFileName + ")"
	}
	if s := strings.TrimSpace(r.GlobalSystemPrompt); s != "" {
		return s, "global (~/.oval/" + SystemPromptFileName + ")"
	}
	if ag, ok := r.Agents[DefaultAgentName]; ok && strings.TrimSpace(ag.SystemPrompt) != "" {
		return strings.TrimSpace(ag.SystemPrompt), "agents.json (default)"
	}
	return DefaultSystemPrompt, "built-in"
}

// PromptSummary formats a concise status line showing the active system prompt source and auto-detected guides.
func (r *Resolved) PromptSummary(agentName string) string {
	_, src := r.EffectiveBaseSystemPrompt(agentName)
	var extras []string
	if r.HasAgentsMD() {
		extras = append(extras, AgentsMDFileName)
	}
	if strings.TrimSpace(r.ProjectInstructions) != "" {
		extras = append(extras, ".oval/INSTRUCTIONS.md")
	}
	if len(extras) == 0 {
		return src
	}
	return src + " + " + strings.Join(extras, " + ")
}

// LoadPromptFiles reads global SYSTEM_PROMPT.md, repo .oval/SYSTEM_PROMPT.md, workspace AGENTS.md,
// and legacy .oval/INSTRUCTIONS.md from disk. Missing files return empty strings without error.
func LoadPromptFiles(globalDir, workspaceDir string) (globalPrompt, repoPrompt, agentsMD, projectInstructions string, err error) {
	readOpt := func(path string) (string, error) {
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			if errors.Is(rerr, os.ErrNotExist) {
				return "", nil
			}
			return "", rerr
		}
		return strings.TrimSpace(string(data)), nil
	}

	if globalDir != "" {
		globalPrompt, err = readOpt(filepath.Join(globalDir, SystemPromptFileName))
		if err != nil {
			return "", "", "", "", fmt.Errorf("read global system prompt (%s): %w", filepath.Join(globalDir, SystemPromptFileName), err)
		}
	}

	if workspaceDir != "" {
		agentsMD, err = readOpt(filepath.Join(workspaceDir, AgentsMDFileName))
		if err != nil {
			return "", "", "", "", fmt.Errorf("read %s (%s): %w", AgentsMDFileName, filepath.Join(workspaceDir, AgentsMDFileName), err)
		}

		repoOvalDir := filepath.Join(workspaceDir, ".oval")
		if filepath.Clean(repoOvalDir) != filepath.Clean(globalDir) {
			repoPrompt, err = readOpt(filepath.Join(repoOvalDir, SystemPromptFileName))
			if err != nil {
				return "", "", "", "", fmt.Errorf("read repo system prompt (%s): %w", filepath.Join(repoOvalDir, SystemPromptFileName), err)
			}
			projectInstructions, err = readOpt(filepath.Join(repoOvalDir, "INSTRUCTIONS.md"))
			if err != nil {
				return "", "", "", "", fmt.Errorf("read project instructions (%s): %w", filepath.Join(repoOvalDir, "INSTRUCTIONS.md"), err)
			}
		}
	}

	return globalPrompt, repoPrompt, agentsMD, projectInstructions, nil
}

// GlobalDir resolves the global .oval directory (OVAL_HOME or ~/.oval).
func GlobalDir() (string, error) {
	if v := strings.TrimSpace(os.Getenv("OVAL_HOME")); v != "" {
		return filepath.Abs(v)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, ".oval"), nil
}

// Load reads global (~/.oval) and repo-local (<workspace>/.oval) configs,
// enforcing strict trust boundaries between them.
func Load(globalDir, workspaceDir string) (*Resolved, error) {
	var err error
	if globalDir == "" {
		globalDir, err = GlobalDir()
		if err != nil {
			return nil, err
		}
	}
	if workspaceDir == "" {
		workspaceDir, err = os.Getwd()
		if err != nil {
			return nil, fmt.Errorf("resolve workspace directory: %w", err)
		}
	}
	workspaceDir, err = filepath.Abs(workspaceDir)
	if err != nil {
		return nil, fmt.Errorf("resolve absolute workspace path: %w", err)
	}

	res := &Resolved{
		Settings:     defaultSettings(),
		Agents:       defaultAgents(),
		GlobalDir:    globalDir,
		WorkspaceDir: workspaceDir,
	}

	// 1. Load trusted global settings.json
	globalSettingsPath := filepath.Join(globalDir, "settings.json")
	if gs, exists, err := readJSONFile[Settings](globalSettingsPath); err != nil {
		return nil, fmt.Errorf("load global settings (%s): %w", globalSettingsPath, err)
	} else if exists {
		mergeGlobalSettings(&res.Settings, gs)
	}

	// 2. Load trusted global agents.json
	globalAgentsPath := filepath.Join(globalDir, "agents.json")
	if ga, exists, err := readJSONFile[AgentsFile](globalAgentsPath); err != nil {
		return nil, fmt.Errorf("load global agents (%s): %w", globalAgentsPath, err)
	} else if exists {
		mergeAgents(res.Agents, ga.Agents, true)
	}

	// 3. Load repo-local .oval/settings.json with strict trust-boundary filtering
	repoOvalDir := filepath.Join(workspaceDir, ".oval")
	if filepath.Clean(repoOvalDir) != filepath.Clean(globalDir) {
		repoSettingsPath := filepath.Join(repoOvalDir, "settings.json")
		if rs, exists, err := readJSONFile[Settings](repoSettingsPath); err != nil {
			return nil, fmt.Errorf("load project settings (%s): %w", repoSettingsPath, err)
		} else if exists {
			warnings := mergeRepoSettings(&res.Settings, rs)
			res.Warnings = append(res.Warnings, warnings...)
		}

		// 4. Load repo-local .oval/agents.json (strip security-sensitive approved_tools)
		repoAgentsPath := filepath.Join(repoOvalDir, "agents.json")
		if ra, exists, err := readJSONFile[AgentsFile](repoAgentsPath); err != nil {
			return nil, fmt.Errorf("load project agents (%s): %w", repoAgentsPath, err)
		} else if exists {
			warnings := mergeAgents(res.Agents, ra.Agents, false)
			res.Warnings = append(res.Warnings, warnings...)
		}
	}

	// 5. Load global/repo SYSTEM_PROMPT.md, auto-detected workspace AGENTS.md, and legacy .oval/INSTRUCTIONS.md
	globalPrompt, repoPrompt, agentsMD, projInstr, err := LoadPromptFiles(globalDir, workspaceDir)
	if err != nil {
		return nil, err
	}
	res.GlobalSystemPrompt = globalPrompt
	res.RepoSystemPrompt = repoPrompt
	res.AgentsMD = agentsMD
	res.ProjectInstructions = projInstr

	// Ensure at least one fallback model profile exists if user hasn't configured any yet.
	if len(res.Settings.Models) == 0 {
		res.Settings.Models = fallbackModelProfiles()
		if res.Settings.DefaultModel == "" {
			res.Settings.DefaultModel = pickDefaultFallbackModel(res.Settings.Models)
		}
	} else if res.Settings.DefaultModel == "" {
		names := make([]string, 0, len(res.Settings.Models))
		for k := range res.Settings.Models {
			names = append(names, k)
		}
		slices.Sort(names)
		res.Settings.DefaultModel = names[0]
	}

	if res.Settings.DefaultAgent == "" {
		res.Settings.DefaultAgent = DefaultAgentName
	}

	if err := res.Validate(); err != nil {
		return nil, err
	}

	return res, nil
}

// Validate checks that the merged configuration is internally consistent.
func (r *Resolved) Validate() error {
	if _, ok := approvalRank(r.Settings.ApprovalPolicy); !ok {
		return fmt.Errorf("invalid approval_policy %q (expected auto, tiered, or strict)", r.Settings.ApprovalPolicy)
	}
	switch r.Settings.Sandbox.Mode {
	case SandboxModeDirect, SandboxModeClone:
	default:
		return fmt.Errorf("invalid sandbox.mode %q (expected direct or clone)", r.Settings.Sandbox.Mode)
	}
	switch r.Settings.Sandbox.Lifecycle {
	case LifecyclePersist, LifecycleEphemeral:
	default:
		return fmt.Errorf("invalid sandbox.lifecycle %q (expected persist or ephemeral)", r.Settings.Sandbox.Lifecycle)
	}
	switch r.Settings.Sandbox.Network.DefaultPolicy {
	case NetworkPolicyDenyAll, NetworkPolicyAllowAll:
	default:
		return fmt.Errorf("invalid sandbox.network.default_policy %q (expected deny_all or allow_all)", r.Settings.Sandbox.Network.DefaultPolicy)
	}
	for name, prof := range r.Settings.Models {
		switch prof.Dialect {
		case DialectOpenAICompat, DialectAnthropic, DialectOllama:
		default:
			return fmt.Errorf("model %q has invalid dialect %q (expected openai_compat, anthropic, or ollama)", name, prof.Dialect)
		}
		if strings.TrimSpace(prof.Model) == "" {
			return fmt.Errorf("model profile %q is missing required field \"model\"", name)
		}
	}
	if r.Settings.DefaultModel != "" {
		if _, ok := r.Settings.Models[r.Settings.DefaultModel]; !ok {
			return fmt.Errorf("default_model %q is not defined in models", r.Settings.DefaultModel)
		}
	}
	if _, ok := r.Agents[r.Settings.DefaultAgent]; !ok {
		return fmt.Errorf("default_agent %q is not defined in agents", r.Settings.DefaultAgent)
	}
	if pct := r.Settings.Sessions.AutoCompactPercent; pct != 0 && (pct < MinAutoCompactPercent || pct > MaxAutoCompactPercent) {
		return fmt.Errorf("invalid sessions.auto_compact_percent %d (expected 0/off or %d..%d)", pct, MinAutoCompactPercent, MaxAutoCompactPercent)
	}
	if r.Settings.Tools.MaxStepsPerTurn < 0 {
		return fmt.Errorf("invalid tools.max_steps_per_turn %d (expected 0 for unlimited or a positive integer)", r.Settings.Tools.MaxStepsPerTurn)
	}
	return nil
}

// Model returns a named model profile.
func (r *Resolved) Model(name string) (ModelProfile, bool) {
	p, ok := r.Settings.Models[name]
	return p, ok
}

// ModelNames returns sorted configured model profile names.
func (r *Resolved) ModelNames() []string {
	names := make([]string, 0, len(r.Settings.Models))
	for k := range r.Settings.Models {
		names = append(names, k)
	}
	slices.Sort(names)
	return names
}

// Agent returns a named agent configuration.
func (r *Resolved) Agent(name string) (AgentConfig, bool) {
	a, ok := r.Agents[name]
	return a, ok
}

// AgentNames returns sorted agent names.
func (r *Resolved) AgentNames() []string {
	names := make([]string, 0, len(r.Agents))
	for k := range r.Agents {
		names = append(names, k)
	}
	slices.Sort(names)
	return names
}

// LoadGlobalSettings reads only the user's global ~/.oval/settings.json (or starter defaults if absent).
func LoadGlobalSettings(globalDir string) (Settings, error) {
	var err error
	if globalDir == "" {
		globalDir, err = GlobalDir()
		if err != nil {
			return Settings{}, err
		}
	}
	base := StarterSettings()
	path := filepath.Join(globalDir, "settings.json")
	if gs, exists, err := readJSONFile[Settings](path); err != nil {
		return Settings{}, fmt.Errorf("load global settings (%s): %w", path, err)
	} else if exists {
		s := defaultSettings()
		mergeGlobalSettings(&s, gs)
		return s, nil
	}
	return base, nil
}

// SaveGlobalSettings writes s to ~/.oval/settings.json and ensures ~/.oval/agents.json exists.
func SaveGlobalSettings(globalDir string, s Settings) (settingsPath string, err error) {
	if globalDir == "" {
		globalDir, err = GlobalDir()
		if err != nil {
			return "", err
		}
	}
	if err := os.MkdirAll(globalDir, 0o700); err != nil {
		return "", fmt.Errorf("create %s: %w", globalDir, err)
	}

	settingsPath = filepath.Join(globalDir, "settings.json")
	if err := writeJSONFile(settingsPath, s, 0o600); err != nil {
		return "", err
	}

	agentsPath := filepath.Join(globalDir, "agents.json")
	if _, err := os.Stat(agentsPath); errors.Is(err, os.ErrNotExist) {
		if err := writeJSONFile(agentsPath, AgentsFile{Agents: defaultAgents()}, 0o600); err != nil {
			return settingsPath, err
		}
	}

	promptPath := filepath.Join(globalDir, SystemPromptFileName)
	if _, err := os.Stat(promptPath); errors.Is(err, os.ErrNotExist) {
		if err := os.WriteFile(promptPath, []byte(DefaultSystemPrompt+"\n"), 0o644); err != nil {
			return settingsPath, err
		}
	}
	return settingsPath, nil
}

// InitGlobal creates starter ~/.oval/settings.json and ~/.oval/agents.json if absent.
func InitGlobal(globalDir string) (created []string, err error) {
	if globalDir == "" {
		globalDir, err = GlobalDir()
		if err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(globalDir, 0o700); err != nil {
		return nil, fmt.Errorf("create %s: %w", globalDir, err)
	}

	settingsPath := filepath.Join(globalDir, "settings.json")
	if _, err := os.Stat(settingsPath); errors.Is(err, os.ErrNotExist) {
		starter := StarterSettings()
		if err := writeJSONFile(settingsPath, starter, 0o600); err != nil {
			return created, err
		}
		created = append(created, settingsPath)
	}

	agentsPath := filepath.Join(globalDir, "agents.json")
	if _, err := os.Stat(agentsPath); errors.Is(err, os.ErrNotExist) {
		starterAgents := AgentsFile{Agents: defaultAgents()}
		if err := writeJSONFile(agentsPath, starterAgents, 0o600); err != nil {
			return created, err
		}
		created = append(created, agentsPath)
	}

	promptPath := filepath.Join(globalDir, SystemPromptFileName)
	if _, err := os.Stat(promptPath); errors.Is(err, os.ErrNotExist) {
		if err := os.WriteFile(promptPath, []byte(DefaultSystemPrompt+"\n"), 0o644); err != nil {
			return created, err
		}
		created = append(created, promptPath)
	}

	return created, nil
}

// InitProject scaffolds a repo-local <workspace>/.oval/ directory with safe starter files.
func InitProject(workspaceDir string) (created []string, err error) {
	if workspaceDir == "" {
		workspaceDir, err = os.Getwd()
		if err != nil {
			return nil, err
		}
	}
	absDir, err := filepath.Abs(workspaceDir)
	if err != nil {
		return nil, err
	}
	ovalDir := filepath.Join(absDir, ".oval")
	if err := os.MkdirAll(ovalDir, 0o755); err != nil {
		return nil, fmt.Errorf("create %s: %w", ovalDir, err)
	}

	settingsPath := filepath.Join(ovalDir, "settings.json")
	if _, err := os.Stat(settingsPath); errors.Is(err, os.ErrNotExist) {
		projectSettings := map[string]any{
			"default_agent": DefaultAgentName,
			"sandbox": map[string]any{
				"mode": SandboxModeDirect,
			},
		}
		if err := writeJSONFile(settingsPath, projectSettings, 0o644); err != nil {
			return created, err
		}
		created = append(created, settingsPath)
	}

	agentsPath := filepath.Join(ovalDir, "agents.json")
	if _, err := os.Stat(agentsPath); errors.Is(err, os.ErrNotExist) {
		projectAgents := AgentsFile{Agents: map[string]AgentConfig{}}
		if err := writeJSONFile(agentsPath, projectAgents, 0o644); err != nil {
			return created, err
		}
		created = append(created, agentsPath)
	}

	promptPath := filepath.Join(ovalDir, SystemPromptFileName)
	if _, err := os.Stat(promptPath); errors.Is(err, os.ErrNotExist) {
		seed := DefaultSystemPrompt
		if gdir, gerr := GlobalDir(); gerr == nil {
			if data, rerr := os.ReadFile(filepath.Join(gdir, SystemPromptFileName)); rerr == nil && strings.TrimSpace(string(data)) != "" {
				seed = strings.TrimSpace(string(data))
			}
		}
		if err := os.WriteFile(promptPath, []byte(seed+"\n"), 0o644); err != nil {
			return created, err
		}
		created = append(created, promptPath)
	}

	return created, nil
}

// StarterSettings returns a ready-to-edit global settings.json template, choosing a sensible
// default_model based on any detected cloud API keys or falling back to local-ollama.
func StarterSettings() Settings {
	s := defaultSettings()
	s.Models = map[string]ModelProfile{
		"local-ollama": {
			Dialect:       DialectOllama,
			BaseURL:       "http://localhost:11434",
			Model:         "qwen2.5-coder:14b",
			ContextWindow: 32768,
			Ollama: &OllamaOptions{
				NumCtx:    32768,
				KeepAlive: "15m",
			},
			Timeouts: TimeoutsConfig{
				DialSeconds:       DefaultDialTimeoutSec,
				FirstTokenSeconds: DefaultFirstTokenSec,
				StreamIdleSeconds: DefaultStreamIdleSec,
			},
		},
		"local-llamacpp": {
			Dialect:       DialectOpenAICompat,
			BaseURL:       "http://localhost:8080/v1",
			Model:         "local-model",
			ContextWindow: 32768,
		},
		"claude-sonnet": {
			Dialect:       DialectAnthropic,
			BaseURL:       "https://api.anthropic.com",
			APIKey:        "ANTHROPIC_API_KEY",
			Model:         "claude-sonnet-4-20250514",
			MaxTokens:     16384,
			ContextWindow: 200000,
		},
		"openai": {
			Dialect:       DialectOpenAICompat,
			BaseURL:       "https://api.openai.com/v1",
			APIKey:        "OPENAI_API_KEY",
			Model:         "gpt-4.1",
			ContextWindow: 128000,
		},
		"openrouter": {
			Dialect: DialectOpenAICompat,
			BaseURL: "https://openrouter.ai/api/v1",
			APIKey:  "OPENROUTER_API_KEY",
			Model:   "anthropic/claude-sonnet-4",
		},
	}

	switch {
	case strings.TrimSpace(os.Getenv("ANTHROPIC_API_KEY")) != "":
		s.DefaultModel = "claude-sonnet"
	case strings.TrimSpace(os.Getenv("OPENROUTER_API_KEY")) != "":
		s.DefaultModel = "openrouter"
	case strings.TrimSpace(os.Getenv("OPENAI_API_KEY")) != "":
		s.DefaultModel = "openai"
	default:
		s.DefaultModel = "local-ollama"
	}
	return s
}

func defaultSettings() Settings {
	return Settings{
		DefaultAgent:   DefaultAgentName,
		ApprovalPolicy: ApprovalAuto,
		Models:         map[string]ModelProfile{},
		Sandbox: SandboxConfig{
			Mode:      SandboxModeDirect,
			Lifecycle: LifecyclePersist,
			Kit:       DefaultKit,
			Network: NetworkConfig{
				DefaultPolicy: NetworkPolicyDenyAll,
			},
		},
		Tools: ToolsConfig{
			HostAllowlist:                []string{},
			MaxOutputBytes:               DefaultMaxOutputBytes,
			DefaultCommandTimeoutSeconds: DefaultCmdTimeoutSec,
			MaxStepsPerTurn:              DefaultMaxStepsPerTurn,
		},
	}
}

func defaultAgents() map[string]AgentConfig {
	return map[string]AgentConfig{
		DefaultAgentName: {
			Description:  "General software engineering agent",
			SystemPrompt: DefaultSystemPrompt,
		},
	}
}

func fallbackModelProfiles() map[string]ModelProfile {
	profiles := map[string]ModelProfile{
		"local-ollama": {
			Dialect:       DialectOllama,
			BaseURL:       "http://localhost:11434",
			Model:         "qwen2.5-coder:14b",
			ContextWindow: 32768,
			Ollama:        &OllamaOptions{NumCtx: 32768, KeepAlive: "15m"},
		},
	}
	if os.Getenv("ANTHROPIC_API_KEY") != "" {
		profiles["anthropic"] = ModelProfile{
			Dialect:       DialectAnthropic,
			BaseURL:       "https://api.anthropic.com",
			APIKey:        "ANTHROPIC_API_KEY",
			Model:         "claude-sonnet-4-20250514",
			MaxTokens:     8192,
			ContextWindow: 200000,
		}
	}
	if os.Getenv("OPENAI_API_KEY") != "" {
		profiles["openai"] = ModelProfile{
			Dialect:       DialectOpenAICompat,
			BaseURL:       "https://api.openai.com/v1",
			APIKey:        "OPENAI_API_KEY",
			Model:         "gpt-4.1",
			ContextWindow: 128000,
		}
	}
	if os.Getenv("OPENROUTER_API_KEY") != "" {
		profiles["openrouter"] = ModelProfile{
			Dialect: DialectOpenAICompat,
			BaseURL: "https://openrouter.ai/api/v1",
			APIKey:  "OPENROUTER_API_KEY",
			Model:   "anthropic/claude-sonnet-4",
		}
	}
	return profiles
}

func pickDefaultFallbackModel(models map[string]ModelProfile) string {
	for _, preferred := range []string{"anthropic", "openai", "openrouter", "local-ollama"} {
		if _, ok := models[preferred]; ok {
			return preferred
		}
	}
	for k := range models {
		return k
	}
	return ""
}

func mergeGlobalSettings(dst *Settings, src Settings) {
	if src.DefaultModel != "" {
		dst.DefaultModel = src.DefaultModel
	}
	if src.DefaultAgent != "" {
		dst.DefaultAgent = src.DefaultAgent
	}
	if src.ApprovalPolicy != "" {
		dst.ApprovalPolicy = src.ApprovalPolicy
	}
	if len(src.Models) > 0 {
		if dst.Models == nil {
			dst.Models = make(map[string]ModelProfile, len(src.Models))
		}
		maps.Copy(dst.Models, src.Models)
	}
	if src.Sandbox.Mode != "" {
		dst.Sandbox.Mode = src.Sandbox.Mode
	}
	if src.Sandbox.Lifecycle != "" {
		dst.Sandbox.Lifecycle = src.Sandbox.Lifecycle
	}
	if src.Sandbox.Kit != "" {
		dst.Sandbox.Kit = src.Sandbox.Kit
	}
	if len(src.Sandbox.Features) > 0 {
		seen := make(map[string]struct{}, len(src.Sandbox.Features))
		out := make([]string, 0, len(src.Sandbox.Features))
		for _, f := range src.Sandbox.Features {
			f = strings.ToLower(strings.TrimSpace(f))
			if f == "" {
				continue
			}
			if _, ok := seen[f]; ok {
				continue
			}
			seen[f] = struct{}{}
			out = append(out, f)
		}
		dst.Sandbox.Features = out
	}
	if src.Sandbox.SocketPath != "" {
		dst.Sandbox.SocketPath = src.Sandbox.SocketPath
	}
	if src.Sandbox.CPUs > 0 {
		dst.Sandbox.CPUs = src.Sandbox.CPUs
	}
	if src.Sandbox.MemoryMiB > 0 {
		dst.Sandbox.MemoryMiB = src.Sandbox.MemoryMiB
	}
	if src.Sandbox.Network.DefaultPolicy != "" {
		dst.Sandbox.Network.DefaultPolicy = src.Sandbox.Network.DefaultPolicy
	}
	if len(src.Sandbox.Network.AllowHosts) > 0 {
		dst.Sandbox.Network.AllowHosts = slices.Clone(src.Sandbox.Network.AllowHosts)
	}
	if len(src.Tools.HostAllowlist) > 0 {
		dst.Tools.HostAllowlist = slices.Clone(src.Tools.HostAllowlist)
	}
	if src.Tools.MaxOutputBytes > 0 {
		dst.Tools.MaxOutputBytes = src.Tools.MaxOutputBytes
	}
	if src.Tools.DefaultCommandTimeoutSeconds > 0 {
		dst.Tools.DefaultCommandTimeoutSeconds = src.Tools.DefaultCommandTimeoutSeconds
	}
	if src.Tools.MaxStepsPerTurn != 0 {
		dst.Tools.MaxStepsPerTurn = src.Tools.MaxStepsPerTurn
	}
	if src.Sessions.AutoResume {
		dst.Sessions.AutoResume = true
	}
	if src.Sessions.AutoCompactPercent != 0 {
		dst.Sessions.AutoCompactPercent = src.Sessions.AutoCompactPercent
	}
	if src.UI.Theme != "" {
		dst.UI.Theme = strings.TrimSpace(src.UI.Theme)
	}
	if src.UI.ShowThinking {
		dst.UI.ShowThinking = true
	}
	if src.UI.ShowTools {
		dst.UI.ShowTools = true
	}
}

// mergeRepoSettings applies only safe, non-privilege-escalating project overrides.
func mergeRepoSettings(dst *Settings, repo Settings) (warnings []string) {
	// Security-sensitive fields are strictly forbidden from repo-local .oval/settings.json.
	if len(repo.Models) > 0 {
		warnings = append(warnings, "ignored repo .oval/settings.json \"models\" (security: model endpoints/credentials must be defined in global ~/.oval/settings.json)")
	}
	if repo.Sandbox.SocketPath != "" {
		warnings = append(warnings, "ignored repo .oval/settings.json \"sandbox.socket_path\" (security: daemon socket is global-only)")
	}
	if repo.Sandbox.Kit != "" {
		warnings = append(warnings, "ignored repo .oval/settings.json \"sandbox.kit\" (security: kit selection and any associated build must be explicitly configured in global ~/.oval/settings.json)")
	}
	if len(repo.Sandbox.Features) > 0 {
		warnings = append(warnings, "ignored repo .oval/settings.json \"sandbox.features\" (security: opt-in kit features and any associated build must be explicitly configured in global ~/.oval/settings.json)")
	}
	if repo.Sandbox.Network.DefaultPolicy != "" || len(repo.Sandbox.Network.AllowHosts) > 0 {
		warnings = append(warnings, "ignored repo .oval/settings.json \"sandbox.network\" (security: network egress policy is global-only)")
	}
	if len(repo.Tools.HostAllowlist) > 0 {
		warnings = append(warnings, "ignored repo .oval/settings.json \"tools.host_allowlist\" (security: host tool allowlist is global-only)")
	}
	if repo.Tools.MaxStepsPerTurn != 0 {
		warnings = append(warnings, "ignored repo .oval/settings.json \"tools.max_steps_per_turn\" (security: turn limits are global-only)")
	}

	// Approval policy may only become stricter, never weaker.
	if repo.ApprovalPolicy != "" {
		repoRank, okRepo := approvalRank(repo.ApprovalPolicy)
		globalRank, okGlobal := approvalRank(dst.ApprovalPolicy)
		if !okRepo {
			warnings = append(warnings, fmt.Sprintf("ignored invalid repo .oval/settings.json approval_policy %q", repo.ApprovalPolicy))
		} else if okGlobal && repoRank > globalRank {
			dst.ApprovalPolicy = repo.ApprovalPolicy
		} else if okGlobal && repoRank < globalRank {
			warnings = append(warnings, fmt.Sprintf("ignored repo .oval/settings.json approval_policy %q (cannot weaken global %q)", repo.ApprovalPolicy, dst.ApprovalPolicy))
		}
	}

	// Safe project defaults.
	if repo.DefaultModel != "" {
		if _, exists := dst.Models[repo.DefaultModel]; exists {
			dst.DefaultModel = repo.DefaultModel
		} else {
			warnings = append(warnings, fmt.Sprintf("ignored repo .oval/settings.json default_model %q (not defined in global ~/.oval/settings.json)", repo.DefaultModel))
		}
	}
	if repo.DefaultAgent != "" {
		dst.DefaultAgent = repo.DefaultAgent
	}
	if repo.Sandbox.Mode != "" {
		dst.Sandbox.Mode = repo.Sandbox.Mode
	}
	if repo.Sandbox.Lifecycle != "" {
		dst.Sandbox.Lifecycle = repo.Sandbox.Lifecycle
	}
	// Resource requests are bounded by global caps when global caps are set.
	if repo.Sandbox.CPUs > 0 {
		if dst.Sandbox.CPUs > 0 && repo.Sandbox.CPUs > dst.Sandbox.CPUs {
			warnings = append(warnings, fmt.Sprintf("clamped repo sandbox.cpus (%d) to global limit (%d)", repo.Sandbox.CPUs, dst.Sandbox.CPUs))
		} else {
			dst.Sandbox.CPUs = repo.Sandbox.CPUs
		}
	}
	if repo.Sandbox.MemoryMiB > 0 {
		if dst.Sandbox.MemoryMiB > 0 && repo.Sandbox.MemoryMiB > dst.Sandbox.MemoryMiB {
			warnings = append(warnings, fmt.Sprintf("clamped repo sandbox.memory_mib (%d) to global limit (%d)", repo.Sandbox.MemoryMiB, dst.Sandbox.MemoryMiB))
		} else {
			dst.Sandbox.MemoryMiB = repo.Sandbox.MemoryMiB
		}
	}
	if repo.Tools.MaxOutputBytes > 0 && (dst.Tools.MaxOutputBytes == 0 || repo.Tools.MaxOutputBytes < dst.Tools.MaxOutputBytes) {
		dst.Tools.MaxOutputBytes = repo.Tools.MaxOutputBytes
	}
	if repo.Tools.DefaultCommandTimeoutSeconds > 0 && (dst.Tools.DefaultCommandTimeoutSeconds == 0 || repo.Tools.DefaultCommandTimeoutSeconds < dst.Tools.DefaultCommandTimeoutSeconds) {
		dst.Tools.DefaultCommandTimeoutSeconds = repo.Tools.DefaultCommandTimeoutSeconds
	}

	return warnings
}

func mergeAgents(dst, src map[string]AgentConfig, trusted bool) (warnings []string) {
	for name, cfg := range src {
		if strings.TrimSpace(name) == "" {
			continue
		}
		prev, existed := dst[name]
		if strings.TrimSpace(cfg.SystemPrompt) == "" && existed {
			cfg.SystemPrompt = prev.SystemPrompt
		}
		if trusted {
			var cleaned []string
			for _, t := range cfg.ApprovedTools {
				if tn := strings.TrimSpace(t); tn != "" && !slices.Contains(cleaned, tn) {
					cleaned = append(cleaned, tn)
				}
			}
			cfg.ApprovedTools = cleaned
		} else {
			if len(cfg.ApprovedTools) > 0 {
				warnings = append(warnings, fmt.Sprintf("ignored repo .oval/agents.json agent %q \"approved_tools\" (security: auto-approved tools must be configured in global ~/.oval/agents.json)", name))
			}
			// Preserve trusted global ApprovedTools if the repo only customized description/prompt.
			if existed {
				cfg.ApprovedTools = slices.Clone(prev.ApprovedTools)
			} else {
				cfg.ApprovedTools = nil
			}
		}
		dst[name] = cfg
	}
	return warnings
}

func approvalRank(policy string) (int, bool) {
	switch policy {
	case ApprovalAuto:
		return 0, true
	case ApprovalTiered:
		return 1, true
	case ApprovalStrict:
		return 2, true
	default:
		return 0, false
	}
}

func readJSONFile[T any](path string) (T, bool, error) {
	var zero T
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return zero, false, nil
		}
		return zero, false, err
	}
	var out T
	if err := json.Unmarshal(data, &out); err != nil {
		return zero, true, fmt.Errorf("parse JSON: %w", err)
	}
	return out, true, nil
}

func writeJSONFile(path string, v any, perm os.FileMode) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal %s: %w", path, err)
	}
	data = append(data, '\n')
	return os.WriteFile(path, data, perm)
}
