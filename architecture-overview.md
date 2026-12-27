# Architecture & System Design: `ovalcode`
### Cross-Platform Single-Binary Personal AI Agent Harness with Docker Sandboxes (SBX)

---

## 1. Vision & Core Philosophy

`ovalcode` is a personal, single-binary Go AI coding agent harness built for **security**, **local & cloud LLM interoperability**, and **frontend modularity**. It launches with a rich terminal UI (TUI) first, while keeping the core runtime strictly decoupled so future frontends (headless CLI, web UI, daemon/RPC) can reuse the exact same engine.

### Fundamental Pillars
1. **Single Go Binary**: Pure Go (`go 1.27.0`), cross-platform across Linux, WSL2, macOS, and Windows. Only external runtime dependency for sandboxing is the local Docker Sandboxes (`sbx`) daemon.
2. **Host-Side Credentials & Inference**: All LLM clients, API keys, and local/LAN model connections live strictly on the host. Neither cloud API keys nor local inference network access ever cross into the sandbox VM.
3. **Hypervisor MicroVM Isolation**: Agent tool execution runs inside a **Docker Sandbox (SBX)** microVM via the official Go SDK (`github.com/docker/sandbox-sdk/go`), with strict network egress controls (default `deny-all`).
4. **Sandbox-by-Default Tooling (Host Allowlist)**: Every agent tool executes inside the sandbox by default. Executing a tool on the host requires explicit inclusion in a small, auditable host-tool allowlist (empty in MVP), preventing accidental privilege leakage.
5. **Direct Mode (MVP) + Clone Mode (Phase 2)**:
   - **Direct Mode**: Mounts the host repository read-write into the persistent workspace sandbox for fast, turn-by-turn iteration (Phase 1 MVP).
   - **Clone Mode**: Mounts the host repository read-only, runs the agent inside an isolated sandbox-local Git clone, and pulls commits back for user-approved diff review and merge on the host (Phase 2).
6. **Frontend-Agnostic Core**: `internal/core` communicates exclusively through typed commands and streaming events. Bubble Tea (`internal/tui`) is just the first consumer.
7. **First-Class Local LLM Support**: Native support for **OpenAI-compatible Chat Completions** (llama.cpp, vLLM, LM Studio, Docker Model Runner, OpenRouter, OpenAI), **Anthropic Messages**, and **Ollama Native** APIs, built to tolerate slow prompt evaluation, small context windows, and occasional malformed tool calls.

---

## 2. High-Level Architecture

