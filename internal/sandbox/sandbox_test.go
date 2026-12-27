package sandbox

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestDisplayNameDeterministicAndValid(t *testing.T) {
	n1 := DisplayName("/home/oval/code/ovalcode", BackendBwrap)
	n2 := DisplayName("/home/oval/code/ovalcode/", BackendBwrap)
	if n1 != n2 {
		t.Fatalf("expected identical names for equivalent paths: %q vs %q", n1, n2)
	}
	if !strings.HasPrefix(n1, "bwrap-ovalcode-") {
		t.Errorf("unexpected bwrap display name: %q", n1)
	}

	n3 := DisplayName("/Users/alice/My Super Long Game Engine Project Name", BackendSeatbelt)
	if !strings.HasPrefix(n3, "seatbelt-") {
		t.Errorf("unexpected seatbelt display name: %q", n3)
	}
	if len(n3) > 63 {
		t.Errorf("display name too long (%d): %q", len(n3), n3)
	}

	n4 := DisplayName("/tmp/ws", BackendNone)
	if !strings.HasPrefix(n4, "none-") {
		t.Errorf("unexpected host display name: %q", n4)
	}
}

func TestResolveBackendAndNewProvider(t *testing.T) {
	auto := ResolveBackend(BackendAuto)
	switch runtime.GOOS {
	case "linux":
		if auto != BackendBwrap {
			t.Fatalf("ResolveBackend(auto) on linux = %q, want bwrap", auto)
		}
	case "darwin":
		if auto != BackendSeatbelt {
			t.Fatalf("ResolveBackend(auto) on darwin = %q, want seatbelt", auto)
		}
	}

	if p, err := NewProvider(BackendNone); err != nil || p.Backend() != BackendNone {
		t.Fatalf("NewProvider(none) = (%v, %v)", p, err)
	}
	if _, err := NewProvider(Backend("bogus")); err == nil {
		t.Fatal("expected error for unsupported backend")
	}
}

func TestResolveNetworkMode(t *testing.T) {
	if got := ResolveNetworkMode(NetworkSummary{Mode: NetworkDenyAll}, nil, NetworkAllowAll); got != NetworkDenyAll {
		t.Errorf("got %q, want deny_all", got)
	}
	if got := ResolveNetworkMode(NetworkSummary{Mode: "unknown"}, nil, NetworkAllowAll); got != NetworkAllowAll {
		t.Errorf("got %q, want allow_all fallback", got)
	}
	if got := ResolveNetworkMode(NetworkSummary{}, os.ErrNotExist, ""); got != NetworkDenyAll {
		t.Errorf("got %q, want deny_all default fallback", got)
	}
}

func TestBuildSandboxPathFiltersWindowsAndUnmounted(t *testing.T) {
	tc := hostToolchainInfo{
		HomeDir: "/home/alice",
		GoRoot:  "/home/alice/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.27.0.linux-amd64",
		ROPaths: []string{
			"/home/alice/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.27.0.linux-amd64",
			"/home/alice/.local/bin",
		},
	}
	hostPath := strings.Join([]string{
		"/home/alice/.local/bin",
		"/home/alice/.secret/bin",
		"/mnt/c/Windows/System32",
		"/usr/local/bin",
		"/usr/bin",
	}, string(os.PathListSeparator))

	got := buildSandboxPath(hostPath, "/home/alice/code/app", tc, bwrapSystemPrefixes)
	entries := filepath.SplitList(got)

	if entries[0] != tc.GoRoot+"/bin" {
		t.Errorf("expected GOROOT/bin first in PATH, got %v", entries)
	}
	if !slices.Contains(entries, "/home/alice/.local/bin") {
		t.Errorf("expected mounted ~/.local/bin in PATH, got %v", entries)
	}
	if slices.Contains(entries, "/mnt/c/Windows/System32") {
		t.Errorf("Windows /mnt/c path must be stripped from sandbox PATH: %v", entries)
	}
	if slices.Contains(entries, "/home/alice/.secret/bin") {
		t.Errorf("unmounted home path must be stripped from sandbox PATH: %v", entries)
	}
}

