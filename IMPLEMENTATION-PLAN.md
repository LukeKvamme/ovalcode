Here is the complete, detailed implementation plan for fixing the high-speed (~200 tok/s) TUI render lag and jumbled-token corruption.

> **Workspace Status Note:** After your previous `"yes"` and `"resume"`, partial edits were already written to the working tree (`internal/core/engine.go`, `internal/core/engine_test.go`, `internal/tui/renderer.go`, `internal/tui/model.go`, `internal/tui/approval.go`, `internal/tui/clipboard.go`). I have stopped making edits until you review this plan. An implementer can either continue from those edits (using the "Current Status / Remaining Gaps" checklist below) or reset to `HEAD` (`0aaa5ba`) and implement fresh from this blueprint. Also note that this sandbox microVM does not have the `go` toolchain installed, so `make vet && make test` must be run on the host or inside a Go-equipped sandbox kit.

---

# Implementation Plan: Decoupled Lossless TUI Streaming & Rendering Pipeline

## 1. Problem Statement & Root Causes

When a fast local server (e.g. M5 Ultra serving Qwen at ~200 tok/s) streams thinking and assistant tokens into `ovalcode`:

1. **Silent Token Dropping → Jumbled Output (`internal/core/engine.go`)**:
   - `Engine.events` is a 256-slot channel (`make(chan Event, 256)`).
   - `Engine.emit()` uses a non-blocking `select { case e.events <- ev: default: }` that **silently drops** events when the channel is full.
   - `Engine.runTurn()` writes every SSE delta cleanly to `thinkingBuf` and `textBuf` (so the `.jsonl` session file is 100% intact), then calls `e.emit()`. Once the TUI lags by 256 tokens (~1.3 s at 200 tok/s), random subword deltas are dropped while others get through whenever a slot opens—producing unintelligible word-salad in the live TUI and risking dropped `UsageUpdatedEvent` / `TurnFinishedEvent` control events.

2. **Synchronous Per-Token Re-Render on the Bubble Tea Thread (`internal/tui/model.go`)**:
   - `Update()` processes one `coreEventMsg` per token and synchronously calls `a.refreshViewport()`, spawning 200 `tea.Cmd`s/s and 200 full Bubble Tea repaints/s.
   - **Main Chat (`refreshViewport`)**: runs `renderMarkdown()` + syntax highlighting + `wrapStyledLine()` on the full growing assistant message on every single token ($O(N^2)$), and even rebuilds the chat viewport when only `ThinkingDeltaEvent` arrives while inline thinking is hidden.
   - **Thinking Side Tile (`refreshSideTiles`)**: has **zero caching**—re-wraps *every* `entryThinking` block in the entire session with `proseStyle.Render(...)` on every single token.
   - **Tools Side Tile (`refreshSideTiles`)**: has **zero caching**—re-renders all tool cards on every token.
   - **Help / Stats Drawer (`refreshHelpContent`)**: called inside `refreshViewport()` on every token; if `/stats` is open, `renderStatsTab()` reads and parses **all JSONL session files on disk** on every single token.
   - **String Allocation Churn**: `a.entries[last].text += e.Text` copies the entire string on every delta ($O(N^2)$ allocations).
   - **`SoftWrap = true` Mismatch**: `viewport`, `thinkingVP`, `toolsVP`, and `helpVP` enable `SoftWrap = true` even though Markdown and Lip Gloss already pre-wrap lines, which wastes viewport CPU and can break the 1:1 screen-row ↔ document-line invariant required by mouse drag selection (`internal/tui/selection.go`).

---

## 2. Target Architecture (4 Layers / Boundaries)

1. **Lossless Coalescing Event Delivery in `internal/core`** (zero UI imports — preserves ADR-01):
   - `Engine.emit()` must never drop tokens or control events and must never deadlock `runTurn()`.
2. **Lossless Ingestion Goroutine in `internal/tui/renderer.go`**:
   - Dedicated goroutine drains `eng.Events()` continuously at microsecond speed.
   - Appends `ThinkingDeltaEvent`, `TextDeltaEvent`, and `ToolOutputChunkEvent` directly into `sync.Mutex`-protected `strings.Builder` buffers, bumps a monotonic `version`, sets per-pane dirty bits, and pokes a buffered size-1 `triggerCh`.
   - Forwards only non-delta control/lifecycle events to Bubble Tea via `prog.Send(...)`.
3. **Single-Flight Background Render Goroutine + Per-Entry Cache in `internal/tui/renderer.go`**:
   - Exactly **one** background goroutine blocks on `<-triggerCh` (strict ordering: frames can never finish out of order).
   - Snapshots `(version, dirtyMask, renderConfig, entries)` under lock, unlocks, renders only dirty panes using a per-entry cache keyed by `(entryID, pane, width, themeGen, expandTools, streaming)`, and dispatches `renderDoneMsg` via `prog.Send(...)`.
   - Enforces a ~16–20 ms cooldown during active streaming (`turnActive == true`) so 200 tok/s bursts batch into smooth ~45–60 fps frames without delaying idle/finalized renders.
4. **Thin Bubble Tea `Update()` / `View()` in `internal/tui/model.go`**:
   - Zero Markdown parsing or Lip Gloss wrapping in `Update()` during live streaming.
   - On `renderDoneMsg`, rejects stale frames (`m.version < lastRenderVersion`, `m.themeGen != a.themeGen`, or pane width mismatch after resize), applies dirty panes via `setPaneContent()`, and scrolls to bottom only when `follow*` is true and no selection drag is active on that pane.
   - Keeps `SoftWrap = false` on all four panes and ensures every entry type pre-wraps strictly to `<= width`.