```
┌───────────────────────────────────────── HOST MACHINE ─────────────────────────────────────────┐
│                                                                                                │
│  Config & State:                                                                               │
│  📁 ~/.oval/  (global settings.json, agents.json, sessions/<ws>/<id>.jsonl)                    │
│  📁 <repo>/.oval/  (repo settings.json, agents.json, INSTRUCTIONS.md — restricted trust)       │
│  📁 <repo>/  (Developer Git Workspace on Host)                                                 │
│                                                                                                │
│  ┌──────────────────────────── SINGLE GO BINARY: ovalcode ──────────────────────────────────┐  │
│  │                                                                                          │  │
│  │  ┌──────────────────────┐        Typed Commands / Events        ┌─────────────────────┐  │  │
│  │  │   Frontend Adapter   │ ◄───────────────────────────────────► │    Core Engine      │  │  │
│  │  │  • internal/tui      │   SendMessage, Cancel, SwitchModel,   │  (internal/core)    │  │  │
│  │  │    (Bubble Tea — MVP)│   ResetSandbox, Compact, Approve      │  • Agent Loop       │  │  │
│  │  │  • future: CLI/Web   │   TextDelta, ToolChunk, Usage, Error  │  • Session Store    │  │  │
│  │  └──────────────────────┘                                       │  • Context Manager  │  │  │
│  │                                                                 │  • Approval Hook    │  │  │
│  │                                                                 └──┬───────┬───────┬──┘  │  │
│  │                                                                    │       │       │     │  │
│  │          ┌─────────────────────────────────────────────────────────┘       │       │     │  │
│  │          ▼                                                                 ▼       ▼     │  │
│  │  ┌───────────────────────┐                                 ┌───────────────────┐ ┌────┐  │  │
│  │  │   LLM Router/Clients  │                                 │   Tool Registry   │ │Git │  │  │
│  │  │   (internal/llm)      │                                 │  (internal/tools) │ │Mgr │  │  │
│  │  │  • OpenAI-compatible  │                                 │ • Default:Sandbox │ │(P2)│  │  │
│  │  │  • Anthropic Messages │                                 │ • Host Allowlist  │ └────┘  │  │
│  │  │  • Ollama Native      │                                 └─────────┬─────────┘         │  │
│  │  └───────────┬───────────┘                                           │                   │  │
│  │              │                                                       ▼                   │  │
│  │              │ HTTPS / Local HTTP                          ┌──────────────────────────┐  │  │
│  │              │ (Host Only — Keys Stay Here)                │    Sandbox Manager       │  │  │
│  │              ▼                                             │   (internal/sandbox)     │  │  │
│  │     [Cloud APIs / Local LLM                                │ • docker/sandbox-sdk/go  │  │  │
│  │      Ollama / llama.cpp / vLLM]                            │ • DirectStrategy (MVP)   │  │  │
│  │                                                            │ • CloneStrategy (P2)     │  │  │
│  └────────────────────────────────────────────────────────────┴────────────┬─────────────┘  │  │
│                                                                            │                │  │
│                                            Unix Socket / Windows Named Pipe                 │  │
│                                            (sandboxd.sock / \\.\pipe\docker_kaname_sandboxd)│  │
│                                                                            ▼                │  │
│  ┌────────────────────────────── DOCKER SBX MICROVM ────────────────────────────────────────┐  │
│  │  Persistent per-workspace microVM (`ovalcode-<slug>-<hash>`), own Linux kernel           │  │
│  │                                                                                          │  │
│  │  [Phase 1 — Direct Mode]                  [Phase 2 — Clone Mode]                         │  │
│  │  • Host repo mounted RW as Workspace      • Host repo mounted RO as Attachment           │  │
│  │  • Agent edits host working tree in place • Private RW Git clone inside VM workspace     │  │
│  │                                           • Commits fetched back via git bundle / remote │  │
│  │                                                                                          │  │
│  │  All Agent Tools Execute Here: bash, read_file, write_file, edit_file, list_files, grep  │  │
│  │  ⛔ NO HOST API KEYS  •  ⛔ DEFAULT EGRESS DENY-ALL  •  ⛔ NO HOST KERNEL ACCESS         │  │
│  └──────────────────────────────────────────────────────────────────────────────────────────┘  │
└────────────────────────────────────────────────────────────────────────────────────────────────┘
```

---

## 3. Decoupled Runtime & Frontend Contract (`internal/core`)

`internal/core` contains **zero** Bubble Tea, terminal, or ANSI dependencies. Any frontend creates a `core.Engine` and interacts strictly through commands and an event stream.

### Inbound Commands (Frontend → Engine)
- `SendMessage(ctx, text string)` — Starts an agent turn.
- `CancelTurn()` — Cancels the active LLM stream and sends `SignalKill` to any running sandbox process.
- `SwitchModel(profileName string)` — Switches the active LLM profile mid-session.
- `SwitchAgent(agentName string)` — Switches the active agent persona/system prompt.
- `CompactHistory(ctx)` — Summarizes older turns to reclaim context window budget.
- `ResetSandbox(ctx)` — Deletes and recreates the workspace microVM cleanly.
- `RespondApproval(id string, decision ApprovalDecision)` — Used for approval gates and Phase 2 Clone Mode merge prompts (`Approve`, `Reject`, `Revise`).

