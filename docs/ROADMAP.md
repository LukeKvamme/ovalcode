# Engineering Roadmap & Future Phase Blueprints (`ovalcode`)

This guide gives future developers and AI agents concrete, file-level implementation plans for upcoming phases while preserving every security and architectural invariant in [`AGENTS.md`](../AGENTS.md).

---

## Phase 2: Git Integration, Bundle-Synced Clone Mode & Worktrees

> **Full Design Specification**: See [`docs/GIT_DESIGN.md`](GIT_DESIGN.md) for the complete architecture, host SSH agent model, `~/.oval/worktrees/<repo>/<branch>` layout, `git bundle` microVM sync protocol, and `approved_tools` trust-boundary rules.

### Phase 2A — Host Git Service, `approved_tools`, & `/git` TUI Drawer (**DONE**)
**Files**: `internal/git/` (`git.go`, `ops.go`, `branch.go`, `worktree.go`), `internal/config/config.go`, `internal/tools/git_tools.go`, `internal/core/git.go`, `internal/tui/git_panel.go`, `internal/tui/approval.go`
- Shipped: host `internal/git` service (`Status`, `Diff`, `Stage`/`Unstage`/`Discard`/`Remove`/`Commit`, `Fetch`/`PullFF`/`PushPreview`/`Push`, `BranchList`/`BranchCreate`/`BranchSwitch`/`BranchDelete`/`BranchDiff`/`BranchMergePreview`/`BranchMerge`, managed `~/.oval/worktrees/<repo>/<branch>`, `CheckMerge`, `MergeBranch`), global-only `approved_tools` trust boundary, **12** host-mediated `git_*` tools (7 repo tools + 5 workspace branch tools), strict per-call approvals for high-impact operations (`git_branch_merge` implements `PerCallApprovalTool`, so `[a]` Allow-for-session never applies), interactive approval banner (`[y]`/`[a]`/`[n]`), live header `↑↓`/`wt:` telemetry, tabbed `/git` drawer (with `Enter` live worktree switching + `Ctrl+G` AI commit drafting).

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

### Phase 2D — Trusted Opt-In Sandbox Kits & Toolchains
> **Full Specification**: See [`docs/SANDBOX_KITS.md`](SANDBOX_KITS.md).
- **Trust boundary (implemented and host-validated in the current working tree)**: ignore repo-local `sandbox.kit` with a `config_trust` warning; preserve trusted global selection; stop writing `kit` from `InitProject`. Focused config tests, `make vet`, and the full race-enabled `make test` passed on the host; regression coverage and embedded documentation are included.
- **Feasibility proven with disposable host probes**: CLI local-source build/create works, including two simultaneous mixins; direct SDK local-path and local-template kit creation fail; SDK attach/exec/sandbox-stop/start/delete works on CLI-created sandboxes with read-write workspaces. Scoped policy exact-ID persistence/revocation across SDK-driven sandbox stop/start also passed, with default deny preserved and disposable resources cleaned up. No `sandboxd`/service restart or outbound data-plane enforcement was tested. This is not yet production integration coverage.
- **Next**: define and test a narrow explicit host-side creation adapter (trusted global feature sources → user-initiated `sbx create` → SDK attach). Cover kit args only after obtaining a real schema, workspace identity, persistent reuse, reset/recreate, ephemeral cleanup, and failure paths. If daemon/service-restart persistence is required, design a separate maintenance-window probe that protects active workspaces. Never silently build repo-supplied sources or delete an existing sandbox after failure.
- **Then**: implement one pinned opt-in toolchain vertical slice with SHA256 verification, build-time smoke tests, and offline dependency tests. Add setup/`/settings` feature selection only after recreation semantics work; feature changes require explicit sandbox recreation.
- Keep runtime egress `deny-all` by default. Existing global-only `sandbox.network.allow_hosts` remains the scoped exception mechanism; any cache-warming flow needs separate explicit approval and revocation design.

### Phase 2E — Host-Mediated Web Search (LAN SearXNG + Tavily) & Web Fetch
> **Full Specification**: See [`docs/WEB_TOOLS.md`](WEB_TOOLS.md).
- Keep microVM egress strictly `deny-all` (zero LAN access, zero Tavily API keys in VM).
- Add global-only `web` config block in `~/.oval/settings.json` (`provider`, `searxng_url`, `tavily_api_key`, `allow_private_fetch: false`; strictly ignored in repo `.oval/settings.json`).
- Implement pure-Go `internal/web` (SearXNG JSON + Tavily Search API + SSRF-safe `web_fetch` blocking private/loopback/metadata IPs after DNS resolution and across redirects) and register `web_search` / `web_fetch` in `internal/tools/web_tools.go` gated by `ApprovalAwareTool` + global `approved_tools`.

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

