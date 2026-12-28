package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHostMakeRunsAllowedTargetAndStreamsOutput(t *testing.T) {
	workspace := t.TempDir()
	makefile := "release:\n\t@printf 'release-output\\n'\nclippy:\n\t@printf 'clippy-output\\n'\n"
	if err := os.WriteFile(filepath.Join(workspace, "Makefile"), []byte(makefile), 0o644); err != nil {
		t.Fatal(err)
	}
	tool := hostMakeTool{}
	if !tool.AlwaysPrompt() || !tool.NeedsApproval() || tool.ReadOnly() || tool.Target() != TargetHost {
		t.Fatal("host_make must be a host tool requiring per-call approval")
	}

	var streamed strings.Builder
	env := ExecEnv{
		WorkspaceDir:       workspace,
		HostMakeWorkspaces: []string{workspace},
		OnOutput:           func(_ string, p []byte) { streamed.Write(p) },
	}
	res := tool.Execute(context.Background(), env, []byte(`{"target":"release"}`))
	if res.IsError || res.ExitCode != 0 || !strings.Contains(res.Content, "release-output") {
		t.Fatalf("host_make release result mismatch: %+v", res)
	}
	if !strings.Contains(streamed.String(), "release-output") {
		t.Fatalf("expected streamed Make output, got %q", streamed.String())
	}

	res = tool.Execute(context.Background(), env, []byte(`{"target":"clippy","timeout_seconds":1}`))
	if res.IsError || !strings.Contains(res.Content, "clippy-output") {
		t.Fatalf("host_make clippy result mismatch: %+v", res)
	}
}

func TestHostMakeRejectsUnsafeTargets(t *testing.T) {
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "Makefile"), []byte("vet:\n\t@true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	env := ExecEnv{WorkspaceDir: workspace, HostMakeWorkspaces: []string{workspace}}
	for _, raw := range []string{
		`{"target":"--eval=$(shell touch pwned)"}`,
		`{"target":"-f /tmp/evil.mk"}`,
		`{"target":"-C /tmp"}`,
		`{"target":"PREFIX=/usr/bin"}`,
		`{"target":"CC=evil"}`,
		`{"target":"clean; touch pwned"}`,
		`{"target":"../other"}`,
		`{"target":".hidden"}`,
		`{"target":""}`,
	} {
		res := (hostMakeTool{}).Execute(context.Background(), env, []byte(raw))
		if !res.IsError || !strings.Contains(res.Content, "invalid target") {
			t.Fatalf("expected invalid target error for %s, got %+v", raw, res)
		}
	}
	if _, err := os.Stat(filepath.Join(workspace, "pwned")); !os.IsNotExist(err) {
		t.Fatal("unsafe target created pwned file")
	}
}

func TestHostMakeEnforcesExactWorkspaceAllowlist(t *testing.T) {
	parent := t.TempDir()
	allowed := filepath.Join(parent, "project")
	prefixSibling := filepath.Join(parent, "project-evil")
	for _, dir := range []string{allowed, prefixSibling} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "Makefile"), []byte("vet:\n\t@printf 'ok\\n'\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Empty allowlist denies everything.
	if IsHostMakeAllowed(allowed, nil) {
		t.Fatal("empty allowlist must deny workspace")
	}
	res := (hostMakeTool{}).Execute(context.Background(), ExecEnv{WorkspaceDir: allowed}, []byte(`{"target":"vet"}`))
	if !res.IsError || !strings.Contains(res.Content, "not allowlisted") {
		t.Fatalf("expected not allowlisted error, got %+v", res)
	}

	// Prefix sibling must not match exact allowlist entry.
	if IsHostMakeAllowed(prefixSibling, []string{allowed}) {
		t.Fatal("prefix sibling must not match allowlisted workspace")
	}

	// Symlink to allowlisted directory matches canonically.
	link := filepath.Join(parent, "project-link")
	if err := os.Symlink(allowed, link); err == nil {
		if !IsHostMakeAllowed(link, []string{allowed}) {
			t.Fatal("symlink to allowlisted workspace should match canonically")
		}
	}

	// Trailing slash matches canonically.
	if !IsHostMakeAllowed(allowed+string(os.PathSeparator), []string{allowed}) {
		t.Fatal("allowlisted workspace with trailing slash should match")
	}
}

func TestHostMakeReturnsNonzeroExit(t *testing.T) {
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "Makefile"), []byte("vet:\n\t@exit 7\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	env := ExecEnv{WorkspaceDir: workspace, HostMakeWorkspaces: []string{workspace}}
	res := (hostMakeTool{}).Execute(context.Background(), env, []byte(`{"target":"vet"}`))
	if !res.IsError || res.ExitCode == 0 || !strings.Contains(res.Content, "exit code") {
		t.Fatalf("expected nonzero Make exit, got %+v", res)
	}
}

func TestHostMakeCapsBufferedOutput(t *testing.T) {
	workspace := t.TempDir()
	makefile := "vet:\n\t@printf '0123456789abcdefghijklmnopqrstuvwxyz'\n"
	if err := os.WriteFile(filepath.Join(workspace, "Makefile"), []byte(makefile), 0o644); err != nil {
		t.Fatal(err)
	}
	env := ExecEnv{WorkspaceDir: workspace, HostMakeWorkspaces: []string{workspace}, MaxOutputBytes: 12}
	res := (hostMakeTool{}).Execute(context.Background(), env, []byte(`{"target":"vet"}`))
	if res.IsError {
		t.Fatalf("unexpected error: %+v", res)
	}
	if !strings.Contains(res.Content, "buffered output capped; 24 bytes omitted") {
		t.Fatalf("expected capped buffer marker, got %q", res.Content)
	}
}

func TestHostMakeStripsSecretEnvVars(t *testing.T) {
	workspace := t.TempDir()
	t.Setenv("OPENROUTER_API_KEY", "sk-secret-default")
	t.Setenv("CUSTOM_OVAL_LLM_KEY", "sk-secret-custom")
	t.Setenv("SAFE_HOST_MAKE_VAR", "keep-me")
	makefile := "vet:\n\t@printf 'or=[%s] custom=[%s] safe=[%s]\\n' \"$$OPENROUTER_API_KEY\" \"$$CUSTOM_OVAL_LLM_KEY\" \"$$SAFE_HOST_MAKE_VAR\"\n"
	if err := os.WriteFile(filepath.Join(workspace, "Makefile"), []byte(makefile), 0o644); err != nil {
		t.Fatal(err)
	}
	env := ExecEnv{
		WorkspaceDir:       workspace,
		HostMakeWorkspaces: []string{workspace},
		SecretEnvNames:     []string{"CUSTOM_OVAL_LLM_KEY"},
	}
	res := (hostMakeTool{}).Execute(context.Background(), env, []byte(`{"target":"vet"}`))
	if res.IsError {
		t.Fatalf("unexpected error: %+v", res)
	}
	want := "or=[] custom=[] safe=[keep-me]"
	if !strings.Contains(res.Content, want) {
		t.Fatalf("expected %q in output, got %q", want, res.Content)
	}
}
