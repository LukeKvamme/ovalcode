package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
)

const copyToastDuration = 3 * time.Second

type copyToastClearMsg struct {
	seq int
}

type clipboardResultMsg struct {
	err error
}

// copyText copies text to the clipboard using BOTH OSC 52 (instant via Bubble Tea v2)
// and an asynchronous native host clipboard fallback (clip.exe/powershell.exe on WSL2,
// pbcopy on macOS, wl-copy/xclip/xsel on Linux), and displays a footer confirmation toast.
func (a *App) copyText(text, label string) tea.Cmd {
	if text == "" {
		return a.showToast("Nothing to copy")
	}

	var toast string
	charCount := len([]rune(text))
	sizeStr := formatCharCount(charCount)
	if label != "" {
		toast = fmt.Sprintf("✓ Copied %s (%s)", label, sizeStr)
	} else {
		toast = fmt.Sprintf("✓ Copied %s", sizeStr)
	}
	toastCmd := a.showToast(toast)

	// Test seam: allow unit tests to capture clipboard writes without touching host OS clipboard.
	if a.clipboardFn != nil {
		if err := a.clipboardFn(text); err != nil {
			return a.showToast("✖ Copy failed: " + err.Error())
		}
		return toastCmd
	}

	// 1. Instant OSC 52 via Bubble Tea v2 (UTF-8 native across Windows Terminal, Ghostty,
	//    Kitty, Alacritty, WezTerm, iTerm2, tmux, SSH).
	oscCmd := tea.SetClipboard(text)

	// 2. Async native host clipboard fallback (non-blocking).
	hostCmd := func() tea.Msg {
		return clipboardResultMsg{err: writeHostClipboard(text)}
	}

	return tea.Batch(oscCmd, hostCmd, toastCmd)
}

func (a *App) showToast(msg string) tea.Cmd {
	a.toastSeq++
	seq := a.toastSeq
	a.toastMsg = msg
	return tea.Tick(copyToastDuration, func(time.Time) tea.Msg {
		return copyToastClearMsg{seq: seq}
	})
}

func formatCharCount(n int) string {
	if n >= 1000 {
		return fmt.Sprintf("%.1fk chars", float64(n)/1000.0)
	}
	if n == 1 {
		return "1 char"
	}
	return fmt.Sprintf("%d chars", n)
}

// handleCopyCommand implements `/copy`, `/copy code`, and `/copy all`.
func (a *App) handleCopyCommand(arg string) tea.Cmd {
	entries := a.currentEntriesSnapshot()
	sub := strings.ToLower(strings.TrimSpace(arg))
	switch sub {
	case "", "last", "turn":
		text := extractLastTurnAssistant(entries)
		if text == "" {
			return a.showToast("Nothing to copy from the latest turn")
		}
		return a.copyText(text, "")

	case "code", "block":
		code, lang := extractLastCodeBlock(entries)
		if code == "" {
			return a.showToast("No fenced code block found in the latest turn")
		}
		lbl := "code block"
		if lang != "" {
			lbl = lang + " block"
		}
		return a.copyText(code, lbl)

	case "all", "session", "transcript":
		text := extractFullTranscript(entries)
		if text == "" {
			return a.showToast("Session has no messages to copy")
		}
		return a.copyText(text, "transcript")

	default:
		a.appendLocalEntry(viewEntry{
			kind: entryError,
			text: "Usage: /copy [code|all]  (default copies all assistant output since your last prompt)",
		})
		return nil
	}
}

// extractLastTurnAssistant gathers every assistant output entry produced after the
// most recent user message (joining multi-step assistant blocks cleanly with "\n\n").
func extractLastTurnAssistant(entries []viewEntry) string {
	startIdx := 0
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].kind == entryUser {
			startIdx = i + 1
			break
		}
	}
	var parts []string
	for i := startIdx; i < len(entries); i++ {
		if entries[i].kind != entryAssistant {
			continue
		}
		txt := strings.TrimSpace(entries[i].text)
		if txt != "" {
			parts = append(parts, txt)
		}
	}
	return strings.Join(parts, "\n\n")
}

// extractLastCodeBlock returns the inner text and optional language tag of the last
// Markdown fenced code block in the latest turn (or most recent assistant entry if none
// occurred after the last user message).
func extractLastCodeBlock(entries []viewEntry) (code string, lang string) {
	source := extractLastTurnAssistant(entries)
	if source == "" {
		// Fall back to the most recent assistant message with a code fence.
		for i := len(entries) - 1; i >= 0; i-- {
			if entries[i].kind == entryAssistant && strings.TrimSpace(entries[i].text) != "" {
				c, l := parseLastFencedBlock(entries[i].text)
				if c != "" {
					return c, l
				}
			}
		}
		return "", ""
	}
	return parseLastFencedBlock(source)
}

