# AGENTS.md — AI Coding Agent Guide for `ovalcode`

Welcome to **`ovalcode`** (installed CLI: `oval` and alias `ov`) — a single-binary Go personal AI coding agent harness with host-side LLM orchestration, a Bubble Tea v2 tiled TUI, and lightweight **OS-native sandboxing** (`bwrap` on Linux/WSL2, Seatbelt `sandbox-exec` on macOS, plus opt-in `--no-sandbox`).

Read this file first before making changes. Deeper engineering docs live in `docs/`:
- [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md) — System design, data flows, and Architectural Decision Records (ADRs).
- [`docs/SANDBOX.md`](docs/SANDBOX.md) — OS-native sandbox isolation (`bwrap` mount/network namespaces, macOS Seatbelt SBPL profiles, `--no-sandbox`, allowlisted read-only host toolchains, and env sanitization).
- [`docs/API_REFERENCE.md`](docs/API_REFERENCE.md) — Complete Go package APIs, external wire protocols (OpenAI-compat/OpenRouter, Anthropic, Ollama), config/JSONL schemas, and tool schemas.
- [`docs/GIT_DESIGN.md`](docs/GIT_DESIGN.md) — Local vs. remote Git security model, host SSH agent bridging, `~/.oval/worktrees/<repo>/<branch>`, per-agent `approved_tools`, and `/git` TUI drawer.
- [`docs/WEB_TOOLS.md`](docs/WEB_TOOLS.md) — Host-mediated `web_search` (LAN SearXNG + Tavily) and SSRF-protected `web_fetch` while keeping sandboxes offline (`deny_all`).
- [`docs/ROADMAP.md`](docs/ROADMAP.md) — Engineering blueprints for upcoming phases (Web Tools, headless CLI, web/WS daemon, MCP).

---

## Fast Orientation

- **Language / Toolchain**: Go `1.27.0` (`go.mod` specifies `go 1.27.0`).
- **Direct Dependencies** (keep dependency footprint minimal — only 3 direct deps!):
  - `charm.land/bubbletea/v2`, `charm.land/bubbles/v2`, `charm.land/lipgloss/v2` — TUI framework (**always import `charm.land/*/v2`**, never deprecated `github.com/charmbracelet/*` v1).
- **Git Object Format**: This repository uses **`sha256`** (`git rev-parse --show-object-format` → `sha256`) to match `origin` (`git@github.com:LukeKvamme/ovalcode.git`). Do not re-init as `sha1`.

### Standard Commands

