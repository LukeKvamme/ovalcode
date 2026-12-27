# Architectural Overview & Design Rationale (`ovalcode`)

This document explains how `ovalcode` is structured, how data and control flow through the system, **why** specific architectural and UX decisions were made, and real-world operational quirks discovered when integrating with Docker Sandboxes (`sbx`).

---

## 1. System Topology & Trust Boundaries

`ovalcode` splits execution cleanly across two hard trust boundaries:

1. **Trusted Host Process (`oval` single Go binary)**:
   - Owns all user configuration (`~/.oval/`), API credentials, LLM HTTP clients (cloud APIs & local/LAN inference engines), append-only JSONL session transcripts, host Git metadata, and the UI frontend.
   - Orchestrates the multi-step LLM ↔ tool loop inside `internal/core.Engine`.
2. **Untrusted MicroVM Sandbox (Docker Sandboxes `sandboxd`)**:
   - Hardware-virtualized Linux microVM (KVM on Linux/WSL2, Apple Virtualization on macOS, WHP on Windows) with its own Linux kernel and isolated Docker daemon.
   - Runs **all** agent-callable tools (`bash`, `read_file`, `write_file`, `edit_file`, `list_files`, `grep`) via `github.com/docker/sandbox-sdk/go` over the user-restricted local daemon Unix socket (`~/.local/state/sandboxes/sandboxes/sandboxd/sandboxd.sock`) or Windows named pipe (`\\.\pipe\docker_kaname_sandboxd`).
   - Receives **no** host API keys (`WithoutSpecAutomaticBinding()`), **no** access to `~/.oval/`, and defaults to **`deny-all` outbound network egress** via local `sbx` policy.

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
│  │                            │ • Go SDK client │                                         │  │
│  │                            │ • Direct / Clone│                                         │  │
│  │                            └────────┬────────┘                                         │  │
│  └─────────────────────────────────────┼──────────────────────────────────────────────────┘  │
│                                        │ Unix Socket / Named Pipe (sandboxd)                 │
│                                        ▼                                                     │
│  ┌───────────────────────────── DOCKER SBX MICROVM ───────────────────────────────────────┐  │
│  │  Persistent per-workspace VM (`ovalcode-<slug>-<mode>-<hash>`)                         │  │
│  │  • Phase 1 Direct Mode: Host repo mounted RW as Workspace                              │  │
│  │  • Phase 2 Clone Mode:  Host repo mounted RO Attachment -> private RW in-VM Git clone  │  │
│  │  • Tools executed here via sandbox.Cmd (binary-safe stdin/stdout streaming)            │  │
│  │  ⛔ No host API keys   ⛔ Default egress deny-all   ⛔ Separate Linux kernel          │  │
│  └────────────────────────────────────────────────────────────────────────────────────────┘  │
└──────────────────────────────────────────────────────────────────────────────────────────────┘
```

---

## 2. Lifecycle & Runtime Data Flows

### 2.1 Startup Sequence (`cmd/oval/main.go` → `core.Engine.Start`)
1. **CLI Routing**: Subcommands (`setup`, `doctor`/`check`, `init`, `sessions`, `stats`) run directly; bare `oval [flags] [workspace]` launches the TUI.
2. **Zero-Friction Bootstrap**: `config.InitGlobal` ensures `~/.oval/settings.json` and `~/.oval/agents.json` exist on first run (auto-selecting a cloud profile if `ANTHROPIC_API_KEY`, `OPENROUTER_API_KEY`, or `OPENAI_API_KEY` is exported, else `local-ollama`).
3. **Layered Config Load**: `config.Load(globalDir, workspace)` merges global `~/.oval/` with restricted `<repo>/.oval/`, returning warnings if the repo attempted to set privileged fields.
4. **Session Selection**: Resolves `-r <id>` → `FindByID`, or if `!-n && (-c || cfg.Settings.Sessions.AutoResume)` → `FindLatest`.
5. **Engine Start**:
   - Inspects host Git repo (`git.Inspect`) for branch & dirty-tree telemetry.
   - Runs `sbxProv.Preflight(ctx)` (auto-starting `sbx daemon start` if `sbx` is on `PATH` and stopped; verifying KVM group on live `sandboxd`, `sbx policy ls`, and `/v0/features`).
   - Calls `sbxProv.Ensure` (or `Reset` if `--reset-sandbox`) to attach/start or create the deterministic workspace microVM, then detects the exact in-VM mount path via `detectWorkspaceDir`. HTTP 504, HTTP 500 internal, and deadline starts become typed `StartTimeoutError`s; the CLI prints retry, daemon-restart, and target-reset guidance.
   - Opens existing JSONL store (replaying messages from last `compaction` boundary + summing cumulative `ReplayTotals`) or creates a new `.jsonl` file with `session_meta`.
   - Emits `SessionReadyEvent` (plus `UsageUpdatedEvent` if resumed totals > 0, plus `WarningEvent` if Direct Mode opens a dirty Git repo).
   - If `contextLimit == 0` (provider-managed cloud model like OpenRouter), spawns a background goroutine `resolveActiveContextWindow` to fetch `/models` metadata and emit `ContextLimit` seamlessly.
6. **Frontend Run**: `tui.Run(engine)` supplies `engine.Events()` and `prog.Send` to the app. `App.Init` starts the lossless ingestion and background render workers after Bubble Tea initializes its event loop. `/quit`, `/exit`, and confirmed double-`Ctrl+C` request a read-only repo `ExitPlan` before quitting; deferred `engine.Shutdown` cancels active work, performs approved repo cleanup, closes the JSONL store, and closes the event stream after the event pump exits. Signals without an approved plan use the conservative current-only fallback when sharing is possible.

### 2.2 Workspace Switch & SBX Start Recovery
1. `core.Engine.SwitchWorkspace` ensures the target microVM before tearing down the current workspace, so an ordinary failure leaves the current session intact.
2. A 504 means the start outcome is unknown: `sandboxd` may still finish in the background. `StartTimeoutError` preserves that context and a bounded, known-marker hint from `daemon.log` for the frontend.
3. The TUI recovery popup delegates an explicit `SandboxRecoveryAction` to `SwitchWorkspaceRecover`:
   - **Poll/retry** calls `EnsureWithRetry`, which observes live status first and never implicitly deletes a failed persistent VM.
   - **Restart daemon** calls the human-only host `RestartDaemon` primitive, retries the target, and attempts to restore the previous workspace after any target switch or session-creation failure.
   - **Reset target** calls `Reset` only for the target spec. Direct Mode host files remain on the host; only in-VM state is recreated.
4. `/sbx restart-daemon` (alias `/sandbox`) exposes the same host restart behind confirmation. These lifecycle methods stay on `core.Engine` / `sandbox.Provider` and are never registered as agent-callable tools.
5. Ordinary `Ensure` also leaves failed persistent workloads untouched. After an explicit reset failure, the engine revalidates inventory and clears the active handle if the old VM is gone, preventing cached running status and stale-ID stop/warm errors.

### 2.3 Repo-Wide Exit Cleanup
1. `Engine.PlanExit` reads `sbx --no-input ls --format json` through `sandbox.Provider.List`; it does not parse the human table or mutate workloads.
2. Canonical path matching covers the main checkout, linked worktrees, and ovalcode's managed worktree root. Only active `ovalcode-` descriptors are eligible; unrelated SBXs and nested independent Git repos are excluded.
3. With no other ovalcode process detected, the frontend approves the plan and exits immediately. A possible shared process (including an unverifiable process check) opens a target prompt; inventory failure requires explicit current-only approval. Exit request sequence numbers prevent stale plans from quitting after cancellation.
4. `Engine.Shutdown` revalidates the inventory against approved IDs/names, skips newly discovered unapproved targets, stops additional targets by ID, applies the current workspace's persist/ephemeral lifecycle, aggregates errors, and closes session/event resources. Discovered additional targets are stopped rather than deleted because inventory lacks their lifecycle metadata.
5. Custom socket paths refuse CLI inventory rather than risking a different daemon; cleanup then falls back to the known active instance with a warning.

### 2.4 Agent Turn Loop (`core.Engine.runTurn`)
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
- **Reasoning**: Single-binary cross-platform distribution with zero runtime interpreters (no Node/Python on host). Using Charm v2 avoids deprecated `github.com/charmbracelet/*` v1 modules and gives native `tea.View`, `tea.KeyPressMsg`, `tea.MouseWheelMsg`/`MouseClickMsg`, and `tea.ExecProcess` for interactive `sudo`/`sbx login` provisioning. Strict `core.Engine` isolation lets Phase 3 headless CLI and HTTP/WebSocket frontends plug directly into the exact same orchestration engine.

### ADR-02: Official Docker Sandboxes Go SDK Behind `sandbox.Provider`
- **Decision**: Build `internal/sandbox/sdk.go` directly against `github.com/docker/sandbox-sdk/go` (requiring Go `1.27.0`), wrapped behind `sandbox.Provider` and `sandbox.Instance` interfaces with an in-process `sandbox.MockProvider` for tests.
- **Reasoning**: Gives typed Unix-socket / Windows named-pipe communication, native `os/exec`-like `sandbox.Cmd` with bidirectional streaming `Stdin`/`Stdout`/`Stderr`, feature discovery via `GET /v0/features`, and a clean future path to Docker Cloud sandboxes. Wrapping behind interfaces keeps all 9 packages testable under `go test -race` without requiring KVM or a running daemon.

### ADR-03: Direct Mode First (MVP), `WorkspaceStrategy` Seam for Clone Mode
- **Decision**: Ship Direct Mode (`StorageRoleWorkspace` RW host mount) in Phase 1 while modeling workspace provisioning via `sandbox.WorkspaceStrategy` (`DirectStrategy` + `CloneStrategy` placeholder).
- **Reasoning**: Direct Mode eliminates Git remote/bundle/merge plumbing during MVP while still delivering full microVM isolation and host-side credential separation. Because `github.com/docker/sandbox-sdk/go` v0 does not yet expose `sbx`'s `--clone` / `sandbox-<name>` remote natively, `WorkspaceStrategy` provides a clean extension point for Phase 2 (either adopting native SDK clone if released, or mounting a scratch writable workspace + RO host `StorageRoleAttachment` + in-VM `git clone` + `git bundle` streaming over `Cmd.Stdout`).

### ADR-04: Sandbox-by-Default Tooling, Host Allowlist, & `box.Command` Transport
- **Decision**: Every tool defaults to `TargetSandbox`; registering a `TargetHost` tool fails with `ErrHostToolNotAllowed` unless explicitly listed in global `tools.host_allowlist` (empty in MVP). File tools (`read_file`, `write_file`, `edit_file`, `list_files`, `grep`) and `bash` execute via `sandbox.Instance.Exec` using argv-safe POSIX commands and binary-safe `Cmd.Stdin`/`Cmd.Stdout` streaming, with `edit_file`'s exact unique matching computed in Go on the host.
- **Reasoning**: Allowlisting host tools (rather than blacklisting sandbox tools) fails closed so newly added tools cannot accidentally execute on the host. Using `box.Command` stdin/stdout streaming avoids maintaining a cross-compiled Linux ELF helper binary pipeline (preserving pure `go build` on macOS/Windows/Linux) and eliminates shell-escaping bugs or Python/Node assumptions inside arbitrary sandbox images.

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
  - Consolidate toggles and persisted preferences (`sessions.auto_resume`, `ui.show_thinking`, `ui.show_tools`, default effort, `sandbox.lifecycle`, default model, agent) into one flat, zero-nesting `/settings` panel while keeping a tight primary slash command list with live `/` predictive autocomplete.
  - Prevent viewport flickering/jumping by: (1) keeping compact tools & thinking at a constant 1-line height while running and after finishing (no auto-expand-then-collapse bounce), (2) animating the spinner exclusively in the 1-line footer instead of rebuilding `viewport.SetContent` on every 100ms tick, (3) locking header & footer to `MaxHeight(1)`, (4) word-wrapping prose via Lip Gloss `.Width(innerW)` instead of `viewport.SoftWrap` mid-word breaks, and (5) clearing `bubbles/v2/textarea`'s black `CursorLine` background so `ultraviolet` does not emit `ECH` strips across the composer.
  - Route `Ctrl+O` to toggle compact vs. expanded output *inside* the Tools side tile when open (keeping `#ms` durations everywhere and keeping the main chat free of tool clutter).
  - Decouple high-rate streaming from Bubble Tea with three stages in `internal/tui/renderer.go`:
    1. **Lossless ingestion goroutine** drains `Engine.Events()` continuously, appends deltas to mutex-protected `strings.Builder` entries, tracks per-pane dirty bits, and forwards only lifecycle/control events. Token deltas never wake `Update()` individually.
    2. **Single-flight render goroutine** snapshots immutable entry strings and configuration, renders only dirty panes, and paces active streams at roughly 45–60 fps. Finalized entries use a revision-keyed cache; width/theme changes invalidate affected panes and `resetGen` clears all blocks after `/new` or session/workspace switches.
    3. **Thin Bubble Tea `Update()`** accepts only frames matching the current reset generation, version, theme, and pane width. It performs no Markdown parsing during streaming. `/copy` reads immutable raw-entry snapshots, not rendered text.
  - Keep `SoftWrap = false` on streaming viewports and enforce a final per-line width guard. This preserves the one-screen-row-per-document-line invariant required by mouse highlight-to-copy. During a drag, only the selected pane's repaint is deferred; other panes continue rendering and release triggers a fresh lossless frame.
  - `internal/core.Engine.emit` uses a lossless FIFO backlog when the 256-slot public channel fills. Adjacent text/thinking/tool chunks coalesce without changing their byte order; control events remain ordered. A single lifetime-owned pump prevents reordering and owns channel closure during shutdown.

### ADR-09: Live Docker Sandboxes (`sbx` v0.57.0) Quirks & Mitigations
During live testing on WSL2 Ubuntu with `sbx v0.57.0` + `feature.runtime-backend=true`, we discovered and built guards for four non-obvious daemon behaviors:
1. **`sbx policy init` required for host mounts**: Fresh `sbx` installs lack `local-policy` (`filesystem:read` / `filesystem:write` allow `**`), causing `POST /v0/sandboxes` with `storage.host_path` to fail with `403 permission_denied: A storage host path is not allowed by this host's mount policy`. Mitigation: `InspectHostEnv()` and `SDKProvider.Preflight()` check `sbx policy ls`, and `oval setup` automatically runs `sbx policy init <deny-all|allow-all>`.
2. **`/v0/policies` on local `sandboxd` is `authority: "delegated"`**: Local `GET /v0/features` reports `policy.*` with `"authority": "delegated"` (proxied to Docker Cloud governance) and omits `policy_ids` from local `sandbox.create.inputs`. Do not rely on `/v0/policies` to create local filesystem mount rules; local policies are managed via `sbx policy`. The tested daemon also reports `networkpolicy.get` unserved, so use sandbox-scoped `sbx policy allow/rm network` plus `sbx policy ls --json/--wide` for hybrid-policy management and inspection. `SDKInstance.NetworkPolicy` returns an unverified empty summary on this error and `sandbox.ResolveNetworkMode` displays `<configured> (configured; unverified)`.
3. **`WithSpecLabels` rejected with `HTTP 400 invalid_argument`**: Local `sandboxd` v0.57.0 refuses `labels` in `POST /v0/sandboxes`. Mitigation: do not send `WithSpecLabels` on local sandbox creation.
4. **Stale `sandboxd` missing `kvm` supplementary group (Linux/WSL2)**: Running `sudo usermod -aG kvm "$USER"` followed immediately by `sbx daemon restart` in the same shell starts `sandboxd` *without* the `kvm` GID, causing microVM shims (`docklet`) to crash-loop on `/dev/kvm` `EACCES` until create times out. Mitigation: `checkSandboxdKVMGroup()` inspects `/proc/<sandboxd.pid>/status` (`Groups:`) against `getent group kvm` during preflight/doctor, and `internal/setup/provision.go` restarts the daemon via `sudo -u "$USER" sbx daemon restart` (which reloads supplementary groups via `initgroups()`). Also note minimal Ubuntu WSL2 images may not ship `newgrp`.