### Phase 3C — Tiered & Strict Tool Approval Settings
**Files**: `internal/tui/model.go`, `internal/core/engine.go`
- Interactive approval banner (`[y]` Allow once • `[a]` Allow for session • `[n]` Deny), `ApprovalAllowSession`, and per-agent global `approved_tools` are already implemented (Phase 2A).
- Remaining polish: expose `approval_policy` (`auto` / `tiered` / `strict`) as a row inside `/settings` and allow toggling per-agent `approved_tools` directly from `/settings`.

### Phase 3D — Optional Persistent In-VM Tool Worker (`ToolRunner`)
**Files**: `internal/tools/runner.go` (new), `cmd/oval-worker/` (optional)
- Right now each structured file tool (`read_file`, `write_file`, `edit_file`, `list_files`, `grep`) spawns one `box.Command(...)` call (~15–40ms overhead per call).
- Introduce a `ToolRunner` interface in `internal/tools` keeping current `ExecToolRunner` as the zero-setup cross-platform default, with an optional persistent JSON-RPC worker running over a single `box.Command` stdin/stdout pipe inside the VM for sub-millisecond batched file operations and rich AST/ripgrep search.

### Phase 3E — MCP Tools & Direct-API Pricing Fallback
- **MCP Integration**: Carefully evaluate trust boundaries before wiring MCP servers — host-side stdio MCP servers run *outside* the microVM (see Docker Sandboxes isolation docs), so any host-side MCP tool MUST be gated by the explicit global `tools.host_allowlist` invariant!
- **Per-Provider Pricing Fallback Table**: Currently OpenRouter reports exact `usage.cost` live. For direct Anthropic and OpenAI APIs (which return token counts without `cost`), optionally add an overridable pricing map in `~/.oval/settings.json` (or `internal/llm/pricing.go`) to compute estimated USD cost for direct API keys as well.

---

## Deferred Reliability Follow-Ups

### Sandbox Startup Diagnostics & Recovery Guidance — **DEFERRED**
**Files**: `internal/sandbox/sdk.go`, `internal/core/engine.go`, `cmd/oval/main.go`, `docs/ARCHITECTURE.md`
- A reported startup sequence began with `sandboxd` Unix-socket `connection refused`, then returned HTTP 504 while starting the existing persistent workspace sandbox. Removing that sandbox and letting the next `ov` invocation create a replacement restored access.
- This established an unhealthy existing-sandbox/startup path, **not a proven root cause or image corruption**. Daemon health, Linux/WSL2 KVM group membership, and microVM runtime state remain possible contributors.
- When work resumes, first add a reproducible diagnostic capture procedure: run `oval doctor`, `sbx daemon status`, `sbx ls`, `sbx policy ls`, inspect `/dev/kvm` and the live `sandboxd` groups, and collect daemon/runtime logs **before** deleting or resetting a sandbox.
- Improve the existing-sandbox start-failure message with targeted next steps (`oval doctor`, daemon diagnostics, and the explicit `oval --reset-sandbox` or `/sandbox reset` recovery options). Do not automatically delete, retry indefinitely, or recreate persistent sandboxes until the failure mode is understood.
- Add regression coverage for daemon-unavailable and existing-sandbox start-timeout paths once the supported diagnostics and recovery contract are defined.

---

## TUI Ergonomics & Self-Documentation Backlog

*(Ordered by implementation priority — Rich Formatting is intentionally last.)*

### 1. Embedded Self-Documentation (`~/.oval/documentation/`) — **DONE**
**Files**: `docsembed.go`, `internal/selfdocs/selfdocs.go`, `internal/tools/docs_tool.go`, `internal/core/engine.go`, `cmd/oval/main.go`
- Shipped: `README.md`, `AGENTS.md`, and `docs/*.md` are embedded via `//go:embed` (`docsembed.go`) and auto-synced to `~/.oval/documentation/` on launch/`oval init`/`oval doctor` (pruning stale managed docs via `.manifest.json` while preserving custom user `.md` notes). Exposed read-only jailed `oval_docs` (`list`/`read`/`search`) with a 1-line runtime pointer in `buildSystemPromptLocked()`, plus a doc-drift unit test and maintenance rule in `AGENTS.md`.

