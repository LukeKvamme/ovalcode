package tui

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/LukeKvamme/ovalcode/internal/config"
)

func (a *App) launchPromptEditor(scope string) tea.Cmd {
	cfg := a.eng.Config()
	if cfg == nil {
		a.settingsMsg = "✖ Configuration not loaded"
		return nil
	}
	cmd, meta, err := preparePromptEdit(cfg, scope)
	if err != nil {
		a.settingsMsg = "✖ " + err.Error()
		return nil
	}
	return tea.ExecProcess(cmd, func(execErr error) tea.Msg {
		meta.err = execErr
		return meta
	})
}

func (a *App) handlePromptEdited(m promptEditedMsg) {
	if m.err != nil {
		if m.scope == "repo" && m.createdNew {
			cleanupUnchangedPromptFile(m.path, m.seededContent)
		}
		a.settingsMsg = "✖ Editor exited with error: " + m.err.Error()
		return
	}
	if m.scope == "repo" && m.createdNew {
		if cleanupUnchangedPromptFile(m.path, m.seededContent) {
			_, _ = a.eng.ReloadPrompts()
			a.settingsMsg = "No changes — repo continues inheriting global SYSTEM_PROMPT.md"
			return
		}
	}
	summary, err := a.eng.ReloadPrompts()
	if err != nil {
		a.settingsMsg = "✖ Failed to reload prompt: " + err.Error()
		return
	}
	a.settingsMsg = "✓ Prompt reloaded: " + summary
}

func preparePromptEdit(cfg *config.Resolved, scope string) (*exec.Cmd, promptEditedMsg, error) {
	var (
		path          string
		createdNew    bool
		seededContent string
	)

	switch scope {
	case "global":
		path = cfg.GlobalSystemPromptPath()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, promptEditedMsg{}, fmt.Errorf("create %s: %w", filepath.Dir(path), err)
		}
		if _, err := os.Stat(path); os.IsNotExist(err) {
			seed := config.DefaultSystemPrompt
			if strings.TrimSpace(cfg.GlobalSystemPrompt) != "" {
				seed = strings.TrimSpace(cfg.GlobalSystemPrompt)
			}
			seededContent = seed + "\n"
			if err := os.WriteFile(path, []byte(seededContent), 0o644); err != nil {
				return nil, promptEditedMsg{}, fmt.Errorf("create %s: %w", path, err)
			}
			createdNew = true
		}

	case "repo":
		path = cfg.RepoSystemPromptPath()
		if _, err := os.Stat(path); os.IsNotExist(err) {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				return nil, promptEditedMsg{}, fmt.Errorf("create %s: %w", filepath.Dir(path), err)
			}
			seed := config.DefaultSystemPrompt
			if strings.TrimSpace(cfg.GlobalSystemPrompt) != "" {
				seed = strings.TrimSpace(cfg.GlobalSystemPrompt)
			}
			seededContent = seed + "\n"
			if err := os.WriteFile(path, []byte(seededContent), 0o644); err != nil {
				return nil, promptEditedMsg{}, fmt.Errorf("create %s: %w", path, err)
			}
			createdNew = true
		}

	default:
		return nil, promptEditedMsg{}, fmt.Errorf("unknown prompt scope %q", scope)
	}

	cmd, err := resolveEditorCommand(path)
	if err != nil {
		if scope == "repo" && createdNew {
			cleanupUnchangedPromptFile(path, seededContent)
		}
		return nil, promptEditedMsg{}, err
	}
	return cmd, promptEditedMsg{
		scope:         scope,
		path:          path,
		createdNew:    createdNew,
		seededContent: seededContent,
	}, nil
}

func resolveEditorCommand(targetPath string) (*exec.Cmd, error) {
	for _, envKey := range []string{"VISUAL", "EDITOR"} {
		if raw := strings.TrimSpace(os.Getenv(envKey)); raw != "" {
			parts := strings.Fields(raw)
			if len(parts) > 0 {
				args := append(parts[1:], targetPath)
				return exec.Command(parts[0], args...), nil
			}
		}
	}
	candidates := []string{"nano", "vim", "vi"}
	if runtime.GOOS == "windows" {
		candidates = []string{"notepad", "code"}
	}
	for _, bin := range candidates {
		if p, err := exec.LookPath(bin); err == nil {
			return exec.Command(p, targetPath), nil
		}
	}
	return nil, fmt.Errorf("no editor found — set $EDITOR (e.g. export EDITOR=nano)")
}

// cleanupUnchangedPromptFile deletes a newly seeded repo SYSTEM_PROMPT.md (and removes .oval/
// only if it became empty) when the user closed the editor without making edits.
func cleanupUnchangedPromptFile(path, seededContent string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	if strings.TrimSpace(string(data)) == "" || string(data) == seededContent {
		_ = os.Remove(path)
		_ = os.Remove(filepath.Dir(path)) // succeeds only if .oval/ is empty
		return true
	}
	return false
}
