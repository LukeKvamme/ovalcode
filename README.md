# ovalcode (`oval` / `ov`)

A personal, single-binary Go AI coding agent harness with a tiled Bubble Tea terminal UI, host-side multi-provider LLM orchestration (local and cloud), and hypervisor-level **Docker Sandboxes (SBX)** microVM isolation.

> **Status**: Phase 1 (**Direct Mode MVP**) and **Phase 2A** (host Git service, `approved_tools`, workspace branching, `/git` drawer, interactive approvals) are complete and working end-to-end, along with the full TUI ergonomics backlog (embedded self-docs, `/copy` + highlight-to-copy, semantic themes + rich Markdown/Mermaid). Next on the roadmap: Phase 2B (**bundle-synced Clone Mode** + automated diff/merge review), 2D (trusted opt-in kits), and 2E (host-mediated web tools) — see [`docs/ROADMAP.md`](docs/ROADMAP.md).

### Engineering Docs (for Developers & AI Agents)
- [`AGENTS.md`](AGENTS.md) — Fast onboarding, build/test commands, non-negotiable security invariants, and package map.
- [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md) — System topology, runtime data flows, Architectural Decision Records (ADRs), and live `sbx` quirks.
- [`docs/API_REFERENCE.md`](docs/API_REFERENCE.md) — Internal Go package APIs, external wire protocols (Docker SBX, OpenAI-compat/OpenRouter, Anthropic, Ollama), and config/JSONL/tool schemas.
- [`docs/GIT_DESIGN.md`](docs/GIT_DESIGN.md) — Local vs. remote Git architecture, host SSH agent bridging, `~/.oval/worktrees/<repo>/<branch>`, bundle-synced Clone Mode, `approved_tools`, and `/git` drawer spec.
- [`docs/SANDBOX_KITS.md`](docs/SANDBOX_KITS.md) — Trusted global-only kit selection, opt-in toolchains, verified CLI-create/SDK-attach feasibility, and scoped egress.
- [`docs/WEB_TOOLS.md`](docs/WEB_TOOLS.md) — Host-mediated `web_search` (LAN SearXNG + Tavily) and SSRF-safe `web_fetch` design.
- [`docs/ROADMAP.md`](docs/ROADMAP.md) — File-level engineering blueprints for Phase 2 (Git, Clone Mode, Worktrees, Kits, Web Tools) and Phase 3 (headless CLI, web/WS daemon, in-VM worker, MCP).

---

## Why `ovalcode`?

- **Host-side credentials & inference**: All API keys (`~/.oval/settings.json` or host env vars) and connections to cloud APIs or local/LAN inference servers stay strictly on the host. Neither secrets nor inference endpoints are exposed inside the sandbox VM.
- **Hypervisor microVM isolation**: Agent tools execute inside a lightweight Linux microVM via the official Docker Sandboxes Go SDK (`github.com/docker/sandbox-sdk/go`), with its own kernel, isolated Docker daemon, and default `deny-all` outbound network egress.
- **Sandbox-by-default tooling**: Every tool runs inside the microVM unless explicitly placed on a global host-tool allowlist (empty by default).
- **First-class local & cloud LLMs**: Built-in streaming support for **OpenAI-compatible** servers (`llama-server`, `vLLM`, `oMLX`, LM Studio, Docker Model Runner, OpenRouter, OpenAI), **Anthropic Messages**, and **Ollama Native** (`num_ctx`, `keep_alive`, model discovery), with local-inference-friendly timeouts and malformed tool-call self-correction.
- **Frontend-agnostic core**: `internal/core` communicates strictly through typed commands and events with zero Bubble Tea dependencies, making it straightforward to add headless CLI, web, or RPC frontends later.
- **Lossless high-rate streaming**: a coalescing core event queue and decoupled TUI render pipeline batch token bursts into background frames without dropping or reordering output. Finalized Markdown entries are cached by revision, and mouse-drag selection temporarily freezes only the selected pane while raw text continues arriving losslessly.
- **Human-readable JSONL history & cost tracking**: Every session is stored as crash-safe append-only `.jsonl` under `~/.oval/sessions/`, powering full-text session search, live hot-switching, auto-resume, and cumulative token/cache/cost/TTFT/TPS telemetry.

---

## Requirements

- **Go**: `1.27+` (or Go `1.26+` with `GOTOOLCHAIN=auto`)
- **Git**: for workspace inspection (and Phase 2 Clone Mode)
- **Docker Sandboxes (`sbx`)**: standalone `sbx` CLI `v0.56.0+` (Docker Desktop is **not** required)
  - **Linux / WSL2**: `/dev/kvm` available (nested virtualization enabled in WSL2) and user in the `kvm` group
  - **macOS**: macOS 14+ (Apple Silicon)
  - **Windows**: Windows 11 x64 with Windows Hypervisor Platform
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

Once tagged releases are published, you can also install via Go directly:

```bash
go install github.com/LukeKvamme/ovalcode/cmd/oval@latest
```

### 2. Run the Interactive Setup Wizard

```bash
oval setup
```

