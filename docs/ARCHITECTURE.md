# Architectural Overview & Design Rationale (`ovalcode`)

This document explains how `ovalcode` is structured, how data and control flow through the system, and **why** specific architectural and UX decisions were made.

---

## 1. System Topology & Trust Boundaries

`ovalcode` splits execution cleanly across two hard trust boundaries:

1. **Trusted Host Process (`oval` single Go binary)**:
   - Owns all user configuration (`~/.oval/`), API credentials, LLM HTTP clients (cloud APIs & local/LAN inference engines), append-only JSONL session transcripts, host Git metadata/operations, and the UI frontend.
   - Orchestrates the multi-step LLM ↔ tool loop inside `internal/core.Engine`.
2. **Isolated OS-Native Sandbox (`bwrap` on Linux/WSL2, Seatbelt `sandbox-exec` on macOS)**:
   - Runs **all** agent-callable file/shell tools (`bash`, `read_file`, `write_file`, `edit_file`, `list_files`, `grep`) in ~5 ms per command with zero background daemon.
   - Mounts/allows **read-write ONLY** inside the active workspace directory (+ subfolders) and a private per-session temp directory (wiped cleanly on exit).
   - Mounts/allows OS binaries and host developer toolchains (`go`, `gcc`, `python3`/`uv`, `node`, `rust`, `godot`, `rg`, plus global `sandbox.ro_paths`) **read-only**.
   - Completely hides `~/.oval`, `~/.ssh`, `~/.aws`, `~/.gnupg`, `/mnt/c` (WSL2), and sibling repositories; strips all host secrets from environment variables (`--clearenv`); and blocks outbound/LAN network (`deny_all`) by default.
   - Explicit opt-out via `--no-sandbox` or trusted global `sandbox.backend: "none"` (clearly flagged `⚠ UNSANDBOXED` in the UI).

```text
┌──────────────────────────────────────── HOST MACHINE ────────────────────────────────────────┐
│  ~/.oval/SYSTEM_PROMPT.md, settings.json (0600), agents.json, sessions/<ws>/<id>.jsonl       │
│  <repo>/AGENTS.md (auto-detected), <repo>/.oval/SYSTEM_PROMPT.md, settings.json, agents.json │
│                                                                                              │
│  ┌──────────────────────────────────── oval binary ───────────────────────────────────────┐  │
│  │                                                                                        │  │
│  │   Frontends                     Core Runtime (UI-agnostic)         Host Integrations   │  │
│  │  ┌────────────────┐   Cmds    ┌───────────────────────────┐       ┌─────────────────┐  │  │
│  │  │ internal/tui   │ ────────► │      internal/core        │ ────► │ internal/llm    │  │  │
│  │  │ (Bubble Tea v2)│ ◄──────── │ • Agent loop & tool exec  │       │ • OpenAI-compat │  │  │
│  │  │                │  Events   │ • Session replay & stats  │       │ • Anthropic     │  │  │
│  │  │ Future:        │           │ • Model catalog discovery │       │ • Ollama native │  │  │
│  │  │ • CLI headless │           │ • Compaction & approvals  │       └────────┬────────┘  │  │
│  │  │ • Web / WS API │           └─────┬───────────────┬─────┘                │ HTTPS/HTTP│  │
│  │  └────────────────┘                 │               │                      ▼           │  │
│  │                                     ▼               ▼             [Cloud / Local LLMs] │  │
│  │                            ┌─────────────────┐ ┌───────────┐                           │  │
│  │                            │ internal/tools  │ │internal/  │                           │  │
│  │                            │ • Sandbox-first │ │ session   │                           │  │
│  │                            │ • Host allowlist│ │ (JSONL)   │                           │  │
│  │                            └────────┬────────┘ └───────────┘                           │  │
│  │                                     ▼                                                  │  │
│  │                            ┌─────────────────┐                                         │  │
│  │                            │internal/sandbox │                                         │  │
│  │                            │ • bwrap (Linux) │                                         │  │
│  │                            │ • Seatbelt (Mac)│                                         │  │
│  │                            │ • Host (opt-in) │                                         │  │
│  │                            └────────┬────────┘                                         │  │
│  └─────────────────────────────────────┼──────────────────────────────────────────────────┘  │
│                                        │ ~5ms per-command OS isolation                       │
│                                        ▼                                                     │
│  ┌───────────────────────────── OS-NATIVE SANDBOX ────────────────────────────────────────┐  │
│  │  • RW: active workspace (or ~/.oval/worktrees/<repo>/<branch>) + private /tmp          │  │
│  │  • RO: OS libs/binaries + allowlisted host toolchains/caches + global sandbox.ro_paths │  │
│  │  ⛔ No host API keys (--clearenv)   ⛔ Hidden ~/.oval, ~/.ssh, /mnt/c   ⛔ deny_all    │  │
│  └────────────────────────────────────────────────────────────────────────────────────────┘  │
└──────────────────────────────────────────────────────────────────────────────────────────────┘
```

