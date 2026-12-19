# Git Integration, Worktrees & Multi-Agent Design (`ovalcode`)

This document specifies how `ovalcode` handles local Git, remote Git (`fetch`/`pull`/`push`), `~/.oval/worktrees/<repo>/<branch>`, Clone Mode microVMs, host-mediated Git tools with per-agent `approved_tools`, and the `/git` TUI workflow.

> **Status**: Design finalized — ready for phased implementation (see [`docs/ROADMAP.md`](ROADMAP.md)). No code changes from this design are implemented yet.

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

### 3.3 The Proven Solution: Two Complementary Modes

#### Mode A — Bundle-Synced Clone MicroVM + Host Worktree Landing Zone (**Default for Clone Mode & Multi-Agent**)
This architecture guarantees **100% working in-VM `git`**, **zero broken worktree pointers**, **zero `.git/hooks` host exposure**, and **zero untracked `.env` secret leakage**:

```text
Host Repo (~/code/myrepo, on `main`)
  │
  ├─► Host Worktree: ~/.oval/worktrees/<repo>/<branch>  (branch: `oval/<task>`)
  │     ▲  (Your host IDE/review/merge landing zone)
  │     │
  │     │  2. Sync OUT: `git bundle create - <baseSHA>..HEAD` over sandboxd Cmd.Stdout
  │     │     Host fetches bundle -> fast-forwards host worktree -> diff & merge-tree check
  │     │
  ├─► 1. Seed IN: `git bundle create - HEAD` over sandboxd Cmd.Stdin (few hundred KB; shallow option for huge repos)
  ▼
MicroVM (`ovalcode-<repo>-<branch>-<hash>`)
  └─ Standalone RW Git repo inside VM (full `.git/` — `git status/diff/add/commit/log` all work natively!)
     ⛔ Zero host `.git/` access   ⛔ Zero untracked `.env` files   ⛔ Zero SSH keys
```

**Step-by-step lifecycle**:
1. **Create worktree on host**: `git -C <repo> worktree add -b <branch> ~/.oval/worktrees/<repo>/<branch> <baseRef>` (records `baseSHA`).
2. **Start microVM**: Creates an isolated sandbox with an empty scratch workspace (`~/.oval/scratch/<sandbox-name>`).
3. **Seed repo into microVM**: Host runs `git -C <repo> bundle create - <branch>` (or `--depth=N` for very large repos) and pipes the bundle into the microVM via `box.Command` `Cmd.Stdin` → `git clone /tmp/seed.bundle . && git checkout -b <branch> && rm /tmp/seed.bundle`.
   - Verified empirically on this `sha256` repo: bundle is ~400 KB and clones in <0.2s.
4. **Agent works freely inside microVM**: Edits files, runs builds/tests, runs local `git status`, `git diff`, `git add`, `git commit` on its own isolated `.git/`.
5. **Sync commits back to host worktree**:
   - Inside VM: checks for uncommitted changes (prompting/auto-committing WIP if desired), then runs `git bundle create - <baseSHA>..HEAD` streaming ONLY the new commits over `Cmd.Stdout` to a temp host `.bundle` file.
   - On host: `git -C <repo> fetch <bundle> HEAD:refs/oval/<branch>`, fast-forwards `~/.oval/worktrees/<repo>/<branch>`, runs non-destructive `git merge-tree --write-tree <targetBranch> refs/oval/<branch>` to check conflicts before touching your main branch.
6. **Review & Merge**: User inspects diff in `/git` Review tab (`[m] Merge into main`, `[b] Keep branch/worktree`, `[r] Revise`, `[x] Reject & cleanup`).
7. **Resource safety for Multi-Agent**:
   - Each concurrent microVM consumes host RAM (~512 MiB–2 GiB depending on workload/kit).
   - Multi-agent orchestration MUST enforce a configurable concurrency cap (`sandbox.max_concurrent`, default `3`) and stop/delete completed task microVMs promptly while keeping the lightweight `~/.oval/worktrees/<repo>/<branch>` directory on disk until merged or removed.

#### Mode B — Direct Worktree Mount (**Optional Zero-Copy Mode for Huge Repos / Game Dev**)
For multi-GB repositories (e.g., Godot/Unity/Bevy/Unreal game projects with large art/audio/3D assets, Git LFS, or `.godot/imported/` caches) where even a shallow bundle copy adds disk overhead and forces engine asset re-imports:
- Host creates `~/.oval/worktrees/<repo>/<branch>` and mounts it RW directly into the microVM (like Direct Mode today).
- **Benefits**: Zero disk copy, instant startup, file-level isolation between concurrent agents (each edits its own worktree branch directory), AND live host-IDE/engine preview (open the worktree directly in Godot/Blender on the host while the agent edits scripts/scenes in the microVM).
- **Trade-off**: Raw `git` CLI commands inside the VM will not resolve the parent `.git` pointer; Git status/diff/stage/commit/push run cleanly on the **host** (`/git` UI or host-mediated `git_*` tools).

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
| `git_push` | Host (remote write) | `git push <remote> <branch>` (no `--force`) | Prompt unless in `approved_tools` |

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
- **Session Override**: When a non-approved tool triggers the interactive TUI approval modal (`[y] Allow once • [a] Allow for session • [n] Deny`), choosing `[a]` adds the tool to an in-memory session allowlist without modifying `agents.json`.

---

## 5. TUI UX Specification

### 5.1 Header Bar (1-Line Telemetry)
Upgrade the existing `(main*)` badge in `internal/tui/model.go`:
- Clean: `DIRECT RW  (main)`
- Dirty + remote tracking: `DIRECT RW  (main* ↑2 ↓1)`
- Active worktree / Clone Mode: `CLONE RO   (wt:feat-auth • 2 pending)`
- Refreshed automatically on startup, after each turn finishes, and after any `/git` operation.

### 5.2 Unified Right-Side `/git` Drawer (4 Tabs)
One top-level slash command (`/git`, with optional shortcuts `/git diff`, `/git sync`, `/git worktrees`, `/git review`) opens a tabbed right-side drawer matching `/help` and `/sessions`:

1. **`Changes` (Local Staging & Commit)**
   - Grouped list: Staged (`+`), Modified (`M`), Deleted (`D`), Untracked (`?`).
   - Keys: `Space` stage/unstage • `a` stage/unstage all • `Enter` toggle colored inline diff • `x` discard/remove (`[y/N]`) • `c` commit input (`g` asks active LLM to draft commit message from staged diff).
2. **`Sync` (Local vs. Remote)**
   - Shows branch, upstream (`origin/main`), ahead/behind counts, and last 20 commits (`git log --oneline`).
   - Keys: `f` `git fetch --prune` • `l` `git pull --ff-only` • `p` `git push` (shows exact commits + target ref, requires `[y/N]` confirmation).
3. **`Worktrees` (`~/.oval/worktrees/<repo>/<branch>`)**
   - Lists all worktrees (`git worktree list --porcelain`): branch, path, dirty badge, active `oval` agent/VM badge.
   - Keys: `n` create new worktree + branch • `Enter` switch workspace / launch session in worktree • `m` dry-run `git merge-tree` check → diff review → merge into main • `D` remove clean/merged worktree.
4. **`Review` (Clone Mode & Multi-Agent Inbox)**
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
3. **Git Phase 3 (Multi-Agent Worktree Orchestration)**:
   - Spawn parallel sandboxed sub-agents (capped by `sandbox.max_concurrent`), each with its own microVM clone + `~/.oval/worktrees/<repo>/<branch>` landing zone, surfacing live status and review queues in `/git` `Worktrees` & `Review`.