### Outbound Events (Engine → Frontend)
- `SessionReady{SessionID, Workspace, Mode, Branch, DirtyTree, Model, Agent, SandboxInfo}`
- `SandboxStatusChanged{State, SandboxID, DisplayName, NetworkMode, Message}`
- `TurnStarted{TurnID}`
- `ThinkingDelta{Text}` (for models emitting reasoning/thinking blocks)
- `TextDelta{Text}` (streaming assistant response tokens)
- `ToolCallStarted{CallID, Name, Target, ArgsPreview}`
- `ToolOutputChunk{CallID, Stream, Data}` (real-time streaming stdout/stderr from `sandbox.Cmd`)
- `ToolCallFinished{CallID, Name, ExitCode, Duration, Truncated, Err}`
- `UsageUpdated{PromptTokens, CompletionTokens, ContextUsed, ContextLimit, Estimated}`
- `ApprovalRequested{ID, Kind, Summary, Diff}` (Phase 2 clone merge & optional approval policies)
- `TurnFinished{TurnID, StopReason}`
- `WarningEvent{Code, Message}` / `ErrorEvent{Message, Fatal}`

---

## 4. Configuration & `.oval/` Directory Layout

All configuration uses standard **JSON**. Configuration is layered between a trusted user-global directory and an untrusted/restricted project-local `.oval/` folder.

### Directory Structure

```text
~/.oval/                                  # Global user dir (override via OVAL_HOME)
├── settings.json                         # Model profiles (`api_key`: env var name or key, 0600), security & UI defaults
├── agents.json                           # Global reusable agent personas
└── sessions/
    └── <workspace-slug>-<hash>/
        └── <timestamp>-<shortid>.jsonl   # Append-only human-readable session history

<project-root>/.oval/                     # Optional project-local config (checked in or gitignored)
├── settings.json                         # Project defaults (safe subset only)
├── agents.json                           # Project-specific agent personas (e.g. Godot, Rust, Go)
└── INSTRUCTIONS.md                       # Optional project instructions injected into system prompt
```

### Trust Boundary (Global vs. Repo `.oval/`)
Repo-local `.oval/settings.json` may come from an untrusted codebase. Therefore, configuration merging strictly enforces privilege separation:

| Setting | Global `~/.oval/settings.json` | Repo `.oval/settings.json` |
|---|---|---|
| `default_model`, `default_agent` | Allowed | Allowed (must reference an existing profile name) |
| `sandbox.cpus`, `sandbox.memory_mib`, `sandbox.mode` | Allowed | Allowed (resource requests bounded by global caps if set) |
| `sandbox.kit` | Allowed | **Ignored** (kit selection/build requires explicit trusted global configuration and user initiation) |
| `models` (endpoints, `api_key_env`, headers) | Allowed | **Ignored** (prevents credential exfiltration to attacker `base_url`) |
| `sandbox.network` (egress allowlist) | Allowed | **Ignored** (repo cannot widen sandbox egress) |
| `tools.host_allowlist` | Allowed | **Ignored** (repo cannot escalate tools to host) |
| `approval_policy` | Allowed | **Cannot weaken** global setting |

### Example `~/.oval/settings.json`

```json
{
  "default_model": "local-qwen",
  "default_agent": "default",
  "approval_policy": "auto",
  "models": {
    "local-qwen": {
      "dialect": "ollama",
      "base_url": "http://localhost:11434",
      "model": "qwen2.5-coder:32b",
      "context_window": 32768,
      "ollama": {
        "num_ctx": 32768,
        "keep_alive": "15m"
      },
      "timeouts": {
        "dial_seconds": 10,
        "first_token_seconds": 180,
        "stream_idle_seconds": 60
      }
    },
    "local-llamacpp": {
      "dialect": "openai_compat",
      "base_url": "http://localhost:8080/v1",
      "model": "local-model",
      "context_window": 32768
    },
    "claude-sonnet": {
      "dialect": "anthropic",
      "base_url": "https://api.anthropic.com",
      "api_key_env": "ANTHROPIC_API_KEY",
      "model": "claude-sonnet-4-20250514",
      "max_tokens": 8192,
      "context_window": 200000
    },
    "openrouter-default": {
      "dialect": "openai_compat",
      "base_url": "https://openrouter.ai/api/v1",
      "api_key_env": "OPENROUTER_API_KEY",
      "model": "anthropic/claude-sonnet-4",
      "context_window": 200000
    }
  },
  "sandbox": {
    "mode": "direct",
    "lifecycle": "persist",
    "kit": "sbx/shell",
    "socket_path": "",
    "network": {
      "default_policy": "deny_all",
      "allow_hosts": []
    }
  },
  "tools": {
    "host_allowlist": [],
    "max_output_bytes": 32768,
    "default_command_timeout_seconds": 120
  }
}
```