---

## 2. Lifecycle & Runtime Data Flows

### 2.1 Startup Sequence (`cmd/oval/main.go` → `core.Engine.Start`)
1. **CLI Routing**: Subcommands (`setup`, `doctor`/`check`, `version`, `init`, `sessions`, `stats`) run directly; bare `oval [flags] [workspace]` launches the TUI.
2. **Zero-Friction Bootstrap**: `config.InitGlobal` ensures `~/.oval/settings.json` and `~/.oval/agents.json` exist on first run and `selfdocs.Sync` mirrors embedded docs into `~/.oval/documentation/`.
3. **Layered Config Load**: `config.Load(globalDir, workspace)` merges global `~/.oval/` with restricted `<repo>/.oval/`, returning warnings if the repo attempted to set privileged fields (`models`, `sandbox.backend`, `sandbox.ro_paths`, `sandbox.network`, `tools.host_allowlist`, `tools.host_make_workspaces`, etc.).
4. **Provider Selection**: Resolves `sandbox.backend` (`auto` → `bwrap` on Linux/WSL2, `seatbelt` on macOS; `--no-sandbox` forces `none`). If `bwrap` is missing or blocked on Linux, wraps the error in `UnavailableProvider` so `oval` opens cleanly in degraded chat-only mode.
5. **Engine Start**:
   - Inspects host Git repo (`git.Inspect`) for branch & dirty-tree telemetry.
   - Runs `sandboxProv.Preflight(ctx)` and `sandboxProv.Ensure(ctx, spec)` (~5 ms) to prepare the sandbox configuration and private per-session temp directory.
   - Opens existing JSONL store (replaying messages from last `compaction` boundary + summing cumulative `ReplayTotals`) or creates a new `.jsonl` file with `session_meta`.
   - Emits `SessionReadyEvent` (plus `UsageUpdatedEvent` if resumed totals > 0, plus `WarningEvent` if unsandboxed or degraded chat-only).
   - If `contextLimit == 0` (provider-managed cloud model like OpenRouter), spawns a background goroutine `resolveActiveContextWindow` to fetch `/models` metadata and emit `ContextLimit` seamlessly.
6. **Frontend Run**: `tui.RunWithRestart(engine, ...)` supplies `engine.Events()` and `prog.Send` to the app. `App.Init` starts the lossless ingestion and background render workers. `/quit`, `/exit`, and double-`Ctrl+C` quit immediately via `tea.Quit`; deferred `engine.Shutdown` cancels active work, removes the private session temp directory (`inst.Stop`), closes the JSONL store, and drains/closes the event stream. `/refresh` (`/reload`) shuts the engine down once and hands off to `cmd/oval`'s `replaceProcess` (`syscall.Exec` on Unix preserving PID/TTY, `Start`/`Release` on non-Unix, stripping Linux `" (deleted)"` after atomic `make install`) with `--global-dir`, `--workspace`, `--resume-file`, `--model`, `--model-id`, `--agent`, `--thinking`, and sandbox/network flags.

