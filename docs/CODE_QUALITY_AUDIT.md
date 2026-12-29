# Code Quality & Maintainability Audit

## Scope and revision

This document records a read-only audit of coupling, cohesion, test baseline, and documentation drift for `ovalcode`.

The findings in this revision were verified against **`main` at `0aa46fc`** (`feat: add /refresh restart and allowlisted host_make tool`).

An earlier review also examined `feat/ui-enhancements` at `e860646`. That branch splits the TUI into focused files and fixes several UI issues. Those changes are **not present on `main`** and are not treated as completed work in this document. Core engine, configuration, tool, and Git files are identical between `0aa46fc` and `e860646` for the reviewed areas.

No source files were changed by the audit. This document is the only audit artifact.

## Executive summary

The repository has a sound architectural foundation and a passing vet and race-test baseline. The package dependency graph is acyclic, the direct dependency footprint is small, and the reviewed core packages do not import terminal UI frameworks.

The repository does not yet have uniformly high cohesion and low coupling. The principal maintainability risks are:

1. `internal/core/engine.go` combines too many responsibilities.
2. `internal/tui/model.go` on `main` is a 3,903-line controller and renderer monolith.
3. The TUI `EngineClient` interface has 57 methods and exposes concrete infrastructure types.
4. Workspace startup and switching duplicate important orchestration logic.
5. Settings updates and LLM request handling are repeated across engine methods.
6. Production and test-only renderer paths add unnecessary behavioral complexity.
7. Configuration and tool registration are broader than necessary.

The documentation is substantially aligned with the architecture, but concrete drift remains in the API reference, README command list, worktree path descriptions, and backlog status.

## Verification

The following commands passed on `main` at `0aa46fc`:

- `make vet`
- `make test` — `go test -race -count=1 ./...`

Additional read-only checks confirmed:

- `go list` found no package import cycles.
- The reviewed core packages do not import Bubble Tea, Bubbles, Lip Gloss, or terminal packages.
- `go.mod` has three direct dependencies, all Charm v2 modules.
- The working tree was clean before this document was added.

Test coverage was also measured on `feat/ui-enhancements` at `e860646`; all packages passed, with statement coverage ranging from 54.4% for `internal/setup` to 83.8% for `internal/selfdocs`. Coverage is a baseline signal, not proof of correctness.

### Known test limitation

`internal/tui/selection_wrap_test.go` explicitly skips a known over-wide coordinate-mapping defect. `docs/ROADMAP.md` also records this issue. The passing suite therefore does not imply that every known behavior is correct.

## Strengths to preserve

- `internal/config`, `internal/session`, `internal/git`, `internal/llm`, and `internal/sandbox` have clear top-level responsibilities.
- `internal/tools/registry.go` centralizes tool registration, execution targets, host allowlist checks, and approval interfaces.
- `internal/core/events.go` provides a typed event boundary instead of exposing all engine internals directly.
- The renderer separates streaming ingestion, background rendering, and Bubble Tea updates.
- The project has a small direct dependency footprint and useful package-level unit tests.

These boundaries should be preserved during refactoring. Improving maintainability should not require weakening the frontend/core or host/sandbox trust boundaries.

## Findings

### 1. High — `Engine` has too many responsibilities

**Evidence:** `internal/core/engine.go` is 2,644 lines. `Engine` coordinates LLM provider creation and model switching, model discovery, agent switching, configuration persistence, session creation and replay, sandbox lifecycle, tool registration and execution, approvals, conversation turns, compaction, prompt construction, event queuing, shutdown, session statistics, and token estimation. `internal/core/git.go` adds another 471 lines, including most Git methods and `SwitchWorkspace`.

**Impact:** Changes to one subsystem require understanding and testing a large coordination type. New features can easily be added to `Engine` instead of a focused component.

**Recommended direction:** Keep `Engine` as a facade, but delegate to focused components such as:

