# Git Integration, Worktrees & Multi-Agent Design (`ovalcode`)

This document specifies how `ovalcode` handles local Git, remote Git (`fetch`/`pull`/`push`), managed worktrees under `~/.oval/worktrees/<repo>/<branch>`, host-mediated Git tools with per-agent `approved_tools`, and the `/git` TUI workflow.

> **Status**: **Phase 2A Complete** (host `internal/git` service, `approved_tools` trust boundary, 12 host-mediated `git_*` tools, interactive approval banner, header `↑↓` telemetry, and tabbed `/git` TUI drawer with live worktree switching). Next up: **Multi-Lane Worktree Orchestration** — see [`docs/ROADMAP.md`](ROADMAP.md).

---

## 1. Core Architectural Principle: Host vs. Sandbox Git Split

`ovalcode` enforces two hard invariants:
1. **Credentials never enter the sandbox** (no `~/.ssh`, no `$SSH_AUTH_SOCK`, no GitHub/GitLab PATs, no `.git-credentials`).
2. **Sandbox egress defaults to `deny_all`**.

Therefore, Git operations split cleanly across the Host / Sandbox boundary:

| Category | Commands | Execution Location | Network / Credentials |
|---|---|---|---|
| **Local Git (Read)** | `status`, `diff`, `log`, `show`, `branch` | Host (`/git` UI & read-only `git_*` tools) or Sandbox (in main checkout) | None |
| **Local Git (Write)** | `add`/`stage`, `rm`, `restore`, `commit`, `branch` | **Host** (`/git` UI & approval-gated host-mediated `git_*` tools) | None |
| **Remote Git** | `fetch`, `pull`, `push` | **Host ONLY** (never inside the sandbox) | Host SSH agent / `~/.ssh` / `gh` / Git credential helper |
| **Worktrees & Merges** | `worktree add/list/remove`, `merge-tree`, `merge` | **Host Harness ONLY** | Host filesystem & `.git/` (linked worktrees never mount parent `.git/hooks` or `.git/config` into the sandbox) |

---

## 2. How Host SSH Agent (`fetch` / `pull` / `push`) Works

Because **`ovalcode`** itself is a regular Go binary running directly on **your host** (in your Linux/WSL2 or macOS terminal, as your user), it already lives in the same environment where you manually run `git push`:

```text
Your Host Terminal ($SSH_AUTH_SOCK, ~/.ssh/, git credential.helper, gh auth)
  └─ ovalcode binary (`oval` / `ov`, Host Go process)
       ├─ internal/git      ──► exec.Command("git", "fetch" / "pull" / "push") ──► GitHub / Remote
       │                        (inherits host SSH agent & credential helper!)
       │
       └─ internal/sandbox  ──► bwrap / Seatbelt (NO ~/.ssh, NO $SSH_AUTH_SOCK, network: deny_all)
```

### Step-by-step execution flow
1. When you trigger `fetch`/`pull`/`push` from the `/git` panel — or when the agent requests a host-mediated Git tool (e.g. `git_push`) and you approve it — `internal/git` runs `exec.CommandContext(ctx, "git", ...)` **on the host** against the target repo or worktree directory.
2. That host `git` subprocess inherits your host user's `$SSH_AUTH_SOCK`, `~/.ssh/config`, keys, and HTTPS credential helpers (`git-credential-manager`, `gh auth git-credential`, macOS Keychain, etc.) automatically.
3. **Preventing hidden terminal hangs**:
   - Host `git` calls run with `GIT_TERMINAL_PROMPT=0` and `GIT_SSH_COMMAND` configured with `-o BatchMode=yes` (preserving any user `core.sshCommand` / `GIT_SSH_COMMAND` where possible) so background/TUI `git` commands never silently hang waiting for a passphrase or host-key prompt.
   - If authentication fails because an SSH key needs a passphrase (e.g., `Permission denied (publickey)` / `Enter passphrase`), `oval` surfaces a clear hint (e.g., run `ssh-add`).
4. **Hard Host Safety Rails (Non-Overridable)**:
   - `git_push` refuses `--force` / `--force-with-lease` by default and refuses arbitrary URL targets (only configured named remotes like `origin`).
   - Pushing directly to protected/default branches (`main`, `master`) always requires per-call `[y]` confirmation (cannot be bypassed by `[a]` or `approved_tools`).
   - `git_pull` defaults to `--ff-only` so a pull never silently creates messy merge commits or conflicts over a dirty tree.

---

## 3. Managed Git Worktrees (`~/.oval/worktrees/<repo>/<branch>`)

### 3.1 Directory Layout
All `ovalcode`-managed worktrees live under `~/.oval/worktrees/` so the user's code directory (`~/code/`) stays completely clean:

```text
~/.oval/
└── worktrees/
    └── <repo-slug>-<hash>/
        ├── feat-auth/          # git worktree on branch `feat-auth`
        └── fix-parser/         # git worktree on branch `fix-parser`
```

*(Branch names containing `/` are sanitized cleanly for filesystem paths.)*

### 3.2 How Worktrees Interact with the OS-Native Sandbox
A linked Git worktree has a 1-line `.git` pointer file:

```text
gitdir: /home/oval/code/myrepo/.git/worktrees/feat-auth
```

