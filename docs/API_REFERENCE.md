# API & Wire Protocol Reference (`ovalcode`)

Complete reference for:
1. Internal Go package APIs (`internal/*`)
2. External HTTP & SDK protocols (Docker Sandboxes, OpenAI-compatible/OpenRouter, Anthropic, Ollama)
3. On-disk file formats (`settings.json`, `agents.json`, `*.jsonl`)
4. Built-in sandbox tool JSON schemas

---

## 1. Internal Go Package APIs

### 1.1 `internal/config`

**Constants & Thinking Levels**:
- Dialects: `DialectOpenAICompat` (`"openai_compat"`), `DialectAnthropic` (`"anthropic"`), `DialectOllama` (`"ollama"`)
- Thinking/Effort (`ThinkingLevels`): `ThinkingAuto` (`"auto"`), `ThinkingOff` (`"off"`), `ThinkingLow` (`"low"`), `ThinkingMedium` (`"medium"`), `ThinkingHigh` (`"high"`), `ThinkingMax` (`"max"`)
- Sandbox modes: `SandboxModeDirect` (`"direct"`), `SandboxModeClone` (`"clone"`)
- Sandbox lifecycles: `LifecyclePersist` (`"persist"`), `LifecycleEphemeral` (`"ephemeral"`)
- Approval policies: `ApprovalAuto` (`"auto"`), `ApprovalTiered` (`"tiered"`), `ApprovalStrict` (`"strict"`)
- Network policies: `NetworkPolicyDenyAll` (`"deny_all"`), `NetworkPolicyAllowAll` (`"allow_all"`)

**Key Functions**:
- `GlobalDir() (string, error)` — returns `$OVAL_HOME` (abs) or `~/.oval`.
- `Load(globalDir, workspaceDir string) (*Resolved, error)` — merges global `~/.oval/` + repo `<workspace>/.oval/` enforcing trust boundaries; validates config; returns security warnings in `Resolved.Warnings`.
- `LoadGlobalSettings(globalDir string) (Settings, error)` — reads global `settings.json` only (used before mutating & saving user preferences so repo overrides are never accidentally written back to `~/.oval/settings.json`).
- `SaveGlobalSettings(globalDir string, s Settings) (string, error)` — writes `~/.oval/settings.json` (`0600`) and creates `~/.oval/agents.json` if missing.
- `InitGlobal(globalDir string) ([]string, error)` / `InitProject(workspaceDir string) ([]string, error)` — idempotent scaffolders (creates `SYSTEM_PROMPT.md` alongside JSON configs).
- `LoadPromptFiles(globalDir, workspaceDir string)` — loads `~/.oval/SYSTEM_PROMPT.md`, `<workspace>/.oval/SYSTEM_PROMPT.md`, auto-detected `<workspace>/AGENTS.md`, and legacy `<workspace>/.oval/INSTRUCTIONS.md`.
- `(*Resolved).EffectiveBaseSystemPrompt(agentName string) (prompt, source string)` / `(*Resolved).PromptSummary(agentName string) string` — resolves base system prompt precedence (`repo .oval/SYSTEM_PROMPT.md` > `global ~/.oval/SYSTEM_PROMPT.md` > `agents.json` > built-in; custom named personas continue using `agents.json`).
- `LooksLikeEnvVar(s string) bool` — matches `^[A-Z][A-Z0-9_]*$` (len 2..64).
- `NormalizeThinkingLevel(raw string) (string, error)` — normalizes aliases (`""`/`"default"` → `"auto"`, `"none"`/`"disabled"`/`"0"` → `"off"`, `"minimal"` → `"low"`, `"med"` → `"medium"`, `"xhigh"` → `"max"`).
- `ParseAutoCompactPercent(raw string) (int, error)` / `FormatAutoCompactPercent(pct int) string` — parses `"off"`/`"0"` or `"10%".."95%"` (`MinAutoCompactPercent..MaxAutoCompactPercent`) into `sessions.auto_compact_percent`.
- `ToolsConfig.MaxStepsPerTurn` (`tools.max_steps_per_turn`) — global-only LLM/tool-step cap per turn. `0` (default) is unlimited; a positive integer stops the turn with `max_steps`. Negative values are rejected, and repo settings cannot override it.
- `MaskSecret(s string) string` — safe masked display (`abcd…wxyz` or `••••`).

