# Engineering Roadmap & Future Phase Blueprints (`ovalcode`)

This guide gives future developers and AI agents concrete, file-level implementation plans for upcoming phases while preserving every security and architectural invariant in [`AGENTS.md`](../AGENTS.md).

---

## Phase 2: Git Integration, Bundle-Synced Clone Mode & Worktrees

> **Full Design Specification**: See [`docs/GIT_DESIGN.md`](GIT_DESIGN.md) for the complete architecture, host SSH agent model, `~/.oval/worktrees/<repo>/<branch>` layout, `git bundle` microVM sync protocol, and `approved_tools` trust-boundary rules.

### Phase 2A — Host Git Service, `approved_tools`, & `/git` TUI Drawer (**DONE**)
**Files**: `internal/git/` (`git.go`, `ops.go`, `worktree.go`), `internal/config/config.go`, `internal/tools/git_tools.go`, `internal/core/git.go`, `internal/tui/git_panel.go`, `internal/tui/approval.go`
- Shipped: host `internal/git` service (`Status`, `Diff`, `Stage`/`Unstage`/`Discard`/`Remove`/`Commit`, `Fetch`/`PullFF`/`PushPreview`/`Push`, managed `~/.oval/worktrees/<repo>/<branch>`, `CheckMerge`, `MergeBranch`), global-only `approved_tools` trust boundary, 7 host-mediated `git_*` tools, interactive approval banner (`[y]`/`[a]`/`[n]`), live header `↑↓`/`wt:` telemetry, tabbed `/git` drawer (with `Enter` live worktree switching + `Ctrl+G` AI commit drafting).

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

### Phase 2D — Pre-Baked Sandbox Kits & Toolchains (`oval-base`, `oval-go`, `oval-godot`)
> **Full Specification**: See [`docs/SANDBOX_KITS.md`](SANDBOX_KITS.md).
- Add `kits/oval-base/` (`gcc`/`build-essential`, `ripgrep`, `fd-find`), `kits/oval-go/` (Go `1.27.x`), and `kits/oval-godot/` (Godot `4.8-stable` Linux headless binary, export templates opt-in only) with mandatory build-time smoke tests (`gcc --version`, `rg --version`, `go version`, `godot --headless --version`).
- Verify local kit/template loading with `sbx v0.57.0` + `github.com/docker/sandbox-sdk/go`, add `oval kit ls` / `oval kit build <name>`, and support optional scoped per-sandbox registry egress (`sbx policy allow network --sandbox <name> <registry>`) while keeping `deny-all` default.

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

## TUI Ergonomics & Self-Documentation Backlog

*(Ordered by implementation priority — Rich Formatting is intentionally last.)*

### 1. Embedded Self-Documentation (`~/.oval/documentation/`)
**Goal**: Let `ovalcode` accurately explain its own architecture, config schemas, CLI flags, slash commands, and capabilities from **any** project directory without bloating every turn's prompt.
**Files**: `internal/docs/` (new, `//go:embed`), `internal/config/config.go`, `internal/tools/docs_tool.go`, `internal/core/engine.go`
- Embed `README.md`, `AGENTS.md`, and `docs/*.md` into the single Go binary via `//go:embed`, and automatically sync/refresh them into `~/.oval/documentation/` on `oval` startup / `oval init` / `make install` (single-binary portability, never goes stale after upgrades).
- **Do NOT inject full docs into the system prompt** (would waste 6K–10K tokens/turn on local models). Instead:
  - Add a 1-line index in `buildSystemPromptLocked()`'s Runtime Environment section noting self-docs are available via the read-only `oval_docs` tool.
  - Register a strictly read-only host tool `oval_docs` (`ReadOnly: true`, `NeedsApproval: false`) scoped exclusively to `~/.oval/documentation/*.md` (zero access to `~/.oval/settings.json` or `~/.oval/sessions/`), supporting topic listing and reading/searching sections on demand.

### 2. Clipboard Copying (`/copy` + Terminal Mouse Highlight-to-Copy)
**Goal**: Make copying agent answers or code snippets effortless in a pure terminal TUI (zero Electron).
**Files**: `internal/tui/clipboard.go` (new), `internal/tui/selection.go` (new), `internal/tui/model.go`
- **Cross-Platform Clipboard Writer (`clipboard.go`)**:
  - Emit **OSC 52** (`\x1b]52;c;<base64>\x07`) — supported natively in Windows Terminal (WSL2), Ghostty, Kitty, Alacritty, WezTerm, iTerm2, tmux, and over SSH — paired with native host clipboard fallback (`clip.exe` on WSL2/Windows, `pbcopy` on macOS, `wl-copy`/`xclip`/`xsel` on Linux).
- **Part A — `/copy` Slash Command**:
  - `/copy` collects **all assistant output chunks produced since the last user prompt** (`entryUser` → end of `a.entries`, combining multi-step assistant blocks from the entire turn with `\n\n`) and copies clean raw text to the clipboard with a footer confirmation toast (`✓ Copied 1.4k chars`).
  - Optional arguments: `/copy code` (copies the last fenced code block from the turn), `/copy all` (full session transcript).
- **Part B — Pane-Aware Terminal Highlight-to-Copy (`selection.go`)**:
  - Handle Bubble Tea v2 `tea.MouseClickMsg` (press) + `tea.MouseMotionMsg` (drag) + `tea.MouseReleaseMsg` (release) inside the Chat viewport (and Thinking/Tools tiles):
    - Map `(X, Y)` + `viewport.YOffset()` strictly within that pane's boundaries (never bleeding horizontally across the right-rail border!).
    - Highlight the dragged character range live while dragging.
    - On mouse release, strip ANSI styling & trailing padding, copy the exact highlighted text automatically to the clipboard via OSC 52 + host fallback, and flash a subtle `"✓ Copied N chars"` footer toast.

### 3. Rich Terminal Output Formatting — Markdown Tables, Syntax Highlighting & Mermaid Diagrams *(Planned Last)*
**Goal**: Render Markdown tables, code blocks, and Mermaid diagrams readably inside the terminal instead of raw text.
**Files**: `internal/tui/markdown.go` (new), `internal/tui/mermaid.go` (new), `internal/tui/model.go`
- **Markdown & Tables**:
  - Render headings, bold/italic, lists, inline code, syntax-highlighted fenced code blocks, and dynamically width-fitted Unicode box-drawn tables (`┌───┬───┐` / `│ … │ … │`) sized to `viewport.Width()` without mid-word breaks or flicker during streaming.
  - Preserve raw Markdown source in `viewEntry.text` so `/copy` and JSONL transcripts remain lossless!
- **Mermaid Diagrams**:
  - Detect ```` ```mermaid ```` blocks and render readable Unicode/ASCII box-and-arrow diagrams in pure Go (starting with `flowchart`/`graph TD|LR` and `sequenceDiagram`), with graceful fallback to highlighted source and preserving original Mermaid syntax for `/copy`.