### Example `.oval/agents.json`

```json
{
  "agents": {
    "default": {
      "description": "General software engineering agent",
      "system_prompt": "You are ovalcode, a pragmatic software engineering assistant operating inside an isolated sandbox workspace..."
    },
    "gamedev": {
      "description": "Game development specialist (Godot / Rust / headless testing)",
      "model": "claude-sonnet",
      "system_prompt": "You are a game engineering specialist. Verify changes with headless engine runs and automated tests..."
    }
  }
}
```

---

## 5. Session History Format (JSONL) (`internal/session`)

Each session writes to an append-only JSON Lines (`.jsonl`) file under `~/.oval/sessions/<workspace-slug>-<hash>/<session-id>.jsonl`.

### Why JSONL
- Human-readable and inspectable with `tail -f`, `jq`, or any text editor.
- Crash-safe: each event is flushed as a single line; an unexpected kill never corrupts prior turns.
- Easy to replay when resuming a session (`ovalcode --resume <id>` or `--continue`).

### Record Schema
Every line is a self-contained JSON object with a shared envelope:

```jsonl
{"v":1,"ts":"2026-07-01T14:00:00Z","type":"session_meta","session_id":"20260701-a1b2c3","workspace":"/home/oval/code/myproj","mode":"direct","model":"local-qwen","agent":"default","sandbox_name":"ovalcode-myproj-9f3a"}
{"v":1,"ts":"2026-07-01T14:00:12Z","type":"message","role":"user","content":"Add unit tests for the parser"}
{"v":1,"ts":"2026-07-01T14:00:15Z","type":"message","role":"assistant","thinking":"Let me inspect the repo layout first.","content":"I'll check the project structure first.","tool_calls":[{"id":"call_1","name":"list_files","arguments":{"path":"."}}],"usage":{"prompt_tokens":420,"completion_tokens":38}}
{"v":1,"ts":"2026-07-01T14:00:16Z","type":"tool_result","call_id":"call_1","name":"list_files","target":"sandbox","duration_ms":42,"is_error":false,"content":"go.mod\nparser.go\n"}
{"v":1,"ts":"2026-07-01T14:05:00Z","type":"compaction","dropped_until_line":42,"summary":"Earlier turns added table-driven tests for parser.go..."}
```

---

## 6. LLM Provider Layer (`internal/llm`)

All dialects implement one minimal streaming interface:

```go
type Provider interface {
    Name() string
    Stream(ctx context.Context, req ChatRequest) (<-chan StreamEvent, error)
}

type ModelDiscoverer interface {
    ListModels(ctx context.Context) ([]ModelInfo, error)
}
```

### Supported MVP Dialects
1. **OpenAI-Compatible (`openai_compat`)**:
   - Endpoint: `POST <base_url>/chat/completions` (`stream: true`, `stream_options: {"include_usage": true}`).
   - Covers: OpenAI, OpenRouter, `llama-server` (llama.cpp), vLLM, LM Studio, Docker Model Runner, Groq, Together, etc.
   - Optional `api_key_env` (omits `Authorization` header cleanly when empty for local servers).
   - Supports reasoning deltas (`reasoning_content` / `reasoning` fields emitted by local reasoning models like DeepSeek-R1 / Qwen-QwQ) alongside standard `content` and incremental `tool_calls`.
2. **Anthropic Messages (`anthropic`)**:
   - Endpoint: `POST <base_url>/v1/messages` with SSE streaming (`content_block_start`, `content_block_delta`, `thinking_delta`, `input_json_delta`, `message_delta`).
   - Supports native tool use, system prompts, `anthropic-version` header, and optional prompt caching breakpoints.
