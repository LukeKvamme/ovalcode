# AGENTS.md — AI Coding Agent Guide for `ovalcode`

Welcome to **`ovalcode`** (installed CLI: `oval` and alias `ov`) — a single-binary Go personal AI coding agent harness with host-side LLM orchestration, a Bubble Tea v2 tiled TUI, and Docker Sandboxes (SBX) microVM isolation.

Read this file first before making changes. Deeper engineering docs live in `docs/`:
- [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md) — System design, data flows, Architectural Decision Records (ADRs), and live `sbx` quirks.
- [`docs/API_REFERENCE.md`](docs/API_REFERENCE.md) — Complete Go package APIs, external wire protocols (Docker SBX, OpenAI-compat/OpenRouter, Anthropic, Ollama), config/JSONL schemas, and tool schemas.
- [`docs/GIT_DESIGN.md`](docs/GIT_DESIGN.md) — Local vs. remote Git security model, host SSH agent bridging, `~/.oval/worktrees/<repo>/<branch>`, bundle-synced Clone Mode microVMs, per-agent `approved_tools`, and `/git` TUI drawer.
- [`docs/SANDBOX_KITS.md`](docs/SANDBOX_KITS.md) — Trusted global-only kit selection, opt-in toolchain profiles, verified CLI-create/SDK-attach feasibility, build-time smoke tests, and scoped egress.
- [`docs/WEB_TOOLS.md`](docs/WEB_TOOLS.md) — Host-mediated `web_search` (LAN SearXNG + Tavily) and SSRF-protected `web_fetch` while keeping microVMs `deny-all`.
- [`docs/ROADMAP.md`](docs/ROADMAP.md) — Step-by-step engineering blueprints for Phase 2 (Git, Clone Mode, Worktrees, Kits, Web Tools) and Phase 3 (headless CLI, web/WS daemon, in-VM worker, MCP).

---

## Fast Orientation

- **Language / Toolchain**: Go `1.27.0` (`go.mod` specifies `go 1.27.0`, required by `github.com/docker/sandbox-sdk/go`).
- **Direct Dependencies** (keep dependency footprint minimal!):
  - `github.com/docker/sandbox-sdk/go` — Docker Sandboxes local/cloud API SDK
  - `charm.land/bubbletea/v2`, `charm.land/bubbles/v2`, `charm.land/lipgloss/v2` — TUI framework (**always import `charm.land/*/v2`**, never deprecated `github.com/charmbracelet/*` v1).
- **Git Object Format**: This repository uses **`sha256`** (`git rev-parse --show-object-format` → `sha256`) to match `origin` (`git@github.com:LukeKvamme/ovalcode.git`). Do not re-init as `sha1`.

### Standard Commands

```bash
make vet           # go vet ./...
make test          # go test -race -count=1 ./... (all 11 internal packages; uses MockProvider)
make build         # builds ./oval with version/commit/date ldflags
make install       # builds and installs ~/.local/bin/oval + symlink ~/.local/bin/ov
make clean         # removes ./oval from repo root
make deps-outdated # checks direct Go dependencies + Go toolchain for updates
make vulncheck     # runs govulncheck ./... locally
make tag-preview   # prints next Go-safe CalVer tag (v0.YYYYMM.N, UTC)
make tag           # verifies clean tree + vet/test, creates annotated v0.YYYYMM.N tag

# Opt-in live integration test against local Docker Sandboxes daemon (requires sbx + KVM):
OVAL_LIVE_SBX=1 go test -v -run TestLiveSDKSandbox ./internal/sandbox/...
```

Always run `make vet && make test` before committing, and `make install` (followed by `rm -f ./oval` or `make clean`) when validating live CLI/TUI changes.

---

## Non-Negotiable Security & Architectural Invariants

Do **not** violate these invariants when adding features or refactoring:

1. **Strict Frontend ↔ Core Decoupling**:
   - `internal/core`, `internal/config`, `internal/session`, `internal/llm`, `internal/sandbox`, `internal/tools`, and `internal/git` must have **zero** imports of `bubbletea`, `bubbles`, `lipgloss`, or terminal/ANSI packages.
   - All UI frontends (TUI today; CLI/web/RPC tomorrow) must interact with `core.Engine` exclusively through its typed command methods and outbound `Events() <-chan core.Event`.