The wizard walks you through:
1. Choosing a default LLM provider (Ollama, Local OpenAI-Compatible, OpenRouter, Anthropic, OpenAI, or Custom LAN/Tailscale endpoint).
2. Detecting existing API key env vars (like `OPENROUTER_API_KEY`) or letting you paste a key directly into `~/.oval/settings.json` (`0600`), plus a live filterable **Default Model** picker.
3. Setting sandbox defaults (`persist` vs `ephemeral`, `deny_all` vs `allow_all`, kit).
4. Checking KVM, `sbx`, local policy, and `sandboxd` — press **`i`** on Step 4 to run guided `sbx` / KVM / `sbx policy init` setup interactively (or jump straight to sandbox checks anytime with `ov setup --sandbox`).

### 3. Verify & Launch

```bash
ov doctor            # Verify config, LLM, KVM, sbx CLI, policy, and sandboxd
cd ~/your-project
ov                   # Launch the TUI in the current directory
```

---

## CLI Usage

```text
oval [flags] [workspace]        Launch TUI in current directory (auto-initializes ~/.oval/)
oval setup [--sandbox]          Interactive onboarding wizard & guided SBX/KVM provisioning
oval doctor [--verbose]         Check versions, config, LLM endpoint, git, KVM, sbx CLI, and daemon
oval version [--verbose|--json] Print ovalcode version, compiled Go modules, and host tool versions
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
| `-m`, `--model <profile>` | Override the default model profile for this run |
| `-a`, `--agent <name>` | Override the agent persona from `.oval/agents.json` |
| `-w`, `--workspace <dir>` | Target workspace directory (default `.`) |
| `--mode <direct\|clone>` | Sandbox workspace mode (`direct` in Phase 1; `clone` in Phase 2) |
| `--ephemeral` | Delete the workspace microVM on exit instead of stopping/persisting it |
| `--reset-sandbox` | Delete and recreate a fresh workspace microVM on startup |

---

## In-TUI Commands & Keybindings

Typing **`/`** opens a live predictive command popup directly above the composer (`Tab` autocompletes, `↑`/`↓` + `Enter` runs).

### Slash Commands

| Command | Action |
|---|---|
| `/model [name]` | Open the right-side multi-provider **Model Picker** (queries cloud APIs & local servers in parallel). `Enter` swaps for the current session; `Ctrl+D` swaps and saves as default. |
| `/effort [lvl]` or `/thinking [lvl]` | Change thinking/effort level (`auto`, `off`, `low`, `medium`, `high`, `max`) with a live option popup. |
| `/sessions [query]` or `/resume` | Open the right-side full-text searchable **Session Picker** and hot-switch sessions without restarting the sandbox. |
| `/git [changes\|sync\|branches\|worktrees]` | Open the right-side tabbed **Git** panel: **Changes** (stage/unstage, colored diff, discard, commit + `Ctrl+G` AI commit message draft, or `i` to `git init`), **Sync** (host `fetch --prune`, `pull --ff-only`, confirmed `push` using host SSH), **Branches** (in-place switch preserving session/sandbox, worktree jump prompt, create, branch diff `d`, dry-run merge `m`, safe/force delete `D`), and **Worktrees** (create/switch/merge-check/remove under `~/.oval/worktrees/`). |
| `/settings` (or `/set`) | Open the flat right-side **Settings** panel to toggle auto-resume, auto-compact threshold, Thinking/Tools side tiles, default effort, sandbox lifecycle, default model, agent persona, and edit global/repo `SYSTEM_PROMPT.md` in `$EDITOR` (persisted & hot-reloaded immediately). |
| `/stats` | View cumulative **This Session**, **This Project / Sandbox**, **All Projects (Global)**, and **By Model** token, cache %, and `$` cost totals. |
| `/sbx [status\|warm\|reset\|stop\|restart-daemon]` (alias `/sandbox`) | Inspect, warm dependency caches, recreate, or stop the workspace microVM; restart the host `sbx` daemon with explicit confirmation. |
| `/copy [code\|all]` | Copy all assistant output since your last prompt (`code` = last fenced code block, `all` = full session transcript). Dragging with the mouse inside Chat, Thinking, Tools, or Help also auto-copies on release. |
| `/compact [N%\|off]` | Summarize older turns now, or set an automatic compaction threshold checked at turn and tool-batch boundaries (e.g. `/compact 70%`, `/compact off`). |
| `/new` (or `/clear`) | Start a fresh JSONL session while keeping the sandbox running. |
| `/help` | Toggle the right-side tabbed guide (**Commands**, **Keys**, **Status**, **Stats**). |
| `/quit` (or `/exit`) | Clean up running SBXs associated with the current repo and exit; shared-process targets prompt first. |

### SBX Start Recovery

If a workspace switch times out with an HTTP 504 or fails with an HTTP 500, the TUI shows a recovery popup instead of discarding the current session:

- **`r` — Poll & retry**: checks whether the original start finished in the background, then retries a stopped VM with a bounded backoff. Never deletes a failed persistent VM.
- **`d` — Restart `sbx` daemon & retry**: restarts the host daemon and retries the switch. **This stops all local sandboxes.** If the target still fails, ovalcode attempts to restore the previous workspace.
- **`x` — Recreate target sandbox**: deletes and recreates only the target workspace microVM. Direct Mode host files are not deleted; only in-VM state is reset.
- **`Esc` — Cancel**: stay in the current workspace.

`/sbx restart-daemon` (and `/sandbox restart-daemon`) provides the same daemon restart outside the popup, behind a `[y/N]` confirmation. Startup sandbox-start failures print equivalent recovery commands, including `oval --reset-sandbox`. Ordinary `Ensure` never deletes a failed persistent VM; if an explicit reset fails after removing the old VM, ovalcode revalidates inventory and marks the stale handle unavailable instead of reporting cached running state.

### Repo-Wide Exit Cleanup

`/quit`, `/exit`, and the confirmed double-`Ctrl+C` exit use `sbx ls --format json` to find **running `ovalcode-` SBXs whose host workspace belongs to the current Git repo** (main checkout, linked worktrees, and ovalcode-managed worktree paths). Unrelated SBXs and nested independent Git repos are excluded.

- With no other ovalcode process detected, cleanup proceeds immediately. The current persistent SBX is stopped; the current ephemeral SBX is deleted. Other discovered SBXs are **stopped, not deleted**, because daemon inventory does not record their ovalcode lifecycle.
- If another ovalcode process may share the repo, or process ownership cannot be verified, a prompt lists the affected SBXs. `Esc` cancels and leaves ovalcode running.
- If inventory inspection fails, the prompt requires explicit approval for current-only cleanup; ovalcode never guesses at repo ownership.
- Stop failures and skipped unapproved targets are reported. Custom socket configurations cannot use CLI inventory, so cleanup is limited to the known active SBX with a warning. Use `sbx ls` to verify remaining workloads.

### Keybindings

- **`Enter`** / **`Shift+Enter`** (or `Ctrl+J`) — send prompt / insert newline
- **`Ctrl+O`** — toggle compact (1-line + `#ms`) ↔ expanded tool output (inside the **Tools** side tile when open, or inline in chat when closed)
- **Mouse wheel** — scroll whichever pane your cursor hovers over (Chat, Thinking, Tools, Help, Models, Sessions)
- **`F2`** (or click a side tile) — cycle keyboard scroll focus (`Chat ↔ Thinking ↔ Tools`); **`Alt+↑`/`↓`/`PgUp`/`PgDn`** scrolls the active side tile without leaving the composer
- **`Tab` / `Shift+Tab`** — autocomplete slash commands or switch tabs in `/help`
- **`Esc`** — close active right-side drawer, exit tile scroll focus, or dismiss autocomplete popup
- **`Ctrl+C`** — cancel active turn/tool execution or manual compaction; with an idle, empty composer, press twice within two seconds to run repo-wide exit cleanup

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
Repo-local `<project>/.oval/settings.json` may come from an untrusted repository, so `internal/config` strictly ignores repo attempts to define `models` (endpoints/credentials), select `sandbox.kit`, widen `sandbox.network`, change `sandbox.socket_path`, populate `tools.host_allowlist`, or weaken `approval_policy`.