### 2.2 Workspace Switch & Live Network Toggle
1. `core.Engine.SwitchWorkspace(ctx, targetDir)` loads the target workspace config, ensures a fresh lightweight sandbox instance for `targetDir` (~1 ms), opens/creates the target JSONL session, cleans up the old instance's temp directory, and emits `WorkspaceSwitchedEvent`.
2. `core.Engine.SetSandboxNetwork(policy)` validates and persists `deny_all`/`allow_all` to global `~/.oval/settings.json` and immediately swaps in a refreshed sandbox instance (~1 ms) without interrupting the session.

### 2.3 Agent Turn Loop (`core.Engine.runTurn`)
1. Appends user message to in-memory `messages` and flushes a `message` line to JSONL.
2. Loops until the model finishes, cancellation, or the optional global `tools.max_steps_per_turn` cap (default `0` = unlimited):
   - Builds effective system prompt: base prompt (`<repo>/.oval/SYSTEM_PROMPT.md` override > `~/.oval/SYSTEM_PROMPT.md` global > active agent `SystemPrompt` > built-in; named custom personas keep their `agents.json` prompt) + auto-detected `<repo>/AGENTS.md` + optional legacy `<repo>/.oval/INSTRUCTIONS.md` + runtime environment block (workspace path, mode, sandbox boundary).
   - Calls `provider.Stream(ctx, ChatRequest{Model, SystemPrompt, Messages, Tools, MaxTokens, Thinking})`.
   - Streams `ThinkingDeltaEvent` and `TextDeltaEvent` immediately to the frontend while accumulating `ToolCall`s and `Usage`.
   - Updates cumulative session totals (`totalInput`, `totalOutput`, `totalCacheRead`, `totalCacheWr`, `totalCostUSD`), writes assistant `message` + `usage` + `model` to JSONL, emits `UsageUpdatedEvent` (and warns at ≥85% context usage if `contextLimit > 0`).
   - If `len(toolCalls) == 0`, emits `TurnFinishedEvent` and ends turn.
   - Otherwise executes each `ToolCall` sequentially through `tools.Registry.Execute`:
     - Evaluates `ApprovalPolicy` hook (`auto` in MVP; `tiered`/`strict` ready via `ApprovalRequestedEvent` + `RespondApproval`).
     - Streams `ToolOutputChunkEvent` live from `sandbox.Cmd` stdout/stderr callbacks.
     - Appends `RoleTool` message to in-memory history and `tool_result` record to JSONL, including its estimated tokens in current context usage.
     - After the complete tool batch, checks `sessions.auto_compact_percent` before the next LLM request. Compaction summarizes complete message groups so no orphaned tool result remains.
     - Repeats the LLM step so the model inspects tool outputs and continues.

---

## 3. Architectural Decision Records (ADRs)

### ADR-01: Go Single Binary + Bubble Tea v2 + Decoupled Core Engine
- **Decision**: Implement as a single Go binary with Bubble Tea v2 (`charm.land/bubbletea/v2`, `bubbles/v2`, `lipgloss/v2`), keeping `internal/core` strictly free of UI imports.
- **Reasoning**: Single-binary cross-platform distribution with zero runtime interpreters (no Node/Python on host). Using Charm v2 avoids deprecated `github.com/charmbracelet/*` v1 modules and gives native `tea.View`, `tea.KeyPressMsg`, `tea.MouseWheelMsg`/`MouseClickMsg`, and `tea.ExecProcess` for interactive package install / `$EDITOR` workflows. Strict `core.Engine` isolation lets Phase 3 headless CLI and HTTP/WebSocket frontends plug directly into the exact same orchestration engine.

### ADR-02: OS-Native Sandboxing (`bwrap` + macOS Seatbelt + Opt-In `--no-sandbox`)
- **Decision**: Use lightweight, zero-daemon OS-native sandboxes behind `sandbox.Provider` and `sandbox.Instance`:
  - **Linux / WSL2**: `bwrap` (Bubblewrap) allowlist mount/PID/IPC/UTS/network namespaces (`--clearenv`, `--die-with-parent`, `--new-session`).
  - **macOS**: `/usr/bin/sandbox-exec` (Seatbelt) generated deny-by-default SBPL profiles.
  - **Opt-in bypass**: `--no-sandbox` / `sandbox.backend: "none"` for direct host execution when explicitly requested.