**Key Methods on `ModelProfile`**:
- `ResolveAPIKey() string` — checks `APIKey` (if `LooksLikeEnvVar`, reads `os.Getenv`; else returns literal key), falling back to legacy `APIKeyEnv`.
- `ConfiguredEnvVar() string` — returns env var name if profile references one, else `""`.
- `APIKeySource() string` — safe display label (`"env:OPENROUTER_API_KEY"`, `"settings.json (sk-o…1234)"`, or `""`).
- `EffectiveTimeouts() TimeoutsConfig` — fills zero fields with defaults (`10s` dial, `180s` first-token, `60s` stream-idle).
- `EffectiveContextWindow() int` — returns `ContextWindow`, else `Ollama.NumCtx`, else `0` (provider-managed).
- `EffectiveMaxTokens() int` — returns `MaxTokens` or `4096`.

---

### 1.2 `internal/session`

**Key Functions & Methods**:
- `WorkspaceKey(absWorkspace string) string` — `<slug>-<8-hex-sha256>`.
- `SessionsDir(globalDir, absWorkspace string) string` — `<globalDir>/sessions/<WorkspaceKey>`.
- `New(globalDir, absWorkspace string, meta Meta) (*Store, error)` — creates `<YYYYMMDD-HHMMSS>-<6hex>.jsonl` (`0600`) and writes `session_meta`.
- `Open(path string) (*Store, []Record, error)` — reads valid records (tolerating truncated trailing line at EOF) and opens append-only handle.
- `ReadAll(path string) ([]Record, error)` — read-only full JSONL scan.
- `List(globalDir, absWorkspace string) ([]Summary, error)` — newest-first summaries with `Preview` (first user message), `SearchText` (bounded 16 KiB lowercased user+assistant content), `MessageCount`, `Model`, and `Totals`.
- `Summary.MatchesQuery(query string) bool` — case-insensitive multi-token substring match across `ID`, `Model`, `Agent`, `Preview`, and `SearchText`.
- `FindLatest(globalDir, absWorkspace string) (string, error)` / `FindByID(globalDir, absWorkspace, idOrPrefix string) (string, error)`
- `(*Store).Append(rec Record) error`, `ID() string`, `Path() string`, `LineCount() int`, `Close() error`
- `ReplayTotals(records []Record) Totals` — sums `UsageRecord` across assistant messages.
- `ComputeWorkspaceStats(globalDir, absWorkspace string) (*StatsReport, error)` / `ComputeGlobalStats(globalDir string) (*StatsReport, error)` — rollups by session, project, sandbox, and model (sorted by descending cost, then total tokens).

---

### 1.3 `internal/llm`

**Interfaces**:
```go
type Provider interface {
    Name() string
    Profile() config.ModelProfile
    Stream(ctx context.Context, req ChatRequest) (<-chan StreamEvent, error)
}

type ModelDiscoverer interface {
    ListModels(ctx context.Context) ([]ModelInfo, error)
}
```

**Factory**: `NewProvider(profileName string, profile config.ModelProfile) (Provider, error)` dispatches to `NewOpenAICompatProvider`, `NewAnthropicProvider`, or `NewOllamaProvider`.

**Stream Events (`EventType`)**:
- `EventTextDelta` (`Text`)
- `EventThinkingDelta` (`Thinking`)
- `EventToolCall` (`*ToolCall{ID, Name, Arguments}`) — emitted as complete assembled calls right before `EventDone` (OpenAI-compat) or on `content_block_stop` (Anthropic) or inline (Ollama).
- `EventUsage` (`*Usage{PromptTokens, CompletionTokens, CacheReadTokens, CacheWriteTokens, CostUSD, TTFT, PromptEvalRate, GenRate, Estimated}`)
- `EventDone` (`StopReason`)
- `EventError` (`Err`)

---

### 1.4 `internal/sandbox`

**Core Interfaces**:
```go
type Provider interface {
    Preflight(ctx context.Context) (*PreflightReport, error)
    Ensure(ctx context.Context, spec Spec) (Instance, error)
    EnsureWithRetry(ctx context.Context, spec Spec) (Instance, error)
    Reset(ctx context.Context, spec Spec) (Instance, error)
    RestartDaemon(ctx context.Context) error
    List(ctx context.Context) ([]SandboxDescriptor, error)
    StopByID(ctx context.Context, id string) error
}

type SandboxDescriptor struct {
    ID            string
    DisplayName   string
    Status        string
    WorkspaceDirs []string
}

type Instance interface {
    ID() string
    DisplayName() string
    Mode() Mode
    WorkDir() string
    Status() string
    Exec(ctx context.Context, req ExecRequest) (*ExecResult, error)
    NetworkPolicy(ctx context.Context) (NetworkSummary, error)
    Stop(ctx context.Context) error
    Delete(ctx context.Context) error
}

type WorkspaceStrategy interface {
    Mode() Mode
    CreateOptions(spec Spec) (opts []dockersbx.CreateOption, workDir string, err error)
    Prepare(ctx context.Context, inst Instance, spec Spec) error
}
```