---

## 3. Detailed File-by-File Implementation Blueprint

### Step 1: Lossless Coalescing Event Queue in `internal/core/engine.go`

- **Where**: `Engine` struct (~line 54), `NewEngine` (~line 162), `Shutdown` (~line 1399), `emit` (~line 2119).
- **Why**: Fixing only the TUI still loses tokens if `Engine.emit()` drops them on a 256-slot channel. Keeping the fix inside `internal/core` keeps `Engine.Events() <-chan Event` unchanged and protects all future frontends (CLI, web/WS daemon).
- **What**:
  1. Add an internal lossless FIFO queue on `Engine`:
     - `eventMu sync.Mutex`
     - `eventQueue []*queuedEvent`
     - `eventClosed bool`
     - `eventWake chan struct{}` (buffered size 1)
     - `eventStop chan struct{}` (closed in `Shutdown`)
     - `eventDone chan struct{}` (closed by pump goroutine on exit)
     - `eventPumpOn bool` (lazy-started only if channel actually overflows, so normal/fast tests spawn zero extra goroutines)
     - `eventPumpActive bool` (true while pump goroutine has dequeued an item and is blocked sending to `e.events`)
  2. Define `queuedEvent` with a `strings.Builder` (`queuedPlain`, `queuedTextDelta`, `queuedThinkingDelta`, `queuedToolChunk`):
     - When backlogged, adjacent `TextDeltaEvent`s coalesce in $O(1)$ into one `strings.Builder`; adjacent `ThinkingDeltaEvent`s coalesce in $O(1)$; adjacent `ToolOutputChunkEvent`s with matching `(CallID, Stream)` coalesce in $O(1)$.
     - Non-delta control events (`TurnStartedEvent`, `ToolCallStartedEvent`, `ToolCallFinishedEvent`, `UsageUpdatedEvent`, `ApprovalRequestedEvent`, `TurnFinishedEvent`, etc.) are never coalesced and stay strictly ordered relative to the deltas before and after them.
  3. **Fast path** in `emit(ev)`:
     - Under `eventMu`, ONLY take the direct `select { case e.events <- ev: return; default: }` fast path when **`len(e.eventQueue) == 0 && !e.eventPumpActive`**.
     - *Why this guard matters (Thing to look out for)*: Without `!e.eventPumpActive`, the pump goroutine could dequeue item $A$ (making `len(eventQueue) == 0`), block on `e.events <- A`, and a concurrent `emit(B)` could observe `len == 0` and slip $B$ ahead of $A$ when a slot opens — **reordering events** (e.g., `TurnFinishedEvent` overtaking the final `TextDeltaEvent`). Holding `eventPumpActive = true` across the send guarantees strict FIFO order.
  4. **Shutdown ordering** in `Shutdown()`:
     - Inside `e.closeEvt.Do(...)`: set `e.eventClosed = true`, clear `e.eventQueue`, `close(e.eventStop)`, wait `<-e.eventDone` if `pumpOn` was true, and **then** `close(e.events)`.
     - *Thing to look out for*: Never close `e.events` before `pumpEvents()` returns, or `pumpEvents` will panic with `send on closed channel`.
  5. **Do NOT violate ADR-01**: Zero TUI/ANSI imports in `internal/core`.

### Step 2: Core Lossless Burst Test in `internal/core/engine_test.go`

- **Where**: Append `TestEngineEmitLosslessCoalescingUnderHighThroughputBurst` at the end of `internal/core/engine_test.go`.
- **What & Why**:
  - Script a turn emitting 1,500 distinct `EventThinkingDelta` tokens (`T0000 `..`T1499 `) followed by 1,500 distinct `EventTextDelta` tokens (`W0000 `..`W1499 `) and `EventDone`.
  - Deliberately `time.Sleep(50 * time.Millisecond)` before draining `eng.Events()` so the 256-slot buffer saturates and exercises the coalescing backlog pump.
  - Assert:
    - All 1,500 thinking tokens arrive in exact order before any text token.
    - All 1,500 text tokens arrive in exact order with zero missing or jumbled tokens.
    - `TurnFinishedEvent` arrives cleanly and `Shutdown()` exits without goroutine leaks under `-race`.

### Step 3: 3-Layer Decoupled Pipeline & Per-Entry Cache in `internal/tui/renderer.go` (new file)

