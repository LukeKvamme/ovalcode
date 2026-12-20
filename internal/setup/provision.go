package setup

import (
	"fmt"
	"os/exec"
	"runtime"
	"strings"

	"github.com/LukeKvamme/ovalcode/internal/config"
	"github.com/LukeKvamme/ovalcode/internal/sandbox"
)

// ProvisionStep describes one host setup action for Docker Sandboxes (sbx) / KVM.
type ProvisionStep struct {
	ID          string
	Title       string
	Description string
	NeedsSudo   bool
	Commands    []string
}

// BuildProvisionPlan inspects the current host environment and preflight error and returns
// only the missing steps required to get Docker Sandboxes (sbx) + KVM running locally.
func BuildProvisionPlan(env sandbox.HostEnvStatus, preflightErr error, networkPolicy string) []ProvisionStep {
	var steps []ProvisionStep

	// Step 1: Install standalone sbx CLI if absent.
	if !env.SBXInstalled {
		switch env.GOOS {
		case "linux":
			steps = append(steps, ProvisionStep{
				ID:          "install_sbx",
				Title:       "Install Docker Sandboxes (sbx)",
				Description: "Adds Docker's apt repository and installs the standalone docker-sbx package.",
				NeedsSudo:   true,
				Commands: []string{
					"curl -fsSL https://get.docker.com | sudo REPO_ONLY=1 sh",
					"sudo apt-get update && sudo apt-get install -y docker-sbx",
				},
			})
		case "darwin":
			steps = append(steps, ProvisionStep{
				ID:          "install_sbx",
				Title:       "Install Docker Sandboxes (sbx)",
				Description: "Installs sbx via Homebrew.",
				Commands: []string{
					"brew trust docker/tap",
					"brew install docker/tap/sbx",
				},
			})
		case "windows":
			steps = append(steps, ProvisionStep{
				ID:          "install_sbx",
				Title:       "Install Docker Sandboxes (sbx)",
				Description: "Installs sbx via WinGet.",
				Commands: []string{
					"winget install -h Docker.sbx",
				},
			})
		}
	}

	// Step 2: Grant KVM group access on Linux/WSL2 if /dev/kvm exists and user isn't in kvm group yet.
	if env.KVMRequired && env.KVMDeviceExists && !env.KVMAvailable && !env.KVMGroupConfigured {
		steps = append(steps, ProvisionStep{
			ID:          "grant_kvm",
			Title:       "Grant KVM access (/dev/kvm)",
			Description: "Adds your user to the kvm group so local microVMs can run with hardware virtualization.",
			NeedsSudo:   true,
			Commands: []string{
				`sudo usermod -aG kvm "$USER"`,
			},
		})
	}

	// Step 3: Initialize local policy & enable the experimental local SDK runtime.
	needsKVMGroupRefresh := env.GOOS == "linux" && env.KVMRequired && (!env.KVMAvailable || (env.DaemonRunning && !env.DaemonHasKVM))
	if !env.SBXInstalled || !env.PolicyInitialized || preflightErr != nil || needsKVMGroupRefresh {
		policyMode := "deny-all"
		if networkPolicy == config.NetworkPolicyAllowAll {
			policyMode = "allow-all"
		}

		restartCmd := "sbx daemon restart"
		needsSudo := false
		if needsKVMGroupRefresh {
			// `sudo -u "$USER"` reloads supplementary groups (including kvm) immediately without needing a reboot.
			restartCmd = `sudo -u "$USER" sbx daemon restart`
			needsSudo = true
		}

		var cmds []string
		if !env.SBXInstalled || preflightErr != nil {
			cmds = append(cmds,
				"sbx login",
				"sbx settings set platform.allowExperimentalFeatures true",
				"sbx settings set feature.runtime-backend true",
			)
		}
		cmds = append(cmds, restartCmd)
		if !env.SBXInstalled || !env.PolicyInitialized {
			cmds = append(cmds, fmt.Sprintf("sbx policy ls >/dev/null 2>&1 || sbx policy init %s", policyMode))
		}
		cmds = append(cmds, "sbx daemon status")

		steps = append(steps, ProvisionStep{
			ID:          "configure_sbx",
			Title:       "Configure SBX runtime, policy & daemon",
			Description: "Enables the local SDK runtime, restarts sandboxd with KVM access, and initializes local mount/network policy.",
			NeedsSudo:   needsSudo,
			Commands:    cmds,
		})
	}

	return steps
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
