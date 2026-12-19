package sandbox

import (
	"context"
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