### 2. Clipboard Copying (`/copy` + Terminal Mouse Highlight-to-Copy) — **DONE; OVER-WIDE COORDINATE FOLLOW-UP OPEN**
**Files**: `internal/tui/clipboard.go`, `internal/tui/selection.go`, `internal/tui/clipboard_test.go`, `internal/tui/model.go`, `internal/tui/selection_wrap_test.go`
- Shipped:
  - Cross-platform clipboard writer combining instant **OSC 52** (`tea.SetClipboard`) with async native host fallbacks (`win32yank.exe`, `clip.exe` for ASCII / UTF-8 `powershell.exe Set-Clipboard` for non-ASCII on WSL2, `pbcopy` on macOS, `wl-copy`/`xclip`/`xsel` on Linux) and an auto-expiring 3s footer confirmation toast (`✓ Copied ...`).
  - **`/copy`** (all assistant output since last user prompt, joining multi-step assistant blocks), **`/copy code`** (last fenced code block), and **`/copy all`** (full Markdown transcript), plus predictive `/copy ` popup suggestions.
  - Pane-aware terminal mouse highlight-to-copy (`MouseClickMsg` + `MouseMotionMsg` + `MouseReleaseMsg`) across **Chat**, **Thinking**, **Tools**, and **Help** viewports: clamps strictly inside the clicked pane (never bleeding across the right-rail border), highlights live with SGR-preserving Tokyo Night blue, gently auto-scrolls at pane edges, strips ANSI & trailing padding on release, and auto-copies to clipboard.
  - Host validation passed for wrapping and selection extraction while the row/line invariant holds. The exact-name coordinate test passed for pre-wrapped content and intentionally skipped an over-wide case reporting `row 2 -> doc line 2 (want 1)` at `paneW=100`. This confirms drift from the test’s wrap-aware model, not the original paste’s root cause or Bubble Tea’s exact wrapping behavior. Production wrapping code is unchanged; reproduce a rendered pane before designing a fix.

### 3. Semantic Theme Engine (`~/.oval/themes/`) & Rich Terminal Output Formatting — **DONE**
**Files**: `internal/config/config.go`, `internal/core/engine.go`, `internal/tui/theme.go`, `internal/tui/styles.go`, `internal/tui/highlight.go`, `internal/tui/markdown.go`, `internal/tui/mermaid.go`, `internal/tui/model.go`, `internal/tui/theme_test.go`, `internal/tui/markdown_test.go`, `internal/tui/mermaid_test.go`
- **Shipped (Stages 0–3)**:
  - CSS-like Semantic Theme Engine with 6 built-in themes (`tokyo-night`, `tokyo-light`, `catppuccin-mocha`, `gruvbox-dark`, `emacs-ansi`, `monochrome`), custom `~/.oval/themes/*.json` (`extends`, `$token` palette variables, `border` geometry, selector `overrides`), zero hardcoded colors in views/renderers, and instant hot-swap & persistence (`ui.theme`) in `/settings`.
  - Theme-driven Markdown & Table renderer: headings, hanging-indent lists & checklists, blockquotes, links, inline code & word-bounded underscores (`approved_tools` safe), zero-dep lexical syntax highlighting (Go, GDScript, Python, JS/TS, Bash, JSON, YAML, TOML, SQL, Rust, C/C++, Diff, Mermaid), and proportionally budgeted word-wrapped Unicode tables via `lipgloss/v2/table` with automatic stacked key-value cards on narrow panes.
  - Pure-Go architecture-first Mermaid renderer: 2D styled Unicode canvas with 4-bit box-junction merging, `flowchart`/`graph` (`TD`/`TB`/`LR`/`RL`/`BT`) with cleanly tiered `subgraph` trust-boundary frames, semantic shapes (`[Service]`, `[(DB)]`, `{Gateway}`, `([Client])`), labeled/styled edges (`-->`, `<-->`, `-.->`, `==>`), cycle safety, auto `LR→TD` reflow, `sequenceDiagram` (lifelines + compact narrow fallback), `stateDiagram-v2`, and styled fallback for unsupported types.
  - Per-entry render cache keyed by `(width, text, themeGen, streaming)` keeping streaming smooth, unclosed Mermaid fences calm (`mermaid (streaming…)`), and `/copy` + JSONL 100% lossless raw Markdown.