- **Reasoning**: Delivers ~5 ms per-command isolation with zero background daemons, strict workspace-only RW access, complete hiding of `~/.oval`/`~/.ssh`/`/mnt/c`, default-off networking, instant read-only access to host-installed toolchains, and zero third-party sandbox SDK dependencies.

### ADR-03: Workspace Isolation + Managed Git Worktrees
- **Decision**: Isolate the active workspace directory inside the OS-native sandbox and pair it with host-managed Git worktrees (`~/.oval/worktrees/<repo>/<branch>`) via `/git` Worktrees for parallel branch isolation.
- **Reasoning**: Each worktree gets its own directory mounted RW inside the OS-native sandbox (while `~/.oval/settings.json` stays invisible/denied), giving instant zero-copy branch isolation with host-mediated Git operations (`git_*` tools and `/git` drawer).

### ADR-04: Sandbox-by-Default Tooling & Host Allowlist
- **Decision**: Every tool defaults to `TargetSandbox`; registering a `TargetHost` tool fails with `ErrHostToolNotAllowed` unless explicitly listed in global `tools.host_allowlist` (empty by default). Built-in audited host tools (`git_*`, `oval_docs`, and allowlist-gated `host_make`) register via an internal package-private path with strict path/flag validation. `host_make` is only registered and permitted when the workspace exactly matches a canonical entry in global `tools.host_make_workspaces` (empty by default), enforces `PerCallApprovalTool` with an explicit `UNSANDBOXED` host warning, validates target names with `^[A-Za-z0-9][A-Za-z0-9_.-]*$`, strips known and configured API-key env vars, bounds buffered output, and kills its process group on timeout. File tools (`read_file`, `write_file`, `edit_file`, `list_files`, `grep`) and `bash` execute via `sandbox.Instance.Exec` using argv-safe POSIX commands and binary-safe stdin/stdout streaming, with `edit_file`'s exact unique matching computed in Go on the host.
- **Reasoning**: Allowlisting host tools (rather than blacklisting sandbox tools) fails closed so newly added tools cannot accidentally execute on the host, while avoiding any cross-compiled helper binary pipeline.

### ADR-05: Layered `.oval/` Directory, Trust Boundary, & Unified `api_key`
- **Decision**: Store global user config in `~/.oval/` (`settings.json` mode `0600`, `agents.json`, `sessions/`) and optional repo overrides in `<repo>/.oval/` (`settings.json`, `agents.json`, `INSTRUCTIONS.md`). Use a single `"api_key"` field on `ModelProfile` accepting either an environment variable name (matching `^[A-Z][A-Z0-9_]*$`, e.g. `"OPENROUTER_API_KEY"`) or a literal pasted key (e.g. `"sk-or-v1-..."`), while keeping legacy `"api_key_env"` readable.
- **Reasoning**: One config directory convention (`.oval/`) is memorable and clean. Strict separation prevents malicious cloned repos from redirecting API keys to attacker `base_url`s, opening sandbox network egress, or enabling host tools. Unified `"api_key"` matches user mental models: `oval setup` checks if `OPENROUTER_API_KEY` already exists in the host environment and visibly flags it; users who want to override paste a key directly into `settings.json` (`0600`) without juggling an extra `auth.json` file.

### ADR-06: Append-Only JSONL Transcripts as Single Source of Truth
- **Decision**: Store every session as append-only `.jsonl` under `~/.oval/sessions/<workspace-slug>-<sha256>/<timestamp>-<hex>.jsonl`, storing per-turn `model` and enriched `usage` (`prompt_tokens`, `completion_tokens`, `cache_read_tokens`, `cache_write_tokens`, `cost_usd`, `ttft_ms`, `gen_tps`, `prompt_tps`). Derive `/sessions` full-text search and `/stats` / `oval stats` project/sandbox/model rollups directly from these files.
- **Reasoning**: Human-readable, inspectable with `tail`/`jq`, crash-safe (a truncated trailing line on SIGKILL is ignored gracefully on `Open`), and eliminates database synchronization bugs between a separate SQLite stats DB and session files.

