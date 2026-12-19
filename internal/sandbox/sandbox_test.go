package sandbox

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestDisplayNameDeterminismAndBounds(t *testing.T) {
	n1 := DisplayName("/home/oval/code/My Super Long Game Engine Project Name", ModeDirect)
	n2 := DisplayName("/home/oval/code/My Super Long Game Engine Project Name", ModeDirect)
	n3 := DisplayName("/home/oval/code/My Super Long Game Engine Project Name", ModeClone)

	if n1 != n2 {
		t.Fatalf("DisplayName not deterministic: %q vs %q", n1, n2)
	}
	if n1 == n3 {
		t.Fatalf("Direct and Clone modes should produce distinct sandbox names: %q", n1)
	}
	if len(n1) > 63 {
		t.Fatalf("DisplayName too long (%d): %q", len(n1), n1)
	}
	if !strings.HasPrefix(n1, "ovalcode-") {
		t.Fatalf("unexpected prefix: %q", n1)
	}
}

func TestStrategies(t *testing.T) {
	ws := t.TempDir()
	direct, err := StrategyFor(ModeDirect)
	if err != nil {
		t.Fatal(err)
	}
	opts, dir, err := direct.CreateOptions(Spec{WorkspaceDir: ws, Mode: ModeDirect})
	if err != nil || len(opts) != 1 || dir == "" {
		t.Fatalf("DirectStrategy.CreateOptions = (%d opts, %q, %v)", len(opts), dir, err)
	}

	clone, err := StrategyFor(ModeClone)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := clone.CreateOptions(Spec{WorkspaceDir: ws, Mode: ModeClone}); err == nil {
		t.Fatalf("expected Phase 2 placeholder error for CloneStrategy")
	}
}

func TestMockProviderLifecycleAndStreamingExec(t *testing.T) {
	ctx := context.Background()
	ws := t.TempDir()
	p := NewMockProvider()

	rep, err := p.Preflight(ctx)
	if err != nil || !rep.Ready {
		t.Fatalf("Preflight = (%+v, %v)", rep, err)
	}

	inst, err := p.Ensure(ctx, Spec{WorkspaceDir: ws, Mode: ModeDirect})
	if err != nil {
		t.Fatal(err)
	}
	if p.CreateCount != 1 {
		t.Fatalf("CreateCount = %d, want 1", p.CreateCount)
	}

	// Second Ensure reuses existing persistent sandbox.
	inst2, err := p.Ensure(ctx, Spec{WorkspaceDir: ws, Mode: ModeDirect})
	if err != nil || inst2.ID() != inst.ID() || p.CreateCount != 1 {
		t.Fatalf("expected sandbox reuse, got id=%q count=%d err=%v", inst2.ID(), p.CreateCount, err)
	}

	var streamed strings.Builder
	res, err := inst.Exec(ctx, ExecRequest{
		Command: "sh",
		Args:    []string{"-c", "echo hello-out; echo hello-err >&2; exit 3"},
		Timeout: 5 * time.Second,
		OnStdout: func(b []byte) {
			streamed.Write(b)
		},
	})
	if err != nil {
		t.Fatalf("Exec unexpected transport error: %v", err)
	}
	if res.ExitCode != 3 {
		t.Errorf("ExitCode = %d, want 3", res.ExitCode)
	}
	if strings.TrimSpace(res.Stdout) != "hello-out" || strings.TrimSpace(res.Stderr) != "hello-err" {
		t.Errorf("unexpected outputs: stdout=%q stderr=%q", res.Stdout, res.Stderr)
	}
	if strings.TrimSpace(streamed.String()) != "hello-out" {
		t.Errorf("streamed callback missed stdout: %q", streamed.String())
	}

	if err := inst.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if inst.Status() != "stopped" {
		t.Errorf("Status = %q, want stopped", inst.Status())
	}

	// Reset recreates clean instance.
	_, err = p.Reset(ctx, Spec{WorkspaceDir: ws, Mode: ModeDirect})
	if err != nil || p.CreateCount != 2 || p.ResetCount != 1 {
		t.Fatalf("Reset failed: create=%d reset=%d err=%v", p.CreateCount, p.ResetCount, err)
	}
}
