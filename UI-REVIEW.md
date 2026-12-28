# UI Review — `ovalcode` (`internal/tui`)

Reviewed on branch `feat/ui-enhancements` (base `0aa46fc`).

Scope: `internal/tui/` (`model.go`, `renderer.go`, `git_panel.go`, `git_history.go`, `selection.go`, `clipboard.go`, `theme.go`, `styles.go`, `approval.go`, `highlight.go`, and overview of `markdown.go`/`mermaid.go`).

---

## Strengths Worth Preserving

- **3-layer decoupled render pipeline** (`internal/tui/renderer.go`): lossless ingestion goroutine, single-flight background worker with 18ms cooldown, `rev`-keyed per-entry cache, and `SoftWrap = false` paired with `fitPaneLines`. No viewport rebuilds on `spinner.TickMsg`.
- **Mouse-drag selection + hold mask** (`internal/tui/selection.go`): freezes only the dragged pane while background ingestion continues losslessly, and strips decorative code-frame gutters on copy.
- **Dual clipboard** (`internal/tui/clipboard.go`): OSC 52 plus non-blocking native OS fallback (including UTF-8-safe WSL2 handling).
- **Theme system** (`internal/tui/theme.go`): pure-data specs, `$token` indirection, `extends` inheritance, and live hot-swap via `themeGen`.
- **Approval safety UX** (`internal/tui/approval.go`): `PerCallOnly` hides `[a] Allow for session`, and `Ctrl+C` safely denies instead of quitting.

---

## Concrete Bugs

- [x] **`PgUp` in Git History only moves up 1 commit** — `internal/tui/git_history.go:45`
  - `for range max(1, delta)` evaluates to `1` when `delta < 0` (e.g., `pgup`), ignoring the page size.
  - Fix: iterate over `abs(delta)` (e.g., `steps := max(1, delta); if delta < 0 { steps = -delta }`).

- [x] **Byte-slicing truncation corrupts UTF-8 across 30+ call sites** — `internal/tui/model.go:2559`
  - `truncatePlain` slices bytes (`s[:maxLen-1] + "…"`) instead of runes/display cells, which can split multi-byte UTF-8 characters (branch names, commit subjects, session previews, model IDs, mermaid labels) and misalign column widths.
  - Fix: delegate to or replace with `truncateDisplayWidth` (already in `internal/tui/mermaid.go:363`).

- [x] **Slash-suggestion popup can overflow its reserved height** — `internal/tui/model.go:1007`, `internal/tui/model.go:1354`
  - `popupHeight()` assumes 1 row per suggestion, but `renderSuggestionsPopup()` does not truncate long descriptions to `a.width - 4`. On narrower terminals, wrapping inside `suggestBox` pushes the AltScreen layout vertically.
  - Fix: truncate each rendered suggestion row to the inner popup width (with `MaxHeight(1)` or `truncateDisplayWidth`).

- [x] **Missing `branch_add` / `branch_add_base` in non-key message forwarding** — `internal/tui/model.go:875`
  - `Update()` forwards non-key messages (cursor blink, paste) to `a.gitInput.Update(msg)` only for `commit` and `wt_add`, omitting `branch_add` and `branch_add_base`.
  - Fix: share a helper or match all four text-input git modes (`commit`, `wt_add`, `branch_add`, `branch_add_base`).

- [x] **Worktrees tab has no scrolling** — `internal/tui/git_panel.go:1147`
  - Changes (`gitFileScroll`) and Branches (`gitBranchScroll`) scroll with the cursor, while `renderGitWorktreesTab` simply does `if i >= maxRows { break }`, allowing `gitWTIdx` to move onto a hidden row.
  - Fix: add `gitWTScroll` (mirroring Changes/Branches).

- [x] **Git refresh resets History cursor and scroll** — `internal/tui/git_panel.go:134`
  - `handleGitLoaded` unconditionally resets `a.gitHistoryIdx = firstGitHistoryCommit(a.gitHistory)` and `a.gitHistoryScroll = 0` on every `r` refresh or git action.
  - Fix: preserve selection by commit SHA when still present; otherwise clamp cleanly.

- [x] **Settings panel is missing from `hitTestRightRail`** — `internal/tui/model.go:2904`
  - Mouse-wheel events over `/settings` fall through to `default` and scroll the chat viewport behind the panel.
  - Fix: return `"settings"` from `hitTestRightRail` and handle wheel scrolling over `settingsIdx` / `settingsScrollTop` in `handleMouseWheel`.

- [x] **Hardcoded dark `textarea` styles even on light themes** — `internal/tui/model.go:352`, `internal/tui/model.go:3322`
  - Both `NewApp` and `applyTheme` call `textarea.DefaultDarkStyles()`, leaving dark-mode cursor/placeholder styling on `tokyo-light` (and `monochrome`).
  - Fix: pick light/dark base styles based on the active theme (or derive all composer styles directly from `theme`).

- [x] **Autocomplete drift for `/git history`** — `internal/tui/model.go:1205`
  - `computeSuggestions()` lists `changes`, `sync`, `branches`, and `worktrees` under `/git `, but omits `history` even though both `handleSlashCommand` and `gitTabNames` include it.
  - Fix: add `history` to the `/git ` suggestion list.