- **Where**: New file `internal/tui/renderer.go`.
- **Why**: Separates raw-buffer ingestion, expensive Markdown/syntax/wrapping work, and Bubble Tea UI state management so token rate can never stall `Update()` / `View()`.
- **What**:
  1. **Data types**:
     - `paneMask` bitset: `paneChat`, `paneThinking`, `paneTools`, `paneAll`.
     - `streamEntry`: `{ id uint64, rev uint64, kind entryKind, buf strings.Builder, callID, toolName, target, args, running, isError, exitCode, duration, truncated }`. Uses `strings.Builder` for $O(1)$ amortized delta appends instead of string concatenation.
     - `entrySnap`: immutable value snapshot of `streamEntry` for lock-free rendering.
     - `renderConfig`: `{ ready, chatW, thinkW, toolsW, railOpen, showThinkingTile, showToolsTile, expandTools, turnActive, thinkingLevel, theme, themeGen, hideInlineThinking, hideInlineTools }`.
     - `renderDoneMsg`: `{ version uint64, themeGen int, hasChat bool, chatW int, chatOut string, hasThinking bool, thinkW int, thinkOut string, hasTools bool, toolsW int, toolsOut string, toolCount int, toolRunning bool, streamingThink bool }`.
  2. **`paneRenderer` (single-goroutine owned, zero locks needed inside)**:
     - Cache map keyed by `entryCacheKey{ id, pane, width, themeGen, expandTools, streaming }` → `cachedBlock{ rev, textHash, rendered }`.
     - Cache invalidation rules:
       - `themeGen` changed → `invalidateAll()`.
       - `chatW` changed → `invalidatePane(paneChat)`.
       - `thinkW` changed → `invalidatePane(paneThinking)`.
       - `toolsW` changed → `invalidatePane(paneTools)`.
       - On `clearEntries()` / session switch / workspace switch → reset entries (new monotonic IDs, and optionally prune or clear cache so old session blocks do not stay in memory indefinitely!).
         - **Thing to look out for (Memory Leak Check)**: Make sure `paneRenderer` clears `r.cache` when a session is cleared or switched (e.g., via a monotonic `resetGen uint64` on `streamPipeline` / `renderSnapshot`) so long-running `oval` processes switching across many sessions don't retain old rendered blocks in `r.cache` forever! *(Note: this `resetGen` cache clear is NOT yet in the draft `renderer.go` — add it!)*
     - Render ONLY panes whose bit is set in `snap.dirty` (and for side tiles, only if `showThinkingTile` / `showToolsTile` is enabled).
     - Cache **finalized** entries across all three panes:
       - Chat: cache all non-streaming entries (`!streaming`), including `entryUser`, `entryAssistant`, `entryCompaction`, `entryTool` (when `!ent.running`), `entryThinking`, `entryInfo`, `entryWarning`, `entryError`. Only the active streaming tail (`turnActive && i == len-1 && kind == entryAssistant`) re-parses Markdown per frame.
       - Thinking tile: cache every finalized `entryThinking` wrapped at `(thinkW, themeGen)`. Only the active streaming tail (`turnActive && i == len-1`) re-wraps per frame.
       - Tools tile: cache every finished `entryTool` card at `(toolsW, themeGen, expandTools)`.
     - **Important width invariant (`SoftWrap = false`)**:
       - Every rendered line in Chat MUST be `<= chatW` (currently `w = max(20, chatW-1)`):
         - Wrap `entryThinking` compact placeholder (`th.metaMuted.Width(w).Render(...)`).
         - Wrap `entryTool` header AND body (`hdrStyle.Width(w).Render(...)` and `th.toolOutput.Width(w).Render(body)`).
         - Wrap `entryUser`, `entryInfo`, `entryWarning`, `entryError`, and `renderMarkdown(...)` to `w`.
       - Every rendered line in Thinking tile MUST be `<= thinkW`.
       - Every rendered line in Tools tile MUST be `<= toolsW`.
       - *Thing to look out for*: Check `renderToolEntryAtWidth` and `renderToolTileCardAtWidth` for ANSI/border width math under Lip Gloss v2 (`Style.Width(w)` includes border + padding; `th.toolOutput` has a left border + 1-col left padding, so `.Width(w)` produces outer width `<= w`, which is safe). Verify with a unit test asserting `lipgloss.Width(line) <= vp.Width()` for every line across all 4 panes!
  3. **`streamPipeline` (layers 1 & 2)**:
     - Holds `mu sync.Mutex`, `entries []*streamEntry`, `toolIdxByID map[string]int`, `version uint64`, `resetGen uint64`, `dirty paneMask`, `cfg renderConfig`, `triggerCh chan struct{}` (buffered size 1), `cooldown time.Duration` (default `18 * time.Millisecond`), `renderer *paneRenderer`, `asyncRunning bool`.
     - `ingestCoreEvent(ev core.Event) (forwardToUI bool)`:
       - Acquires `p.mu`, applies **all** entry mutations in exact arrival order (so `TextDeltaEvent` arriving right after `ToolCallFinishedEvent` or `TurnStartedEvent` can NEVER race with Bubble Tea mutating entries concurrently).
       - Sets minimal `dirty` bits via `dirtyForEntryKind`:
         - `ThinkingDeltaEvent` when Thinking tile is open on right rail → `dirty = paneThinking` **only** (Chat is untouched!).
         - `TextDeltaEvent` → `dirty = paneChat` **only** (Thinking & Tools tiles are untouched!).
         - `ToolOutputChunkEvent` when `!expandTools` → `dirty = 0` (no render needed while collapsed, raw data is still losslessly buffered for instant `Ctrl+O`!).
         - `TurnFinishedEvent` → `p.cfg.turnActive = false`, `dirty = paneChat` (+ `paneThinking` if visible) so unclosed/streaming Markdown & Mermaid blocks finalize immediately.
       - Returns `forwardToUI = false` for `ThinkingDeltaEvent`, `TextDeltaEvent`, `ToolOutputChunkEvent` (so Bubble Tea `Update()` is NEVER woken per token!), and `forwardToUI = true` for lifecycle/telemetry/UI events (`SessionReadyEvent`, `TurnStartedEvent`, `TurnFinishedEvent`, `UsageUpdatedEvent`, `ApprovalRequestedEvent`, `ToolCallStartedEvent`, `ToolCallFinishedEvent`, `GitStatusEvent`, `ModelSwitchedEvent`, `ThinkingChangedEvent`, `AgentSwitchedEvent`, `SessionSwitchedEvent`, `WorkspaceSwitchedEvent`, `CompactionEvent`, `SandboxStatusEvent`, `InfoEvent`, `WarningEvent`, `ErrorEvent`).
     - `start(ctx, events, send) (stop func())`:
       - Launches 2 goroutines:
         1. `ingestLoop`: `for` loop draining `events`, calling `ingestCoreEvent(ev)`, and calling `send(coreEventMsg{ev: ev, ok: true, preIngested: true})` only when `forward == true`.
         2. `renderLoop`: single-flight loop blocking on `<-p.triggerCh`, taking a snapshot (`takeSnapshot`), rendering off-thread (`p.renderer.render(snap)`), calling `send(frame)`, and sleeping `p.cooldown` ONLY if `snap.cfg.turnActive && p.cooldown > 0` (and waking immediately on `ctx.Done()`).
       - **CRITICAL Thing to look out for (Cooldown + `TurnFinishedEvent` Race / Exit Deadlock)**:
         1. Suppose `renderLoop` renders a streaming frame (`snap.cfg.turnActive == true`) and enters its 18 ms cooldown sleep. During that 18 ms, `TurnFinishedEvent` arrives, sets `turnActive = false`, sets `dirty = paneChat`, and pokes `triggerCh` (buffered size 1). When the 18 ms timer fires, `renderLoop` immediately wakes on `<-p.triggerCh` and renders the final frame. Because `triggerCh` has capacity 1, the poke is never lost!
         2. **CRITICAL Deadlock Risk on Shutdown with `prog.Send()`**: In Bubble Tea v2, `prog.Send(msg)` blocks if the program's internal message channel is full or can block/ignore after `prog.Run()` stops reading! Check how `tea.Program.Send` behaves when `prog.Run()` exits:
            - `stopPipeline()` is called in `defer stopPipeline()` **after** `prog.Run()` returns, which cancels `runCtx`.
            - If `ingestLoop` or `renderLoop` is currently blocked inside `send(...)` (`prog.Send(...)`) while `prog.Run()` is tearing down, `wg.Wait()` could hang if `prog.Send` blocks!
            - Check `tea.Program.Send` implementation in `go.mod` / `bubbletea/v2` (`p.Send` checks `<-p.ctx.Done()` internally, so once `prog.Run()` returns `p.ctx` is cancelled and `p.Send` unblocks immediately — still verify this in tests with a real `tea.NewProgram` using `tea.WithoutRenderer()` and `tea.WithInput(nil)`!).
         3. **CRITICAL Timing Bug in `Run()` Startup**:
            - In `cmd/oval/main.go`, `engine.Start()` emits `SessionReadyEvent` into `engine.Events()` **before** `tui.Run(engine)` is called.
            - In `tui.Run(eng)`: if `app.pipeline.start(...)` starts **before** `prog.Run()` enters its event loop, `ingestLoop` immediately reads `SessionReadyEvent`, calls `ingestCoreEvent` (populating `p.entries`), pokes `triggerCh` (at which point `p.cfg.ready == false`, so `renderLoop` sees `!ready` and skips rendering while **preserving** `p.dirty` — wait: check `takeSnapshot()`! When `!p.cfg.ready`, `takeSnapshot` returns `false` WITHOUT clearing `p.dirty`, good!), and then calls `prog.Send(coreEventMsg{ev: SessionReadyEvent, preIngested: true})`.
            - **WAIT — CHECK THIS CAREFULLY**: Does `prog.Send()` block if called *before* `prog.Run()` starts its event loop?
              - In Bubble Tea v2, `p.msgs` is a small buffered channel (or unbuffered in some versions). If `engine.Start()` queued several startup events (`WarningEvent`s + `SessionReadyEvent` + `UsageUpdatedEvent`) and `ingestLoop` calls `prog.Send()` before `prog.Run()` starts reading `p.msgs`, calling `p.Send()` in a goroutine is fine up to buffer capacity, **OR** even safer: launch `startPipeline` via `app.Init()` or after `prog` starts, OR pass a startup-ready gate! Actually, in `Run()`: `ingestLoop` runs in its own goroutine, so even if `prog.Send()` waits for `prog.Run()` to start reading `p.msgs`, `Run()` immediately proceeds on the main goroutine to call `prog.Run()`, which starts reading `p.msgs` right away!
              - However, what if `WindowSizeMsg` arrives before `coreEventMsg{SessionReadyEvent}` vs after?
                - Case A: `SessionReadyEvent` is ingested first (`p.entries` populated, `p.dirty = paneAll`), then `WindowSizeMsg` sets `a.ready = true`, calls `a.layout()` and `a.refreshViewport()` → `updateConfig(cfg, 0)` sees `cfg.ready && !prev.ready`, marks `paneAll` dirty, pokes `triggerCh` → `renderLoop` renders `SessionReadyEvent` cleanly!
                - Case B: `WindowSizeMsg` arrives first (`ready = true`), then `SessionReadyEvent` is ingested → `ingestCoreEvent` sets `dirty = paneAll` and pokes `triggerCh` → `renderLoop` renders `SessionReadyEvent` cleanly!
              - Both orderings work cleanly.
         4. **CRITICAL Ordering Bug with `updateConfig` and `turnActive`**:
            - In async mode, `ingestCoreEvent` sets `p.cfg.turnActive = true` on `TurnStartedEvent` and `false` on `TurnFinishedEvent` immediately on the ingestion goroutine, *before* Bubble Tea `Update()` processes `coreEventMsg{TurnStartedEvent/TurnFinishedEvent}`.
            - Therefore, if `Update()` calls `a.pipeline.updateConfig(a.currentRenderConfig(), ...)` (for example on a keypress or resize while a turn just started/finished), `a.turnActive` on `App` might lag `p.cfg.turnActive` by a few milliseconds!
            - `updateConfig` MUST preserve `prev.turnActive` when `p.asyncRunning` is true (so `Update()` never clobbers the ingestion goroutine's authoritative `turnActive` state).
         5. **CRITICAL Race with `appendLocalEntry` vs `SendMessage`**:
            - When the user presses Enter (`model.go`), `Update()` calls:
              ```go
              a.appendLocalEntry(viewEntry{kind: entryUser, text: text})
              a.eng.SendMessage(text)
              ```
              Because `a.appendLocalEntry(...)` acquires `p.mu` and appends `entryUser` synchronously **before** `a.eng.SendMessage(text)` spawns `runTurn()`, the user message is guaranteed to appear in `p.entries` strictly before any `ThinkingDeltaEvent` or `TextDeltaEvent` from that turn. Keep this exact order!

### Step 4: Thin Bubble Tea Integration in `internal/tui/model.go`, `approval.go`, `clipboard.go`, `selection.go`

- **Where**:
  - `internal/tui/model.go`: `coreEventMsg`, `viewEntry`, `App`, `NewApp`, `Run`, `Init`, `Update`, `handleCoreEvent`, `handleSlashCommand`, `renderThinkingTile`, `renderToolsTile`, `refreshViewport`, `refreshSideTiles`, `renderEntry`, `applyTheme`, `layout`, model/session picker error paths.
  - `internal/tui/approval.go`: line 47 (`appendLocalEntry`).
  - `internal/tui/clipboard.go`: `handleCopyCommand` reads `a.currentEntriesSnapshot()` and uses `appendLocalEntry`.
  - `internal/tui/selection.go`: verify `setPaneContent` behavior when `SoftWrap = false` and when a selection drag is active during streaming.
- **What**:
  1. **Disable `SoftWrap` on all viewports (`model.go` `NewApp`)**:
     - Set `vp.SoftWrap = false`, `thinkVP.SoftWrap = false`, `toolVP.SoftWrap = false`, `helpVP.SoftWrap = false`.
     - Check `refreshHelpContent()` (`model.go`): verify every line produced in all 4 tabs (`Commands`, `Keys`, `Status`, `Stats`) is wrapped to `innerW` so nothing clips horizontally with `SoftWrap = false`!
       - **Thing to look out for**: Check `renderStatsTab()` lines ~2050–2120 and `refreshHelpContent()` tab 2 (`Status`)! Currently `renderStatsTab()` wraps the whole joined string with `lipgloss.NewStyle().Width(innerW).Render(...)`, and tab 0/1/2 wrap each row with `.Width(innerW)`. Verify no un-wrapped line exceeds `innerW`.
  2. **Wire `Run()` and `Init()` (`model.go`)**:
     - `NewApp` initializes `app.pipeline = newStreamPipeline(app.currentRenderConfig())`.
     - `Run(eng)` creates `app` and `prog := tea.NewProgram(app)`, starts `stop := app.pipeline.start(context.Background(), eng.Events(), prog.Send)`, `defer stop()`, then `prog.Run()`.
     - `Init()` returns only `a.spin.Tick` when `a.pipeline.isAsync()` is true (so Bubble Tea does NOT also read `a.eng.Events()` in competition with `ingestLoop`!), and keeps `tea.Batch(waitForCoreEvent(...), a.spin.Tick)` when not async.
  3. **Make `Update()` thin (`model.go`)**:
     - Add `case renderDoneMsg: a.applyRenderFrame(m); return a, nil`.
     - `applyRenderFrame(m)`:
       - Reject if `!a.ready || m.version < a.lastRenderVersion || m.themeGen != a.themeGen`.
       - **Thing to look out for (Stale Width / Partial Pane Rejection)**:
         - Suppose a `renderDoneMsg` arrives with `m.version > a.lastRenderVersion` and `m.hasChat == true`, `m.chatW == 80`, **right after** `WindowSizeMsg` resized the terminal to `a.viewport.Width() == 100`.
         - `applyRenderFrame` checks `if m.hasChat && m.chatW == a.viewport.Width()` — it skips the stale `80`-col frame cleanly!
         - **HOWEVER**, check `a.lastRenderVersion = m.version`! If a newer frame with version 5 had width 80 (rejected) and version 6 (queued for width 100) arrives next, `6 >= 5` succeeds. What if version 5 had `hasChat=true (stale width 80)` and `hasThinking=false`? Setting `a.lastRenderVersion = m.version` is still safe because any post-resize render pass will have a strictly higher `version` (since `updateConfig` bumped `p.version++` on resize). Still, only update `a.renderedToolCount` / `a.renderedToolRun` / `a.renderedThinkLive` cleanly and never apply mismatched widths.
       - For each accepted dirty pane (`chat`, `thinking`, `tools`), call `a.setPaneContent(pane, out)` and if `follow*` is true AND `!(a.sel.active && a.sel.pane == pane)`, call `vp.GotoBottom()`.
       - **Thing to look out for (Preserving scroll offset when `follow* == false`!)**:
         - Inspect `selection.go:138–145` (`setPaneContent`):
           ```go
           yOff := vp.YOffset()
           if a.sel.active && a.sel.dragged && a.sel.pane == pane {
               vp.SetContent(highlightContent(raw, a.sel, a.theme.selOpenANSI))
               vp.SetYOffset(yOff)
               return
           }
           vp.SetContent(raw)
           ```
         - Verify in `bubbles/v2/viewport` whether `vp.SetContent(raw)` preserves `YOffset` when the user is scrolled up (`followThinking == false` or `followBottom == false`). Existing test `TestTUIRenderingEventsAndCommands` line 648 explicitly asserts `app.thinkingVP.YOffset() == pausedOffset` after an incoming thinking delta while scrolled up—so `SetContent` preserves `YOffset` as long as `GotoBottom()` isn't called. Keep that exact guard.
     - In `case coreEventMsg:`:
       - Call `a.handleCoreEvent(m.ev, m.preIngested)`.
       - If `m.preIngested`: do **NOT** call `a.refreshViewport()` and do **NOT** return `waitForCoreEvent(...)`! Only call `a.refreshHelpContent()` if `shouldRefreshHelpForEvent(m.ev)`.
       - If `!m.preIngested` (unit-test path): call `a.refreshViewportForEvent(m.ev)` and return `waitForCoreEvent(a.eng.Events())`.
  4. **Never call `refreshHelpContent()` on streaming delta events**:
     - `shouldRefreshHelpForEvent(ev)` returns `true` only for `SessionReadyEvent`, `SandboxStatusEvent`, `UsageUpdatedEvent`, `ModelSwitchedEvent`, `ThinkingChangedEvent`, `AgentSwitchedEvent`, `SessionSwitchedEvent`, `WorkspaceSwitchedEvent`, `TurnFinishedEvent` — **never** for `TextDeltaEvent`, `ThinkingDeltaEvent`, `ToolOutputChunkEvent`, or `ToolCallStartedEvent`.
     - Even better: in `refreshViewport()`, only call `a.refreshHelpContent()` when `a.helpOpen` is true (already guarded at top of `refreshHelpContent()`, line 2038).
  5. **Tile header counters in `View()`**:
     - `renderThinkingTile` and `renderToolsTile` must **not** read `a.entries` in async mode (because `a.entries` is not populated per-token in async mode; raw entries live in `a.pipeline`). Instead, read `a.renderedThinkLive`, `a.renderedToolCount`, `a.renderedToolRun` populated from `renderDoneMsg` (falling back to `a.entries` only in synchronous test mode).
  6. **All local entry mutations go through `a.appendLocalEntry(...)` / `a.clearLocalEntries()`**:
     - Audit every `a.entries = ...` across `model.go`, `approval.go`, `clipboard.go`, and `git_panel.go`.
     - Also check `applySettingRow` (`model.go` rows 2, 3, 10: toggling `showThinkingTile`, `showToolsTile`, or `applyTheme`): `updateSettingsKey` already calls `a.refreshViewport()`, which calls `a.pipeline.updateConfig(cfg, ...)`.
     - **Thing to look out for in `applySettingRow` rows 2 & 3**: Look at `model.go:3163–3180`: toggling `showThinkingTile` or `showToolsTile` in `/settings` does **not** call `a.layout()` until `/settings` closes — verify if `a.layout()` is called when closing settings (`closeSettings` calls `a.layout()` and `updateSettingsKey` calls `a.refreshViewport()`, which works).
     - **Thing to look out for in `git_panel.go` / `openModelPicker` / `openSettings` / `openSessionPicker`**: When any right-rail panel opens or closes, `a.layout()` changes `a.viewport.Width()` (e.g. full width → 56% width or vice versa). Verify that **every** place calling `a.layout()` also calls `a.refreshViewport()` (or `a.pipeline.updateConfig`) so the background worker immediately re-wraps Chat to the new `chatW`!
       - Let's check existing callers of `a.layout()`:
         - `WindowSizeMsg`: calls `layout()` + `refreshViewport()`. ✓
         - `syncSuggestions()`: calls `layout()` + `refreshViewport()`. ✓
         - `/help`, `/stats`, `/show-thinking`, `/show-tools`, `/settings`, `/sessions`, `/model`, `/git` via Enter in `Update()`: calls `handleSlashCommand` then `refreshViewport()`. ✓
         - `ApprovalRequestedEvent`: inside `handleCoreEvent`, calls `layout()` + `pipeline.updateConfig(cfg, paneAll)`. ✓
         - `updateApprovalKey`: calls `layout()` + `refreshViewport()`. ✓
         - `closeGitPanel`, `closeModelPicker`, `closeSettings`, `closeSessionPicker`: check callers in `git_panel.go` and `model.go` to ensure `refreshViewport()` is always called after closing!
  7. **Fix `/copy` in async mode (`internal/tui/clipboard.go`)**:
     - `handleCopyCommand` calls `entries := a.currentEntriesSnapshot()` so `/copy`, `/copy code`, and `/copy all` read the 100% lossless raw Markdown directly from `a.pipeline` during or after async streaming.
  8. **Preserve unit-test compatibility**:
     - Existing tests (`tui_test.go`, `clipboard_test.go`, `markdown_test.go`, `theme_test.go`) do not call `tui.Run()`; they construct `app := NewApp(eng)` and call `app.Update(...)` or assign `app.entries = [...]` + `app.refreshViewport()` directly.
     - In synchronous mode (`!a.pipeline.isAsync()`), `refreshViewport()` / `refreshViewportForEvent()` / `refreshSideTiles()` sync `a.entries` into `a.pipeline`, run `renderSync()`, call `applyRenderFrame()`, and mirror cache fields (`cachedW`, `cachedThemeGen`, `cachedRendered`) onto `a.entries` so `markdown_test.go:133–143` continues to pass without weakening any existing assertion.

### Step 5: New Comprehensive Tests (`internal/tui/renderer_test.go`)

- **Where**: New file `internal/tui/renderer_test.go`.
- **What & Why** (all must pass under `go test -race -count=1 ./...`):
  1. **`TestStreamPipelineHighRate200TPSLosslessAndCoalesced`**:
     - Start `streamPipeline.start(...)` with `cooldown = 15 * time.Millisecond` against an event channel.
     - Fire a rapid burst of 500 `ThinkingDeltaEvent` tokens + 500 `TextDeltaEvent` tokens (simulating >200 tok/s, e.g. 500 tokens in <10 ms) followed by `TurnFinishedEvent`.
     - Feed every emitted `tea.Msg` (`coreEventMsg` and `renderDoneMsg`) into `app.Update(...)`.
     - Assert:
       - **Losslessness**: `app.currentEntriesSnapshot()` contains the exact uncorrupted 500 thinking tokens and 500 text tokens in exact order.
       - **Rendered output matches final raw text**: final `paneRaw["chat"]` and `paneRaw["thinking"]` contain the complete start, middle, and final tokens.
       - **Coalescing**: total number of `renderDoneMsg` frames produced is dramatically smaller than 1,000 (proving bursts batch cleanly instead of rendering per token).
       - **No token-per-event wakeups**: `Update()` receives zero `coreEventMsg` for `ThinkingDeltaEvent` or `TextDeltaEvent`.
       - Clean shutdown of goroutines with zero race warnings.
  2. **`TestPaneRendererPerEntryCachingKillsQuadraticWork`**:
     - Populate 10 finalized prior turns (user + thinking + tool + assistant Markdown with code block) plus 1 active streaming assistant message.
     - Render 20 incremental streaming deltas on the active assistant message.
     - Assert `renderer.cacheHits` increases by all finalized entries on every frame while `renderer.cacheMisses` only increases by **1 per frame** (the active streaming entry) — proving $O(1)$ finalized reuse instead of $O(N^2)$ re-rendering across both Chat and Thinking tiles!
     - Then change `chatW` (resize) and assert cache invalidates and re-renders at the new width.
     - Then call `clearEntries()` / session switch (`resetGen++`) and assert `len(renderer.cache)` resets cleanly (no memory leak).
  3. **`TestUpdateRejectsStaleRenderFrameAfterResizeAndThemeChange`**:
     - Size `app` to width 120, render a frame (`chatW = 120`).
     - Send `tea.WindowSizeMsg{Width: 80, Height: 30}` (`viewport.Width()` is now 80).
     - Inject a stale `renderDoneMsg{version: 99, themeGen: app.themeGen, hasChat: true, chatW: 120, chatOut: "STALE_WIDE_FRAME"}`.
     - Assert `app.paneRaw["chat"]` does **NOT** become `"STALE_WIDE_FRAME"`.
     - Also inject a stale `renderDoneMsg` with `themeGen: app.themeGen - 1` or `version < app.lastRenderVersion` and assert it is ignored.
  4. **`TestDirtyPaneIsolationThinkingDoesNotRepaintChat`**:
     - Enable `showThinkingTile = true` on a 120-col terminal (`railOpen == true`).
     - Send `ThinkingDeltaEvent` into pipeline, run render snapshot, and assert `frame.hasThinking == true` and **`frame.hasChat == false`** (Chat viewport is not touched during thinking!).
     - Send `TextDeltaEvent`, run render snapshot, and assert `frame.hasChat == true` and **`frame.hasThinking == false`**.
  5. **`TestSoftWrapDisabledAndAllPanesPreWrapStrictlyToWidth`**:
     - Verify `app.viewport.SoftWrap == false`, `app.thinkingVP.SoftWrap == false`, `app.toolsVP.SoftWrap == false`, `app.helpVP.SoftWrap == false`.
     - Render long unbroken words, long prose, expanded inline tool output, code blocks, tables, thinking prose, tools tile cards, and all 4 help tabs at narrow width (e.g. `Width: 80, Height: 30`).
     - Assert every single line in `paneRaw["chat"]`, `paneRaw["thinking"]`, `paneRaw["tools"]`, and `paneRaw["help"]` has `lipgloss.Width(line) <= vp.Width()`, guaranteeing 1:1 screen rows ↔ document lines for mouse highlight-to-copy.
  6. **`TestRunAsyncCopyCommandIsLossless`**:
     - Stream fenced code Markdown through the async `streamPipeline`, run `/copy` and `/copy code`, and verify the clipboard receives the exact raw Markdown / code without truncation or formatting artifacts.

### Step 6: Documentation Update (`docs/ARCHITECTURE.md`)

- **Where**: `docs/ARCHITECTURE.md` (ADR-08: Tiled TUI UX, Anti-Flicker Design, & Flat `/settings`, plus the Data Flow section around line 76).
- **Why**: Per `AGENTS.md` Documentation Maintenance Rule, `docs/*.md` are embedded into the binary via `docsembed.go` (`//go:embed`) and synced into `~/.oval/documentation/` for `oval_docs`. Architecture changes must update `docs/ARCHITECTURE.md` in the same commit.
- **What**:
  - Document the lossless coalescing event queue in `internal/core` (`Engine.emit` + `pumpEvents`).
  - Document the 3-layer TUI rendering pipeline in `internal/tui/renderer.go` (lossless ingestion goroutine → single-flight paced background renderer with per-entry caching → thin Bubble Tea `Update()`/`View()` with `SoftWrap = false`).

---

## 4. Subtle Edge Cases & Things to Watch Out For

1. **FIFO ordering hazard in `Engine.emit()`**: Never take the fast-path direct channel send while `eventPumpActive` is true, or a later event can overtake the event currently held by `pumpEvents()`.
2. **Shutdown panic hazard in `Engine.Shutdown()`**: Always stop and join `pumpEvents()` (`close(e.eventStop); <-e.eventDone`) **before** `close(e.events)`.
3. **Cache memory growth across `/new` and `/sessions` switches**: Add a monotonic `resetGen uint64` on `streamPipeline` / `renderSnapshot` so `paneRenderer.render()` clears `r.cache` whenever the entry list is reset (otherwise old session entries linger in the cache map).
4. **Stale `lastRenderVersion` with partial width mismatch**: Suppose frame `v=5` carries `hasChat=true (width=80, stale)` and `hasThinking=true (width=40, current)` — wait: on resize, `updateConfig` bumps `version` to `6`, so `v=6` will supersede `v=5` anyway; still, consider tracking `lastChatVersion`, `lastThinkVersion`, `lastToolsVersion` separately (or only advancing `lastRenderVersion` per accepted pane) so a rejected stale frame can never block another pane's valid frame.
5. **`turnActive` race between ingestion goroutine and Bubble Tea `Update()`**: In async mode, `streamPipeline.ingestCoreEvent` owns `p.cfg.turnActive`. `updateConfig()` must not overwrite `p.cfg.turnActive` with a stale `a.turnActive` from `App`.
6. **Startup event ordering before `WindowSizeMsg`**: `engine.Start()` emits `SessionReadyEvent` before `tui.Run()` receives the first `tea.WindowSizeMsg`. Ensure `takeSnapshot()` returns `false` **without clearing `p.dirty`** when `!p.cfg.ready`, so once `WindowSizeMsg` sets `ready = true`, the very first render pass paints all pre-buffered startup events.
7. **`SoftWrap = false` overflow check**: Turning `SoftWrap = false` exposes any entry whose rendered line exceeds `vp.Width()` (it would clip instead of wrapping). Double-check:
   - `entryTool` inline header & output (`renderToolEntryAtWidth` must use `.Width(w)` on both header and body).
   - `entryThinking` compact placeholder (`th.metaMuted.Width(w).Render(...)`).
   - `helpVP` all 4 tabs (`Commands`, `Keys`, `Status`, `Stats`).
   - `entryUser` / `entryInfo` / `entryWarning` / `entryError`.
8. **Mouse drag selection during live streaming**: When `a.sel.active && a.sel.pane == pane`, `applyRenderFrame` must NOT call `GotoBottom()` on that pane (preserving the user's scroll position while dragging), and `setPaneContent` must re-apply `highlightContent` and restore `yOff` cleanly.
9. **Help/Stats drawer disk I/O during streaming**: Never call `refreshHelpContent()` on `TextDeltaEvent` / `ThinkingDeltaEvent` / `ToolOutputChunkEvent` — otherwise having `/stats` open during a 200 tok/s stream scans all JSONL files on disk 200 times/second.
10. **Non-blocking `Refresh` when right-rail panels open/close**: Verify every `close*Panel` / `open*Panel` path triggers `refreshViewport()` (or `pipeline.updateConfig`), because opening/closing the right rail changes `a.viewport.Width()` between full width and ~56% width.
11. **Existing unit test compatibility**:
    - `internal/tui/markdown_test.go:133–143` inspects `app.entries[1].cachedRendered` and `app.entries[1].cachedThemeGen`.
    - `internal/tui/tui_test.go:938–960` mutates `app.entries` directly and calls `app.refreshSideTiles()`.
    - `internal/tui/clipboard_test.go:196–200` mutates `app.entries` directly and calls `app.refreshViewport()`.
    - Keep the synchronous test mode working cleanly without weakening any existing test.
12. **Verification commands (must be run in an environment with Go 1.27.0)**:
    ```bash
    make vet
    make test          # go test -race -count=1 ./...
    make build && make clean
    ```

---

## 5. Implementation Status

The blueprint was implemented on `ui-tweaks` after checkpoint `952ea25` and the local-`main` merge `cb101c8`.

- **Core delivery**: `internal/core/engine.go` has lossless coalescing, FIFO protection, one lifetime-owned pump, and shutdown handling for idle and blocked pumps. `internal/core/engine_test.go` and `internal/core/event_queue_test.go` cover bursts, control ordering, and shutdown.
- **TUI pipeline**: `internal/tui/renderer.go` has lossless ingestion, single-flight paced rendering, revision-based caching, reset-generation invalidation, dirty-pane isolation, and per-line width guards. `internal/tui/model.go` starts workers from `Init`, applies only current frames, and centralizes layout invalidation through `relayout()`.
- **Selection**: `internal/tui/selection.go` defers only the dragged pane's repaint and schedules a fresh frame on release. The inline thinking character counter remains live when no Thinking tile is visible.
- **Tests**: `internal/tui/renderer_test.go` covers high-rate losslessness/coalescing, cache reuse/reset, stale frames, both thinking layouts, drag deferral, strict widths, relayout, async copy, idempotent stop, concurrent config/ingestion, and a real headless Bubble Tea startup/shutdown.
- **Documentation**: `README.md`, `AGENTS.md`, and `docs/ARCHITECTURE.md` describe the implemented pipeline.
- **Decisions**: per-frame text hashing and separate per-pane version counters were intentionally omitted. Cache validation trusts entry revisions; frame acceptance uses `(resetGen, version)`.

Verification completed in the Go-equipped sandbox: `go vet ./...`, `go test -count=1 ./...`, and repeated core/TUI runs passed. `make test` still needs a host or image with a C compiler because `-race` requires CGO; the minimal sandbox has Go but no `gcc`. A live omlx 200+ tok/s run remains the final performance/UX validation.