**Implementations & Provisioning Helpers**:
- `NewSDKProvider(socketPath string) (*SDKProvider, error)` — real Docker Sandboxes Go SDK client (`NewLocalClient`, optional `WithLocalSocketPath`). Supports `SetStateDir(dir)` for host-owned provisioning manifests and `SetApprovedKitRoot(root)` for trusted local kit source confinement.
- `NewMockProvider() *MockProvider` — deterministic in-process local-exec sandbox for unit/integration tests.
- `ResolveNetworkMode(sum NetworkSummary, inspectErr error, configuredDefault string) string` — distinguishes observed daemon network policy (`sum.Verified == true`) from configured-but-unverified fallback (`"<mode> (configured; unverified)"`, defaulting to `deny_all`).
- `CanonicalizeIdentity(spec Spec)` / `ProvisioningIdentity.Fingerprint()` / `CompareManifest(...)` / `ManifestStore` — canonical SHA-256 provisioning identity stored in host-owned `~/.oval/sandboxes/<display-name>.json` (mode `0600`). On mismatch or missing legacy manifest, `Ensure` returns `*ProvisioningMismatchError` (`errors.Is(err, ErrProvisioningMismatch)`) without modifying or deleting the existing sandbox.
- `ValidateFeatureSources(...)` / `HashFeatureDir(...)` / `ReconcileScopedNetworkPolicy(...)` / `RevokeScopedNetworkRules(...)` — trusted hybrid CLI creation (`sbx create ... --kit ...`) + SDK attach + marker verification + exact-ID scoped network policy reconciliation. Gated behind explicit `Spec.AllowHybridCreate`.
- `BuiltinFeatures()` / `LookupFeature(name)` / `MaterializeFeatures(kitsRoot, names)` (`internal/sandbox/kits.go`) — host-owned pinned opt-in kit catalog materialized under `~/.oval/kits/<name>/` (each with SHA-256 verification, build-time smoke tests, and `/usr/local/share/oval-kits/<name>.marker`): `go` (`1.27.0`), `c-toolchain` (Debian 13 trixie `gcc`/`g++`/`cc`/`c++`/`libc6-dev`/`binutils`), `java` (Temurin OpenJDK 21 LTS `21.0.13.1+2`), `node` (`22.24.0` LTS), `rust` (`1.101.0`), `python-uv` (`0.14.0`), `godot` (`4.8-stable` headless), and `agent-tools` (`jq`, `yq`, `fd`, `ast-grep`/`sg`, `shellcheck`). Configured via global-only `sandbox.features` in `~/.oval/settings.json` or toggled in `/settings` (requiring explicit `/sandbox reset` or `oval --reset-sandbox`).
- `InspectHostEnv() HostEnvStatus` — probes `sbx` on `PATH`, `sbx policy ls`, Linux `/dev/kvm` existence & RW access, `/etc/group` `kvm` membership (`getent group kvm`), and live `sandboxd` process `Groups:` via `/proc/<pid>/status`.
- `DisplayName(absWorkspace string, mode Mode) string` — deterministic `ovalcode-<slug>-<mode>-<8hex>` (≤ 63 ASCII chars).
- `List(ctx)` reads `sbx --no-input ls --format json` with a bounded timeout and returns ID/name/status/host workspace metadata for repo-scoped cleanup. It refuses custom socket paths rather than querying a different daemon. `StopByID(ctx, id)` stops one explicitly identified workload; neither API is exposed as an agent tool.

**Start Recovery**:
- `StartTimeoutError` classifies HTTP 504, HTTP 500 internal start failures, and deadline-exceeded starts and carries `SandboxName`, `WorkspaceDir`, `StatusCode`, `DaemonHint`, and the wrapped error. `IsStartTimeout(err)` supports classified errors through wrapping.
- `Ensure` and `EnsureWithRetry` never implicitly delete a failed persistent workload; explicit `Reset` is required. `EnsureWithRetry` observes live state before starting again, returns if the original start finished, and uses at most three attempts inside a two-minute child window bounded by the caller's context. Failed resets revalidate inventory and clear stale active handles when the old VM is gone.
- `RestartDaemon` runs host `sbx daemon restart` and waits for preflight readiness. It refuses custom socket paths because they may identify an independently managed daemon. This interface is for human frontends only, never agent tools.
- Daemon hints are limited to known `ProxyCAInstallUnconfirmed` / `CapabilityFatal` markers in the bounded tail of `sandboxd`'s `daemon.log`; raw log contents are not exposed.

