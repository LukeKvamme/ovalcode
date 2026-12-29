# ovalcode (`oval` / `ov`)

A personal, single-binary Go AI coding agent harness with a tiled Bubble Tea terminal UI, host-side multi-provider LLM orchestration (local and cloud), and lightweight **OS-native sandboxing** (`bwrap` on Linux/WSL2, Seatbelt `sandbox-exec` on macOS, plus opt-in `--no-sandbox`).

> **Status**: OS-native sandboxing (`bwrap` / Seatbelt / `--no-sandbox`), host Git service (`approved_tools`, workspace branching, managed worktrees, `/git` drawer, interactive approvals), lossless high-rate streaming, embedded self-docs, `/copy` + highlight-to-copy, semantic themes, and rich Markdown/Mermaid rendering are complete and working end-to-end. See [`docs/ROADMAP.md`](docs/ROADMAP.md) for upcoming phases.

### Engineering Docs (for Developers & AI Agents)
- [`AGENTS.md`](AGENTS.md) — Fast onboarding, build/test commands, non-negotiable security invariants, and package map.
- [`docs/SANDBOX.md`](docs/SANDBOX.md) — OS-native sandbox architecture (`bwrap` mount/PID/network namespaces, macOS Seatbelt SBPL profiles, `--no-sandbox`, allowlisted read-only host toolchains).
- [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md) — System topology, runtime data flows, and Architectural Decision Records (ADRs).
- [`docs/API_REFERENCE.md`](docs/API_REFERENCE.md) — Internal Go package APIs, external wire protocols (OpenAI-compat/OpenRouter, Anthropic, Ollama), and config/JSONL/tool schemas.
- [`docs/GIT_DESIGN.md`](docs/GIT_DESIGN.md) — Local vs. remote Git architecture, host SSH agent bridging, `~/.oval/worktrees/<repo>/<branch>`, `approved_tools`, and `/git` drawer spec.
- [`docs/WEB_TOOLS.md`](docs/WEB_TOOLS.md) — Host-mediated `web_search` (LAN SearXNG + Tavily) and SSRF-safe `web_fetch` design.
- [`docs/ROADMAP.md`](docs/ROADMAP.md) — Engineering blueprints for upcoming features (Web Tools, headless CLI, web/WS daemon, MCP).

---

## Why `ovalcode`?

- **Host-side credentials & inference**: All API keys (`~/.oval/settings.json` or host env vars) and connections to cloud APIs or local/LAN inference servers stay strictly on the host. Neither secrets nor inference endpoints are exposed inside the sandbox.
- **Zero-daemon OS-native sandboxing**: Agent tools execute in ~5 ms inside an allowlisted Linux Bubblewrap (`bwrap`) namespace on Linux/WSL2 or macOS Seatbelt (`sandbox-exec`) profile on macOS — mounting only your workspace (+ private `/tmp`) read-write, host toolchains read-only, completely hiding `~/.oval`, `~/.ssh`, `~/.aws`, `/mnt/c`, and other repos, and blocking network (`deny_all`) by default. No background daemon, no container runtime, and zero leftover state on exit.
- **Uses your host toolchains automatically**: Go, GCC, Python/uv, Node, Rust, Godot, ripgrep, and other tools installed on your host are mounted read-only automatically (plus configurable global `sandbox.ro_paths`).
- **Sandbox-by-default tooling**: Every tool runs inside the sandbox unless explicitly audited (constrained host `git_*` / `oval_docs`) or placed on the global host-tool allowlist (empty by default). Need to bypass isolation for a special workflow? Launch explicitly with `oval --no-sandbox`.
- **First-class local & cloud LLMs**: Built-in streaming support for **OpenAI-compatible** servers (`llama-server`, `vLLM`, `oMLX`, LM Studio, OpenRouter, OpenAI), **Anthropic Messages**, and **Ollama Native** (`num_ctx`, `keep_alive`, model discovery), with local-inference-friendly timeouts and malformed tool-call self-correction.
- **Frontend-agnostic core**: `internal/core` communicates strictly through typed commands and events with zero Bubble Tea dependencies, making it straightforward to add headless CLI, web, or RPC frontends later.
- **Lossless high-rate streaming**: A coalescing core event queue and decoupled TUI render pipeline batch token bursts into background frames without dropping or reordering output. Finalized Markdown entries are cached by revision, and mouse-drag selection temporarily freezes only the selected pane while raw text continues arriving losslessly.
- **Human-readable JSONL history & cost tracking**: Every session is stored as crash-safe append-only `.jsonl` under `~/.oval/sessions/`, powering full-text session search, live hot-switching, auto-resume, and cumulative token/cache/cost/TTFT/TPS telemetry.