3. **Ollama Native (`ollama`)**:
   - Endpoints: `POST <base_url>/api/chat` (NDJSON streaming), `GET <base_url>/api/tags` (model discovery for `/models`), `POST <base_url>/api/show` (auto-detect context length when not overridden).
   - Explicitly sends `options.num_ctx` and `keep_alive` so Ollama does not silently truncate conversations to its small default context window.

### Local Inference Resilience
- **Timeouts**: Never use a short total `http.Client.Timeout` on streaming requests. Instead configure:
  - `DialContext` timeout (default 10s)
  - `ResponseHeaderTimeout` / first-token wait (default 180s for long local prompt prefill)
  - Per-chunk stream-idle watchdog (default 60s)
- **Graceful Tool-Call Recovery**: If a local model produces invalid JSON arguments or calls an unknown tool name, the engine converts the error into a `tool_result` with `is_error: true` and returns it to the model so it can self-correct on the next turn.
- **Tool Output Truncation**: Large command outputs are bounded (default `32 KiB`, keeping head + tail summary) before entering model context, while full output streams to the TUI activity log.
- **Context Window Tracking & Compaction**: Uses provider-reported token usage when present, falling back to a `chars/4` heuristic for local servers that omit usage. Supports manual `/compact` and automatic pre-overflow warning/compaction.

---

## 7. Sandbox Layer (`internal/sandbox`)

### Official Go SDK Backend (`github.com/docker/sandbox-sdk/go`)
The sandbox subsystem is abstracted behind a `Provider` interface so the core engine and TUI remain completely decoupled and unit-testable via a `MockProvider`.

```go
type Mode string
const (
    ModeDirect Mode = "direct"
    ModeClone  Mode = "clone"
)

type Provider interface {
    Preflight(ctx context.Context) (*PreflightReport, error)
    Ensure(ctx context.Context, cfg Spec) (Instance, error)
    Reset(ctx context.Context, displayName string, cfg Spec) (Instance, error)
}

type Instance interface {
    ID() string
    DisplayName() string
    WorkDir() string
    Exec(ctx context.Context, req ExecRequest) (*ExecResult, error)
    NetworkPolicy(ctx context.Context) (NetworkSummary, error)
    Stop(ctx context.Context) error
    Delete(ctx context.Context) error
}
```

### Preflight Diagnostics
On startup, `SDKProvider.Preflight(ctx)` connects via `sandbox.NewLocalClient(...)` (honoring optional `sandbox.socket_path` override) and calls `client.Features.Get(ctx)`:
- Verifies local `sandboxd` reachability (Unix socket `~/.local/state/sandboxes/sandboxes/sandboxd/sandboxd.sock` on Linux/WSL2, `\\.\pipe\docker_kaname_sandboxd` on Windows, Application Support socket on macOS).
- Verifies required actions (`sandbox.create` with `storage.host_path`, `sandbox.get`, `sandbox.start`, `sandbox.stop`, `sandbox.delete`, `process.interact`) and checks whether `policy.create` / `policy_ids` are served.
- On failure, returns actionable remediation steps (e.g., install `sbx`, add user to `kvm`, run `sbx login`, enable `feature.runtime-backend`).

### Persistent Per-Workspace Lifecycle
- Deterministic display name per workspace + mode: `ovalcode-<slug>-<short-sha256(absPath+mode)>`.
- **Startup**: `client.Sandboxes.GetByDisplayName(ctx, name)`:
  - If found & `running`: reuse immediately.
  - If found & `stopped`: call `box.Start(ctx)`.
  - If `ErrNotFound`: create via `client.Sandboxes.Create(...)` with labels (`managed_by=ovalcode`, `workspace_hash=...`, `mode=...`).
- **Shutdown**:
  - Default (`persist`): `box.Stop(ctx)` — stops processes cleanly while preserving installed packages, toolchains, and build caches for next launch.
  - Ephemeral (`--ephemeral`): `box.Delete(ctx)` on exit.
  - Reset (`--reset-sandbox` or `/sandbox reset`): `box.Delete(ctx)` followed by clean recreate.