**Note on `Exec` Error Semantics**:
- Non-zero command exit codes (`*dockersbx.ExitError` / `*exec.ExitError`) return `(*ExecResult{ExitCode: N}, nil)` — **not** a Go transport error.
- Command timeouts return `(*ExecResult{TimedOut: true, ExitCode: 124}, nil)`.
- Non-nil `error` is reserved for transport/daemon/cancellation failures.

---

### 1.5 `internal/tools`

**Core Types**:
```go
type ExecutionTarget string // TargetSandbox ("sandbox", default), TargetHost ("host")

type Tool interface {
    Name() string
    Description() string
    Parameters() json.RawMessage
    Target() ExecutionTarget
    ReadOnly() bool
    Execute(ctx context.Context, env ExecEnv, rawArgs json.RawMessage) Result
}
```

- `NewRegistry(hostAllowlist []string) *Registry` — enforces explicit allowlist on `Register(t)` (rejects unlisted `TargetHost` tools with `ErrHostToolNotAllowed`).
- `RegisterBuiltins(reg *Registry) error` — registers 6 sandbox tools (`bash`, `read_file`, `write_file`, `edit_file`, `list_files`, `grep`).
- `RegisterBuiltinGitTools(reg *Registry) error` — registers 12 audited host-mediated Git tools (`git_status`, `git_diff`, `git_branches` read-only; `git_stage`, `git_commit`, `git_fetch`, `git_pull`, `git_push`, `git_branch_create`, `git_branch_switch`, `git_branch_delete` implementing `ApprovalAwareTool` so they prompt unless listed in global `~/.oval/agents.json` `approved_tools`; and `git_branch_merge` implementing `PerCallApprovalTool` with `AlwaysPrompt() == true` so it ALWAYS prompts per call).
- `RegisterBuiltinDocsTool(reg *Registry) error` — registers the strictly read-only `oval_docs` tool (`ReadOnly: true`, `NeedsApproval: false`), jailed exclusively to `~/.oval/documentation/*.md` (actions: `list`, `read`, `search`).

### 1.5b `internal/selfdocs` & `docsembed.go`

- `ovalcode.EmbeddedDocs` (`docsembed.go`) — `//go:embed README.md AGENTS.md docs/*.md` bundled inside the binary.
- `Dir(globalDir)` → `<globalDir>/documentation`.
- `Sync(globalDir) ([]string, error)` — mirrors embedded Markdown files into `~/.oval/documentation/`, pruning removed managed docs via `.manifest.json` while preserving user-added `.md` notes.
- `List(globalDir)` / `Read(globalDir, doc, offset, limit)` / `Search(globalDir, query, limit)` — symlink-checked, jailed read-only access supporting aliases (`readme`, `agents`, `architecture`, `api`, `git`, `roadmap`, `kits`, `web`).
- `(*Registry).Execute(ctx, env, name, rawArgs) (Result, ExecutionTarget)` — validates tool existence & JSON validity (returning structured `IsError: true` errors for model self-correction) and caps outputs via `TruncateOutput(s, maxBytes)` (60% head + 35% tail).

---

### 1.6 `internal/git`

- `Inspect(ctx, dir) (*RepoInfo, error)` / `Status(ctx, dir) (*StatusReport, error)` — non-fatal host inspection (`IsGitRepo`, `Root`, `Branch`, `HeadSHA`, `Upstream`, `Ahead`, `Behind`, `IsWorktree`, `Dirty`, `Files[]`, `Remotes[]`, `RecentCommits[]`).
- `InitRepo(ctx, dir)` / `Diff(ctx, dir, staged, path)` / `Stage` / `StageAll` / `Unstage` / `UnstageAll` / `Discard` / `Remove` / `Commit` — local host Git mutations strictly validated within repo root.
- `Fetch(ctx, dir, remote)` / `PullFF(ctx, dir, remote)` / `PushPreview(ctx, dir, remote, branch)` / `Push(ctx, dir, remote, branch)` — host-side remote ops inheriting host `$SSH_AUTH_SOCK`/credential helpers with `GIT_TERMINAL_PROMPT=0` + `BatchMode=yes`, refusing arbitrary URLs and `--force`.
- `WorktreePath(globalDir, repoRoot, branch)` / `WorktreeList` / `WorktreeAdd` / `WorktreeRemove` / `CheckMerge` (`git merge-tree --write-tree`) / `MergeBranch` — managed `~/.oval/worktrees/<repo>/<branch>` lifecycle.

---

### 1.7 `internal/core`