---

## Requirements

- **Go**: `1.27+` (or Go `1.26+` with `GOTOOLCHAIN=auto`)
- **Git**: `2.38+` (for host Git operations and `git merge-tree` conflict previews)
- **OS-Native Sandbox**:
  - **Linux / WSL2**: `bubblewrap` (`sudo apt-get install -y bubblewrap`)
  - **macOS**: built-in `/usr/bin/sandbox-exec` (zero installs required)
  - **Optional bypass**: `--no-sandbox` (runs directly on host, clearly marked in the UI)
- **An LLM provider**: either a local inference server (Ollama, oMLX, llama.cpp, vLLM, LM Studio) or an API key (OpenRouter, Anthropic, OpenAI, etc.)

---

## Quick Start

### 1. Clone, Build & Install

```bash
git clone git@github.com:LukeKvamme/ovalcode.git
cd ovalcode
make install
```

`make install` compiles `oval` into `~/.local/bin/oval` and creates the short alias `~/.local/bin/ov` (make sure `~/.local/bin` is on your `PATH`).

### 2. Run the Interactive Setup Wizard

```bash
oval setup
```

The wizard walks you through:
1. Choosing a default LLM provider (Ollama, Local OpenAI-Compatible, OpenRouter, Anthropic, OpenAI, or Custom LAN/Tailscale endpoint).
2. Detecting existing API key env vars (like `OPENROUTER_API_KEY`) or letting you paste a key directly into `~/.oval/settings.json` (`0600`), plus a live filterable **Default Model** picker.
3. Configuring OS-native sandbox defaults (`auto` vs `none`, `deny_all` offline vs `allow_all` online, optional extra read-only host paths).
4. Checking LLM connectivity and OS-native sandbox readiness (`bwrap` on Linux/WSL2, `sandbox-exec` on macOS — press **`i`** on Linux if `bubblewrap` needs installing).

### 3. Verify & Launch

```bash
ov doctor            # Verify config, LLM, git, and OS-native sandbox
cd ~/your-project
ov                   # Launch the TUI in the current directory
```

---

## CLI Usage

```text
oval [flags] [workspace]        Launch TUI in current directory (auto-initializes ~/.oval/)
oval setup [--sandbox]          Interactive onboarding wizard & sandbox checks
oval doctor [--verbose]         Check versions, config, LLM endpoint, git, and OS sandbox
oval version [--verbose|--json] Print ovalcode version, compiled Go modules, and host tools
oval init [--project]           Create starter ~/.oval/ (or ./.oval/ with --project)
oval sessions [query]           List or full-text search saved JSONL sessions for this project
oval stats [--all] [--json]     Show cumulative token, cache, and cost stats
```

### Common Launch Flags

| Flag | Description |
|---|---|
| `-v`, `--version` | Print `ovalcode` version, commit, Go toolchain, and OS/arch and exit |
| `-c`, `--continue` | Resume the most recent session in this workspace |
| `-n`, `--new` | Start a fresh session (overrides `sessions.auto_resume`) |
| `-r`, `--resume <id>` | Resume a specific session ID or unique prefix |
| `--resume-file <path>` | Resume an exact JSONL session file (used internally by `/refresh`) |
| `--global-dir <dir>` | Override the global `~/.oval` directory (used by `/refresh`) |
| `-m`, `--model <profile>` | Override the default model profile for this run |
| `--model-id <id>` | Override the model ID within the selected profile (used by `/refresh`) |
| `--thinking <level>` | Set the thinking level for this process (used by `/refresh`) |
| `-a`, `--agent <name>` | Override the agent persona from `.oval/agents.json` |
| `-w`, `--workspace <dir>` | Target workspace directory (default `.`) |
| `--no-sandbox` | Disable OS-native sandboxing and run commands directly on the host |
| `--sandbox-net` | Allow outbound network inside the sandbox for this session (`allow_all`) |

---

## In-TUI Commands & Keybindings

