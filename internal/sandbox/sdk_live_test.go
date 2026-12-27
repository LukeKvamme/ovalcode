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

// TestLiveHybridMultiToolchainSandbox verifies composing go + c-toolchain + java
// together inside one offline deny-all microVM (including `go test -race`, `gcc`,
// `g++`, `javac`, and `java`).
func TestLiveHybridMultiToolchainSandbox(t *testing.T) {
	if os.Getenv("OVAL_LIVE_SBX") != "1" {
		t.Skip("set OVAL_LIVE_SBX=1 to run live multi-toolchain kit integration test")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	hostBase := t.TempDir()
	ws := filepath.Join(hostBase, "ws")
	kitsRoot := filepath.Join(hostBase, "kits")
	stateDir := filepath.Join(hostBase, "sandboxes")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}

	files := map[string]string{
		"go.mod": "module oval-multi-smoke\n\ngo 1.27.0\n",
		"smoke_test.go": `package smoke

import "testing"

func TestRaceSmoke(t *testing.T) {
	ch := make(chan int, 1)
	go func() { ch <- 42 }()
	if got := <-ch; got != 42 {
		t.Fatalf("got %d, want 42", got)
	}
}
`,
		"csrc/hello.c": `#include <stdio.h>
int main(void) { puts("c-offline-ok"); return 0; }
`,
		"javasrc/Hello.java": `public class Hello {
    public static void main(String[] args) {
        System.out.println("java-offline-ok");
    }
}
`,
	}
	for name, content := range files {
		p := filepath.Join(ws, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	features, err := MaterializeFeatures(kitsRoot, []string{"go", "c-toolchain", "java"})
	if err != nil {
		t.Fatalf("MaterializeFeatures: %v", err)
	}

	prov, err := NewSDKProvider("")
	if err != nil {
		t.Fatal(err)
	}
	prov.SetStateDir(stateDir)
	prov.SetApprovedKitRoot(kitsRoot)

	inst, err := prov.Ensure(ctx, Spec{
		WorkspaceDir:      ws,
		Mode:              ModeDirect,
		Kit:               "sbx/shell",
		Features:          features,
		StateDir:          stateDir,
		AllowHybridCreate: true,
		Network:           NetworkSpec{DefaultPolicy: "deny_all"},
	})
	if err != nil {
		t.Fatalf("hybrid Ensure(go, c-toolchain, java) failed: %v", err)
	}
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cleanCancel()
		if err := inst.Delete(cleanCtx); err != nil {
			t.Errorf("cleanup Delete(%s): %v", inst.DisplayName(), err)
		}
	})

	// 1. Offline Go race test (requires both Go + C toolchain).
	goRace, err := inst.Exec(ctx, ExecRequest{
		Command: "go",
		Args:    []string{"test", "-race", "-count=1", "./..."},
		Timeout: 90 * time.Second,
	})
	if err != nil || goRace.ExitCode != 0 {
		t.Fatalf("go test -race failed: err=%v exit=%d stdout=%q stderr=%q", err, goRace.ExitCode, goRace.Stdout, goRace.Stderr)
	}
	t.Logf("PASS: go test -race\n%s", strings.TrimSpace(goRace.Stdout))

	// 2. Offline C compilation & execution.
	cRes, err := inst.Exec(ctx, ExecRequest{
		Command: "sh",
		Args:    []string{"-c", "gcc csrc/hello.c -o /tmp/hello_c && /tmp/hello_c"},
		Timeout: 30 * time.Second,
	})
	if err != nil || cRes.ExitCode != 0 || strings.TrimSpace(cRes.Stdout) != "c-offline-ok" {
		t.Fatalf("gcc smoke failed: err=%v exit=%d stdout=%q stderr=%q", err, cRes.ExitCode, cRes.Stdout, cRes.Stderr)
	}
	t.Logf("PASS: gcc -> %s", strings.TrimSpace(cRes.Stdout))

	// 3. Offline Java 21 compilation & execution.
	jRes, err := inst.Exec(ctx, ExecRequest{
		Command: "sh",
		Args:    []string{"-c", "javac -d /tmp javasrc/Hello.java && java -cp /tmp Hello"},
		Timeout: 60 * time.Second,
	})
	if err != nil || jRes.ExitCode != 0 || strings.TrimSpace(jRes.Stdout) != "java-offline-ok" {
		t.Fatalf("java smoke failed: err=%v exit=%d stdout=%q stderr=%q", err, jRes.ExitCode, jRes.Stdout, jRes.Stderr)
	}
	t.Logf("PASS: javac/java -> %s", strings.TrimSpace(jRes.Stdout))
}