**Frontend-Agnostic Engine API (`*core.Engine`)**:
- Lifecycle: `NewEngine(Options) (*Engine, error)`, `Start(ctx) error`, `PlanExit(ctx) (ExitPlan, error)`, `ApproveExit(ExitPlan)`, `Shutdown(ctx) error`
- Event Stream: `Events() <-chan Event`, `Config() *config.Resolved`
- Conversation: `SendMessage(text string) error`, `CancelTurn()`, `CompactHistory(ctx) error`, `ClearHistory() error`, `RespondApproval(id string, decision ApprovalDecision)`
- Models & Effort: `SwitchModel(nameOrModelID string) error`, `SelectModel(profileName, modelID string) error`, `DiscoverAllModels(ctx) (*ModelCatalog, error)`, `ListModels(ctx)`, `SetThinking(level string) error`, `Thinking() string`
- Agents: `SwitchAgent(agentName string) error`
- Sessions & Stats: `SessionInfo() (id, path string, msgCount int)`, `ListSessions() ([]session.Summary, error)`, `SwitchSession(path string) error`, `WorkspaceStats() (*session.StatsReport, error)`, `GlobalStats() (*session.StatsReport, error)`
- Sandbox: `ResetSandbox(ctx) error`, `StopSandbox(ctx) error`, `RestartSandboxDaemon(ctx) error`, `SandboxStatus(ctx) (SandboxStatusEvent, error)`. Daemon restart is human-only, refuses active turns, and re-ensures the active workspace.
- Git Operations (`internal/core/git.go`): `GitStatus`, `GitInit`, `GitDiff`, `GitStage`, `GitStageAll`, `GitUnstage`, `GitUnstageAll`, `GitDiscard`, `GitCommit`, `GitGenerateCommitMessage`, `GitFetch`, `GitPullFF`, `GitPushPreview`, `GitPush`, `GitBranches`, `GitBranchCreate`, `GitBranchSwitch`, `GitBranchDelete`, `GitBranchDiff`, `GitBranchMergePreview`, `GitWorktreeList`, `GitWorktreeAdd`, `GitWorktreeRemove`, `GitCheckMerge`, `GitMergeBranch`, `SwitchWorkspace`, `SwitchWorkspaceRecover`
- Workspace recovery: `SandboxRecoveryAction` supports `RecoveryPollRetry`, `RecoveryRestartDaemon`, and `RecoveryResetTarget`. Actions are explicit frontend choices; daemon-restart switch failures make a best-effort attempt to restore the previous workspace without deleting it.
- Repo exit: `ExitPlan` contains the current and additional running repo targets plus shared-process confirmation metadata. `PlanExit` uses canonical main/worktree/managed paths and excludes unrelated or nested independent repos. `ApproveExit` records human-approved targets; `Shutdown` revalidates inventory, skips new unapproved targets, reports stop failures, and falls back to current-only cleanup when inventory is unavailable. Current ephemeral targets are deleted; discovered additional targets are stopped because their lifecycle is not present in daemon inventory.
- Settings Persistence: `SaveDefaultModel() (string, error)`, `SaveDefaultThinking() (string, error)`, `SaveDefaults() (string, error)`, `SetAutoResume(enabled bool) error`, `SetAutoCompactPercent(pct int) error`, `SetUIPrefs(showThinking, showTools bool) error`, `SetUITheme(themeName string) error`, `SetSandboxLifecycle(lifecycle string) error`, `ReloadPrompts() (string, error)`

**Complete Outbound `core.Event` Catalog**:
`SessionReadyEvent`, `SessionSwitchedEvent`, `SandboxStatusEvent`, `TurnStartedEvent`, `ThinkingDeltaEvent`, `TextDeltaEvent`, `ToolCallStartedEvent`, `ToolOutputChunkEvent`, `ToolCallFinishedEvent`, `UsageUpdatedEvent`, `ApprovalRequestedEvent`, `TurnFinishedEvent`, `ModelSwitchedEvent`, `ThinkingChangedEvent`, `AgentSwitchedEvent`, `CompactionEvent`, `InfoEvent`, `WarningEvent`, `ErrorEvent`.

---

### 1.8 `internal/setup` & `internal/tui`

- `internal/setup`:
  - `Run(Options) (*Result, error)` / `NewModel(Options) (*Model, error)` — 4-step Bubble Tea v2 wizard (`Provider → Model → Sandbox → Setup & Save` + `stepProvisionConfirm`). Supports `Options.SandboxOnly` (`oval setup --sandbox`).
  - `BuildProvisionPlan(env sandbox.HostEnvStatus, preflightErr error, networkPolicy string) []ProvisionStep` — computes minimal missing OS-specific steps (`install_sbx`, `grant_kvm`, `configure_sbx`).
  - `BuildExecCommand(steps []ProvisionStep) *exec.Cmd` — builds interactive shell/PowerShell script run via `tea.ExecProcess`.
