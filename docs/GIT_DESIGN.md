# Git Integration, Worktrees & Multi-Agent Design (`ovalcode`)

This document specifies how `ovalcode` handles local Git, remote Git (`fetch`/`pull`/`push`), `~/.oval/worktrees/<repo>/<branch>`, Clone Mode microVMs, host-mediated Git tools with per-agent `approved_tools`, and the `/git` TUI workflow.

> **Status**: **Phase 2A Complete** (host `internal/git` service, `approved_tools` trust boundary, host-mediated `git_*` tools, interactive approval banner, header `↑↓` telemetry, and tabbed `/git` TUI drawer). Next up: **Phase 2B** (Bundle-Synced Clone Mode + `Review` tab) and **Phase 2C** (One-TUI Multi-Lane Worktrees) — see [`docs/ROADMAP.md`](ROADMAP.md).

---

## 1. Core Architectural Principle: Host vs. MicroVM Git Split

`ovalcode` enforces two hard invariants:
1. **Credentials never enter the microVM** (no `~/.ssh`, no `$SSH_AUTH_SOCK`, no GitHub/GitLab PATs, no `.git-credentials`).
2. **Sandbox egress defaults to `deny-all`**.

Therefore, Git operations split cleanly across the Host/MicroVM boundary:

| Category | Commands | Execution Location | Network / Credentials |
|---|---|---|---|
| **Local Git (Read)** | `status`, `diff`, `log`, `show`, `branch` | MicroVM (agent) & Host (`/git` UI) | None |
| **Local Git (Write)** | `add`/`stage`, `rm`, `restore`, `commit`, `stash`, `branch` | MicroVM (Clone Mode: isolated branch; Direct Mode: live host repo) & Host (`/git` UI / host-mediated tool) | None |
| **Remote Git** | `fetch`, `pull`, `push` | **Host ONLY** (never inside the microVM) | Host SSH agent / `~/.ssh` / `gh` / Git credential helper |
| **Worktrees & Merges** | `worktree add/list/remove`, `merge-tree`, `merge` | **Host Harness ONLY** | Host filesystem & `.git/` (VM never gets RW access to parent `.git/hooks` or `.git/config`) |

---

## 2. How Host SSH Agent (`fetch` / `pull` / `push`) Actually Works

Because **`ovalcode`** itself is a regular Go binary running directly on **your host** (in your WSL2 / macOS / Windows terminal, as your user), it already lives in the same environment where you manually run `git push`:

```text
Your Host Terminal ($SSH_AUTH_SOCK, ~/.ssh/, git credential.helper, gh auth)
  └─ ovalcode binary (`oval` / `ov`, Host Go process)
       ├─ internal/git  ──► exec.Command("git", "fetch" / "pull" / "push")  ──► GitHub / Remote
       │                     (inherits host SSH agent & credential helper!)
       │
       └─ sandboxd socket ──► MicroVM (NO ~/.ssh, NO $SSH_AUTH_SOCK, egress: deny-all)
```

### Step-by-step execution flow
1. When you trigger `fetch`/`pull`/`push` from the `/git` panel — or when the agent requests a host-mediated Git tool (e.g. `git_push`) and you approve it — `internal/git` runs `exec.CommandContext(ctx, "git", ...)` **on the host** against the target repo or worktree directory.
2. That host `git` subprocess inherits your host user's `$SSH_AUTH_SOCK`, `~/.ssh/config`, keys, and HTTPS credential helpers (`git-credential-manager`, `gh auth git-credential`, macOS Keychain, etc.) automatically.
3. **Preventing hidden terminal hangs**:
   - Host `git` calls run with `GIT_TERMINAL_PROMPT=0` and `GIT_SSH_COMMAND` configured with `-o BatchMode=yes` (preserving any user `core.sshCommand` / `GIT_SSH_COMMAND` where possible) so background/TUI `git` commands never silently hang waiting for a passphrase or host-key prompt.
   - If authentication fails because an SSH key needs a passphrase (e.g., `Permission denied (publickey)` / `Enter passphrase`), `oval` surfaces a clear hint (e.g., run `ssh-add` or press a key to run the command interactively via `tea.ExecProcess`, just like `$EDITOR` in `/settings`).
4. **Hard Host Safety Rails (Non-Overridable)**:
   - `git_push` refuses `--force` / `--force-with-lease` by default and refuses arbitrary URL targets (only configured named remotes like `origin`).
   - Pushing directly to protected/default branches (`main`, `master`) always displays an explicit warning in the approval prompt.
   - `git_pull` defaults to `--ff-only` so a pull never silently creates messy merge commits or conflicts over a dirty tree.

---

## 3. Git Worktrees (`~/.oval/worktrees/<repo>/<branch>`) + MicroVMs