2. **Host-Side Credentials & Inference Only**:
   - LLM API keys (`~/.oval/settings.json` mode `0600` or host env vars) and HTTP connections to cloud/local LLM endpoints stay **strictly on the host**.
   - Always pass `dockersbx.WithoutSpecAutomaticBinding()` when creating sandboxes so Docker account secrets are never auto-bound into the microVM.
3. **Sandbox-by-Default Tooling (Host Allowlist)**:
   - Every agent-callable tool in `internal/tools` defaults to `TargetSandbox`.
   - `Registry.Register` MUST reject any `TargetHost` tool whose name is not explicitly present in the trusted global `tools.host_allowlist` (empty in MVP).
   - High-impact host lifecycle operations (such as `git_branch_merge`, protected-branch `git_push`, `sbx daemon restart`, repo-wide exit cleanup, and future Phase 2B Clone Mode merges) MUST NEVER be blanket auto-approved via `[a] Allow for session` or `approved_tools`: they enforce `PerCallOnly` (`PerCallApprovalTool`) or stay strictly human-initiated in the TUI (e.g. force-delete `git branch -D`, confirmed `/sbx restart-daemon`, explicit 504/500 recovery choices, and `/quit` / `/exit` / confirmed double-`Ctrl+C`). Repo cleanup must be scoped to the current repo and prompt when another ovalcode process may share it. Daemon restart, sandbox reset, inventory, and targeted-stop methods on `core.Engine` / `sandbox.Provider` must never be registered as agent tools. `Ensure` must never implicitly delete a failed persistent workload; only explicit human-initiated `Reset` may recreate it.
4. **Global vs. Repo `.oval/` Trust Boundary**:
   - `<repo>/.oval/settings.json` is treated as **untrusted input**.
   - `internal/config.mergeRepoSettings` MUST ignore repo-defined `models`, `sandbox.kit`, `sandbox.features`, `sandbox.network`, `sandbox.socket_path`, `tools.host_allowlist`, and MUST NEVER allow a repo to weaken `approval_policy` or exceed global `cpus`/`memory_mib` caps. Kit selection and any associated source build require explicit trusted global configuration and user initiation.
5. **Local-LLM Resilience**:
   - Never attach a short total `http.Client.Timeout` to streaming LLM requests (local prompt prefill can take 60–180s before first token). Use `DialContext` timeout + `ResponseHeaderTimeout` + per-chunk `scanLinesWithIdleTimeout`.
   - Unknown tool names or malformed tool JSON arguments must return `tools.Result{IsError: true}` back to the model so local models can self-correct rather than aborting the turn.
6. **Lossless Event Delivery & Render Ownership**:
   - `Engine.emit` must never silently drop token or control events. Backlogged adjacent deltas may coalesce, but their bytes and control-event ordering must remain lossless.
   - In async TUI mode, `streamPipeline` owns entry text and `turnActive`; Bubble Tea owns layout, theme, selection, and telemetry. Do not read `App.entries` or selection state from render goroutines.
   - Start pipeline workers from `App.Init`, not before `prog.Run`: Bubble Tea v2 `Program.Send` blocks before startup. Keep sends ordered and rely on the program context for teardown cancellation.
   - All streaming viewports use `SoftWrap = false`; every pane line must fit its viewport so mouse selection retains one screen row per document line.

---

## Package Map