func TestBwrapBuildArgsPoliciesAndIsolation(t *testing.T) {
	ws := t.TempDir()
	privTmp := t.TempDir()
	roDir := t.TempDir()

	inst := &bwrapInstance{
		bwrapPath:     "/usr/bin/bwrap",
		workDir:       ws,
		realWorkDir:   ws,
		privTmp:       privTmp,
		networkPolicy: NetworkDenyAll,
		toolchains: hostToolchainInfo{
			HomeDir: "/home/tester",
			ROPaths: []string{roDir},
		},
	}

	args := inst.buildArgs(ExecRequest{Command: "sh", Args: []string{"-c", "echo hi"}})
	if !slices.Contains(args, "--unshare-net") {
		t.Errorf("deny_all bwrap args must include --unshare-net: %v", args)
	}
	if !slices.Contains(args, "--clearenv") {
		t.Errorf("bwrap args must include --clearenv: %v", args)
	}
	if !slices.Contains(args, "--die-with-parent") {
		t.Errorf("bwrap args must include --die-with-parent: %v", args)
	}
	if !hasArgTriple(args, "--bind", ws, ws) {
		t.Errorf("bwrap args must bind workspace RW: %v", args)
	}
	if !hasArgTriple(args, "--bind", privTmp, "/tmp") {
		t.Errorf("bwrap args must bind private temp dir to /tmp: %v", args)
	}
	if !hasArgTriple(args, "--ro-bind-try", roDir, roDir) {
		t.Errorf("bwrap args must bind allowlisted RO dir read-only: %v", args)
	}

	// allow_all omits --unshare-net.
	inst.networkPolicy = NetworkAllowAll
	onlineArgs := inst.buildArgs(ExecRequest{Command: "echo", Args: []string{"ok"}})
	if slices.Contains(onlineArgs, "--unshare-net") {
		t.Errorf("allow_all bwrap args must omit --unshare-net: %v", onlineArgs)
	}
}

func hasArgTriple(args []string, a, b, c string) bool {
	for i := 0; i+2 < len(args); i++ {
		if args[i] == a && args[i+1] == b && args[i+2] == c {
			return true
		}
	}
	return false
}

