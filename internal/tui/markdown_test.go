package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/LukeKvamme/ovalcode/internal/config"
	"github.com/LukeKvamme/ovalcode/internal/core"
)

func assertMaxWidth(t *testing.T, rendered string, maxW int) {
	t.Helper()
	for i, line := range strings.Split(rendered, "\n") {
		if w := lipgloss.Width(line); w > maxW {
			t.Errorf("line %d width %d exceeds maxW %d:\n%q", i+1, w, maxW, stripANSI(line))
		}
	}
}

func TestMarkdownInlinePreservesIntraWordUnderscores(t *testing.T) {
	th := defaultTheme()
	src := "Set `approved_tools` or my_var_name and _real italic_ plus **bold** and [docs](https://example.com)."
	out := renderMarkdown(src, 80, th, false)
	plain := stripANSI(out)

	flat := strings.Join(strings.Fields(plain), " ")
	for _, mustKeep := range []string{"approved_tools", "my_var_name", "real italic", "bold", "docs (https://example.com)"} {
		if !strings.Contains(flat, mustKeep) {
			t.Fatalf("expected %q in rendered plain output:\n%s", mustKeep, plain)
		}
	}
	assertMaxWidth(t, out, 80)
}

func TestMarkdownTableProportionalWordWrapAndNarrowCards(t *testing.T) {
	th := defaultTheme()
	md := `| Tool | Safe | Description |
| :--- | :---: | :--- |
| ` + "`git_status`" + ` | Yes | Read-only host repository status including branch, upstream, and dirty files |
| ` + "`git_commit`" + ` | Gated | Creates a local host commit with escaped pipe ` + "`a | b`" + ` preserved cleanly |`

	// 1. Wide pane (76 cols): renders crisp Unicode box-drawn table with word-wrapped Description!
	wide := renderMarkdown(md, 76, th, false)
	plainWide := stripANSI(wide)
	if !strings.Contains(plainWide, "╭") && !strings.Contains(plainWide, "┌") {
		t.Fatalf("expected Unicode box table in wide mode:\n%s", plainWide)
	}
	if !strings.Contains(plainWide, "| b") || !strings.Contains(plainWide, "branch, upstream, and dirty files") {
		t.Fatalf("expected multi-line word-wrapped cell & inline-code pipe preserved:\n%s", plainWide)
	}
	assertMaxWidth(t, wide, 76)
	t.Logf("\n=== Rendered 76-col Table ===\n%s", plainWide)

	// 2. Narrow pane with 6 columns (54 cols): automatically falls back to clean stacked cards!
	wideCols := `| ID | Service | Protocol | Auth | Region | Notes |
|---|---|---|---|---|---|
| 1 | Gateway | HTTPS | JWT | us-east | Primary ingress router |
| 2 | Worker | gRPC | mTLS | us-west | Background job runner |`
	narrow := renderMarkdown(wideCols, 54, th, false)
	plainNarrow := stripANSI(narrow)
	if !strings.Contains(plainNarrow, "Row 1") || !strings.Contains(plainNarrow, "Gateway") {
		t.Fatalf("expected stacked card fallback for narrow 6-column table:\n%s", plainNarrow)
	}
	assertMaxWidth(t, narrow, 54)
	t.Logf("\n=== Rendered 54-col Stacked Card Fallback ===\n%s", plainNarrow)
}

func TestMarkdownHeadingsListsBlockquotesAndCodeHighlight(t *testing.T) {
	th := defaultTheme()
	md := `# Architecture Overview

## Key Invariants

- [x] **Host-side inference** keeps credentials out of the sandbox and wraps cleanly across narrow lines without breaking words.
- [ ] *Worktree lanes* run isolated feature branches.
  - Nested bullet detail.

> Keep ` + "`internal/core`" + ` decoupled from UI packages.

---

` + "```go\n// Greet prints a greeting\nfunc Greet(name string) int {\n\treturn len(name) + 42\n}\n```"

	out := renderMarkdown(md, 68, th, false)
	plain := stripANSI(out)
	for _, want := range []string{"Architecture Overview", "━━", "☑", "☐", "◦ Nested bullet detail.", "┃", "╭─ go", "func Greet"} {
		if !strings.Contains(plain, want) {
			t.Errorf("expected %q in rendered Markdown:\n%s", want, plain)
		}
	}
	assertMaxWidth(t, out, 68)
}

func TestStreamingMermaidCalmAndCopyRemainsRawMarkdown(t *testing.T) {
	cfg := &config.Resolved{
		GlobalDir:    t.TempDir(),
		WorkspaceDir: t.TempDir(),
		Settings:     config.StarterSettings(),
	}
	eng := &stubEngine{cfg: cfg, events: make(chan core.Event, 4), thinking: config.ThinkingAuto}
	app := NewApp(eng)
	var copied string
	app.clipboardFn = func(s string) error {
		copied = s
		return nil
	}
	app.Update(tea.WindowSizeMsg{Width: 100, Height: 30})

	// 1. Mid-stream unclosed Mermaid block renders calmly without broken boxes.
	partial := "Architecture:\n```mermaid\nflowchart TD\n    A[Host] --> B[Sandbox]"
	app.turnActive = true
	app.entries = []viewEntry{
		{kind: entryUser, text: "Draw architecture"},
		{kind: entryAssistant, text: partial},
	}
	app.refreshViewport()
	if !strings.Contains(stripANSI(app.paneRaw["chat"]), "mermaid (streaming…)") {
		t.Fatalf("expected calm streaming frame for unclosed mermaid block:\n%s", stripANSI(app.paneRaw["chat"]))
	}

	// 2. Closing fence + TurnFinished snaps into rendered box diagram & caches cleanly!
	complete := partial + "\n```"
	app.turnActive = false
	app.entries[1].text = complete
	app.refreshViewport()
	renderedChat := stripANSI(app.paneRaw["chat"])
	if !strings.Contains(renderedChat, "Host") || !strings.Contains(renderedChat, "Sandbox") || !strings.Contains(renderedChat, "▼") {
		t.Fatalf("expected rendered Mermaid box diagram after close:\n%s", renderedChat)
	}
	cachedBeforeTheme := app.entries[1].cachedRendered
	if cachedBeforeTheme == "" {
		t.Fatal("expected rendered assistant entry to populate per-entry cache")
	}

	// 3. Hot-swapping theme invalidates cache and repaints cleanly!
	app.applyTheme("gruvbox-dark")
	app.refreshViewport()
	if app.entries[1].cachedThemeGen != app.themeGen {
		t.Fatal("expected cache invalidated and updated to new themeGen")
	}

	// 4. /copy and /copy code STILL return 100% lossless raw Markdown & Mermaid!
	app.handleSlashCommand("/copy")
	if copied != complete {
		t.Fatalf("/copy altered raw Markdown source:\ngot:  %q\nwant: %q", copied, complete)
	}
	app.handleSlashCommand("/copy code")
	if !strings.Contains(copied, "flowchart TD") || !strings.Contains(copied, "A[Host] --> B[Sandbox]") {
		t.Fatalf("/copy code did not return raw Mermaid source: %q", copied)
	}
}
