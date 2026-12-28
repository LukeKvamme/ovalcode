package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/LukeKvamme/ovalcode/internal/sandbox"
	"github.com/LukeKvamme/ovalcode/internal/tui"
)

func TestMakeRestartPlanPreservesRuntimeState(t *testing.T) {
	request := tui.RestartRequest{
		WorkspaceDir: "/tmp/repo", GlobalDir: "/tmp/custom-oval", ResumeSessionPath: "/tmp/session.jsonl",
		ModelProfile: "local", ModelID: "model-v2", AgentName: "reviewer",
		ThinkingLevel: "high", NetworkMode: "allow_all", SandboxBackend: sandbox.BackendBwrap,
	}
	executable := filepath.Join(t.TempDir(), "oval")
	if err := os.WriteFile(executable, []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	plan, err := makeRestartPlan(executable, request)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(plan.Args, " ")
	for _, want := range []string{"--global-dir /tmp/custom-oval", "--workspace /tmp/repo", "--resume-file /tmp/session.jsonl", "--model local", "--model-id model-v2", "--agent reviewer", "--thinking high", "--sandbox-net"} {
		if !strings.Contains(joined, want) {
			t.Errorf("restart args missing %q: %s", want, joined)
		}
	}
	if strings.Contains(joined, "--no-sandbox") {
		t.Fatalf("bwrap restart unexpectedly disabled sandbox: %s", joined)
	}
	if !strings.Contains(strings.Join(plan.Env, "\n"), "OVAL_HOME=/tmp/custom-oval") {
		t.Fatalf("restart did not preserve OVAL_HOME: %v", plan.Env)
	}
}

func TestMakeRestartPlanRequiresSessionAndValidatesOptions(t *testing.T) {
	request := tui.RestartRequest{WorkspaceDir: "/tmp/repo", ModelProfile: "local", AgentName: "default"}
	executable := filepath.Join(t.TempDir(), "oval")
	if err := os.WriteFile(executable, []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := makeRestartPlan(executable, request); err == nil {
		t.Fatal("expected missing session to fail")
	}
	request.ResumeSessionPath = "/tmp/session.jsonl"
	request.NetworkMode = "invalid"
	if _, err := makeRestartPlan(executable, request); err == nil {
		t.Fatal("expected invalid network mode to fail")
	}
}

func TestMakeRestartPlanStripsDeletedSuffix(t *testing.T) {
	customDir := t.TempDir()
	executable := filepath.Join(customDir, "oval")
	if err := os.WriteFile(executable, []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	request := tui.RestartRequest{
		WorkspaceDir: "/tmp/repo", ResumeSessionPath: "/tmp/session.jsonl",
		ModelProfile: "local", AgentName: "default",
	}
	plan, err := makeRestartPlan(executable+" (deleted)", request)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Executable != executable {
		t.Fatalf("expected stripped executable %q, got %q", executable, plan.Executable)
	}
}

func TestReplaceProcessHelper(t *testing.T) {
	if os.Getenv("GO_WANT_REPLACE_PROCESS_HELPER") != "1" {
		return
	}
	target := os.Getenv("GO_REPLACE_TARGET")
	plan := restartPlan{
		Executable: target,
		Args:       []string{"--ok"},
		Env:        setEnv(os.Environ(), "OVAL_REFRESH_MARKER", "present"),
	}
	if err := replaceProcess(plan); err != nil {
		t.Fatalf("replaceProcess failed: %v", err)
	}
}

func TestReplaceProcessExecsTarget(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell helper fixture is Unix-only")
	}
	target := filepath.Join(t.TempDir(), "target.sh")
	script := "#!/bin/sh\nprintf 'arg=%s marker=%s\\n' \"$1\" \"$OVAL_REFRESH_MARKER\"\n"
	if err := os.WriteFile(target, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestReplaceProcessHelper$")
	cmd.Env = append(os.Environ(), "GO_WANT_REPLACE_PROCESS_HELPER=1", "GO_REPLACE_TARGET="+target)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("helper subprocess failed: %v\noutput: %s", err, string(out))
	}
	if got := strings.TrimSpace(string(out)); got != "arg=--ok marker=present" {
		t.Fatalf("unexpected replaced process output: %q", got)
	}
}

func TestSetEnvReplacesExistingValue(t *testing.T) {
	env := setEnv([]string{"OVAL_HOME=/old", "PATH=/bin"}, "OVAL_HOME", "/new")
	joined := strings.Join(env, "\n")
	if strings.Contains(joined, "/old") || !strings.Contains(joined, "OVAL_HOME=/new") {
		t.Fatalf("setEnv did not replace value: %v", env)
	}
}