func TestBwrapLiveIsolation(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("bwrap live test runs on Linux/WSL2")
	}
	prov := NewBwrapProvider()
	ctx := context.Background()
	if _, err := prov.Preflight(ctx); err != nil {
		t.Skipf("bwrap not usable on this host: %v", err)
	}

	// Put a secret env var in the host process to confirm it NEVER leaks into bwrap.
	t.Setenv("OPENROUTER_API_KEY", "sk-or-super-secret-host-key")
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-super-secret-host-key")

	parent := t.TempDir()
	ws := filepath.Join(parent, "workspace")
	sibling := filepath.Join(parent, "other-repo")
	roExtra := filepath.Join(parent, "extra-ro")
	for _, d := range []string{ws, sibling, roExtra} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(sibling, "secret.txt"), []byte("DO NOT READ"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(roExtra, "sdk.txt"), []byte("SDK_OK"), 0o644); err != nil {
		t.Fatal(err)
	}

	inst, err := prov.Ensure(ctx, Spec{
		WorkspaceDir: ws,
		Backend:      BackendBwrap,
		Mode:         ModeDirect,
		ROPaths:      []string{roExtra},
		Network:      NetworkSpec{DefaultPolicy: NetworkDenyAll},
	})
	if err != nil {
		t.Fatalf("Ensure() error: %v", err)
	}
	privTmp := inst.(*bwrapInstance).privTmp

	// 1. Read/write inside workspace works.
	res, err := inst.Exec(ctx, ExecRequest{
		Command: "sh",
		Args:    []string{"-c", "echo hello > created.txt && cat created.txt"},
	})
	if err != nil || res.ExitCode != 0 || strings.TrimSpace(res.Stdout) != "hello" {
		t.Fatalf("workspace write/read failed: res=%+v err=%v", res, err)
	}

	// 2. Sibling directory outside workspace is completely invisible.
	res, err = inst.Exec(ctx, ExecRequest{
		Command: "sh",
		Args:    []string{"-c", "cat " + sibling + "/secret.txt"},
	})
	if err != nil {
		t.Fatalf("Exec error: %v", err)
	}
	if res.ExitCode == 0 || strings.Contains(res.Stdout, "DO NOT READ") {
		t.Fatalf("SECURITY FAILURE: bwrap read sibling dir outside workspace: %+v", res)
	}

	// 3. Configured ROPaths directory is readable, but NOT writable.
	res, err = inst.Exec(ctx, ExecRequest{
		Command: "sh",
		Args:    []string{"-c", "cat " + roExtra + "/sdk.txt"},
	})
	if err != nil || res.ExitCode != 0 || strings.TrimSpace(res.Stdout) != "SDK_OK" {
		t.Fatalf("expected extra RO path readable, got res=%+v err=%v", res, err)
	}
	res, err = inst.Exec(ctx, ExecRequest{
		Command: "sh",
		Args:    []string{"-c", "echo bad > " + roExtra + "/pwn.txt"},
	})
	if err != nil {
		t.Fatalf("Exec error: %v", err)
	}
	if res.ExitCode == 0 {
		t.Fatalf("SECURITY FAILURE: wrote into read-only extra path: %+v", res)
	}

	// 4. Host LLM API keys are stripped from sandboxed child env.
	res, err = inst.Exec(ctx, ExecRequest{
		Command: "sh",
		Args:    []string{"-c", `printf "%s|%s" "$OPENROUTER_API_KEY" "$ANTHROPIC_API_KEY"`},
	})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("env check failed: res=%+v err=%v", res, err)
	}
	if res.Stdout != "|" {
		t.Fatalf("SECURITY FAILURE: host API key leaked into bwrap env: %q", res.Stdout)
	}

	// 5. Host ~/.oval is completely hidden (even if it exists on host).
	if home, herr := os.UserHomeDir(); herr == nil && home != "" {
		res, err = inst.Exec(ctx, ExecRequest{
			Command: "sh",
			Args:    []string{"-c", "ls -la " + filepath.Join(home, ".oval")},
		})
		if err != nil {
			t.Fatalf("Exec error: %v", err)
		}
		if res.ExitCode == 0 {
			t.Fatalf("SECURITY FAILURE: ~/.oval visible inside bwrap: %+v", res)
		}
	}

	// 5b. Host localhost/LAN is unreachable in deny_all mode (--unshare-net isolates network namespace).
	if _, curlErr := exec.LookPath("curl"); curlErr == nil {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("HOST_SECRET_SERVICE"))
		}))
		defer srv.Close()

		res, err = inst.Exec(ctx, ExecRequest{
			Command: "curl",
			Args:    []string{"-fsS", "--max-time", "2", srv.URL},
		})
		if err != nil {
			t.Fatalf("Exec curl error: %v", err)
		}
		if res.ExitCode == 0 || strings.Contains(res.Stdout, "HOST_SECRET_SERVICE") {
			t.Fatalf("SECURITY FAILURE: deny_all bwrap reached host localhost service %s: %+v", srv.URL, res)
		}

		// Verify allow_all mode CAN reach the server when explicitly enabled.
		onlineInst, err := prov.Ensure(ctx, Spec{
			WorkspaceDir: ws,
			Backend:      BackendBwrap,
			Mode:         ModeDirect,
			Network:      NetworkSpec{DefaultPolicy: NetworkAllowAll},
		})
		if err != nil {
			t.Fatalf("Ensure(allow_all) error: %v", err)
		}
		defer func() { _ = onlineInst.Stop(ctx) }()

		onlineRes, err := onlineInst.Exec(ctx, ExecRequest{
			Command: "curl",
			Args:    []string{"-fsS", "--max-time", "2", srv.URL},
		})
		if err != nil || onlineRes.ExitCode != 0 || onlineRes.Stdout != "HOST_SECRET_SERVICE" {
			t.Fatalf("expected allow_all bwrap to reach %s, got res=%+v err=%v", srv.URL, onlineRes, err)
		}
	}

	// 6. Stop cleans up private temporary directory.
	if err := inst.Stop(ctx); err != nil {
		t.Fatalf("Stop() error: %v", err)
	}
	if _, err := os.Stat(privTmp); !os.IsNotExist(err) {
		t.Errorf("expected private temp dir %q removed on Stop(), stat err=%v", privTmp, err)
	}
	if _, err := inst.Exec(ctx, ExecRequest{Command: "echo", Args: []string{"after-stop"}}); err == nil {
		t.Error("expected Exec after Stop to fail")
	}
}

