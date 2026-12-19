package tools

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"ovalcode/internal/sandbox"
	"ovalcode/internal/selfdocs"
)

type fakeHostTool struct {
	name   string
	target ExecutionTarget
}

func (f fakeHostTool) Name() string                { return f.name }
func (f fakeHostTool) Description() string         { return "fake" }
func (f fakeHostTool) Parameters() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (f fakeHostTool) Target() ExecutionTarget     { return f.target }
func (f fakeHostTool) ReadOnly() bool              { return true }
func (f fakeHostTool) Execute(context.Context, ExecEnv, json.RawMessage) Result {
	return Result{Content: "ok"}
}

func TestHostAllowlistEnforcement(t *testing.T) {
	reg := NewRegistry(nil)

	// Host tool rejected when allowlist is empty.
	err := reg.Register(fakeHostTool{name: "danger", target: TargetHost})
	if !errors.Is(err, ErrHostToolNotAllowed) {
		t.Fatalf("expected ErrHostToolNotAllowed, got %v", err)
	}

	// Default empty target normalizes safely to sandbox and succeeds.
	if err := reg.Register(fakeHostTool{name: "safe_default", target: ""}); err != nil {
		t.Fatalf("expected default target tool to register, got %v", err)
	}

	// Explicit allowlist admits only named host tools.
	reg2 := NewRegistry([]string{"approved_host"})
	if err := reg2.Register(fakeHostTool{name: "approved_host", target: TargetHost}); err != nil {
		t.Fatalf("expected allowlisted host tool to register, got %v", err)
	}
	if err := reg2.Register(fakeHostTool{name: "other_host", target: TargetHost}); !errors.Is(err, ErrHostToolNotAllowed) {
		t.Fatalf("expected ErrHostToolNotAllowed for unapproved host tool, got %v", err)
	}
}

func TestBuiltinsEndToEndInMockSandbox(t *testing.T) {
	ctx := context.Background()
	ws := t.TempDir()
	mp := sandbox.NewMockProvider()
	inst, err := mp.Ensure(ctx, sandbox.Spec{WorkspaceDir: ws, Mode: sandbox.ModeDirect})
	if err != nil {
		t.Fatal(err)
	}

	reg := NewRegistry(nil)
	if err := RegisterBuiltins(reg); err != nil {
		t.Fatal(err)
	}

	var streamed strings.Builder
	env := ExecEnv{
		Sandbox:        inst,
		MaxOutputBytes: 4096,
		OnOutput: func(_ string, b []byte) {
			streamed.Write(b)
		},
	}

	// 1. write_file with nested dir and special characters (single quotes, $, backticks).
	special := "package main\n\nconst msg = \"hello 'world' $USER `ok`\"\n"
	writeArgs, _ := json.Marshal(map[string]any{"path": "sub/main.go", "content": special})
	res, target := reg.Execute(ctx, env, "write_file", writeArgs)
	if res.IsError || target != TargetSandbox {
		t.Fatalf("write_file failed: target=%q res=%+v", target, res)
	}

	// 2. read_file
	res, _ = reg.Execute(ctx, env, "read_file", json.RawMessage(`{"path":"sub/main.go","offset":1,"limit":10}`))
	if res.IsError || !strings.Contains(res.Content, "hello 'world' $USER `ok`") {
		t.Fatalf("read_file unexpected: %+v", res)
	}

	// 3. Path traversal rejection
	res, _ = reg.Execute(ctx, env, "read_file", json.RawMessage(`{"path":"../../etc/passwd"}`))
	if !res.IsError || !strings.Contains(res.Content, "escapes workspace root") {
		t.Fatalf("expected workspace escape error, got %+v", res)
	}

	// 4. edit_file
	editArgs, _ := json.Marshal(map[string]any{
		"path":     "sub/main.go",
		"old_text": "hello 'world'",
		"new_text": "hello 'ovalcode'",
	})
	res, _ = reg.Execute(ctx, env, "edit_file", editArgs)
	if res.IsError || !strings.Contains(res.Content, "edited sub/main.go") {
		t.Fatalf("edit_file failed: %+v", res)
	}

	// 5. grep
	res, _ = reg.Execute(ctx, env, "grep", json.RawMessage(`{"pattern":"ovalcode","path":"sub"}`))
	if res.IsError || !strings.Contains(res.Content, "sub/main.go") {
		t.Fatalf("grep unexpected: %+v", res)
	}

	// 6. list_files
	res, _ = reg.Execute(ctx, env, "list_files", json.RawMessage(`{"path":"."}`))
	if res.IsError || !strings.Contains(res.Content, "sub/main.go") {
		t.Fatalf("list_files unexpected: %+v", res)
	}

	// 7. bash streaming
	res, _ = reg.Execute(ctx, env, "bash", json.RawMessage(`{"command":"echo streaming-works"}`))
	if res.IsError || strings.TrimSpace(res.Content) != "streaming-works" {
		t.Fatalf("bash unexpected: %+v", res)
	}
	if !strings.Contains(streamed.String(), "streaming-works") {
		t.Fatalf("expected streamed bash output, got %q", streamed.String())
	}

	// 8. Malformed JSON self-correction error
	res, _ = reg.Execute(ctx, env, "read_file", json.RawMessage(`{bad json`))
	if !res.IsError || !strings.Contains(res.Content, "invalid JSON") {
		t.Fatalf("expected invalid JSON error, got %+v", res)
	}
}

func TestTruncateOutput(t *testing.T) {
	big := strings.Repeat("a", 500) + strings.Repeat("z", 500)
	out, truncated := TruncateOutput(big, 200)
	if !truncated {
		t.Fatal("expected truncation")
	}
	if !strings.Contains(out, "truncated") || !strings.HasPrefix(out, "aaa") || !strings.HasSuffix(out, "zzz") {
		t.Fatalf("unexpected truncated output: %q", out)
	}
}

