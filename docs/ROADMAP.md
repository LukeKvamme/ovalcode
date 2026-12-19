# Engineering Roadmap & Future Phase Blueprints (`ovalcode`)

This guide gives future developers and AI agents concrete, file-level implementation plans for upcoming phases while preserving every security and architectural invariant in [`AGENTS.md`](../AGENTS.md).

---

## Phase 2: Clone Mode + Automated Git Diff & Merge Review

**Goal**: Allow running agents with zero write access to the host working tree or host `.git/` directory. Edits and headless tests run in an isolated sandbox-local Git clone; committed changes are fetched back to the host for explicit user review and merge.

### Step 1 — Implement `CloneStrategy` in `internal/sandbox`
**Files**: `internal/sandbox/sandbox.go`, `internal/sandbox/clone.go` (new), `internal/sandbox/sdk.go`

1. **Check upstream SDK first**: Inspect whether `github.com/docker/sandbox-sdk/go` has added native clone-mode creation (`--clone` + daemon-socket Git remote).
   - **If native clone exists in SDK**: Wire it directly in `CloneStrategy.CreateOptions`.
   - **If using SDK v0 (works today)**:
     1. In `CloneStrategy.CreateOptions(spec)`:
        - Create an empty host scratch directory `~/.oval/scratch/<display-name>` (`0700`) and pass it as `StorageMount{Role: StorageRoleWorkspace, HostPath: scratchDir}` (satisfies SDK v0's requirement of exactly one writable workspace mount).
        - Pass the real host repository as `StorageMount{Role: StorageRoleAttachment, HostPath: absRepoDir, ReadOnly: true}`.
        - Note: remember `StorageRoleAttachment` mount path inside the VM must be discovered in `CloneStrategy.Prepare` (inspect `/run/sandbox/source` or `mount` output inside the VM via `inst.Exec`).
     2. In `CloneStrategy.Prepare(ctx, inst, spec)`:
        - Verify `inst.WorkDir()` is not already cloned (`[ -d .git ]`).
        - Run `git clone <ro-mount-path> .` inside `inst.WorkDir()`.
        - Configure sandbox-local agent Git identity:
          `git config user.name "ovalcode"` and `git config user.email "agent@ovalcode.local"`.
        - Create an ephemeral task branch `git checkout -b oval/task-<shortid>` from the current host `HEAD` commit (record `baseSHA` for diff/bundle export).
     3. Clean up `~/.oval/scratch/<display-name>` on `Reset` and `Delete`.
2. **Add `ExportBundle` / `WorkspaceDiff` helper on `sandbox.Instance` (or `CloneBridge`)**:
   - Inside the VM: run `git status --porcelain` (warn or auto-commit uncommitted clone edits onto the task branch if requested), then run `git bundle create - <baseSHA>..HEAD` piping raw binary bundle bytes directly via `Cmd.Stdout` (`io.Writer`) into a temp `.bundle` file on the host!
   - Why `git bundle` over `Cmd.Stdout`? Zero open localhost TCP ports (unlike legacy port 9418), 100% authenticated via the local `sandboxd` Unix socket/pipe, and transfers full commit history + binary assets cleanly.
3. **Security Note**: Document/warn clearly in UI that Clone Mode protects the host repo from **writes**, not **reads** (the RO mount still exposes untracked `.env` files inside the repo directory).

### Step 2 — Expand `internal/git` with Host Fetch, Dry-Run Merge & Apply
**Files**: `internal/git/merge.go` (new), `internal/git/merge_test.go` (new)

Add host-only harness functions (NEVER register these as agent-callable tools in `internal/tools`!):
- `FetchBundle(ctx, repoDir, bundlePath, targetRef string) (*FetchSummary, error)` — runs `git fetch <bundlePath> HEAD:<targetRef>` (e.g. `refs/ovalcode/task-<id>`), returning commit list (`git log --oneline <base>..<targetRef>`) and unified diff (`git diff --stat` + `git diff <base>..<targetRef>`).
- `CheckMerge(ctx, repoDir, baseRef, incomingRef string) (clean bool, conflicts []string, err error)` — runs `git merge-tree --write-tree <baseRef> <incomingRef>` (non-destructive dry-run conflict check; never touches host index or working tree!).
- `MergeRef(ctx, repoDir, incomingRef string, ffOnly bool) error` — applies fast-forward or standard merge ONLY after explicit user approval.
- `CheckoutBranch(ctx, repoDir, branchName, incomingRef string) error` — alternative approval option that creates a host branch (`git branch <branchName> <incomingRef>`) without modifying the user's currently checked-out working tree.
- `DeleteRef(ctx, repoDir, ref string) error` — cleanup on Reject.

### Step 3 — Wire Clone Review Lifecycle in `internal/core`
**Files**: `internal/core/engine.go`, `internal/core/events.go`

- Add `ReviewChanges(ctx) error` command on `Engine` (callable via `/review` in TUI or automatically offered at end of Clone Mode turn when commits exist in sandbox):
  1. Exports bundle from sandbox -> `git.FetchBundle` -> `git.CheckMerge`.
  2. Emits `ApprovalRequestedEvent{ID, Kind: "clone_merge", Summary, Diff}` and blocks on `e.approvals[id]` (already scaffolded in `Engine.RespondApproval`!).
  3. On `ApprovalApprove` → `git.MergeRef`; on `ApprovalBranch` (add decision value) → `git.CheckoutBranch`; on `ApprovalReject` → `git.DeleteRef`; on `ApprovalRevise` → keeps sandbox alive and returns control to composer so user can prompt revisions!
- Update `internal/setup/setup.go` Step 3 to expose the **Direct Mode vs. Clone Mode** toggle once `CloneStrategy` is verified end-to-end.

### Step 4 — Build Interactive Diff & Merge Review Modal in `internal/tui`
**Files**: `internal/tui/review.go` (new), `internal/tui/model.go`

- Handle `core.ApprovalRequestedEvent` (`Kind == "clone_merge"`) by opening a full-height scrollable diff viewer (colored `+`/`-`/`@@` hunks via Lip Gloss + `viewport.Model`) with clear action footer:
  `[m] Merge into current branch  •  [b] Save as branch  •  [r] Revise  •  [x] Reject & discard`
- Invoke `eng.RespondApproval(id, decision)` on keypress.
- Add `/review` slash command (visible in Clone Mode) and update header badge (`CLONE RO`, already styled in `styles.go`!).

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
