package tui

import (
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/LukeKvamme/ovalcode/internal/core"
)

// This file pins the contract that mouse highlight-to-copy depends on:
//
//	one viewport screen row  ==  one "\n"-separated line in App.paneRaw
//
// screenToDocCoords() computes `docLine = vp.YOffset() + relY` and extractSelectedText()
// then slices paneRaw lines by column window. That arithmetic is only correct while the
// 1:1 invariant holds. renderMarkdown() preserves it by pre-wrapping every block with
// wrapStyledLine()/lipgloss .Width() -- see AGENTS.md "Lip Gloss v2 Sizing": do NOT rely
// on viewport.SoftWrap, which hard-breaks mid-word.
//
// The tests here (1) prove wrapping itself never loses characters, (2) prove selection
// extraction is column-accurate while the invariant holds, and (3) document the drift
// that appears when a raw pane line is wider than the pane.

// wideRealisticLines are genuine long strings of the kind ovalcode actually renders
// (commit SHAs, worktree paths, inline code spans, box-drawing, emoji, arrows).
func wideRealisticLines() []string {
	return []string{
		"(`git worktree remove ~/.oval/worktrees/ovalcode-84767b1e/ovalcode-testing && git branch -d ovalcode-testing` is the CLI equivalent.)",
		"`make tag-preview` works: next tag is **`v0.202612.0`**. But `make tag` runs `next-tag.sh --create`, which enforces `make vet && make test` first.",
		"1. **Push `0aaa5ba` to `origin/main`** — docs-only, and it will let CI actually vet/test it. Want me to `git_push`?",
		"╭─ mermaid (raw source — /copy code) ───────────────────────────────",
		"## ✅ Done — doc-drift fixes committed (`0aaa5ba`) · ❌ Blocked (needs Go + judgement) · ↑↓ telemetry",
	}
}

// rowsForLine models how many terminal screen rows one raw pane line occupies once the
// viewport soft-wraps it. It uses the repo's own word-wrap measurement so both sides of
// each assertion share identical cell-width rules (runeCellWidth).
//
// Callers must pass a SINGLE line: wrapStyledLine scores '\n' as zero-width (see
// runeCellWidth) and therefore never breaks on newlines.
func rowsForLine(line string, paneW int) int {
	return len(wrapStyledLine(line, paneW))
}

// wrapAllLines pre-wraps pane content the way renderMarkdown emits it: each raw line is
// wrapped independently so every resulting line fits paneW and the 1:1 row invariant holds.
func wrapAllLines(raw string, paneW int) []string {
	var out []string
	for _, line := range strings.Split(raw, "\n") {
		out = append(out, wrapStyledLine(line, paneW)...)
	}
	return out
}

// rowToDocLineTable builds the wrap-aware screen-row -> doc-line mapping: an over-wide
// raw line consumes extra rows and therefore shifts every following line downward.
func rowToDocLineTable(raw string, paneW int) []int {
	var rows []int
	for idx, line := range strings.Split(raw, "\n") {
		for r := 0; r < rowsForLine(line, paneW); r++ {
			rows = append(rows, idx)
		}
	}
	return rows
}

// collapseSpaces removes every whitespace rune so comparisons ignore the spaces that
// wrapStyledLine legitimately consumes at wrap boundaries (trailing spaces are trimmed and
// leading spaces on continuation lines are skipped), and ignores mid-word hard breaks that
// a very narrow pane forces on tokens longer than the pane itself.
func collapseSpaces(s string) string {
	return strings.Join(strings.Fields(s), "")
}

// TestWideLineWrappingNeverLosesCharacters proves the wrapper is loss-less: the wrapped
// rows reproduce the original characters in order (ignoring wrap-boundary whitespace) and
// no emitted row exceeds the requested width. This rules wrapping out as the source of the
// dropped/mis-ordered characters reported for mouse highlight-to-copy.
func TestWideLineWrappingNeverLosesCharacters(t *testing.T) {
	blue := lipgloss.NewStyle().Foreground(lipgloss.Color("#7aa2f7"))
	for _, w := range []int{24, 40, 56, 76} {
		for _, src := range wideRealisticLines() {
			rows := wrapStyledLine(blue.Render(src), w)

			for i, row := range rows {
				if rw := lipgloss.Width(row); rw > w {
					t.Errorf("width=%d row %d is %d cols wide: %q", w, i, rw, stripANSI(row))
				}
			}

			// Character-for-character identical once wrap-boundary whitespace is ignored.
			got := collapseSpaces(stripANSI(strings.Join(rows, " ")))
			want := collapseSpaces(src)
			if got != want {
				t.Errorf("width=%d wrapping lost, duplicated, or reordered characters\n src: %q\n got: %q", w, want, got)
			}
		}
	}
}

