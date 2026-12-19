# Engineering Roadmap & Future Phase Blueprints (`ovalcode`)

This guide gives future developers and AI agents concrete, file-level implementation plans for upcoming phases while preserving every security and architectural invariant in [`AGENTS.md`](../AGENTS.md).

---

## Phase 2: Git Integration, Bundle-Synced Clone Mode & Worktrees

> **Full Design Specification**: See [`docs/GIT_DESIGN.md`](GIT_DESIGN.md) for the complete architecture, host SSH agent model, `~/.oval/worktrees/<repo>/<branch>` layout, `git bundle` microVM sync protocol, and `approved_tools` trust-boundary rules.

### Phase 2A — Host Git Service, `approved_tools`, & `/git` TUI Drawer (Works in Direct Mode Today)
**Files**: `internal/git/` (`status.go`, `ops.go`, `worktree.go`, `merge.go`), `internal/config/config.go`, `internal/tools/git_tools.go`, `internal/core/engine.go`, `internal/tui/git_panel.go`, `internal/tui/approval.go`

1. **Expand `internal/git`** (strictly host-side; inherits host `$SSH_AUTH_SOCK` & credential helpers with `GIT_TERMINAL_PROMPT=0` / `BatchMode=yes` to prevent silent hangs):
   - `Status(ctx, dir)` — branch, upstream, ahead/behind counts, staged/unstaged/untracked/deleted file list, worktree flag.
   - `Diff(ctx, dir, opts)` — unified diff for unstaged, staged, file-scoped, or ref-range inspection.
   - Local writes: `Stage`, `Unstage`, `Discard`, `Remove`, `Commit`.
   - Remote sync: `Fetch(ctx, dir, remote)` (`--prune`), `PullFF(ctx, dir)` (`--ff-only`), `Push(ctx, dir, remote, branch)` (refuses `--force` and arbitrary URLs).
   - Worktrees (`~/.oval/worktrees/<repo-slug>-<hash>/<branch>`): `WorktreeList`, `WorktreeAdd`, `WorktreeRemove`.
   - Merge helpers: `FetchBundle`, `CheckMerge` (`git merge-tree --write-tree`), `MergeRef`, `CheckoutBranch`, `DeleteRef`.
2. **Per-Agent `approved_tools` + Approval Modal**:
   - Add `ApprovedTools []string` (`json:"approved_tools,omitempty"`) to `config.AgentConfig`.
   - **Trust Boundary**: Enforce in `internal/config.mergeAgents` / `Load` that repo-local `<workspace>/.oval/agents.json` CANNOT set `approved_tools` (strip + emit security warning). Only global `~/.oval/agents.json` is trusted.
   - Wire `ApprovalRequestedEvent` + interactive TUI approval modal (`[y] Allow once • [a] Allow for session • [n] Deny`) in `internal/tui` and `ApprovalAllowSession` in `internal/core`.
   - Register constrained host-mediated Git tools (`git_status`, `git_diff`, `git_stage`, `git_commit`, `git_fetch`, `git_pull`, `git_push`) gated by `approved_tools` / user approval.
3. **Header Telemetry & `/git` Drawer**:
   - Upgrade header badge to show `↑ahead ↓behind` and active worktree indicator, refreshed after turns and Git actions.
   - Ship right-side tabbed `/git` drawer: **`Changes`** (stage/unstage/diff/discard/commit + AI commit message generator; or `[i] git init` in a non-Git folder), **`Sync`** (`fetch`/`pull --ff-only`/`push` with confirm + recent log), **`Worktrees`** (list/create/merge/remove under `~/.oval/worktrees/<repo>/<branch>`).

### Phase 2B — Bundle-Synced Clone Mode & `Review` Tab
**Files**: `internal/sandbox/clone.go` (new), `internal/sandbox/sandbox.go`, `internal/core/engine.go`, `internal/tui/git_panel.go`

1. **Implement `CloneStrategy` in `internal/sandbox/clone.go`** (avoids broken worktree `.git` pointers, prevents host `.git/hooks` RCE, and prevents leaking untracked `.env` files into the microVM):
   - Solo Clone Mode stays in the main repo without creating an extra worktree (only creates an empty scratch dir `~/.oval/scratch/<sandbox-name>` as `StorageRoleWorkspace`).
   - In `CloneStrategy.Prepare`: host runs `git bundle create - HEAD` (with optional shallow depth for huge repos) streamed over `Cmd.Stdin` into the microVM → `git clone /tmp/seed.bundle . && git checkout -b oval/task-<id> && rm /tmp/seed.bundle`, plus sandbox-local `user.name`/`user.email`.
   - Add `ExportBundle(ctx, baseSHA)` helper: inside VM runs `git bundle create - <baseSHA>..HEAD` piping ONLY new commits via `Cmd.Stdout` to a temp host `.bundle` file.
   - Clean up `~/.oval/scratch/<sandbox-name>` on `Reset` / `Delete`.
2. **Wire Clone Review Lifecycle**:
   - Add `ReviewChanges(ctx)` on `core.Engine`: exports bundle → `git.FetchBundle` → `git.CheckMerge` (`git merge-tree`) → emits `ApprovalRequestedEvent{Kind: "clone_merge", Summary, Diff}` → applies `[m] Merge`, `[b] Save as branch`, `[r] Revise`, or `[x] Reject`.
   - Add **`Review`** tab in `/git` drawer, per-repo **Sandbox mode (`direct` / `clone`)** toggle in `/settings`, and global default toggle in `oval setup` Step 3.