### Network Egress Policy
- When `policy.create` and `sandbox.create` (`policy_ids`) are supported by the daemon, `ovalcode` provisions a managed `PolicyAppliesToAttachedSandboxes` policy matching `~/.oval/settings.json`:
  - Default: `deny_all` (no outbound TCP/UDP from inside the microVM; host still talks freely to cloud/local LLMs).
  - Optional user allowlist (`sandbox.network.allow_hosts`) adds explicit `PolicyRuleDecisionAllow` rules for `PolicyActionConnectTCP` (e.g., `proxy.golang.org`, `registry.npmjs.org`).
- Inspects effective policy via `box.NetworkPolicy(ctx)` to display live network status in the TUI header.

### Workspace Strategies

#### Phase 1 (MVP): `DirectStrategy`
- Calls `sandbox.WithSpecStorageMount(sandbox.StorageMount{Role: sandbox.StorageRoleWorkspace, HostPath: absRepoPath})`.
- Host repository is mounted read-write directly at its path inside the microVM.
- Startup check (host-side read-only `git status --porcelain` & branch check):
  - Displays `DIRECT RW` + current git branch in TUI header.
  - Emits a non-blocking `WarningEvent` if the host working tree has uncommitted changes before the agent starts editing.

#### Phase 2: `CloneStrategy` + `internal/git`
- Protects the host working tree and `.git/` directory from all writes inside the VM:
  - **Preferred path**: If `github.com/docker/sandbox-sdk/go` exposes native clone-mode creation by Phase 2, adopt it directly.
  - **SDK v0 compatible path (works today)**:
    1. Create an empty temporary scratch directory on the host as writable `StorageRoleWorkspace` (e.g., under `~/.oval/scratch/<sandbox-name>`), and mount the real host repository as `StorageRoleAttachment{HostPath: absRepoPath, ReadOnly: true}`.
    2. Initialize a private Git clone inside the VM from the read-only attachment into the VM workspace, configuring agent Git identity (`ovalcode <agent@ovalcode.local>`).
    3. When the task finishes (or on `/review`), run `git bundle create - <base>..HEAD` inside the VM, streaming the bundle bytes directly over `Cmd.Stdout` to the host.
    4. Host `internal/git` runs `git fetch <bundle>` into an ephemeral ref (`refs/ovalcode/<task-id>`), computes diff & dry-run merge (`git merge-tree`), and emits `ApprovalRequested` to the TUI for `[Merge / Checkout Branch / Reject / Revise]`.
- Note: Even in Clone Mode, the host repository directory is readable via the RO mount (including untracked files like `.env`). Keep secrets outside the repository directory.

---

## 8. Tooling Architecture (`internal/tools`)

### Security Rule: Sandbox-by-Default, Host-by-Explicit-Allowlist
Every registered tool declares an `ExecutionTarget`:
- `TargetSandbox` (default, zero-value safe)
- `TargetHost` (requires the tool name to appear in `HostAllowlist` compiled/configured strictly from trusted host code + global user config)

```go
type ExecutionTarget string
const (
    TargetSandbox ExecutionTarget = "sandbox"
    TargetHost    ExecutionTarget = "host"
)
```

- `Registry.Register(tool)` **rejects** any `TargetHost` tool whose name is not explicitly present in the trusted host allowlist.
- In MVP, the host allowlist is **empty** (`[]`): 100% of agent-callable tools execute inside the microVM.
- Harness lifecycle operations (such as reading git branch for the TUI status bar, or Phase 2 user-approved git fetch/merge) are internal harness functions triggered by the user/runtime—never exposed as agent tools.

### MVP Built-In Sandbox Toolset
All file/shell tools operate relative to the sandbox workspace root (rejecting path traversal outside workspace where appropriate for structured file tools, while `bash` has full microVM isolation):

