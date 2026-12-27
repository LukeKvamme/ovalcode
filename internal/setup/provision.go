package setup

import (
	"fmt"
	"os/exec"
	"runtime"
	"strings"

	"github.com/LukeKvamme/ovalcode/internal/config"
	"github.com/LukeKvamme/ovalcode/internal/sandbox"
)

// ProvisionStep describes one host setup action for OS-native sandboxing.
type ProvisionStep struct {
	ID          string
	Title       string
	Description string
	NeedsSudo   bool
	Commands    []string
}

// BuildProvisionPlan inspects the current host environment and returns any missing
// installation step required for OS-native sandboxing (bubblewrap on Linux/WSL2).
func BuildProvisionPlan(env sandbox.HostEnvStatus, backend string) []ProvisionStep {
	if strings.EqualFold(strings.TrimSpace(backend), config.SandboxBackendNone) {
		return nil
	}
	if env.GOOS == "linux" && !env.BwrapInstalled {
		cmds := linuxBwrapInstallCommands()
		return []ProvisionStep{{
			ID:          "install_bwrap",
			Title:       "Install bubblewrap (bwrap)",
			Description: "Lightweight unprivileged Linux namespace sandbox (~5ms startup, no daemon).",
			NeedsSudo:   true,
			Commands:    cmds,
		}}
	}
	return nil
}

func linuxBwrapInstallCommands() []string {
	switch {
	case hasBinary("apt-get"):
		return []string{"sudo apt-get update && sudo apt-get install -y bubblewrap"}
	case hasBinary("dnf"):
		return []string{"sudo dnf install -y bubblewrap"}
	case hasBinary("pacman"):
		return []string{"sudo pacman -S --noconfirm bubblewrap"}
	case hasBinary("apk"):
		return []string{"sudo apk add bubblewrap"}
	default:
		return []string{"sudo apt-get update && sudo apt-get install -y bubblewrap"}
	}
}

func hasBinary(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

// BuildExecCommand constructs an interactive command suitable for tea.ExecProcess that runs
// each step transparently and pauses before returning to the TUI so output stays readable.
func BuildExecCommand(steps []ProvisionStep) *exec.Cmd {
	if runtime.GOOS == "windows" {
		var cmds []string
		for _, s := range steps {
			cmds = append(cmds, fmt.Sprintf(`Write-Host "==> %s" -ForegroundColor Cyan`, s.Title))
			cmds = append(cmds, s.Commands...)
		}
		cmds = append(cmds, `Read-Host "Press Enter to return to oval setup"`)
		return exec.Command("powershell", "-NoProfile", "-Command", strings.Join(cmds, "; "))
	}

	var b strings.Builder
	b.WriteString("run_setup() {\n")
	b.WriteString("  set -e\n")
	for i, step := range steps {
		fmt.Fprintf(&b, "  printf '\\n\\033[1;34m[%d/%d] %s\\033[0m\\n'\n", i+1, len(steps), escapeSingleQuoted(step.Title))
		for _, c := range step.Commands {
			fmt.Fprintf(&b, "  printf '\\033[2m$ %s\\033[0m\\n'\n", escapeSingleQuoted(c))
			fmt.Fprintf(&b, "  %s\n", c)
		}
	}
	b.WriteString("}\n")
	b.WriteString("if run_setup; then\n")
	b.WriteString("  printf '\\n\\033[1;32m✓ Sandbox setup steps completed!\\033[0m\\n'\n")
	b.WriteString("else\n")
	b.WriteString("  printf '\\n\\033[1;31m✖ Setup stopped with an error (see output above).\\033[0m\\n'\n")
	b.WriteString("fi\n")
	b.WriteString("printf '\\nPress Enter to return to oval setup...'\n")
	b.WriteString("read -r _ </dev/tty || true\n")

	return exec.Command("bash", "-c", b.String())
}

func escapeSingleQuoted(s string) string {
	return strings.ReplaceAll(s, "'", `'\''`)
}
