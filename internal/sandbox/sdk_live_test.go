package sandbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestLiveSDKSandbox runs an end-to-end smoke test against a real local Docker Sandboxes
// daemon when OVAL_LIVE_SBX=1 is set.
func TestLiveSDKSandbox(t *testing.T) {
	if os.Getenv("OVAL_LIVE_SBX") != "1" {
		t.Skip("set OVAL_LIVE_SBX=1 to run live local sandboxd integration test")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "probe.txt"), []byte("hello-host\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	prov, err := NewSDKProvider("")
	if err != nil {
		t.Fatal(err)
	}
	rep, err := prov.Preflight(ctx)
	if err != nil || !rep.Ready {
		t.Fatalf("Preflight failed: %+v err=%v", rep, err)
	}

	inst, err := prov.Ensure(ctx, Spec{
		WorkspaceDir: dir,
		Mode:         ModeDirect,
		Kit:          "sbx/shell",
	})
	if err != nil {
		t.Fatalf("Ensure() failed: %v", err)
	}
	defer func() {
		_ = inst.Delete(context.Background())
	}()

	t.Logf("Created sandbox id=%s name=%s workDir=%s status=%s", inst.ID(), inst.DisplayName(), inst.WorkDir(), inst.Status())

	// Inspect where host storage mounted inside the VM.
	res, err := inst.Exec(ctx, ExecRequest{
		Command: "sh",
		Args:    []string{"-c", "echo PWD=$(pwd); ls -la; echo ---MOUNT---; mount | grep -E 'virtio|fuse|workspace|oval' || true"},
		Dir:     "/",
		Timeout: 30 * time.Second,
	})
	if err != nil {
		t.Fatalf("Exec(/) error: %v", err)
	}
	t.Logf("Exec(/): exit=%d\nSTDOUT:\n%s\nSTDERR:\n%s", res.ExitCode, res.Stdout, res.Stderr)

	// Verify reading probe.txt from inst.WorkDir().
	res2, err := inst.Exec(ctx, ExecRequest{
		Command: "cat",
		Args:    []string{"probe.txt"},
		Timeout: 30 * time.Second,
	})
	if err != nil {
		t.Fatalf("Exec(cat probe.txt) error: %v", err)
	}
	if res2.ExitCode != 0 || strings.TrimSpace(res2.Stdout) != "hello-host" {
		t.Fatalf("cat probe.txt in WorkDir %q failed: exit=%d stdout=%q stderr=%q",
			inst.WorkDir(), res2.ExitCode, res2.Stdout, res2.Stderr)
	}
}

// TestLiveHybridGoFeatureSandbox verifies the full Step 6 vertical slice against
// the local sbx daemon: materialize pinned Go 1.27.0 mixin -> hybrid sbx create ->
// SDK attach -> marker verification -> offline go version & go run -> manifest reuse ->
// mismatch refusal without deletion -> clean teardown.
func TestLiveHybridGoFeatureSandbox(t *testing.T) {
	if os.Getenv("OVAL_LIVE_SBX") != "1" {
		t.Skip("set OVAL_LIVE_SBX=1 to run live hybrid Go kit integration test")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()

	hostBase := t.TempDir()
	ws := filepath.Join(hostBase, "ws")
	kitsRoot := filepath.Join(hostBase, "kits")
	stateDir := filepath.Join(hostBase, "sandboxes")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	goMod := "module oval-go-kit-smoke\n\ngo 1.27.0\n"
	mainGo := "package main\n\nimport \"fmt\"\n\nfunc main() { fmt.Println(\"go-kit-offline-ok\") }\n"
	if err := os.WriteFile(filepath.Join(ws, "go.mod"), []byte(goMod), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "main.go"), []byte(mainGo), 0o644); err != nil {
		t.Fatal(err)
	}

	features, err := MaterializeFeatures(kitsRoot, []string{"go"})
	if err != nil {
		t.Fatalf("MaterializeFeatures(go): %v", err)
	}

	prov, err := NewSDKProvider("")
	if err != nil {
		t.Fatal(err)
	}
	prov.SetStateDir(stateDir)
	prov.SetApprovedKitRoot(kitsRoot)

	spec := Spec{
		WorkspaceDir:      ws,
		Mode:              ModeDirect,
		Kit:               "sbx/shell",
		Features:          features,
		StateDir:          stateDir,
		AllowHybridCreate: true,
		Network:           NetworkSpec{DefaultPolicy: "deny_all"},
	}

	inst, err := prov.Ensure(ctx, spec)
	if err != nil {
		t.Fatalf("hybrid Ensure(go) failed: %v", err)
	}
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cleanCancel()
		if err := inst.Delete(cleanCtx); err != nil {
			t.Errorf("cleanup Delete(%s): %v", inst.DisplayName(), err)
		}
	})
	t.Logf("Created hybrid Go sandbox id=%s name=%s workDir=%s", inst.ID(), inst.DisplayName(), inst.WorkDir())

	// Verify go version inside the offline microVM.
	verRes, err := inst.Exec(ctx, ExecRequest{
		Command: "go",
		Args:    []string{"version"},
		Timeout: 30 * time.Second,
	})
	if err != nil {
		t.Fatalf("Exec(go version): %v", err)
	}
	if verRes.ExitCode != 0 || !strings.Contains(verRes.Stdout, "go1.27.0") {
		t.Fatalf("go version = (exit=%d stdout=%q stderr=%q), want go1.27.0", verRes.ExitCode, verRes.Stdout, verRes.Stderr)
	}
	t.Logf("in-VM go version: %s", strings.TrimSpace(verRes.Stdout))

	// Verify offline compilation and execution in the mounted workspace.
	runRes, err := inst.Exec(ctx, ExecRequest{
		Command: "go",
		Args:    []string{"run", "main.go"},
		Timeout: 60 * time.Second,
	})
	if err != nil {
		t.Fatalf("Exec(go run main.go): %v", err)
	}
	if runRes.ExitCode != 0 || strings.TrimSpace(runRes.Stdout) != "go-kit-offline-ok" {
		t.Fatalf("go run main.go = (exit=%d stdout=%q stderr=%q), want go-kit-offline-ok", runRes.ExitCode, runRes.Stdout, runRes.Stderr)
	}

	// Second Ensure with AllowHybridCreate=false matches manifest and reuses without rebuilding.
	reuseSpec := spec
	reuseSpec.AllowHybridCreate = false
	inst2, err := prov.Ensure(ctx, reuseSpec)
	if err != nil {
		t.Fatalf("matching Ensure reuse failed: %v", err)
	}
	if inst2.ID() != inst.ID() {
		t.Fatalf("expected reuse of %q, got %q", inst.ID(), inst2.ID())
	}

	// Removing features returns ErrProvisioningMismatch without deleting the sandbox.
	mismatchSpec := reuseSpec
	mismatchSpec.Features = nil
	if _, err := prov.Ensure(ctx, mismatchSpec); !errors.Is(err, ErrProvisioningMismatch) {
		t.Fatalf("expected ErrProvisioningMismatch when features differ, got %v", err)
	}
}