- `internal/tui`:
  - `EngineClient` interface — narrow frontend boundary satisfied by `*core.Engine` and unit-tested with `stubEngine`.
  - `/sbx [status|warm|reset|stop|restart-daemon]` is the primary sandbox command; `/sandbox` is an equivalent alias. Daemon restart requires `[y/N]` confirmation. Workspace-switch `StartTimeoutError`s open a popup with poll/retry (`r`), daemon restart (`d`), target-only recreate (`x`), or cancel (`Esc`).
  - `/quit`, `/exit`, and confirmed double-`Ctrl+C` request a repo `ExitPlan`. Cleanup is immediate when no shared process is detected; possible shared processes or inventory failures open a target confirmation prompt. Exit planning is cancellable and stale results are ignored.
  - `Run(eng EngineClient) error` / `NewApp(eng EngineClient) *App` — Bubble Tea v2 AltScreen + `MouseModeCellMotion` tiled workspace.

---

## 2. External Protocol & Wire Details

### 2.1 Docker Sandboxes Local Daemon (`/v0/*`)
- **Default Socket / Pipe** (handled by `github.com/docker/sandbox-sdk/go`):
  - Linux / WSL2: `$XDG_STATE_HOME/sandboxes/sandboxes/sandboxd/sandboxd.sock` (default `~/.local/state/...`; falls back to `~/.sbx/run/d/sandboxd.sock` or `/tmp/sboxd-<uid>-sandboxes/sandboxd.sock` if path exceeds 107 bytes)
  - macOS: `~/Library/Application Support/com.docker.sandboxes/sandboxes/sandboxd/sandboxd.sock`
  - Windows: `\\.\pipe\docker_kaname_sandboxd`
- **Local Daemon Prerequisites** (`sbx >= v0.56.0`):
  - `sbx login`
  - `sbx settings set platform.allowExperimentalFeatures true`
  - `sbx settings set feature.runtime-backend true`
  - `sbx policy init deny-all` (creates `local-policy` allowing `filesystem:read`/`filesystem:write` mounts)
  - `sbx daemon restart` (under `kvm` group on Linux/WSL2)
- **Observed Local v0.57.0 `GET /v0/features` Capabilities**:
  - Served: `sandbox.{create,get,list,start,stop,delete,renew_timeout}`, `process.{exec,get,get_output,interact,list,signal,start}`, `file.{export,get_content,import,replace_content}`, `port.*`, `secret.*`, `kit.resolve`, `operation.{get,get_events}`, `policy.*` (`authority: "delegated"`).
  - `sandbox.create.inputs`: `["storage.host_path", "bindings.credentials", "bindings.volumes"]` (`policy_ids` and `labels` are NOT accepted locally in v0.57.0).
  - `networkpolicy.get`: `served: false` locally; `Sandbox.NetworkPolicy(ctx)` returns `sandbox: not supported by this deployment: networkpolicy.get` in the tested configuration.
  - Local network rules are managed with sandbox-scoped `sbx policy allow/rm network --sandbox NAME ...`; there is no `sbx policy attach` subcommand. `sbx policy ls` supports `--json` and `--wide` for structured/rule-ID inspection. Host-verified scoped rules include exact `scope`/`applies_to` of `sandbox:NAME`, `resource_type: network`, `decision`, `resources`, `status`, `actions`, and a removable rule `id`; cleanup must revalidate scope before using that ID.
  - `SDKInstance.NetworkPolicy` returns `NetworkSummary{Verified: false}` with the inspection error when `networkpolicy.get` is unserved; callers use `sandbox.ResolveNetworkMode` to display `<configured> (configured; unverified)` rather than presenting configured policy as observed runtime enforcement.

### 2.2 OpenAI-Compatible / OpenRouter (`internal/llm/openai_compat.go`)
- **Chat**: `POST <base_url>/chat/completions` with `stream: true`, `stream_options: {"include_usage": true}`, optional `reasoning_effort` (`none`/`low`/`medium`/`high`, or `xhigh` for `max` on `openrouter.ai`). Automatic HTTP 400 fallback retries stripping `stream_options` and/or `reasoning_effort` for older local servers.
- **Auth**: `Authorization: Bearer <key>` omitted cleanly when key is empty (for local servers like oMLX, llama.cpp, vLLM, LM Studio).
- **SSE Delta Parsing**:
  - Reasoning: `choices[].delta.reasoning_content` or `choices[].delta.reasoning`
  - Text: `choices[].delta.content`
  - Incremental tools: `choices[].delta.tool_calls[]` accumulated by `index`, flushed on `[DONE]` (generating `call_<idx>` if server omits `id`)
  - Telemetry: `usage.prompt_tokens`, `usage.completion_tokens`, `usage.prompt_tokens_details.cached_tokens`, `usage.cost` (OpenRouter USD), `timings.prompt_per_second` & `timings.predicted_per_second` (llama.cpp), plus host-measured `TTFT` and fallback `GenRate`.