### Understanding the Three Persistence Layers
1. **Your project files** (`~/your-project`) — live on your host (mounted into the VM in Direct Mode); never deleted by `oval`.
2. **Agent session history & stats** (`~/.oval/sessions/*.jsonl`) — always persisted on your host across runs (`ov -c`, `/sessions`, `ov stats`).
3. **Sandbox microVM lifecycle** (`persist` vs `ephemeral`) — controls only the microVM's own Linux disk (installed packages, Go/Cargo/pip/npm caches, in-VM Docker images). `persist` stops the VM on exit to keep caches warm; `ephemeral` deletes the VM on exit for a clean slate every run.

---

## Project Layout & Testing

```text
ovalcode/
├── cmd/oval/           # CLI entrypoint (`oval` / `ov`)
├── internal/
│   ├── config/         # Layered .oval/ JSON loader & trust-boundary merger
│   ├── session/        # Append-only JSONL transcripts, full-text search & stats rollups
│   ├── llm/            # Streaming OpenAI-compat, Anthropic Messages & Ollama Native clients
│   ├── sandbox/        # Docker Sandboxes Go SDK provider, workspace strategies & MockProvider
│   ├── tools/          # Sandbox-by-default registry, host allowlist & 6 built-in tools
│   ├── git/            # Host Git repo inspection (Phase 2: clone fetch/diff/merge)
│   ├── core/           # Frontend-agnostic Engine, agent loop, event bus & compaction
│   ├── setup/          # Interactive `oval setup` Bubble Tea wizard & SBX/KVM provisioning
│   └── tui/            # Bubble Tea v2 tiled UI + decoupled streaming renderer
├── Makefile
└── architecture-overview.md
```

Run the full race-checked test suite (uses `sandbox.MockProvider`, no live VM needed):

```bash
make vet
make test
```

To run the opt-in live integration test against your local Docker Sandboxes daemon:

```bash
OVAL_LIVE_SBX=1 go test -v -run TestLiveSDKSandbox ./internal/sandbox/...
```