Typing **`/`** opens a live predictive command popup directly above the composer (`Tab` autocompletes, `↑`/`↓` + `Enter` runs). Each command group appears once with its canonical name and aliases. Typing a canonical name or alias can complete to the canonical form; for example, `/effort l` completes to `/thinking low`, and `/git status` completes to `/git changes`.

### Slash Commands

| Command | Action |
|---|---|
| `/model [name]` | Open the right-side multi-provider **Model Picker** (queries cloud APIs & local servers in parallel). `Enter` swaps for the current session; `Ctrl+D` swaps and saves as default. |
| `/thinking [lvl]` (alias: `/effort`) | Change thinking/effort level (`auto`, `off`, `low`, `medium`, `high`, `max`) with a live option popup. Autocomplete matches aliases but inserts the canonical command. |
| `/sessions [query]` (alias: `/resume`) | Open the right-side full-text searchable **Session Picker** and hot-switch sessions seamlessly. |
| `/git [changes\|sync\|branches\|worktrees\|history]` | Open the right-side tabbed **Git** panel: **Changes** (stage/unstage, colored diff, discard, commit + `Ctrl+G` AI commit message draft, or `i` to `git init`), **Sync** (host `fetch --prune`, `pull --ff-only`, confirmed `push` using host SSH), **Branches** (in-place switch, worktree jump prompt, create, branch diff `d`, dry-run merge `m`, safe/force delete `D`), **Worktrees** (create/switch/merge-check/remove under `~/.oval/worktrees/`), and read-only **History** (all-refs ASCII ancestry graph with branch, remote, tag, and worktree labels). `/git log`, `/git tree`, and `/git graph` open History directly. |
| `/settings` (alias: `/set`) | Open the flat right-side **Settings** panel to toggle auto-resume, auto-compact threshold, Thinking/Tools side tiles, default effort, sandbox network (`deny_all`/`allow_all`), default model, agent persona, theme, and edit global/repo `SYSTEM_PROMPT.md` in `$EDITOR` (persisted & hot-reloaded immediately). |
| `/stats` | View cumulative **This Session**, **This Project / Sandbox**, **All Projects (Global)**, and **By Model** token, cache %, and `$` cost totals. |
| `/sandbox [status\|net offline\|net online]` | Inspect active OS-native sandbox status or instantaneously toggle offline (`deny_all`) vs online (`allow_all`) network egress. |
| `/copy [code\|all]` | Copy all assistant output since your last prompt (`code` = last fenced code block, `all` = full session transcript). Dragging with the mouse inside Chat, Thinking, Tools, or Help also auto-copies on release. |
| `/compact [N%\|off]` | Summarize older turns now, or set an automatic compaction threshold checked at turn and tool-batch boundaries (e.g. `/compact 70%`, `/compact off`). |
| `/new` (alias: `/clear`) | Start a fresh JSONL session. |
| `/thinking-box [on\|off]` (alias: `/show-thinking`) | Toggle the live Thinking side box. |
| `/tool-box [on\|off]` (alias: `/show-tools`) | Toggle the live Tools side box. |
| `/help` | Toggle the right-side tabbed guide (**Commands**, **Keys**, **Status**, **Stats**). |
| `/refresh` (alias: `/reload`) | Cleanly stop the TUI and engine, then replace the process with the newly installed `oval` binary (`syscall.Exec` on Unix preserving PID/TTY, `Start`/`Release` on non-Unix; strips Linux `" (deleted)"` after atomic `make install`). Resumes the exact JSONL session, workspace, model ID/profile, agent, thinking level, sandbox backend, and network policy. During an active turn, the first invocation cancels the turn; invoke once more to confirm the restart. |
| `/quit` (alias: `/exit`) | Clean up the ephemeral sandbox temp dir and exit `ovalcode`. |

### Keybindings

- **`Enter`** / **`Shift+Enter`** (or `Ctrl+J`) — send prompt / insert newline
- **`Ctrl+O`** — toggle compact (1-line + `#ms`) ↔ expanded tool output (inside the **Tools** side tile when open, or inline in chat when closed)
- **Mouse wheel** — scroll whichever pane your cursor hovers over (Chat, Thinking, Tools, Help, Models, Sessions)
- **`F2`** (or click a side tile) — cycle keyboard scroll focus (`Chat ↔ Thinking ↔ Tools`); **`Alt+↑`/`↓`/`PgUp`/`PgDn`** scrolls the active side tile without leaving the composer
- **`Tab` / `Shift+Tab`** — autocomplete slash commands or switch tabs in `/help` and `/git`
- **`←` / `→`** — switch tabs in `/help` and `/git`; in `/settings`, adjust the selected value
- **`↑` / `↓`** — move through lists and the read-only Git History graph, scroll panes, or recall composer history
- **`Esc`** — close active right-side drawer, exit tile scroll focus, or dismiss autocomplete popup
- **`Ctrl+C`** — cancel active turn/tool execution or manual compaction; with an idle, empty composer, press twice within two seconds to exit