### 3.1 Directory Layout
All `ovalcode`-managed worktrees live under `~/.oval/worktrees/` so the user's code directory (`~/code/`) stays completely clean:

```text
~/.oval/
└── worktrees/
    └── <repo-slug>-<hash>/
        ├── feat-auth/          # git worktree on branch `oval/feat-auth` (or `feat-auth`)
        └── fix-parser/         # git worktree on branch `oval/fix-parser`
```

*(Branch names containing `/` are sanitized cleanly for filesystem paths, e.g., `feat/auth` → `feat--auth` or nested safely inside the repo worktree folder.)*

### 3.2 Critical Technical Gotcha: Why Raw Worktree Mounts Break In-VM `git`
A Git worktree does **not** have a self-contained `.git/` directory. Instead, `~/.oval/worktrees/<repo>/<branch>/.git` is a 1-line text file:

```text
gitdir: /home/oval/code/myrepo/.git/worktrees/feat-auth
```

This creates two hard constraints when combined with Docker Sandboxes microVMs:
1. If you mount **only** `~/.oval/worktrees/<repo>/<branch>` into a microVM, any `git` command inside the microVM fails (`fatal: not a git repository: /home/oval/code/myrepo/.git/worktrees/...`).
2. If you mount `/home/oval/code/myrepo/.git` RW into the microVM to "fix" it, a compromised tool inside the microVM can overwrite `.git/hooks/` or `.git/config` (`core.fsmonitor`, `core.sshCommand`), causing **instant host code execution** the next time you run `git status` on the host.

### 3.3 The Proven Solution: Three Clean Workflows

#### Workflow 1 — Solo Clone Mode (No Extra Worktrees Needed)
When working on a single task in Clone Mode (`ov --mode clone` or `"sandbox": { "mode": "clone" }` in `<repo>/.oval/settings.json`), `ovalcode` stays right inside your normal repo without creating any extra worktree folder:
1. Host creates an empty scratch workspace (`~/.oval/scratch/<sandbox-name>`) for the microVM.
2. **Seed IN**: Host streams `git bundle create - HEAD` over `sandboxd` `Cmd.Stdin` → microVM runs `git clone /tmp/seed.bundle . && git checkout -b oval/task-<id> && rm /tmp/seed.bundle` (verified on this `sha256` repo: ~400 KB, <0.2s).
3. Agent works freely inside microVM with a standalone RW `.git/` (zero host `.git/hooks` access, zero untracked `.env` files, zero SSH keys).
4. **Sync OUT**: MicroVM streams ONLY its new commits via `git bundle create - <baseSHA>..HEAD` over `Cmd.Stdout`. Host fetches into `refs/ovalcode/review`, runs non-destructive `git merge-tree --write-tree`, and presents `[m] Merge • [b] Save as branch • [r] Revise • [x] Reject` in `/git` → **Review**.

#### Workflow 2 — Multi-Worktree Orchestration Inside ONE TUI (Switchable Lanes)
Users always launch `ovalcode` from their normal main repository (`cd ~/code/my-game && ov`) and never need to `cd ~/.oval/worktrees/...` manually:
- By default, the TUI starts on **Lane 1 (`main`)**.
- Opening `/git` → **Worktrees** → **`n`** creates `~/.oval/worktrees/<repo>/<branch>` behind the scenes and attaches a live **Lane** (its own `*core.Engine` + microVM + JSONL session + Chat/Thinking/Tools buffers) inside the **same TUI**:
  ```text
  ovalcode  │  [1: main]  [2: enemy-ai ⋯]  [3: ui-shaders ✓]  │  DIRECT WT  effort:high
  ```
  - Status dots per lane: `⋯` running, `✓` finished/ready, `!` awaiting approval.
  - Press **`Alt+1`..`Alt+9`** (or click a lane pill / pick in `/git` → **Worktrees**) to swap active views instantly while other lanes continue executing in the background.
  - Active concurrent microVMs are capped by `sandbox.max_concurrent` (default `3`), and merging/removing a worktree (`m` / `D`) stops/deletes its microVM promptly to free RAM.