func parseLastFencedBlock(text string) (code string, lang string) {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	inFence := false
	fenceChar := byte(0)
	fenceLen := 0
	curLang := ""
	var curLines []string

	lastCode := ""
	lastLang := ""

	for _, line := range lines {
		trimmed := strings.TrimLeft(line, " \t")
		if !inFence {
			if ch, n, rest, ok := matchFenceOpen(trimmed); ok {
				inFence = true
				fenceChar = ch
				fenceLen = n
				fields := strings.Fields(rest)
				if len(fields) > 0 {
					curLang = fields[0]
				} else {
					curLang = ""
				}
				curLines = nil
			}
			continue
		}
		if isFenceClose(trimmed, fenceChar, fenceLen) {
			lastCode = strings.Join(curLines, "\n")
			lastLang = curLang
			inFence = false
			curLines = nil
			continue
		}
		curLines = append(curLines, line)
	}
	// If the model ended mid-fence without closing it, still allow copying what was emitted.
	if inFence && len(curLines) > 0 && lastCode == "" {
		lastCode = strings.Join(curLines, "\n")
		lastLang = curLang
	}
	return lastCode, lastLang
}

func matchFenceOpen(trimmed string) (ch byte, n int, rest string, ok bool) {
	if len(trimmed) < 3 {
		return 0, 0, "", false
	}
	c := trimmed[0]
	if c != '`' && c != '~' {
		return 0, 0, "", false
	}
	i := 0
	for i < len(trimmed) && trimmed[i] == c {
		i++
	}
	if i < 3 {
		return 0, 0, "", false
	}
	after := trimmed[i:]
	// CommonMark rule: backtick info strings cannot contain backticks.
	if c == '`' && strings.ContainsRune(after, '`') {
		return 0, 0, "", false
	}
	return c, i, strings.TrimSpace(after), true
}

func isFenceClose(trimmed string, ch byte, minLen int) bool {
	if len(trimmed) < minLen || trimmed[0] != ch {
		return false
	}
	i := 0
	for i < len(trimmed) && trimmed[i] == ch {
		i++
	}
	return i >= minLen && strings.TrimSpace(trimmed[i:]) == ""
}

// extractFullTranscript formats user & assistant messages from the session cleanly as Markdown.
func extractFullTranscript(entries []viewEntry) string {
	var parts []string
	for _, ent := range entries {
		txt := strings.TrimSpace(ent.text)
		if txt == "" {
			continue
		}
		switch ent.kind {
		case entryUser:
			parts = append(parts, "## You\n\n"+txt)
		case entryAssistant:
			parts = append(parts, "## ovalcode\n\n"+txt)
		}
	}
	return strings.Join(parts, "\n\n---\n\n")
}

// writeHostClipboard writes text to the host OS clipboard using native CLI utilities when
// available. Errors are non-fatal because OSC 52 already runs in parallel.
func writeHostClipboard(text string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	var name string
	var args []string

	switch runtime.GOOS {
	case "darwin":
		if p, err := exec.LookPath("pbcopy"); err == nil {
			name = p
		}
	case "windows":
		name, args = windowsClipboardCmd(text)
	default:
		// Linux / WSL2: prefer native Wayland/X11 clipboards when display server is present,
		// then fall back to WSL2 Windows clipboard utilities.
		switch {
		case os.Getenv("WAYLAND_DISPLAY") != "" && hasBin("wl-copy"):
			name = "wl-copy"
		case os.Getenv("DISPLAY") != "" && hasBin("xclip"):
			name, args = "xclip", []string{"-selection", "clipboard"}
		case os.Getenv("DISPLAY") != "" && hasBin("xsel"):
			name, args = "xsel", []string{"--clipboard", "--input"}
		default:
			name, args = windowsClipboardCmd(text)
		}
	}

	if name == "" {
		return errors.New("no host clipboard command found")
	}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin = strings.NewReader(text)
	return cmd.Run()
}

func windowsClipboardCmd(text string) (string, []string) {
	if hasBin("win32yank.exe") {
		return "win32yank.exe", []string{"-i"}
	}
	// clip.exe is instant (<20ms) and lossless for ASCII; for non-ASCII UTF-8 (box chars,
	// arrows, checkmarks, Unicode), use powershell.exe with explicit UTF-8 input encoding
	// so Windows doesn't corrupt UTF-8 via the legacy OEM codepage.
	if isPureASCII(text) && hasBin("clip.exe") {
		return "clip.exe", nil
	}
	if hasBin("powershell.exe") {
		return "powershell.exe", []string{
			"-NoProfile", "-NonInteractive", "-Command",
			"[Console]::InputEncoding=[System.Text.Encoding]::UTF8; Set-Clipboard -Value ([Console]::In.ReadToEnd())",
		}
	}
	if hasBin("clip.exe") {
		return "clip.exe", nil
	}
	return "", nil
}

func hasBin(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

func isPureASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}