// TestLiveHybridExpandedToolchainsSandbox verifies node, rust (+ c-toolchain),
// python-uv, godot, and agent-tools composed together in one offline deny-all microVM.
func TestLiveHybridExpandedToolchainsSandbox(t *testing.T) {
	if os.Getenv("OVAL_LIVE_SBX") != "1" {
		t.Skip("set OVAL_LIVE_SBX=1 to run live expanded toolchains kit integration test")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
	defer cancel()

	hostBase := t.TempDir()
	ws := filepath.Join(hostBase, "ws")
	kitsRoot := filepath.Join(hostBase, "kits")
	stateDir := filepath.Join(hostBase, "sandboxes")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "hello.rs"), []byte("fn main() { println!(\"rust-offline-ok\"); }\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	features, err := MaterializeFeatures(kitsRoot, []string{"c-toolchain", "node", "rust", "python-uv", "godot", "agent-tools"})
	if err != nil {
		t.Fatalf("MaterializeFeatures: %v", err)
	}

	prov, err := NewSDKProvider("")
	if err != nil {
		t.Fatal(err)
	}
	prov.SetStateDir(stateDir)
	prov.SetApprovedKitRoot(kitsRoot)

	inst, err := prov.Ensure(ctx, Spec{
		WorkspaceDir:      ws,
		Mode:              ModeDirect,
		Kit:               "sbx/shell",
		Features:          features,
		StateDir:          stateDir,
		AllowHybridCreate: true,
		Network:           NetworkSpec{DefaultPolicy: "deny_all"},
	})
	if err != nil {
		t.Fatalf("hybrid Ensure(expanded toolchains) failed: %v", err)
	}
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cleanCancel()
		if err := inst.Delete(cleanCtx); err != nil {
			t.Errorf("cleanup Delete(%s): %v", inst.DisplayName(), err)
		}
	})

	checks := []struct {
		name string
		cmd  string
		want string
	}{
		{"node", `node -e 'console.log("node-offline-ok")'`, "node-offline-ok"},
		{"rust", `rustc hello.rs -o /tmp/hello_rs && /tmp/hello_rs`, "rust-offline-ok"},
		{"python-uv", `uv --version`, pythonUVVersion},
		{"godot", `godot --headless --version`, "4.8.stable"},
		{"agent-tools", `printf '{"ok":true}\n' | jq -r .ok && yq --version >/dev/null && fd --version >/dev/null && ast-grep --version >/dev/null && shellcheck --version >/dev/null`, "true"},
	}
	for _, c := range checks {
		res, err := inst.Exec(ctx, ExecRequest{
			Command: "sh",
			Args:    []string{"-c", c.cmd},
			Timeout: 60 * time.Second,
		})
		if err != nil || res.ExitCode != 0 || !strings.Contains(res.Stdout, c.want) {
			t.Fatalf("%s check failed: err=%v exit=%d stdout=%q stderr=%q (want %q)", c.name, err, res.ExitCode, res.Stdout, res.Stderr, c.want)
		}
		t.Logf("PASS: %s -> %s", c.name, strings.TrimSpace(res.Stdout))
	}
}
