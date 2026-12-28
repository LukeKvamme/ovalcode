package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/LukeKvamme/ovalcode/internal/sandbox"
	"github.com/LukeKvamme/ovalcode/internal/tui"
)

// restartPlan contains the executable, arguments, and environment required to resume the
// current process with the newly installed oval binary.
type restartPlan struct {
	Executable string
	Args       []string
	Env        []string
}

func makeRestartPlan(executable string, request tui.RestartRequest) (restartPlan, error) {
	executable = filepath.Clean(executable)
	if executable == "" || executable == "." {
		return restartPlan{}, errors.New("cannot determine the current oval executable")
	}
	if _, err := os.Stat(executable); err != nil {
		if trimmed, ok := strings.CutSuffix(executable, " (deleted)"); ok && trimmed != "" {
			if _, trimErr := os.Stat(trimmed); trimErr == nil {
				executable = trimmed
			}
		}
	}
	if _, err := os.Stat(executable); err != nil {
		installed, homeErr := os.UserHomeDir()
		if homeErr != nil {
			return restartPlan{}, fmt.Errorf("current oval executable is unavailable: %w", err)
		}
		executable = filepath.Join(installed, ".local", "bin", "oval")
		if _, fallbackErr := os.Stat(executable); fallbackErr != nil {
			return restartPlan{}, fmt.Errorf("current oval executable is unavailable and no installed fallback exists: %w", fallbackErr)
		}
	}
	absExec, err := filepath.Abs(executable)
	if err != nil {
		return restartPlan{}, fmt.Errorf("resolve oval executable: %w", err)
	}
	executable = absExec
	if request.WorkspaceDir == "" {
		return restartPlan{}, errors.New("refresh requires a workspace directory")
	}
	if request.ResumeSessionPath == "" {
		return restartPlan{}, errors.New("refresh requires an active JSONL session")
	}
	if request.ModelProfile == "" || request.AgentName == "" {
		return restartPlan{}, errors.New("refresh requires the active model profile and agent")
	}
	if request.NetworkMode != "" && request.NetworkMode != "deny_all" && request.NetworkMode != "allow_all" {
		return restartPlan{}, fmt.Errorf("refresh has invalid network mode %q", request.NetworkMode)
	}

	args := []string{}
	if request.GlobalDir != "" {
		args = append(args, "--global-dir", request.GlobalDir)
	}
	args = append(args,
		"--workspace", request.WorkspaceDir,
		"--resume-file", request.ResumeSessionPath,
		"--model", request.ModelProfile,
		"--agent", request.AgentName,
	)
	if request.ModelID != "" {
		args = append(args, "--model-id", request.ModelID)
	}
	if request.ThinkingLevel != "" {
		args = append(args, "--thinking", request.ThinkingLevel)
	}
	if request.SandboxBackend == sandbox.BackendNone {
		args = append(args, "--no-sandbox")
	}
	if request.NetworkMode == "allow_all" {
		args = append(args, "--sandbox-net")
	}
	env := os.Environ()
	if request.GlobalDir != "" {
		env = setEnv(env, "OVAL_HOME", request.GlobalDir)
	}
	return restartPlan{Executable: executable, Args: args, Env: env}, nil
}

func setEnv(env []string, key, value string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env)+1)
	for _, entry := range env {
		if !strings.HasPrefix(entry, prefix) {
			out = append(out, entry)
		}
	}
	return append(out, prefix+value)
}
