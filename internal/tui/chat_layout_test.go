package tui

import (
	"strings"
	"testing"
	"time"

	"charm.land/lipgloss/v2"
)

func TestChatLayoutGroupsAgentRoundsWithMutedSeparator(t *testing.T) {
	cfg := renderConfig{
		ready:              true,
		chatW:              80,
		theme:              defaultTheme(),
		themeGen:           1,
		hideInlineThinking: true,
		hideInlineTools:    true,
	}
	entries := []entrySnap{
		{id: 1, rev: 1, kind: entryUser, text: "fix the bug"},
		{id: 2, rev: 1, kind: entryThinking, text: "checking code"},
		{id: 3, rev: 1, kind: entryAssistant, text: "round 1 thought"},
		{id: 4, rev: 1, kind: entryTool, toolName: "read_file", target: "sandbox", duration: 10 * time.Millisecond},
		{id: 5, rev: 1, kind: entryAssistant, text: "round 2 thought"},
		{id: 6, rev: 1, kind: entryTool, toolName: "edit_file", target: "sandbox", duration: 20 * time.Millisecond},
		{id: 7, rev: 1, kind: entryAssistant, text: "final output"},
		{id: 8, rev: 1, kind: entryUser, text: "second question"},
		{id: 9, rev: 1, kind: entryAssistant, text: "second answer"},
	}

	r := newPaneRenderer()
	out := stripANSI(r.renderChatPane(entries, cfg))

	if got := strings.Count(out, "\novalcode\n"); got != 2 {
		t.Fatalf("expected exactly 2 'ovalcode' headers (one per turn), got %d:\n%s", got, out)
	}
	if strings.Contains(out, "ovalcode:") || strings.Contains(out, "You:") {
		t.Fatalf("expected colonless 'ovalcode' and '› ' prompt band, got:\n%s", out)
	}
	if got := strings.Count(out, strings.Repeat("─", 16)); got != 2 {
		t.Fatalf("expected 2 muted round separators inside turn 1 (3 rounds), got %d:\n%s", got, out)
	}
	// Verify round ordering stays intact.
	i1 := strings.Index(out, "round 1 thought")
	i2 := strings.Index(out, "round 2 thought")
	i3 := strings.Index(out, "final output")
	if !(i1 >= 0 && i1 < i2 && i2 < i3) {
		t.Fatalf("unexpected round ordering in:\n%s", out)
	}
}

func TestChatLayoutCompactAndExpandedTurnActivity(t *testing.T) {
	entries := []entrySnap{
		{id: 1, rev: 1, kind: entryUser, text: "inspect repo"},
		{id: 2, rev: 1, kind: entryThinking, text: "first reasoning step"},
		{id: 3, rev: 1, kind: entryTool, toolName: "read_file", target: "sandbox", args: "a.go", text: "alpha body", duration: 12 * time.Millisecond},
		{id: 4, rev: 1, kind: entryAssistant, text: "checking more"},
		{id: 5, rev: 1, kind: entryThinking, text: "second reasoning step"},
		{id: 6, rev: 1, kind: entryTool, toolName: "run_command", target: "sandbox", args: "go test", text: "PASS body", duration: 45 * time.Millisecond},
		{id: 7, rev: 1, kind: entryAssistant, text: "all done"},
	}

	r := newPaneRenderer()
	// 1. Default collapsed: compact 1-line thinking + 1-line latest tool directly under user prompt.
	compactCfg := renderConfig{
		ready:       true,
		chatW:       84,
		theme:       defaultTheme(),
		themeGen:    1,
		expandTools: false,
	}
	compactOut := stripANSI(r.renderChatPane(entries, compactCfg))

	promptIdx := strings.Index(compactOut, "› inspect repo")
	thinkIdx := strings.Index(compactOut, "▸ thinking: 41 chars (2 steps)")
	toolIdx := strings.Index(compactOut, "▸ 2 tools · latest: run_command(go test)")
	agentIdx := strings.Index(compactOut, "ovalcode")
	if !(promptIdx >= 0 && promptIdx < thinkIdx && thinkIdx < toolIdx && toolIdx < agentIdx) {
		t.Fatalf("expected order user -> compact thinking -> compact latest tool -> ovalcode:\n%s", compactOut)
	}
	if strings.Contains(compactOut, "PASS body") || strings.Contains(compactOut, "first reasoning step") {
		t.Fatalf("expected collapsed activity to hide bodies:\n%s", compactOut)
	}

	// 2. Expanded (Ctrl+O): full thinking + tools with most recent tool on top.
	expandedCfg := compactCfg
	expandedCfg.expandTools = true
	expandedOut := stripANSI(r.renderChatPane(entries, expandedCfg))

	if !strings.Contains(expandedOut, "first reasoning step") || !strings.Contains(expandedOut, "second reasoning step") {
		t.Fatalf("expected expanded thinking prose:\n%s", expandedOut)
	}
	latestIdx := strings.Index(expandedOut, "run_command")
	olderIdx := strings.Index(expandedOut, "read_file")
	if !(latestIdx >= 0 && olderIdx >= 0 && latestIdx < olderIdx) {
		t.Fatalf("expected most recent tool (run_command) above older tool (read_file):\n%s", expandedOut)
	}
	if !strings.Contains(expandedOut, "PASS body") || !strings.Contains(expandedOut, "alpha body") {
		t.Fatalf("expected expanded tool outputs:\n%s", expandedOut)
	}
}

func TestUserPromptBandAcrossDarkLightAndMonochromeThemes(t *testing.T) {
	for _, name := range []string{"tokyo-night", "tokyo-light", "monochrome"} {
		th, _ := LoadTheme("", name)
		got := renderUserPrompt("hello\nworld line that is fairly long for wrapping check", 34, th)
		for _, line := range strings.Split(got, "\n") {
			if w := lipgloss.Width(line); w != 34 {
				t.Errorf("theme %s: expected user prompt row width 34, got %d (%q)", name, w, stripANSI(line))
			}
		}
		plain := stripANSI(got)
		if !strings.Contains(plain, "› hello") {
			t.Errorf("theme %s: expected prompt prefix, got:\n%s", name, plain)
		}
		if name == "monochrome" {
			if th.hasUserPromptBG || !strings.Contains(plain, "▌") {
				t.Errorf("monochrome: expected left-bar fallback without bg fill, got:\n%s", plain)
			}
		} else {
			if !th.hasUserPromptBG || !strings.Contains(got, "\x1b[48;2;") {
				t.Errorf("theme %s: expected truecolor background band, got %q", name, got)
			}
		}
	}
}