### ADR-07: Local-LLM-First Streaming & Effort Normalization
- **Decision**: Implement 3 first-class dialects (`openai_compat`, `anthropic`, `ollama`) over custom streaming HTTP clients with short `DialContext` timeout (10s), long `ResponseHeaderTimeout` (180s for slow local prefill), no total `http.Client.Timeout`, and a per-line stream idle watchdog (`scanLinesWithIdleTimeout`, default 60s). Normalize thinking/effort (`auto`, `off`, `low`, `medium`, `high`, `max`) across all 3 dialects, auto-retrying HTTP 400 errors on local servers that reject `stream_options` or `reasoning_effort`. Treat unset `context_window` as provider-managed (`0`) and lazily discover `context_length` from `/models` on cloud gateways like OpenRouter.
- **Compaction timeouts**: Manual `/compact` uses a cancellable context with no total deadline. Local prompt prefill is bounded by the provider's dial and first-token timeouts, then by the stream-idle watchdog; `Ctrl+C` cancels the request explicitly.
- **Reasoning**: Standard HTTP timeouts and rigid OpenAI-only request fields routinely break `llama-server`, `oMLX`, `vLLM`, and `Ollama`. Ollama also silently truncates context to 2K–4K unless `options.num_ctx` is explicitly sent.

### ADR-08: Tiled TUI UX, Anti-Flicker Design, & Flat `/settings`
- **Decision**:
  - Dock auxiliary workflows (`/help`, `/model`, `/sessions`, `/settings`, `/stats`, Thinking tile, Tools tile) into a right-side rail (`44%` width, up to 72 cols) rather than polluting chat history.
  - Consolidate toggles and persisted preferences (`sessions.auto_resume`, `sessions.auto_compact_percent`, `ui.show_thinking`, `ui.show_tools`, default effort, `sandbox.network`, default model, agent, theme) into one flat, zero-nesting `/settings` panel while keeping a tight primary slash command list with live `/` predictive autocomplete.
  - Prevent viewport flickering/jumping by: (1) keeping compact tools & thinking at a constant 1-line height while running and after finishing (no auto-expand-then-collapse bounce), (2) animating the spinner exclusively in the 1-line footer instead of rebuilding `viewport.SetContent` on every 100ms tick, (3) locking header & footer to `MaxHeight(1)`, (4) word-wrapping prose via Lip Gloss `.Width(innerW)` instead of `viewport.SoftWrap` mid-word breaks, and (5) clearing `bubbles/v2/textarea`'s black `CursorLine` background so `ultraviolet` does not emit `ECH` strips across the composer.
  - Route `Ctrl+O` to toggle compact vs. expanded output *inside* the Tools side tile when open (keeping `#ms` durations everywhere and keeping the main chat free of tool clutter).
  - Decouple high-rate streaming from Bubble Tea with three stages in `internal/tui/renderer.go`:
    1. **Lossless ingestion goroutine** drains `Engine.Events()` continuously, appends deltas to mutex-protected `strings.Builder` entries, tracks per-pane dirty bits, and forwards only lifecycle/control events. Token deltas never wake `Update()` individually.
    2. **Single-flight render goroutine** snapshots immutable entry strings and configuration, renders only dirty panes, and paces active streams at roughly 45–60 fps. Finalized entries use a revision-keyed cache; width/theme changes invalidate affected panes and `resetGen` clears all blocks after `/new` or session/workspace switches.
    3. **Thin Bubble Tea `Update()`** accepts only frames matching the current reset generation, version, theme, and pane width. It performs no Markdown parsing during streaming. `/copy` reads immutable raw-entry snapshots, not rendered text.
  - Keep `SoftWrap = false` on streaming viewports and enforce a final per-line width guard. This preserves the one-screen-row-per-document-line invariant required by mouse highlight-to-copy. During a drag, only the selected pane's repaint is deferred; other panes continue rendering and release triggers a fresh lossless frame.
  - `internal/core.Engine.emit` uses a lossless FIFO backlog when the 256-slot public channel fills. Adjacent text/thinking/tool chunks coalesce without changing their byte order; control events remain ordered. A single lifetime-owned pump prevents reordering and owns channel closure during shutdown.