- **Model Discovery**: `GET <base_url>/models` parsing `data[].{id, owned_by, context_length, top_provider.context_length}`.

### 2.3 Anthropic Messages (`internal/llm/anthropic.go`)
- **Chat**: `POST <base_url>/v1/messages` (handles `base_url` with or without `/v1`), headers `x-api-key`, `anthropic-version: 2023-06-01`, `stream: true`.
- **Message Conversion**: Consecutive `RoleTool` messages are grouped into a single `user` message containing multiple `tool_result` blocks (strictly required by Anthropic).
- **Thinking**: `low` → 2048, `medium` → 8192, `high` → 16384, `max` → 32768 `budget_tokens` (`type: "enabled"`), auto-bumping `max_tokens` to `budget_tokens + 4096`; `off` → `type: "disabled"`.
- **Cache Normalization**: `PromptTokens = input_tokens + cache_read_input_tokens + cache_creation_input_tokens` so `CacheReadTokens / PromptTokens` is consistent (0–100%) with OpenAI/OpenRouter.

### 2.4 Ollama Native (`internal/llm/ollama.go`)
- **Chat**: `POST <base_url>/api/chat` (NDJSON streaming), sending `options.num_ctx`, `options.num_predict`, `keep_alive`, and `think` (`false` for `off`, `"low"`/`"medium"`/`"high"`/`"max"` for levels, omitted for `auto`).
- **Telemetry**: Computes exact `PromptEvalRate = prompt_eval_count / (prompt_eval_duration / 1e9)` and `GenRate = eval_count / (eval_duration / 1e9)` from Ollama's nanosecond counters, plus host-measured `TTFT`.
- **Model Discovery**: `GET <base_url>/api/tags` parsing `models[].name`.

---

## 3. On-Disk File Schemas

### 3.1 `~/.oval/settings.json` (mode `0600`)

`sandbox.kit` is trusted global-only configuration. Repo-local `<workspace>/.oval/settings.json` values for `sandbox.kit` are ignored with a `config_trust` warning; `oval init --project` does not write a repo kit value. Kit source builds require separate explicit user initiation.

```json
{
  "default_model": "openrouter",
  "default_agent": "default",
  "approval_policy": "auto",
  "models": {
    "openrouter": {
      "dialect": "openai_compat",
      "base_url": "https://openrouter.ai/api/v1",
      "api_key": "OPENROUTER_API_KEY",
      "model": "meta/muse-ember-1.1",
      "thinking": "medium"
    },
    "local-ollama": {
      "dialect": "ollama",
      "base_url": "http://localhost:11434",
      "model": "qwen2.5-coder:14b",
      "context_window": 32768,
      "ollama": { "num_ctx": 32768, "keep_alive": "15m" },
      "timeouts": { "dial_seconds": 10, "first_token_seconds": 180, "stream_idle_seconds": 60 }
    }
  },
  "sandbox": {
    "mode": "direct",
    "lifecycle": "persist",
    "kit": "sbx/shell",
    "socket_path": "",
    "cpus": 0,
    "memory_mib": 0,
    "network": { "default_policy": "deny_all", "allow_hosts": [] }
  },
  "tools": {
    "host_allowlist": [],
    "max_output_bytes": 32768,
    "default_command_timeout_seconds": 120,
    "max_steps_per_turn": 0
  },
  "sessions": { "auto_resume": false, "auto_compact_percent": 70 },
  "ui": { "show_thinking": true, "show_tools": true }
}
```

### 3.2 `~/.oval/sessions/<workspace-key>/<session-id>.jsonl`
One JSON object per line (`v: 1`, `ts`: RFC3339 UTC, `type`: one of):
- `session_meta`: `session_id`, `workspace`, `mode`, `model`, `agent`, `sandbox_name`
- `message`: `role` (`"user"` | `"assistant"`), `model` (e.g. `"openrouter/meta/muse-ember-1.1"`), `content`, `thinking`, `tool_calls[]`, `usage` (`prompt_tokens`, `completion_tokens`, `cache_read_tokens`, `cache_write_tokens`, `cost_usd`, `ttft_ms`, `gen_tps`, `prompt_tps`, `estimated`)
- `tool_result`: `call_id`, `name`, `target`, `duration_ms`, `exit_code`, `is_error`, `truncated`, `content`
- `compaction`: `dropped_until_line`, `summary`
- `sandbox_event`: `sandbox_name`, `state`, `detail`
- `error`: `error`

