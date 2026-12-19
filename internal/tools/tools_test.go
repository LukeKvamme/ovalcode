package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"ovalcode/internal/sandbox"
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