| Path | Responsibility | Key Files |
|---|---|---|
| `cmd/oval` | CLI flags, subcommands (`setup`, `doctor`, `init`, `sessions`, `stats`), auto-init, signal teardown | `main.go` |
| `internal/config` | `~/.oval/` + `<repo>/.oval/` JSON config loading, trust-boundary merge, `api_key` resolution, thinking level normalization | `config.go` |
| `internal/selfdocs` | Syncs embedded `README.md` / `AGENTS.md` / `docs/*.md` into `~/.oval/documentation/` and provides jailed list/read/search | `selfdocs.go` |
| `internal/session` | Append-only JSONL store, crash-tolerant replay, full-text search summaries, cumulative project/sandbox/model stats | `session.go`, `stats.go` |
| `internal/llm` | Unified streaming `Provider` & `ModelDiscoverer` across OpenAI-compat/OpenRouter, Anthropic Messages, Ollama Native | `types.go`, `http.go`, `openai_compat.go`, `anthropic.go`, `ollama.go` |
| `internal/sandbox` | `Provider`, `Instance`, `WorkspaceStrategy` (`DirectStrategy`, Phase 2 `CloneStrategy` seam), Go SDK wrapper, trusted kit/hybrid provisioning, bounded start recovery, JSON inventory, host KVM/policy diagnostics, `MockProvider` | `sandbox.go`, `sdk.go`, `hybrid.go`, `kits.go`, `manifest.go`, `warm.go`, `recovery.go`, `inventory.go`, `mock.go` |
| `internal/tools` | Sandbox-default `Registry`, host allowlist guard, output truncation, workspace escape check, 6 built-in tools | `registry.go`, `builtins.go` |
| `internal/git` | Host Git inspection, diff/stage/commit/sync, local branches (`branch.go`), worktrees & `git merge-tree` conflict checks | `git.go`, `ops.go`, `branch.go`, `worktree.go` |
| `internal/core` | Frontend-agnostic `Engine`, agent tool loop, lossless coalescing event bus, multi-provider model discovery, compaction, live session/worktree switching, repo-aware exit cleanup, settings persistence | `engine.go`, `events.go`, `git.go`, `exit.go`, `exit_process.go` |
| `internal/setup` | Bubble Tea v2 interactive `oval setup` wizard + OS-aware `sbx`/KVM/policy provisioning via `tea.ExecProcess` | `setup.go`, `provision.go` |
| `internal/version` | Build metadata (`-ldflags` + `runtime/debug.ReadBuildInfo`), compiled Go deps, and host `git`/`sbx` version checks | `version.go` |
| `internal/tui` | Bubble Tea v2 tiled UI plus decoupled lossless ingestion, single-flight background rendering, revision-based entry cache, SBX recovery and repo-exit prompts | `model.go`, `renderer.go`, `selection.go`, `sandbox_recovery.go`, `exit.go`, `styles.go` |

---

## Coding & Testing Conventions

- **Testability**: Every external boundary is mocked in unit tests (`httptest.NewServer` for all 3 LLM dialects, `sandbox.MockProvider` for `tools`/`core`/`setup`, `stubEngine` implementing `tui.EngineClient` for `tui`). All tests must pass under `go test -race -count=1 ./...`.
- **Lip Gloss v2 Sizing**: In Lip Gloss v2 (`charm.land/lipgloss/v2`), `Style.Width(w)` and `Style.Height(h)` specify **outer dimensions including border and padding** (unlike v1). Always wrap prose via Lip Gloss `.Width(innerW)` before inserting into `viewport.Model` (do not rely on `viewport.SoftWrap`, which hard-breaks mid-word).
- **Zero TUI Flicker**: Keep header and footer locked to `MaxHeight(1)`, never rebuild `viewport.SetContent` on `spinner.TickMsg`, and never auto-expand/collapse tool cards mid-turn. During live streaming, render off the Bubble Tea thread and coalesce frames; do not parse Markdown per token in `Update()`.
- **Render Cache & Selection**: Validate finalized entry cache blocks by entry revision, not by hashing all text every frame. Clear the cache on `resetGen` changes. While dragging a selection, defer only that pane's repaint and repaint it on release; raw ingestion remains lossless.
- **No Raw Secrets in Logs/Output**: Never echo raw API keys to stdout, stderr, or JSONL transcripts; use `config.MaskSecret` or `ModelProfile.APIKeySource()`.
- **Documentation Maintenance Rule (Single Source of Truth)**:
  - `README.md`, `AGENTS.md`, and `docs/*.md` in this repository are embedded directly into the `oval` binary via `docsembed.go` (`//go:embed`) and automatically synced into `~/.oval/documentation/` whenever `oval` runs (powering the `oval_docs` self-documentation tool).
  - Never manually edit `~/.oval/documentation/` to document code changes — always update `README.md`, `AGENTS.md`, and/or `docs/*.md` inside this repository in the same commit whenever you add or change CLI flags, slash commands, settings, tools, or architecture.
  - `make test` enforces a doc-drift check verifying all registered built-in tools are documented in `docs/API_REFERENCE.md`.