---

## 4. Built-In Tool Schemas (`internal/tools/`)

### 4.1 Sandbox Tools (`internal/tools/builtins.go`)
All 6 built-ins have `Target() == TargetSandbox`. File tools validate paths via `resolveSandboxPath(workDir, userPath)` to block `..` traversal outside the workspace.

| Tool | ReadOnly | Parameters (required in **bold**) | Implementation Inside Sandbox |
|---|---|---|---|
| `bash` | `false` | **`command`**, `workdir`, `timeout_seconds` | `sh -c <command>` with live `OnStdout`/`OnStderr` streaming |
| `read_file` | `true` | **`path`**, `offset` (1-indexed), `limit` (default 500) | `cat -- "$1"`, binary NUL check, 1-indexed line numbering in Go |
| `write_file` | `false` | **`path`**, **`content`** | `mkdir -p -- "$(dirname -- "$1")" && cat > "$1"` via `Cmd.Stdin` |
| `edit_file` | `false` | **`path`**, **`old_text`**, **`new_text`** | Read via `cat`, verify unique exact match in Go, write via `Cmd.Stdin` |
| `list_files` | `true` | `path`, `max_depth` (default 3), `limit` (default 200) | `find` pruning `.git` & `node_modules` (GNU `-printf` with POSIX fallback) |
| `grep` | `true` | **`pattern`**, `path`, `glob`, `ignore_case`, `limit` (default 100) | Prefers `rg`, automatic fallback to `grep -rnE --exclude-dir=.git` |

### 4.2 Audited Host-Mediated Tools (`git_tools.go`, `docs_tool.go`)

| Tool | ReadOnly | NeedsApproval | Parameters (required in **bold**) | Scope / Safety |
|---|---|---|---|---|
| `git_status` | `true` | `false` | _(none)_ | Read-only host repo status, upstream, files, recent commits |
| `git_diff` | `true` | `false` | `staged`, `path` | Read-only host unified diff (incl. untracked previews) |
| `git_stage` | `false` | `true` | `paths`, `all`, `unstage` | Repo-relative path validation; auto-approvable via global `approved_tools` |
| `git_commit` | `false` | `true` | **`message`** | Local host commit; auto-approvable via global `approved_tools` |
| `git_fetch` | `false` | `true` | `remote` | Host `git fetch --prune` (configured named remotes only) |
| `git_pull` | `false` | `true` | `remote` | Host `git pull --ff-only` |
| `git_push` | `false` | `true` | `remote`, `branch` | Host `git push` (never `--force`; configured named remotes only; protected branches enforce per-call confirmation) |
| `git_branches` | `true` | `false` | _(none)_ | Read-only local branch list with current marker, SHA, upstream `↑/↓`, subject, and linked worktree path |
| `git_branch_create` | `false` | `true` | **`name`**, `base_ref`, `switch` | Create local branch from `HEAD` or validated commit ref; Direct Mode only; rejects flag injection |
| `git_branch_switch` | `false` | `true` | **`name`** | In-place `git switch` preserving workspace/session/sandbox; refuses dirty tracked tree or branch checked out in another worktree |
| `git_branch_delete` | `false` | `true` | **`name`** | Safe delete (`git branch -d` only — never `-D`); refuses current branch, unmerged branches, or branches checked out in another worktree |
| `git_branch_merge` | `false` | **`per-call`** | **`branch`** | Runs non-destructive `git merge-tree` preflight; implements `PerCallApprovalTool` (`AlwaysPrompt() == true` — ignores `[a]` session allow and global `approved_tools`) |
| `oval_docs` | `true` | `false` | **`action`** (`list`/`read`/`search`), `doc`, `query`, `offset`, `limit` | Strictly jailed to `~/.oval/documentation/*.md` (blocks traversal & escaping symlinks) |
| `sandbox_warm` | `false` | **`per-call`** | `ecosystem` (`auto`/`go`/`node`/`rust`/`python`) | Curated dependency cache warming (`go mod download`, `npm ci --ignore-scripts`, `cargo fetch`, `uv sync`); temporarily opens only curated official registry hosts and unconditionally revokes exact rule IDs back to `deny-all`; implements `PerCallApprovalTool` (`AlwaysPrompt() == true`) |