- `TurnRunner`
- `SessionManager`
- `SandboxManager`
- `ModelManager`
- `SettingsService`
- `EventBus`
- `WorkspaceManager`

Extract the shared workspace startup and switching workflow first.

### 2. High — the TUI is a large coordination object on `main`

**Evidence:** `internal/tui/model.go` on `main` is 3,903 lines. `App` state includes chat entries, telemetry, composer state, model picker state, settings state, session picker state, Git state, approvals, rendering state, selection state, clipboard state, and restart state. `Update` begins at `internal/tui/model.go:469`, and slash handling begins at line 1589.

Other large files include:

- `internal/tui/renderer.go`: 1,286 lines
- `internal/tui/git_panel.go`: 1,252 lines
- `internal/setup/setup.go`: 1,366 lines
- `internal/tui/markdown.go`: 1,098 lines
- `internal/tui/mermaid.go`: 1,794 lines

Large specialized renderer files are not automatically defective. The larger concern is that feature controllers share one large mutable `App`.

**Impact:** Input routing, feature state, rendering, and telemetry are tightly coupled. A change to one panel can affect unrelated update and layout behavior.

**Recommended direction:** Introduce focused controllers or state objects for Git, model selection, sessions, settings, chat, and rendering. Keep `App` as a smaller composition and routing layer.

The later `feat/ui-enhancements` branch already performs part of this file split. Its remaining value is reducing shared mutable state and separating behavior from rendering, not merely reducing file lengths.

### 3. High — `EngineClient` is not a narrow frontend contract

**Evidence:** `internal/tui/model.go:30-90` defines 57 methods. The interface exposes concrete types from `config`, `git`, `llm`, `sandbox`, `session`, and `core`. It also exposes `Config() *config.Resolved`, which returns the engine’s mutable resolved configuration through `internal/core/engine.go:207`.

**Impact:** The TUI is coupled to nearly every subsystem. Test doubles must implement a very large surface, and immutable frontend snapshots are difficult to guarantee.

**Recommended direction:**

- Split the interface into smaller capability interfaces.
- Return frontend-oriented DTOs or immutable snapshots.
- Avoid exposing mutable resolved configuration to the frontend.
- Keep `*core.Engine` as the production adapter.

The intended command-and-event boundary should remain the architectural guide; exposing a configuration pointer weakens that boundary.

### 4. High — workspace startup and switching duplicate orchestration

**Evidence:** `SwitchWorkspace` in `internal/core/git.go:47-212` duplicates much of `Start` in `internal/core/engine.go:211-373`: configuration loading, Git inspection, sandbox setup, session creation, cleanup, and event emission.

**Impact:** The two lifecycle paths can drift. A fix to sandbox cleanup, session replay, or configuration trust handling may need to be applied twice.

**Recommended direction:** Extract one workspace activation workflow used by both startup and switching. Keep lifecycle-specific policy at the caller.

### 5. Medium — settings and runtime transitions are duplicated

Methods in `internal/core/engine.go` independently perform similar load-modify-save sequences:

- `SetAutoResume`
- `SetAutoCompactPercent`
- `SetUIPrefs`
- `SetUITheme`
- `SetSandboxNetwork`
- `saveDefaults`

The LLM request paths also differ between normal turns, compaction, and `GitGenerateCommitMessage` in `internal/core/git.go:285-333`.

**Impact:** Persistence and streaming behavior can diverge between callers.

**Recommended direction:** Centralize settings updates and common LLM request handling behind focused services. Preserve operation-specific validation and approval policy.

### 6. Medium — production and test-only renderer paths add complexity

**Evidence:** The renderer contains explicit compatibility machinery for tests:

- `syncFromLegacyEntries` in `internal/tui/renderer.go:1009-1064`
- `mirrorSyncCacheMetadata` in `internal/tui/model.go:2523-2543`
- `preIngested` branching in `internal/tui/model.go`
- synchronous and asynchronous behavior selected through `isAsync`

The compatibility comments state that these paths exist because tests mutate `App.entries` directly.