1. **Workspace isolation stays intact**: Only `~/.oval/worktrees/<repo>/<branch>` (plus private `/tmp`) is mounted read-write inside the sandbox (`bwrap` / Seatbelt). The parent repository's `.git/hooks/` and `.git/config`, as well as `~/.oval/settings.json`, `~/.oval/agents.json`, and `~/.oval/sessions/`, remain completely hidden/denied.
2. **Host-mediated Git tools work seamlessly**: Because `internal/git` executes on the host, all `/git` drawer operations and all 12 `git_*` tools work transparently inside linked worktrees without ever exposing parent `.git/` to untrusted sandbox code.
3. **Zero-copy branch isolation**: Switching to a worktree (`Enter` in `/git` → **Worktrees**) swaps the active sandbox root in ~1 ms with zero file copying — ideal for large repositories and game engines (Godot, Unity, Bevy) where you can preview the worktree directly on the host while the agent edits files.
4. **Non-Git folder**: Opening `/git` in a non-Git directory offers `[i] Initialize Git repo` (`git init`).

### 3.3 Planned Multi-Lane Worktree Orchestration
In the planned Multi-Lane phase (`docs/ROADMAP.md`), users launch `ovalcode` from their main repository (`cd ~/code/my-project && ov`) and open multiple concurrent worktree lanes inside ONE TUI:
```text
ovalcode  │  [1: main]  [2: enemy-ai ⋯]  [3: ui-shaders ✓]  │  ● bwrap (offline)  │  effort:high
```
- Status indicators per lane: `⋯` running, `✓` finished/ready, `!` awaiting approval.
- Press `Alt+1`..`Alt+9` (or pick in `/git` → **Worktrees**) to swap lanes instantly while other lanes continue executing in the background, each with its own independent `*core.Engine` and lightweight OS-native sandbox.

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
| `git_branch_create` | Host | Create local branch from `HEAD` or validated `base_ref`, optionally switching | Prompt unless in `approved_tools` |
| `git_branch_switch` | Host | In-place `git switch <name>` preserving workspace/session/sandbox (refuses dirty tracked tree & branches in other worktrees) | Prompt unless in `approved_tools` |
| `git_branch_delete` | Host | Safe `git branch -d <name>` only (never `-D`; force delete is TUI-only) | Prompt unless in `approved_tools` |
| `git_branch_merge` | Host | Non-destructive `git merge-tree` preflight + `git merge --no-edit <branch>` | **Per-call ONLY** (`AlwaysPrompt() == true` — cannot be bypassed by `[a]` or `approved_tools`) |

### Per-Agent `approved_tools` Schema (`~/.oval/agents.json`)
To allow effortless opt-in auto-approval without per-command flags — and scale cleanly as future tools (web search, MCP, etc.) are added — `AgentConfig` supports an `approved_tools` array:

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
- **`~/.oval/agents.json` (Global)**: Trusted. `approved_tools` entries here auto-approve matching tool requests.
- **`<workspace>/.oval/agents.json` (Repo-local)**: **Untrusted**. Any `approved_tools` field in a repo-local `agents.json` MUST be **stripped and ignored with a security warning** during `config.Load`, matching `tools.host_allowlist` and `sandbox.network`. A cloned repository must NEVER be able to grant itself silent `git_push` or host tool auto-approval!
- **Auditability**: Every auto-approved host Git invocation still writes a normal `tool_result` record to `~/.oval/sessions/<ws>/<id>.jsonl` and shows cleanly in the **Tools** side tile.
- **Session Override & Per-Call Guard**: When a non-approved tool triggers the interactive TUI approval banner (`[y] Allow once • [a] Allow for session • [n] Deny`), choosing `[a]` adds the tool to an in-memory session allowlist without modifying `agents.json`. High-impact actions implementing `PerCallApprovalTool` (`git_branch_merge`, plus `git_push` to protected branches) set `PerCallOnly: true`: they ignore both `[a]` session allowlists and global `approved_tools`, hiding `[a]` in the approval banner so every invocation requires explicit `[y]` confirmation.

---

## 5. TUI UX Specification

### 5.1 Header Bar (1-Line Telemetry)
- Clean checkout: `git:main`
- Dirty + remote tracking: `git:main* ↑2 ↓1`
- Active linked worktree: `git:wt:feat-auth*`
- Refreshed automatically on startup, after each turn finishes, and after any `/git` operation.

### 5.2 Unified Right-Side `/git` Drawer
One top-level slash command (`/git`, with optional shortcuts `/git changes`, `/git sync`, `/git branches`, `/git worktrees`, `/git history`) opens a tabbed right-side drawer matching `/help` and `/sessions`. Use **Left/Right** (or **Tab/Shift+Tab**) to switch tabs; **Up/Down** moves through the current tab's items. Left/Right remain text-editing keys while entering a commit message or branch/worktree name.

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
   - Lists all worktrees (`git worktree list --porcelain`): branch, path, dirty badge, active workspace marker.
   - Keys: `n` create new worktree + branch • `Enter` switch workspace / sandbox live to that worktree • `m` dry-run `git merge-tree` check → diff review → merge into main • `D` remove clean/merged worktree.
5. **`History` (Read-Only Organizational Graph)**
   - Runs bounded host-side `git log --all --graph` over local branches, remote-tracking branches, and tags (up to 200 commits), preserving forks and merges rather than showing only a linear recent list.
   - Shows commit SHA, subject, author/time, branch/remote/tag refs, and `wt:` labels for branches checked out in worktrees (including dirty markers).
   - Keys: `↑`/`↓` select commits, `PgUp`/`PgDn` scroll, `r` refresh. This tab performs no Git mutations and does not switch branches or workspaces. `/git log`, `/git tree`, and `/git graph` are aliases; autocomplete matches these aliases but inserts canonical `/git history`.