```bash
make vet           # go vet ./...
make test          # go test -race -count=1 ./... (all internal packages + live bwrap isolation tests on Linux)
make build         # builds ./oval with version/commit/date ldflags
make install       # builds and installs ~/.local/bin/oval + symlink ~/.local/bin/ov
make clean         # removes ./oval from repo root
make deps-outdated # checks direct Go dependencies + Go toolchain for updates
make vulncheck     # runs govulncheck ./... locally
make tag-preview   # prints next Go-safe CalVer tag (v0.YYYYMM.N, UTC)
make tag           # verifies clean tree + vet/test, creates annotated v0.YYYYMM.N tag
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
   - Sandboxed tool commands run with a sanitized environment allowlist (`--clearenv` in `bwrap`; explicit env map in Seatbelt) and `~/.oval` / `~/.ssh` / `~/.aws` / `/mnt/c` completely hidden so host secrets never enter tool subprocesses.
3. **Sandbox-by-Default Tooling (Host Allowlist)**:
   - Every agent-callable tool in `internal/tools` defaults to `TargetSandbox`.
   - `Registry.Register` MUST reject any `TargetHost` tool whose name is not explicitly present in the trusted global `tools.host_allowlist` (empty by default).
   - High-impact host operations (such as `git_branch_merge`, `host_make`, and protected-branch `git_push`) MUST NEVER be blanket auto-approved via `[a] Allow for session` or `approved_tools`: they enforce `PerCallOnly` (`PerCallApprovalTool`) or stay strictly human-initiated in the TUI (e.g. force-delete `git branch -D`).
4. **Global vs. Repo `.oval/` Trust Boundary**:
   - `<repo>/.oval/settings.json` is treated as **untrusted input**.
   - `internal/config.mergeRepoSettings` MUST ignore repo-defined `models`, `sandbox.backend`, `sandbox.ro_paths`, `sandbox.network`, `tools.host_allowlist`, `tools.host_make_workspaces`, `tools.max_steps_per_turn`, and MUST NEVER allow a repo to weaken `approval_policy`.
5. **Local-LLM Resilience**:
   - Never attach a short total `http.Client.Timeout` to streaming LLM requests (local prompt prefill can take 60–180s before first token). Use `DialContext` timeout + `ResponseHeaderTimeout` + per-chunk `scanLinesWithIdleTimeout`.
   - Unknown tool names or malformed tool JSON arguments must return `tools.Result{IsError: true}` back to the model so local models can self-correct rather than aborting the turn.

---

## Package Map

| Path | Responsibility | Key Files |
|---|---|---|
| `cmd/oval` | CLI flags (`--no-sandbox`, `--sandbox-net`, `--resume-file`, `--global-dir`, `--model-id`, `--thinking`), subcommands (`setup`, `doctor`, `version`, `init`, `sessions`, `stats`), auto-init, signal teardown, `/refresh` process replacement | `main.go`, `restart.go` |
| `internal/config` | `~/.oval/` + `<repo>/.oval/` JSON config loading, trust-boundary merge, `api_key` resolution, thinking level normalization | `config.go` |
| `internal/selfdocs` | Syncs embedded `README.md` / `AGENTS.md` / `docs/*.md` into `~/.oval/documentation/` and provides jailed list/read/search | `selfdocs.go` |
| `internal/session` | Append-only JSONL store, crash-tolerant replay, full-text search summaries, cumulative project/sandbox/model stats | `session.go`, `stats.go` |
| `internal/llm` | Unified streaming `Provider` & `ModelDiscoverer` across OpenAI-compat/OpenRouter, Anthropic Messages, Ollama Native | `types.go`, `http.go`, `openai_compat.go`, `anthropic.go`, `ollama.go` |
| `internal/sandbox` | OS-native `Provider`/`Instance`: Linux/WSL2 `bwrap`, macOS Seatbelt `sandbox-exec`, opt-in `--no-sandbox` host backend, `MockProvider` | `sandbox.go`, `bwrap.go`, `seatbelt.go`, `host.go`, `mock.go` |
| `internal/tools` | Sandbox-default `Registry`, host allowlist guard, output truncation, workspace escape check, 6 sandbox tools + 12 audited host Git tools + `oval_docs` + per-call-approved `host_make` | `registry.go`, `builtins.go`, `git_tools.go`, `host_make.go`, `docs_tool.go` |
| `internal/git` | Host Git inspection, diff/stage/commit/sync, local branches (`branch.go`), worktrees & `git merge-tree` conflict checks | `git.go`, `ops.go`, `branch.go`, `worktree.go` |
| `internal/core` | Frontend-agnostic `Engine`, agent tool loop, lossless event bus, multi-provider model discovery, compaction, live session/worktree switching, settings persistence | `engine.go`, `events.go`, `git.go` |
| `internal/setup` | Bubble Tea v2 interactive `oval setup` wizard + optional `bubblewrap` install via `tea.ExecProcess` | `setup.go`, `provision.go` |
| `internal/version` | Build metadata (`-ldflags` + `runtime/debug.ReadBuildInfo`), compiled Go deps, and host `git`/`bwrap` checks | `version.go` |
| `internal/tui` | Bubble Tea v2 tiled UI (Chat + Thinking/Tools/Help/Models/Sessions/Settings/Git right rail, predictive `/` popup, decoupled renderer, themes, telemetry footer) | `model.go`, `renderer.go`, `git_panel.go`, `theme.go`, `styles.go` |

---

## Coding & Testing Conventions

- **Testability**: Every external boundary is mocked in unit tests (`httptest.NewServer` for all 3 LLM dialects, `sandbox.MockProvider` for `tools`/`core`/`setup`, `stubEngine` implementing `tui.EngineClient` for `tui`), and `internal/sandbox` also runs live `bwrap` isolation tests automatically on Linux hosts where `bwrap` is usable. All tests must pass under `go test -race -count=1 ./...`.
- **Lip Gloss v2 Sizing**: In Lip Gloss v2 (`charm.land/lipgloss/v2`), `Style.Width(w)` and `Style.Height(h)` specify **outer dimensions including border and padding** (unlike v1). Always wrap prose via Lip Gloss `.Width(innerW)` before inserting into `viewport.Model` (do not rely on `viewport.SoftWrap`, which hard-breaks mid-word).
- **Zero TUI Flicker**: Keep header and footer locked to `MaxHeight(1)`, never rebuild `viewport.SetContent` on `spinner.TickMsg`, and never auto-expand/collapse tool cards mid-turn.
- **No Raw Secrets in Logs/Output**: Never echo raw API keys to stdout, stderr, or JSONL transcripts; use `config.MaskSecret` or `ModelProfile.APIKeySource()`.
- **Documentation Maintenance Rule (Single Source of Truth)**:
  - `README.md`, `AGENTS.md`, and `docs/*.md` in this repository are embedded directly into the `oval` binary via `docsembed.go` (`//go:embed`) and automatically synced into `~/.oval/documentation/` whenever `oval` runs (powering the `oval_docs` self-documentation tool).
  - Never manually edit `~/.oval/documentation/` to document code changes — always update `README.md`, `AGENTS.md`, and/or `docs/*.md` inside this repository in the same commit whenever you add or change CLI flags, slash commands, settings, tools, or architecture.
  - `make test` enforces a doc-drift check verifying all registered built-in tools are documented in `docs/API_REFERENCE.md`.