- Each worktree lane can be created in either mode (defaulting to the repo's `sandbox.mode` in `<repo>/.oval/settings.json`, toggled with `Tab` on creation):
  - **Bundle-Synced Clone Worktree** (default for code repos): microVM clones via `git bundle`, agent gets full in-VM `git`, exports commits back into `~/.oval/worktrees/<repo>/<branch>` for diff/merge review.
  - **Direct Worktree Mount** (zero-copy for huge/game-dev repos — Godot/Unity/Bevy/Unreal): mounts `~/.oval/worktrees/<repo>/<branch>` directly RW into the microVM with zero asset copying, instant startup, live host-engine preview (open the worktree path directly in Godot/Blender on the host while the agent edits scripts), and host-handled Git (`/git` drawer & host-mediated `git_*` tools).

#### Workflow 3 — Per-Project Mode Setup (No Slash-Command Bloat)
- **Global default**: `oval setup` Step 3 (`direct` vs `clone`).
- **Per-repo preference**: `/settings` → **Sandbox mode (repo)** toggles `direct` ↔ `clone` in `<repo>/.oval/settings.json` (game repos stay `direct`, code repos can use `clone`).
- **Non-Git folder**: opening `/git` in a non-Git directory offers `[i] Initialize Git repo` (`git init`).

---

## 4. Agent-Requested Git Tools & `approved_tools` Policy

Agents may request host-mediated Git operations through structured, constrained tools in `internal/tools` (backed by `internal/git` on the host — never arbitrary host shell commands):

| Tool Name | Target | Scope | Default Policy |
|---|---|---|---|
| `git_status` | Host (read-only) | Branch, ahead/behind, staged/unstaged files | Safe (auto-allowed) |
| `git_diff` | Host (read-only) | Staged/unstaged/branch diff (truncated) | Safe (auto-allowed) |
| `git_stage` | Host | `git add` / `git restore --staged` / `git rm` (workspace paths only) | Prompt unless in `approved_tools` |
| `git_commit` | Host | `git commit -m <msg>` on current branch/worktree | Prompt unless in `approved_tools` |
| `git_fetch` | Host (remote read) | `git fetch --prune <remote>` | Prompt unless in `approved_tools` |
| `git_pull` | Host (remote write) | `git pull --ff-only` | Prompt unless in `approved_tools` |
| `git_push` | Host (remote write) | `git push <remote> <branch>` (no `--force`) | Prompt unless in `approved_tools` (protected branches ALWAYS prompt per-call) |
| `git_branches` | Host (read-only) | List local branches, upstream ahead/behind, and linked worktree paths | Safe (auto-allowed) |
| `git_branch_create` | Host (Direct Mode) | Create local branch from `HEAD` or validated `base_ref`, optionally switching | Prompt unless in `approved_tools` |
| `git_branch_switch` | Host (Direct Mode) | In-place `git switch <name>` preserving workspace/session/sandbox (refuses dirty tracked tree & branches in other worktrees) | Prompt unless in `approved_tools` |
| `git_branch_delete` | Host (Direct Mode) | Safe `git branch -d <name>` only (never `-D`; force delete is TUI-only) | Prompt unless in `approved_tools` |
| `git_branch_merge` | Host (Direct Mode) | Non-destructive `git merge-tree` preflight + `git merge --no-edit <branch>` | **Per-call ONLY** (`AlwaysPrompt() == true` — cannot be bypassed by `[a]` or `approved_tools`) |

### Per-Agent `approved_tools` Schema (`~/.oval/agents.json`)
To allow effortless opt-in auto-approval without per-command flags — and scale cleanly as future tools (MCP, deploy helpers, etc.) are added — `AgentConfig` gains an `approved_tools` array:

```json
{
  "agents": {
    "default": {
      "description": "General software engineering agent",
      "approved_tools": ["git_fetch", "git_commit"]
    },
    "release-bot": {
      "description": "Careful release assistant",
      "approved_tools": ["git_fetch", "git_stage", "git_commit"]
    }
  }
}
```

### Trust-Boundary Invariant for `approved_tools` (CRITICAL)
- **`~/.oval/agents.json` (Global)**: Trusted. `approved_tools` entries here auto-approve matching tool requests (and are also editable in `/settings` or by editing `~/.oval/agents.json`).
- **`<workspace>/.oval/agents.json` (Repo-local)**: **Untrusted**. Any `approved_tools` field in a repo-local `agents.json` MUST be **stripped and ignored with a security warning** during `config.Load`, matching `tools.host_allowlist` and `sandbox.network`. A cloned repository must NEVER be able to grant itself silent `git_push` or host tool auto-approval!
- **Auditability**: Every auto-approved host Git invocation still writes a normal `tool_result` record to `~/.oval/sessions/<ws>/<id>.jsonl` and shows cleanly in the **Tools** side tile.
- **Session Override & Per-Call Guard**: When a non-approved tool triggers the interactive TUI approval banner (`[y] Allow once • [a] Allow for session • [n] Deny`), choosing `[a]` adds the tool to an in-memory session allowlist without modifying `agents.json`. High-impact actions implementing `PerCallApprovalTool` (`git_branch_merge`, plus `git_push` to protected branches) set `PerCallOnly: true`: they ignore both `[a]` session allowlists and global `approved_tools`, hiding `[a]` in the approval banner so every invocation requires explicit `[y]` confirmation.

---

## 5. TUI UX Specification

### 5.1 Header Bar (1-Line Telemetry)
Upgrade the existing `(main*)` badge in `internal/tui/model.go`:
- Clean: `DIRECT RW  (main)`
- Dirty + remote tracking: `DIRECT RW  (main* ↑2 ↓1)`
- Active worktree / Clone Mode: `CLONE RO   (wt:feat-auth • 2 pending)`
- Refreshed automatically on startup, after each turn finishes, and after any `/git` operation.

### 5.2 Unified Right-Side `/git` Drawer
One top-level slash command (`/git`, with optional shortcuts `/git changes`, `/git sync`, `/git branches`, `/git worktrees`) opens a tabbed right-side drawer matching `/help` and `/sessions`:

1. **`Changes` (Local Staging & Commit)**
   - Grouped list: Staged (`+`), Modified (`M`), Deleted (`D`), Untracked (`?`).
   - Keys: `Space` stage/unstage • `a` stage all • `u` unstage all • `Enter`/`d` toggle colored inline diff • `x` discard/remove (`[y/N]`) • `c` commit input (`Ctrl+G` asks active LLM to draft commit message from staged diff).
2. **`Sync` (Local vs. Remote)**
   - Shows branch, upstream (`origin/main`), ahead/behind counts, and last 20 commits (`git log --oneline`).
   - Keys: `f` `git fetch --prune` • `l` `git pull --ff-only` • `p` `git push` (shows exact commits + target ref, requires `[y/N]` confirmation).
3. **`Branches` (Workspace-Local Branch Management)**
   - Lists local branches (`git for-each-ref` joined with `WorktreeList`): current marker, short SHA, upstream `↑/↓`, commit subject, and `[wt]` badge if checked out in another worktree.
   - Keys: `Enter` in-place `git switch` preserving workspace/session/sandbox (or offers `[y]` jump to that worktree if checked out elsewhere) • `n` create & switch from `HEAD` • `N` create & switch from explicit base ref • `d` view branch diff (`HEAD...<branch>`) • `m` dry-run `BranchMergePreview` (fast-forward / merge commit / up-to-date / conflicts) → `[y]` merge • `D` delete (`[y]` safe `-d` / `[F]` force `-D`) • `f` fetch.
4. **`Worktrees` (`~/.oval/worktrees/<repo>/<branch>`)**
   - Lists all worktrees (`git worktree list --porcelain`): branch, path, dirty badge, active `oval` agent/VM badge.
   - Keys: `n` create new worktree + branch • `Enter` switch workspace / launch session in worktree • `m` dry-run `git merge-tree` check → diff review → merge into main • `D` remove clean/merged worktree.
5. **`Review` (Phase 2B Clone Mode & Multi-Agent Inbox — Planned)**
   - Shows pending incoming commit bundles from Clone Mode / parallel worktree agents with colored unified diff and `[m] Merge • [b] Keep Branch/Worktree • [r] Revise • [x] Reject`.

---

## 6. Phased Implementation Order

1. **Git Phase 1 (Host `internal/git` + Header + `/git` Drawer)**:
   - Extend `internal/git` with `Status`, `Diff`, `Stage`/`Unstage`/`Discard`/`Remove`, `Commit`, `Fetch`, `PullFF`, `Push`, `WorktreeList`/`Add`/`Remove`, and `CheckMerge` (`git merge-tree`).
   - Add `approved_tools` to `config.AgentConfig` (with repo trust-boundary enforcement) + interactive TUI approval modal (`ApprovalRequestedEvent`).
   - Upgrade header badge (`↑ahead ↓behind`) and ship `/git` drawer (`Changes`, `Sync`, `Worktrees` tabs) + AI commit message drafting + optional host-mediated `git_*` tools.
2. **Git Phase 2 (Bundle-Synced Clone Mode + `Review` Tab)**:
   - Implement `CloneStrategy` in `internal/sandbox/clone.go` (seed via `git bundle` into microVM, export via `git bundle create - <base>..HEAD` into `~/.oval/worktrees/<repo>/<branch>`).
   - Wire `/git` `Review` tab and `ApprovalRequestedEvent{Kind: "clone_merge"}`.
3. **Git Phase 3 (One-TUI Multi-Lane Worktree Orchestration)**:
   - Add a `LaneManager` managing concurrent `*core.Engine` instances inside one TUI launched from the main repo (`Alt+1`..`Alt+9` lane switching, live `⋯`/`✓`/`!` lane badges in header, capped by `sandbox.max_concurrent`), supporting both **Bundle-Synced Clone Worktrees** and **Direct Worktree Mounts** (zero-copy game dev) under `~/.oval/worktrees/<repo>/<branch>`.