| Tool | Description | Execution Strategy inside Sandbox |
|---|---|---|
| `bash` | Run shell command with optional `workdir` and `timeout_seconds` | `box.Command("sh", "-c", cmd)` streaming stdout/stderr live via `Cmd.Stdout`/`Cmd.Stderr` |
| `read_file` | Read file contents with optional `offset` / `limit` line range | `box.Command` streaming numbered lines safely (no shell injection; path passed as argv) |
| `write_file` | Create or overwrite a file (auto-creates parent dirs) | `box.Command` receiving exact bytes via `Cmd.Stdin` (binary-safe, zero quoting bugs) |
| `edit_file` | Exact unique search-and-replace edit on a file | Read current bytes from sandbox -> verify unique match & apply cleanly in Go -> stream updated bytes back via `Cmd.Stdin` |
| `list_files` | List directory entries / glob files | `box.Command` (`find` with `.git` pruning, argv-safe) |
| `grep` | Search text/regex across files | `box.Command` (`rg` if present, automatic fallback to `grep -rnE`, argv-safe) |

Executing `edit_file`'s matching/diff logic in Go while reading/writing bytes over `box.Command` stdin/stdout gives exact error messages, reliable unified diffs, zero Python/Node dependency inside the VM, and pure single-binary `go build` portability. Behind a `ToolRunner` interface, we can optionally swap to a persistent in-VM worker later if needed.

### Approval Policy Hook
`core.Engine` evaluates an `ApprovalPolicy` before tool execution:
- MVP default: `auto` (runs all sandboxed tools immediately).
- Architecture supports future `tiered` (auto-approve read-only tools, prompt via `ApprovalRequested` for mutating/exec tools) and `strict` modes via `settings.json` with zero core redesign.

---

## 9. TUI Frontend (`internal/tui`)

Built with Charm's **Bubble Tea** (`bubbletea`), **Lip Gloss** (`lipgloss`), and **Bubbles** (`viewport`, `textarea`, `spinner`).

### Layout

```text
┌──────────────────────────────────────────────────────────────────────────────┐
│ ovalcode  │  DIRECT RW  │  main*  │  SBX: ● running (deny-all)  │ local-qwen │
├──────────────────────────────────────────────────────────────────────────────┤
│                                                                              │
│  You: Add unit tests for the config loader                                   │
│                                                                              │
│  [thinking] Inspecting internal/config to see current loader tests...        │
│  ▸ tool: list_files(path="internal/config")  ✓ 38ms                          │
│  ▾ tool: bash("go test ./internal/config/...")  ⠋ running...                 │
│    │ === RUN   TestLoadSettings                                              │
│    │ --- PASS: TestLoadSettings (0.00s)                                      │
│                                                                              │
│  Assistant: I've added unit tests covering layered .oval/ merge rules...     │
│                                                                              │
├──────────────────────────────────────────────────────────────────────────────┤
│ > Type a message or /command...                                              │
├──────────────────────────────────────────────────────────────────────────────┤
│ Tokens: 4.2k / 32k (13%)  │  Ctrl+C cancel turn  │  Ctrl+O toggle tool logs  │
└──────────────────────────────────────────────────────────────────────────────┘
```

### Key UX Details
- **Zero business logic in TUI**: A thin goroutine pumps `core.Event` into `tea.Program.Send(...)`; user actions invoke `core.Engine` methods.
- **Collapsible Tool Blocks**: Streaming tool output is visible live while running and collapsible afterward (`Ctrl+O`) to keep conversations scannable.
- **Slash Commands**:
  - `/model [name]` — List or switch configured LLM profiles (including Ollama discovered models)
  - `/agent [name]` — List or switch agent personas from `.oval/agents.json`
  - `/sandbox [status|reset|stop]` — Inspect or reset the workspace microVM
  - `/compact` — Compact conversation history
  - `/session` — Show current JSONL session path & stats
  - `/help`, `/quit`
- **Phase 2 Additions**: Interactive diff viewer & `[Merge / Branch / Reject / Revise]` modal driven by `ApprovalRequested` events.

---

## 10. Go Package Layout