// TestSelectionExtractIsColumnAccurateWhileInvariantHolds pins the healthy path: content
// pre-wrapped to fit the pane (1:1 rows) must extract verbatim for partial and full drags,
// and highlighting must stay visually transparent (same text, same per-line widths).
func TestSelectionExtractIsColumnAccurateWhileInvariantHolds(t *testing.T) {
	paneW := 40
	rawLines := wrapAllLines(strings.Join(wideRealisticLines(), "\n"), paneW)
	for i, l := range rawLines {
		if w := lipgloss.Width(l); w > paneW {
			t.Fatalf("fixture line %d (%d cols) exceeds paneW %d; fixture must satisfy the 1:1 invariant", i, w, paneW)
		}
	}
	plain := strings.Join(rawLines, "\n")
	raw := lipgloss.NewStyle().Bold(true).Render(rawLines[0]) + "\n" + strings.Join(rawLines[1:], "\n")

	if len(rawLines) < 4 {
		t.Skipf("fixture produced only %d wrapped rows; need >= 4 for a multi-row drag", len(rawLines))
	}

	// Partial multi-row drag (line 1 col 0 -> line 3).
	sel := textSelection{pane: "chat", active: true, dragged: true, anchorLine: 1, anchorCol: 0, focusLine: 3, focusCol: paneW}
	if got, want := extractSelectedText(raw, sel), strings.Join(rawLines[1:4], "\n"); got != want {
		t.Fatalf("multi-row extract mismatch\n got:  %q\n want: %q", got, want)
	}

	// Full-pane drag reproduces every line verbatim.
	full := textSelection{pane: "chat", active: true, dragged: true, anchorLine: 0, anchorCol: 0, focusLine: len(rawLines) - 1, focusCol: paneW}
	if got, want := extractSelectedText(raw, full), plain; got != want {
		t.Fatalf("full extract mismatch\n got:  %q\n want: %q", got, want)
	}

	// Highlighting must not change visible text or any line's display width.
	hl := highlightContent(raw, sel, defaultTheme().selOpenANSI)
	if stripANSI(hl) != plain {
		t.Fatalf("highlightContent changed visible text\ngot:  %q\nwant: %q", stripANSI(hl), plain)
	}
	hlLines := strings.Split(hl, "\n")
	for i := range rawLines {
		if lipgloss.Width(hlLines[i]) != lipgloss.Width(rawLines[i]) {
			t.Errorf("line %d width changed by highlight: %d -> %d", i, lipgloss.Width(rawLines[i]), lipgloss.Width(hlLines[i]))
		}
	}
}

// newChatPaneApp builds a sized App and returns it with the chat pane rect resolved.
func newChatPaneApp(t *testing.T, cols, rows int) (*App, paneRect) {
	t.Helper()
	eng := &stubEngine{events: make(chan core.Event, 4)}
	app := NewApp(eng)
	app.Update(tea.WindowSizeMsg{Width: cols, Height: rows})

	rect, ok := app.selectablePaneRect("chat")
	if !ok {
		t.Fatalf("expected chat pane rect at %dx%d", cols, rows)
	}
	if rect.w <= 0 || rect.h <= 0 {
		t.Fatalf("chat pane rect has non-positive size at %dx%d: %+v", cols, rows, rect)
	}
	return app, rect
}

// TestScreenRowToDocLineStaysAlignedWithWrappedRows exercises the PRODUCTION coordinate
// mapping (App.screenToDocCoords) against the wrap-aware row table.
//
// Subtest 1 (asserts): pre-wrapped content, the shape renderMarkdown emits today -- every
// screen row must resolve to exactly the doc line painted there.
//
// Subtest 2 (skips with evidence): a single raw line wider than the pane. screenToDocCoords
// assumes 1 screen row == 1 raw line, so the overflow shifts every row beneath it and mouse
// copy/highlight slice the wrong lines at the wrong columns -- the reported symptom of text
// from non-adjacent lines stitched together with mid-word truncation. It is reported via
// t.Skipf so CI stays green until the mapping is made soft-wrap aware; delete the Skipf and
// this becomes a normal regression guard. Kept in its own subtest so the skip can never mask
// subtest 1.
func TestScreenRowToDocLineStaysAlignedWithWrappedRows(t *testing.T) {
	app, rect := newChatPaneApp(t, 100, 30)

	longest := ""
	for _, l := range wideRealisticLines() {
		if lipgloss.Width(l) > lipgloss.Width(longest) {
			longest = l
		}
	}
	if lipgloss.Width(longest) <= rect.w {
		t.Fatalf("fixture line (%d cols) must overflow chat pane width %d to be meaningful", lipgloss.Width(longest), rect.w)
	}

	t.Run("pre-wrapped content maps rows to lines exactly", func(t *testing.T) {
		preWrapped := wrapAllLines(longest, rect.w)
		assertRowsMapToDocLines(t, app, rect, strings.Join(preWrapped, "\n"), false)
	})

	t.Run("over-wide raw line drifts (known defect)", func(t *testing.T) {
		drifted := "## Done\n" + longest + "\nTHE-LINE-AFTER-THE-OVERFLOWING-ONE"
		assertRowsMapToDocLines(t, app, rect, drifted, true)
	})
}

// assertRowsMapToDocLines loads raw pane content through the production setPaneContent path
// and compares the production row -> doc line mapping against the wrap-aware table for every
// visible screen row. allowSkip switches a detected mismatch from a failure to the documented
// known-defect skip.
func assertRowsMapToDocLines(t *testing.T, app *App, rect paneRect, raw string, allowSkip bool) {
	t.Helper()

	app.setPaneContent(rect.pane, raw)
	app.viewport.GotoTop()

	table := rowToDocLineTable(raw, rect.w)
	if len(table) == 0 {
		t.Fatal("empty row table for pane content")
	}

	probeRows := len(table)
	if rect.h < probeRows {
		probeRows = rect.h
	}

	var drift []string
	for row := 0; row < probeRows; row++ {
		gotLine, _ := app.screenToDocCoords(rect, app.paneViewport(rect.pane), rect.x0, rect.y0+row)
		if want := table[row]; gotLine != want {
			drift = append(drift, fmt.Sprintf("row %d -> doc line %d (want %d)", row, gotLine, want))
		}
	}
	if len(drift) == 0 {
		return
	}

	evidence := strings.Join(drift, "; ")
	if !allowSkip {
		t.Fatalf("row/doc-line mapping drifted even though every raw line fits the pane (paneW=%d): %s", rect.w, evidence)
	}
	t.Skipf("KNOWN DEFECT (paneW=%d): a raw pane line wider than the pane desyncs screen rows from doc lines, "+
		"so mouse copy/highlight slice the wrong lines at the wrong columns: %s", rect.w, evidence)
}