func TestBuiltinGitToolsAndApprovalFlags(t *testing.T) {
	ctx := context.Background()
	reg := NewRegistry(nil)
	if err := RegisterBuiltinGitTools(reg); err != nil {
		t.Fatalf("RegisterBuiltinGitTools() error: %v", err)
	}
	// Arbitrary external TargetHost tools MUST still be rejected!
	if err := reg.Register(fakeHostTool{name: "arbitrary_host", target: TargetHost}); !errors.Is(err, ErrHostToolNotAllowed) {
		t.Fatalf("expected arbitrary host tool still rejected, got %v", err)
	}

	// Verify read-only vs approval-required metadata.
	for _, ro := range []string{"git_status", "git_diff"} {
		tool, ok := reg.Get(ro)
		if !ok || !tool.ReadOnly() {
			t.Fatalf("expected %s to be read-only", ro)
		}
		if aa, ok := tool.(ApprovalAwareTool); !ok || aa.NeedsApproval() {
			t.Fatalf("expected %s NeedsApproval()==false", ro)
		}
	}
	for _, rw := range []string{"git_stage", "git_commit", "git_fetch", "git_pull", "git_push"} {
		tool, ok := reg.Get(rw)
		if !ok || tool.ReadOnly() {
			t.Fatalf("expected %s to be non-readonly", rw)
		}
		if aa, ok := tool.(ApprovalAwareTool); !ok || !aa.NeedsApproval() {
			t.Fatalf("expected %s NeedsApproval()==true", rw)
		}
	}

	// End-to-end git_status, git_stage, git_diff, git_commit on a real temp repo.
	repo := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-b", "main")
	run("config", "user.email", "test@ovalcode.local")
	run("config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(repo, "app.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	env := ExecEnv{WorkspaceDir: repo, MaxOutputBytes: 4096}
	res, target := reg.Execute(ctx, env, "git_status", json.RawMessage(`{}`))
	if res.IsError || target != TargetHost || !strings.Contains(res.Content, "app.go") {
		t.Fatalf("git_status unexpected: target=%q res=%+v", target, res)
	}
	res, _ = reg.Execute(ctx, env, "git_stage", json.RawMessage(`{"paths":["app.go"]}`))
	if res.IsError {
		t.Fatalf("git_stage failed: %+v", res)
	}
	res, _ = reg.Execute(ctx, env, "git_diff", json.RawMessage(`{"staged":true}`))
	if res.IsError || !strings.Contains(res.Content, "+package main") {
		t.Fatalf("git_diff staged unexpected: %+v", res)
	}
	res, _ = reg.Execute(ctx, env, "git_commit", json.RawMessage(`{"message":"feat: add app.go"}`))
	if res.IsError || !strings.Contains(res.Content, "Committed") {
		t.Fatalf("git_commit unexpected: %+v", res)
	}
}

func TestOvalDocsToolAndDocDriftGuard(t *testing.T) {
	ctx := context.Background()
	reg := NewRegistry(nil)
	if err := RegisterBuiltins(reg); err != nil {
		t.Fatal(err)
	}
	if err := RegisterBuiltinGitTools(reg); err != nil {
		t.Fatal(err)
	}
	if err := RegisterBuiltinDocsTool(reg); err != nil {
		t.Fatal(err)
	}

	// Verify oval_docs metadata: read-only, no approval needed.
	dt, ok := reg.Get("oval_docs")
	if !ok || !dt.ReadOnly() {
		t.Fatalf("expected oval_docs registered and ReadOnly")
	}
	if aa, ok := dt.(ApprovalAwareTool); !ok || aa.NeedsApproval() {
		t.Fatalf("expected oval_docs NeedsApproval()==false")
	}

	globalDir := t.TempDir()
	env := ExecEnv{GlobalDir: globalDir, MaxOutputBytes: 8192}

	// list auto-syncs and returns docs.
	res, target := reg.Execute(ctx, env, "oval_docs", json.RawMessage(`{"action":"list"}`))
	if res.IsError || target != TargetHost || !strings.Contains(res.Content, "API_REFERENCE.md") {
		t.Fatalf("oval_docs list unexpected: target=%q res=%+v", target, res)
	}

	// search locates known keywords.
	res, _ = reg.Execute(ctx, env, "oval_docs", json.RawMessage(`{"action":"search","query":"git bundle"}`))
	if res.IsError || !strings.Contains(res.Content, "GIT_DESIGN.md:") {
		t.Fatalf("oval_docs search unexpected: %+v", res)
	}

	// read blocks path escape to settings.json.
	if err := os.WriteFile(filepath.Join(globalDir, "settings.json"), []byte(`{"secret":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	res, _ = reg.Execute(ctx, env, "oval_docs", json.RawMessage(`{"action":"read","doc":"../settings.json"}`))
	if !res.IsError {
		t.Fatalf("SECURITY FAILURE: oval_docs read allowed ../settings.json: %+v", res)
	}

	// Doc-drift guard: every registered built-in tool name MUST be documented in embedded API_REFERENCE.md!
	apiRefText, err := selfdocs.Read(globalDir, "api", 1, 1000)
	if err != nil {
		t.Fatalf("failed reading API_REFERENCE.md: %v", err)
	}
	for _, def := range reg.Definitions() {
		if !strings.Contains(apiRefText, "`"+def.Name+"`") {
			t.Errorf("DOC DRIFT: built-in tool %q is not documented in docs/API_REFERENCE.md — update docs/API_REFERENCE.md!", def.Name)
		}
	}
}