func TestSeatbeltProfileGeneration(t *testing.T) {
	home := "/Users/alice"
	worktreeWS := "/Users/alice/.oval/worktrees/ovalcode-1234/feat-branch"
	privTmp := "/var/folders/xx/oval-sbx-1"
	realTmp := "/private/var/folders/xx/oval-sbx-1"

	offline := buildSeatbeltProfile(seatbeltProfileConfig{
		HomeDir:       home,
		WorkspaceDir:  worktreeWS,
		RealWorkDir:   worktreeWS,
		TempDir:       privTmp,
		RealTempDir:   realTmp,
		ROPaths:       []string{"/Users/alice/go/pkg/mod"},
		NetworkPolicy: NetworkDenyAll,
	})

	if !strings.HasPrefix(offline, "(version 1)\n(deny default)") {
		t.Fatalf("SBPL profile must begin with (version 1) and (deny default):\n%s", offline)
	}
	if strings.Contains(offline, "allow network-outbound") {
		t.Errorf("deny_all SBPL profile must NOT allow network-outbound:\n%s", offline)
	}

	denyOvalIdx := strings.Index(offline, `(subpath "/Users/alice/.oval")`)
	allowWSIdx := strings.Index(offline, `(subpath "`+worktreeWS+`")`)
	if denyOvalIdx < 0 || allowWSIdx < 0 {
		t.Fatalf("expected both .oval deny and workspace allow in SBPL profile:\n%s", offline)
	}
	// In Seatbelt SBPL, later matching rules override earlier ones, so denying ~/.oval
	// MUST precede allowing a managed worktree under ~/.oval/worktrees/...
	if denyOvalIdx >= allowWSIdx {
		t.Errorf("SBPL rule order bug: .oval deny (%d) must appear before workspace allow (%d)", denyOvalIdx, allowWSIdx)
	}
	if !strings.Contains(offline, `(subpath "/Users/alice/.ssh")`) {
		t.Errorf("expected ~/.ssh explicitly denied in SBPL profile")
	}
	if !strings.Contains(offline, `(subpath "/Users/alice/go/pkg/mod")`) {
		t.Errorf("expected RO toolchain path in SBPL profile")
	}
	if !strings.Contains(offline, `(subpath "`+realTmp+`")`) {
		t.Errorf("expected realpath temp dir in SBPL profile")
	}

	online := buildSeatbeltProfile(seatbeltProfileConfig{
		HomeDir:       home,
		WorkspaceDir:  "/Users/alice/code/app",
		RealWorkDir:   "/Users/alice/code/app",
		TempDir:       privTmp,
		RealTempDir:   realTmp,
		NetworkPolicy: NetworkAllowAll,
	})
	if !strings.Contains(online, "(allow network-outbound network-inbound system-socket)") {
		t.Errorf("allow_all SBPL profile must allow network:\n%s", online)
	}
}

func TestHostProviderExecutionAndSecretStripping(t *testing.T) {
	t.Setenv("OPENROUTER_API_KEY", "sk-or-secret-should-not-leak")
	ws := t.TempDir()
	prov := NewHostProvider()
	ctx := context.Background()

	rep, err := prov.Preflight(ctx)
	if err != nil || !rep.Ready || rep.Backend != BackendNone {
		t.Fatalf("Preflight() = (%+v, %v)", rep, err)
	}

	inst, err := prov.Ensure(ctx, Spec{WorkspaceDir: ws, Backend: BackendNone})
	if err != nil {
		t.Fatalf("Ensure() error: %v", err)
	}
	if inst.Status() != "unsandboxed" {
		t.Errorf("Status() = %q, want unsandboxed", inst.Status())
	}
	net, err := inst.NetworkPolicy(ctx)
	if err != nil || net.Mode != "host" {
		t.Errorf("NetworkPolicy() = (%+v, %v), want mode=host", net, err)
	}

	res, err := inst.Exec(ctx, ExecRequest{
		Command: "sh",
		Args:    []string{"-c", `printf "%s|%s" "$(pwd)" "$OPENROUTER_API_KEY"`},
		Timeout: 5 * time.Second,
	})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("Exec() failed: res=%+v err=%v", res, err)
	}
	if res.Stdout != ws+"|" {
		t.Errorf("unexpected stdout %q, want %q", res.Stdout, ws+"|")
	}

	// Verify timeout kills hung command cleanly.
	toRes, err := inst.Exec(ctx, ExecRequest{
		Command: "sh",
		Args:    []string{"-c", "sleep 10"},
		Timeout: 100 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("timeout Exec() returned unexpected error: %v", err)
	}
	if !toRes.TimedOut {
		t.Fatalf("expected TimedOut=true, got %+v", toRes)
	}
}

func TestMockProviderLocalExec(t *testing.T) {
	ws := t.TempDir()
	prov := NewMockProvider()
	ctx := context.Background()

	inst, err := prov.Ensure(ctx, Spec{
		WorkspaceDir: ws,
		Backend:      BackendBwrap,
		Mode:         ModeDirect,
		Network:      NetworkSpec{DefaultPolicy: NetworkDenyAll},
	})
	if err != nil {
		t.Fatalf("Ensure() error: %v", err)
	}

	var streamed strings.Builder
	res, err := inst.Exec(ctx, ExecRequest{
		Command:  "sh",
		Args:     []string{"-c", "echo hello-sandbox"},
		OnStdout: func(b []byte) { streamed.Write(b) },
	})
	if err != nil {
		t.Fatalf("Exec() error: %v", err)
	}
	if res.ExitCode != 0 || strings.TrimSpace(res.Stdout) != "hello-sandbox" {
		t.Fatalf("unexpected ExecResult: %+v", res)
	}
	if strings.TrimSpace(streamed.String()) != "hello-sandbox" {
		t.Errorf("expected streamed stdout, got %q", streamed.String())
	}
}