### Phase 2C — One-TUI Multi-Lane Worktree Orchestration
- Add `LaneManager` in `internal/tui` (orchestrating multiple independent `*core.Engine` instances inside one TUI launched from the main repo, zero changes to `core.Engine` decoupling):
  - Header lane pills (`[1: main] [2: enemy-ai ⋯] [3: ui-shaders ✓]`) with `Alt+1`..`Alt+9` instant switching and live running (`⋯`), done (`✓`), and needs-approval (`!`) indicators.
  - Supports creating worktree lanes under `~/.oval/worktrees/<repo>/<branch>` in either **Direct Worktree Mount** mode (zero-copy for game dev / live Godot preview) or **Bundle-Synced Clone** mode (full in-VM `git` isolation).
  - Enforces configurable `sandbox.max_concurrent` (default `3`) and stops/deletes completed task VMs promptly while keeping `~/.oval/worktrees/<repo>/<branch>` on disk until merged/removed.
  - Also supports `ov --worktree <branch>` for users who want a standalone terminal window attached to a worktree.

---

## Phase 3: Multi-Frontend Expansion & Power Features

Because `internal/core.Engine` has zero UI dependencies, all Phase 3 frontends attach directly to `Engine` without changing agent orchestration.

### Phase 3A — Headless / Non-Interactive CLI (`oval run "..."`)
**Files**: `cmd/oval/run.go` (new), `cmd/oval/main.go`
- Add `oval run [flags] "<prompt>"` subcommand (also supports piping prompt from stdin when `-` or piped).
- Flags: `--json` (stream raw NDJSON `core.Event` lines to stdout for CI/scripting), `--ephemeral`, `--mode direct|clone`, `--model`, `--effort`, `--max-steps`.
- Consumes `engine.Events()` in a simple loop: prints `TextDeltaEvent` to stdout, optional tool summaries to stderr, exits `0` on `TurnFinishedEvent{StopReason: "stop"}` or non-zero on error/max_steps/cancel.

### Phase 3B — HTTP / WebSocket Daemon & Web UI
**Files**: `internal/server/` (new: `server.go`, `ws.go`, `auth.go`), `cmd/oval/serve.go`
- Bind strictly to `127.0.0.1:<port>` by default with a random per-launch bearer token (never bind `0.0.0.0` without explicit opt-in & TLS/auth!).
- REST endpoints: `GET /api/status`, `POST /api/sessions`, `GET /api/sessions`, `POST /api/sessions/:id/message`, `POST /api/sessions/:id/cancel`, `GET /api/models`, `GET /api/stats`.
- WebSocket `/api/events`: serializes `core.Event` stream as typed JSON frames and accepts inbound commands (`send_message`, `cancel`, `respond_approval`).
- Web frontend (or mobile/desktop client) becomes a thin client over this exact protocol.

### Phase 3C — Tiered & Strict Tool Approval UX
**Files**: `internal/tui/approval.go` (new), `internal/tui/model.go`, `internal/core/engine.go`
- `core.Engine.checkApproval` ALREADY supports `approval_policy: "tiered"` (auto-approves `tool.ReadOnly() == true`, prompts for writes/edits/bash) and `"strict"` (prompts for every tool) via `ApprovalRequestedEvent{Kind: "tool_call"}` + `RespondApproval`.
- Add a session-scoped "allow tool for session" decision (`ApprovalAllowSession`) in `core.Engine`.
- Render a compact modal/banner in `internal/tui` when `ApprovalRequestedEvent{Kind: "tool_call"}` arrives (`[y] Allow once  •  [a] Allow for session  •  [n] Deny`) and add `approval_policy` as a row inside `/settings`.

### Phase 3D — Optional Persistent In-VM Tool Worker (`ToolRunner`)
**Files**: `internal/tools/runner.go` (new), `cmd/oval-worker/` (optional)
- Right now each structured file tool (`read_file`, `write_file`, `edit_file`, `list_files`, `grep`) spawns one `box.Command(...)` call (~15–40ms overhead per call).
- Introduce a `ToolRunner` interface in `internal/tools` keeping current `ExecToolRunner` as the zero-setup cross-platform default, with an optional persistent JSON-RPC worker running over a single `box.Command` stdin/stdout pipe inside the VM for sub-millisecond batched file operations and rich AST/ripgrep search.

### Phase 3E — MCP Tools, Custom Kits, & Sub-Agent Delegation
- **Custom Sandbox Kits / Images**: Already configurable via `sandbox.kit` in `~/.oval/settings.json` or `<repo>/.oval/settings.json`. Next step: add `/sandbox kit <ref>` and `oval kit` helpers for authoring project-specific dev/gamedev kits (Godot headless, Rust/Bevy, Python/uv).
- **MCP Integration**: Carefully evaluate trust boundaries before wiring MCP servers — host-side stdio MCP servers run *outside* the microVM (see Docker Sandboxes isolation docs), so any host-side MCP tool MUST be gated by the explicit global `tools.host_allowlist` invariant!
- **Per-Provider Pricing Fallback Table**: Currently OpenRouter reports exact `usage.cost` live. For direct Anthropic and OpenAI APIs (which return token counts without `cost`), optionally add an overridable pricing map in `~/.oval/settings.json` (or `internal/llm/pricing.go`) to compute estimated USD cost for direct API keys as well.