```text
ovalcode/
├── go.mod                        # module ovalcode; go 1.27.0
├── go.sum
├── Makefile                      # make install -> ~/.local/bin/oval (+ ov alias)
├── architecture-overview.md
├── cmd/
│   └── oval/
│       └── main.go               # CLI (`oval`/`ov`), auto-init, doctor, TUI launcher
└── internal/
    ├── config/                   # ~/.oval/ & <repo>/.oval/ JSON loader, trust-boundary merger
    ├── session/                  # JSONL append-only store, resume/list helpers
    ├── llm/                      # Provider interface + openai_compat, anthropic, ollama clients
    ├── sandbox/                  # Provider/Instance/WorkspaceStrategy interfaces, Go SDK backend, mock
    ├── tools/                    # Sandbox-default registry, host allowlist enforcement, built-in tools
    ├── git/                      # Host git helpers (MVP: branch/dirty check; Phase 2: bundle/fetch/merge)
    ├── core/                     # Frontend-agnostic Engine, agent loop, event bus, context compaction
    └── tui/                      # Bubble Tea app, viewports, collapsible tool cards, slash commands
```

---

## 11. Local Prerequisites & Phased Roadmap

### Local Machine Prerequisites (WSL2 Ubuntu)
To run real microVMs locally on this workstation:
1. Install standalone `sbx`:
   ```bash
   curl -fsSL https://get.docker.com | sudo REPO_ONLY=1 sh
   sudo apt-get install docker-sbx
   ```
2. Grant KVM access (nested virtualization `/dev/kvm` is already available):
   ```bash
   sudo usermod -aG kvm $USER
   newgrp kvm
   ```
3. Authenticate and enable the experimental local API runtime required by `github.com/docker/sandbox-sdk/go`:
   ```bash
   sbx login
   sbx settings set platform.allowExperimentalFeatures true
   sbx settings set feature.runtime-backend true
   sbx daemon restart
   sbx daemon status
   ```

*(Unit and integration tests for `config`, `session`, `llm`, `tools`, `core`, and `tui` will all run cleanly against `sandbox.MockProvider` even before `sbx` is installed.)*

### Phase 1 — Direct Mode MVP
- [x] Initialize Go module (`ovalcode`, Go 1.27 toolchain) and package skeleton.
- [x] Implement `internal/config` (`~/.oval/` + `<repo>/.oval/` JSON loading with strict trust-boundary merging).
- [x] Implement `internal/session` (JSONL writer/reader + resume).
- [x] Implement `internal/llm` (`openai_compat`, `anthropic`, `ollama` streaming clients + local-LLM timeouts & tool-call parsing).
- [x] Implement `internal/sandbox` (`Provider` interface, `github.com/docker/sandbox-sdk/go` Direct Mode + persistent lifecycle + preflight + network policy + `MockProvider`).
- [x] Implement `internal/tools` (sandbox-default registry with explicit host allowlist guard + `bash`, `read_file`, `write_file`, `edit_file`, `list_files`, `grep`).
- [x] Implement `internal/core` (agent loop, typed event bus, cancellation, context tracking & compaction).
- [x] Implement `internal/tui` (Bubble Tea UI, streaming tokens/thinking, live collapsible tool output, slash commands, status bar).
- [ ] End-to-end verification against live local `sbx` microVM + local/cloud LLM.

### Phase 2 — Clone Mode & Automated Git Review/Merge
- [ ] Implement `CloneStrategy` in `internal/sandbox` (native SDK clone if available, or RO host attachment + scratch workspace + in-VM git clone + `git bundle` streaming).
- [ ] Implement `internal/git` host fetch, diff generation, `git merge-tree` conflict check, and user-approved merge/branch checkout.
- [ ] Add interactive Diff Review & `[Merge / Branch / Reject / Revise]` UI to `internal/tui`.
- [ ] Add CLI flag / `.oval/settings.json` mode switching (`--mode direct|clone`).

### Phase 3 — Beyond TUI & Power Features
- [ ] Headless non-interactive CLI mode (`ovalcode run "..."`) reusing `internal/core` directly.
- [ ] Optional HTTP/WebSocket daemon server + web UI adapter over the exact same `core.Event` / `core.Command` contract.
- [ ] Optional tiered tool-approval UI (`approval_policy: "tiered"`).
- [ ] Optional persistent in-VM tool worker for ultra-low-latency file operations.
