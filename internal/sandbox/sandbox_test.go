package sandbox

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	dockersbx "github.com/docker/sandbox-sdk/go"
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

func TestStartTimeoutClassificationAndDaemonHint(t *testing.T) {
	apiErr := &dockersbx.Error{StatusCode: http.StatusGatewayTimeout, Message: "gateway timeout"}
	spec := Spec{DisplayName: "ovalcode-ui-tweaks-direct-test", WorkspaceDir: "/tmp/ui-tweaks"}
	err := newStartTimeoutError(spec, fmt.Errorf("start existing sandbox: %w", apiErr))
	var timeout *StartTimeoutError
	if !errors.As(err, &timeout) {
		t.Fatalf("expected StartTimeoutError, got %T: %v", err, err)
	}
	if timeout.StatusCode != http.StatusGatewayTimeout || timeout.SandboxName != spec.DisplayName {
		t.Fatalf("unexpected timeout details: %+v", timeout)
	}
	if !errors.Is(err, apiErr) {
		t.Fatal("expected StartTimeoutError to unwrap the SDK error")
	}
	if !IsStartTimeout(fmt.Errorf("wrapped: %w", context.DeadlineExceeded)) {
		t.Fatal("expected context deadline to classify as a start timeout")
	}
	apiErr500 := &dockersbx.Error{StatusCode: http.StatusInternalServerError, Code: dockersbx.ErrorCodeInternal, Message: "request could not be completed"}
	err500 := newStartTimeoutError(spec, fmt.Errorf("start existing sandbox: %w", apiErr500))
	var timeout500 *StartTimeoutError
	if !errors.As(err500, &timeout500) || timeout500.StatusCode != http.StatusInternalServerError {
		t.Fatalf("expected HTTP 500 to classify as StartTimeoutError, got %T: %v", err500, err500)
	}
	if !strings.Contains(timeout500.Error(), "HTTP 500 Internal Server Error") {
		t.Fatalf("unexpected 500 error string: %q", timeout500.Error())
	}
	plain := errors.New("permission denied")
	if got := newStartTimeoutError(spec, plain); got != plain {
		t.Fatalf("non-timeout error changed: %v", got)
	}

	logPath := filepath.Join(t.TempDir(), "daemon.log")
	log := strings.Join([]string{
		`{"name":"other-sandbox","cause":"ProxyCAInstallUnconfirmed"}`,
		`{"name":"ovalcode-ui-tweaks-direct-test","cause":"CapabilityFatal"}`,
		`{"name":"ovalcode-ui-tweaks-direct-test","cause":"ProxyCAInstallUnconfirmed","phase":"BeforeStart"}`,
	}, "\n")
	if err := os.WriteFile(logPath, []byte(log), 0o600); err != nil {
		t.Fatal(err)
	}
	hint := daemonHintFromLog(logPath, spec.DisplayName)
	if !strings.Contains(hint, "ProxyCAInstallUnconfirmed") {
		t.Fatalf("expected actionable proxy CA hint, got %q", hint)
	}
	if hint := daemonHintFromLog(logPath, "missing-sandbox"); hint != "" {
		t.Fatalf("expected no hint for unrelated sandbox, got %q", hint)
	}
	failed := failedStartError(spec)
	if !errors.Is(failed, errSandboxStartFailed) || !IsStartTimeout(failed) {
		t.Fatalf("failed start should remain a typed non-retryable recovery error: %v", failed)
	}
}

func TestRestartDaemonRefusesCustomSocket(t *testing.T) {
	p := &SDKProvider{socketPath: "/tmp/independent-sandboxd.sock"}
	err := p.RestartDaemon(context.Background())
	if err == nil || !strings.Contains(err.Error(), "refusing") {
		t.Fatalf("expected custom socket restart refusal, got %v", err)
	}
}

func TestParseSandboxInventory(t *testing.T) {
	input := []byte(`[
		{"id":"1","name":"ovalcode-main","status":"running","workspaces":["/repo"],"mounts":["/repo:/repo:ro","C:\\work:/workspace"]},
		{"id":"2","name":"other","status":"stopped","effective_working_dir":"/home/agent/workspace"}
	]`)
	descriptors, err := parseSandboxInventory(input)
	if err != nil {
		t.Fatal(err)
	}
	if len(descriptors) != 2 || descriptors[0].ID != "1" || descriptors[0].DisplayName != "ovalcode-main" {
		t.Fatalf("unexpected descriptors: %+v", descriptors)
	}
	joined := strings.Join(descriptors[0].WorkspaceDirs, "|")
	for _, want := range []string{"/repo", `C:\work`} {
		if !strings.Contains(joined, want) {
			t.Errorf("workspace paths %q missing %q", joined, want)
		}
	}
	if _, err := parseSandboxInventory([]byte(`not-json`)); err == nil {
		t.Fatal("expected malformed inventory error")
	}
	p := &SDKProvider{socketPath: "/tmp/other.sock"}
	if _, err := p.List(context.Background()); err == nil {
		t.Fatal("expected custom socket inventory refusal")
	}
}