**Impact:** Tests and production use different state synchronization paths, making tests less representative and implementation harder to reason about.

**Recommended direction:** Remove legacy state mirroring. Tests should construct pipeline state through the same internal APIs used by production.

### 7. Medium — `config` and tool registration are broad

**Evidence:** `internal/config/config.go` is 1,146 lines and combines schemas, defaults, validation, filesystem access, prompt loading, environment handling, initialization, and trust-boundary merging. `NewEngine` in `internal/core/engine.go:118-132` directly registers every built-in tool family.

**Impact:** Configuration changes affect a large file, and engine construction knows about every tool family.

**Recommended direction:**

- Split configuration into types, defaults, loading, merging, prompt handling, and persistence.
- Keep the tool registry generic and split tool families into focused files or packages where useful.
- Move built-in registration composition out of `Engine` into a dedicated factory or application composition root.

### 8. Medium — core event types expose infrastructure details

**Evidence:** `internal/core/events.go` imports `git`, `sandbox`, `session`, and `tools`. `SessionReadyEvent` and `WorkspaceSwitchedEvent` duplicate many snapshot fields.

**Impact:** Future frontends inherit infrastructure schemas, and snapshot fields are likely to drift.

**Recommended direction:** Use core-owned frontend DTOs and shared session and workspace snapshot types where appropriate.

This is not a violation of the current package rules. It is an interface-design and evolvability concern.

### 9. Lower priority — CLI composition is large

**Evidence:** `cmd/oval/main.go` is 795 lines and contains CLI routing, bootstrap, engine startup, TUI startup, and restart handling.

**Recommended direction:** Split subcommands and application bootstrap into focused files so the entry point is easier to scan.

## Documentation drift

The following items require correction:

1. `docs/API_REFERENCE.md:43` says `EffectiveMaxTokens` falls back to `4096`. The implementation uses `16384` in `internal/config/config.go:47` and `internal/config/config.go:272-276`.
2. `README.md` omits implemented commands including `/show-thinking`, `/show-tools`, `/default`, `/agent`, and `/session`. These are handled in the monolithic slash handler on `main` and appear in the command metadata.
3. Several documents use `~/.oval/worktrees/<repo>/<branch>`, while `WorktreePath` in `internal/git/worktree.go:28-36` produces `<repo-slug>-<8hex>/<sanitized-branch>`.
4. `UI-REVIEW.md` exists only on `feat/ui-enhancements`, not `main`. On that branch it describes the pre-split 3,903-line `model.go` and presents the split as future work even though the branch contains the split. It should be marked as a historical review or updated.
5. `docs/API_REFERENCE.md:161` places `Registry.Execute` and `TruncateOutput` under the self-documentation section, although they are implemented in `internal/tools/registry.go`.

The existing doc-drift test in `internal/tools/tools_test.go` checks only whether built-in tool names appear in the API reference. It does not detect these semantic errors.

## Recommended order of work

1. Correct the documentation drift and mark historical review documents accurately.
2. Add characterization tests around current engine and workspace behavior.
3. Extract engine responsibilities and unify workspace startup and switching.
4. Split TUI controllers and narrow `EngineClient` using frontend DTOs.
5. Remove test-only renderer compatibility paths.
6. Centralize settings persistence and tool registration.
7. Add CI checks for package boundaries and documentation consistency.

The highest-value changes are reducing the scope of `Engine` and `App`, and narrowing the frontend contract. They will improve maintainability more than adding more packages alone.

## Maintenance guidelines

- Preserve the acyclic package graph and the prohibition on UI imports in core packages.
- Keep frontend contracts small and use explicit, preferably immutable, DTOs.
- Prefer focused components over adding responsibilities to `Engine` or `App`.
- Test production code paths rather than maintaining parallel test-only state synchronization.
- Treat this audit as a point-in-time record. Revalidate file sizes, line references, and documentation status when changing branches or revisiting the findings.