- [x] **ANSI wrapping quirk on selected History row** — `internal/tui/git_history.go:135`
  - `a.theme.suggestSel.Render(row)` wraps an already-styled string, so inner ANSI resets drop the selection style after the first segment.
  - Fix: style each segment directly with `suggestSel` when selected (matching `renderGitChangesTab`).

---

## Local-Model UX Enhancements

- [ ] **Prefill vs. generating phase + live elapsed timer** — `internal/tui/model.go:1977`
  - Local prompt prefill can take 30–180s before the first token. Right now the footer only displays `⠋ Working` until `UsageUpdatedEvent` arrives.
  - Idea: record turn start time (and whether the first text/thinking token has arrived) to show `⠋ Prefilling… 14s` → `⠋ Generating… 32s • 24t/s`, reducing "is it hung?" uncertainty.
  - Related: while `a.turnActive`, lead the footer key hint with `Ctrl+C stop`.

- [ ] **Context pressure color coding** — `internal/tui/model.go:1993`
  - Local models often run tight `num_ctx` windows (8k–32k). The footer renders `14.2k/32k (88%)` in plain muted text.
  - Idea: tint yellow at ≥70% and red at ≥85% (or near `auto_compact_percent`) for instant visibility before overflow or compaction.

- [ ] **Scrolled-up / live output indicator on the main Chat viewport**
  - Thinking and Tools tiles already display `% ↑` when `!followThinking` / `!followTools`, while the main chat pane shows no indicator when `!a.followBottom` during streaming.
  - Idea: surface a compact badge (e.g. `↓ live` or `↓ 74%`) and/or `End` jump-to-bottom cue when scrolled above the fold.

- [ ] **Priority-based truncation in Header / Footer** — `internal/tui/model.go:1919`, `internal/tui/model.go:1977`
  - On 80–100 col terminals, `MaxWidth(a.width)` clips strictly from the right — hiding the **effort pill** / **model name** in the header and **toast / key hints** in the footer.
  - Idea: shed or shorten lower-priority segments first (e.g. shorten `git:branch`, drop `cache %` or idle hints before clipping `model`, `effort`, or `toastMsg`).

- [ ] **Git rail tab bar wraps at narrow rail widths** — `internal/tui/git_panel.go:884`
  - Five padded tab labels (`Changes`, `Sync`, `Branches`, `Worktrees`, `History`) take ~49 columns, while the minimum right rail is 40 columns (`innerW = 36`). Wrapping shifts the tab bar onto 2 lines and puts `height-8` off by 1 row.
  - Idea: use compact labels / tighter horizontal padding or render a horizontally fitted tab strip when `innerW < 50`, and derive body height from the actual rendered header line count.

- [ ] **Auto-growing composer height** — `internal/tui/model.go:1026`
  - The composer is fixed at 3 inner rows (`composerH := 5`).
  - Idea: dynamically grow from 3 up to ~6–8 rows when typing/pasting multi-line prompts (capped by terminal height, triggering `relayout()` only when height changes).

- [ ] **Re-render open Git diff on terminal resize** — `internal/tui/git_panel.go`
  - When `gitDiffOpen` is true and the terminal resizes, `a.gitDiffVP` updates dimensions but `colorizeUnifiedDiff` is not re-run at the new width.
  - Idea: cache the raw diff string (`gitDiffRaw`) and re-colorize on width change in `relayout()` / `WindowSizeMsg`.

- [ ] **Bonus polish items noticed during review**
  - `renderSettingsPanel` (`internal/tui/model.go:3497`): truncate or cap height of `a.settingsMsg` so long errors/summaries don't push past the panel height.
  - `renderModelPicker` (`internal/tui/model.go:2785`): compute `availModelW` using `lipgloss.Width` instead of `len(tag) + len(ctxBadge)`.
  - `renderModelPicker` / `renderSettingsPanel` reuse `a.theme.helpBox`; optional dedicated theme selectors could allow independent customization later.

---

## Maintainability

- [ ] **Split `internal/tui/model.go` (3,903 lines)**
  - `model.go` currently mixes `App` state, `Update()`/`View()`, slash commands, suggestions, header/footer, help/stats, model picker, settings panel, session picker, and prompt editor launch.
  - Natural follow-up (separate refactor PR/commit from behavior fixes): extract `model_picker.go`, `settings_panel.go`, `session_picker.go`, `suggestions.go`, and `help_drawer.go` to match the existing pattern (`git_panel.go`, `git_history.go`, `approval.go`, `selection.go`, `clipboard.go`, `renderer.go`).

---

## Suggested Implementation Order

1. **Quick bugfix batch**: all 10 items under **Concrete Bugs** (small, surgical fixes + unit tests).
2. **Local-model UX polish**: prefill/generating phase + elapsed timer, context pressure colors, chat `↓` scroll indicator, priority truncation in header/footer, Git tab bar narrow-width fit, and diff resize re-wrap.
3. **Ergonomics & cleanup**: auto-growing composer and `model.go` file split.