---

## Configuration & `.oval/` Directory Layout

```text
~/.oval/                                  # Global user config (override via OVAL_HOME)
├── SYSTEM_PROMPT.md                      # Global default system prompt (plain Markdown; editable via /settings)
├── settings.json                         # Model profiles (`api_key`: env var name or key, 0600), sandbox, session & UI prefs (`ui.theme`)
├── agents.json                           # Reusable global agent personas (incl. trusted `approved_tools`)
├── themes/                               # Optional custom CSS-like JSON themes (`<name>.json` with `extends`, `palette`, `overrides`)
├── documentation/                        # Auto-synced mirror of ovalcode's embedded docs (readable via `oval_docs`)
├── worktrees/                            # Managed Git worktrees (`<repo>-<hash>/<branch>`)
└── sessions/
    └── <workspace-slug>-<hash>/
        └── <timestamp>-<shortid>.jsonl   # Append-only human-readable session transcripts

<project>/
├── AGENTS.md                             # Auto-detected if present and appended to system prompt
└── .oval/                                # Optional project-local config (`oval init --project`)
    ├── SYSTEM_PROMPT.md                  # Optional project override of ~/.oval/SYSTEM_PROMPT.md
    ├── settings.json                     # Safe project overrides only
    └── agents.json                       # Project-specific personas (e.g. Godot, Rust, Go)
```

### Security Trust Boundary
Repo-local `<project>/.oval/settings.json` may come from an untrusted repository, so `internal/config` strictly ignores repo attempts to define `models` (endpoints/credentials), change `sandbox.backend` (e.g. to `"none"`), add `sandbox.ro_paths`, widen `sandbox.network`, populate `tools.host_allowlist`, populate `tools.host_make_workspaces`, override `tools.max_steps_per_turn`, or weaken `approval_policy`.

### Opt-In Host `make` (`host_make`)
For projects where you actively install binaries or run host-level `Makefile` targets (e.g. `ovalcode`, Rust, C++), add canonical workspace paths to **global** `~/.oval/settings.json`:

```json
{
  "tools": {
    "host_make_workspaces": [
      "/home/you/code/ovalcode",
      "~/code/my-rust-backend"
    ]
  }
}
```

`host_make` stays hidden and disabled everywhere else (`[]` by default). In allowlisted workspaces, it validates plain target names (`^[A-Za-z0-9][A-Za-z0-9_.-]*$`), strips known and configured API-key env vars, caps output buffering, kills its process group on timeout, and **always** requires per-call `[y]` approval with an explicit `UNSANDBOXED` host warning. (Inside other repos, `make build` / `make test` / `make clean` still work inside the sandbox via `bash`.)

---

## Project Layout & Testing

```text
ovalcode/
├── cmd/oval/           # CLI entrypoint (`oval` / `ov`)
├── internal/
│   ├── config/         # Layered .oval/ JSON loader & trust-boundary merger
│   ├── session/        # Append-only JSONL transcripts, full-text search & stats rollups
│   ├── llm/            # Streaming OpenAI-compat, Anthropic Messages & Ollama Native clients
│   ├── sandbox/        # OS-native sandbox backends (bwrap, macOS Seatbelt, opt-in host) & MockProvider
│   ├── tools/          # Sandbox-by-default registry, host allowlist & built-in tools
│   ├── git/            # Host Git repo inspection, branching, sync & worktrees
│   ├── core/           # Frontend-agnostic Engine, agent loop, event bus & compaction
│   ├── setup/          # Interactive `oval setup` Bubble Tea wizard & bubblewrap install helper
│   └── tui/            # Bubble Tea v2 tiled UI + decoupled streaming renderer
└── Makefile
```

Run the full race-checked test suite (including live `bwrap` isolation tests when running on Linux/WSL2):

```bash
make vet
make test
```