func TestMockProviderRecoveryAndDaemonRestart(t *testing.T) {
	ctx := context.Background()
	p := NewMockProvider()
	spec := Spec{WorkspaceDir: t.TempDir(), Mode: ModeDirect}
	inst, err := p.Ensure(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}

	p.EnsureErrors = []error{&StartTimeoutError{SandboxName: inst.DisplayName(), Err: context.DeadlineExceeded}}
	retried, err := p.EnsureWithRetry(ctx, spec)
	if err != nil {
		t.Fatalf("EnsureWithRetry() error: %v", err)
	}
	if retried.ID() != inst.ID() || p.RetryCount != 1 {
		t.Fatalf("unexpected retry result: id=%q retries=%d", retried.ID(), p.RetryCount)
	}

	if err := p.RestartDaemon(ctx); err != nil {
		t.Fatal(err)
	}
	if p.RestartCount != 1 || inst.Status() != "stopped" {
		t.Fatalf("daemon restart did not stop mock VM: count=%d status=%q", p.RestartCount, inst.Status())
	}
	if _, err := p.Ensure(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if inst.Status() != "running" {
		t.Fatalf("Ensure after daemon restart status = %q", inst.Status())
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

func TestNetworkSummaryFromSDKAndResolveNetworkMode(t *testing.T) {
	t.Run("unsupported inspection returns unverified empty summary and configured fallback", func(t *testing.T) {
		unsupportedErr := errors.New("sandbox: not supported by this deployment: networkpolicy.get")
		sum, err := networkSummaryFromSDK(dockersbx.NetworkPolicy{}, unsupportedErr)
		if !errors.Is(err, unsupportedErr) {
			t.Fatalf("err = %v, want %v", err, unsupportedErr)
		}
		if sum.Verified || sum.Mode != "" {
			t.Fatalf("sum = %+v, want unverified empty summary", sum)
		}
		got := ResolveNetworkMode(sum, err, "deny_all")
		if got != "deny_all (configured; unverified)" {
			t.Fatalf("ResolveNetworkMode = %q, want %q", got, "deny_all (configured; unverified)")
		}
	})

	t.Run("empty configured default preserves deny_all safe default", func(t *testing.T) {
		got := ResolveNetworkMode(NetworkSummary{}, errors.New("boom"), "")
		if got != "deny_all (configured; unverified)" {
			t.Fatalf("ResolveNetworkMode = %q, want %q", got, "deny_all (configured; unverified)")
		}
	})

	t.Run("verified effective policy reports observed mode directly", func(t *testing.T) {
		pol := dockersbx.NetworkPolicy{
			Effective: dockersbx.NetworkPolicyEffective{
				Mode:          dockersbx.NetworkPolicyEffectiveMode("deny_all"),
				AllowNetworks: []dockersbx.NetworkPolicyRule{{}},
				DenyNetworks:  []dockersbx.NetworkPolicyRule{{}},
			},
		}
		sum, err := networkSummaryFromSDK(pol, nil)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if !sum.Verified || sum.Mode != "deny_all" || sum.AllowCount != 1 || sum.DenyCount != 1 {
			t.Fatalf("sum = %+v", sum)
		}
		if got := ResolveNetworkMode(sum, nil, "allow_all"); got != "deny_all" {
			t.Fatalf("ResolveNetworkMode = %q, want observed %q", got, "deny_all")
		}
	})

	t.Run("verified empty effective mode reports unspecified", func(t *testing.T) {
		pol := dockersbx.NetworkPolicy{}
		sum, err := networkSummaryFromSDK(pol, nil)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if !sum.Verified || sum.Mode != "unspecified" {
			t.Fatalf("sum = %+v", sum)
		}
		if got := ResolveNetworkMode(sum, nil, "deny_all"); got != "unspecified" {
			t.Fatalf("ResolveNetworkMode = %q, want %q", got, "unspecified")
		}
	})
}
