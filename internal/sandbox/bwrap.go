package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

// BwrapProvider runs commands inside Linux Bubblewrap (bwrap) mount/PID/network namespaces.
type BwrapProvider struct {
	bwrapPath string
}

// NewBwrapProvider returns a Provider backed by Linux bubblewrap (`bwrap`).
func NewBwrapProvider() *BwrapProvider {
	return &BwrapProvider{}
}

func (p *BwrapProvider) Backend() Backend { return BackendBwrap }

func (p *BwrapProvider) resolvePath() (string, error) {
	if p.bwrapPath != "" {
		return p.bwrapPath, nil
	}
	path, err := exec.LookPath("bwrap")
	if err != nil {
		return "", err
	}
	return path, nil
}

// Preflight verifies that bwrap is installed and unprivileged user namespaces work on this kernel.
func (p *BwrapProvider) Preflight(ctx context.Context) (*PreflightReport, error) {
	rep := &PreflightReport{Backend: BackendBwrap}
	if runtime.GOOS != "linux" {
		err := fmt.Errorf("bubblewrap (bwrap) sandbox is only supported on Linux/WSL2 (current OS: %s)", runtime.GOOS)
		rep.Err = err
		rep.Remediation = []string{
			"On macOS, set sandbox.backend=\"auto\" (uses built-in Seatbelt sandbox-exec) or launch with --no-sandbox.",
		}
		return rep, err
	}

	bwrapPath, err := p.resolvePath()
	if err != nil {
		missErr := errors.New("bwrap (bubblewrap) not found on PATH")
		rep.Err = missErr
		rep.Remediation = []string{
			"Debian/Ubuntu/WSL2: sudo apt-get update && sudo apt-get install -y bubblewrap",
			"Fedora/RHEL:        sudo dnf install -y bubblewrap",
			"Arch Linux:         sudo pacman -S bubblewrap",
			"Or launch unsandboxed with: oval --no-sandbox",
		}
		return rep, missErr
	}
	rep.ToolPath = bwrapPath

	if err := probeBwrapUsable(ctx, bwrapPath); err != nil {
		rep.Err = err
		rep.Remediation = []string{
			"Bubblewrap failed to create an unprivileged user namespace on this kernel.",
			"On Ubuntu 24.04+, check: sysctl kernel.apparmor_restrict_unprivileged_userns",
			"Or launch unsandboxed with: oval --no-sandbox",
		}
		return rep, err
	}

	rep.Ready = true
	return rep, nil
}

func probeBwrapUsable(ctx context.Context, bwrapPath string) error {
	args := []string{
		"--unshare-all",
		"--die-with-parent",
		"--ro-bind", "/", "/",
		"--dev", "/dev",
		"--proc", "/proc",
		"--", "/bin/true",
	}
	out, err := exec.CommandContext(ctx, bwrapPath, args...).CombinedOutput()
	if err != nil {
		detail := strings.TrimSpace(string(out))
		if detail != "" {
			return fmt.Errorf("bwrap namespace check failed: %s (%w)", detail, err)
		}
		return fmt.Errorf("bwrap namespace check failed: %w", err)
	}
	return nil
}

// Ensure creates a lightweight bwrap Instance with a private ephemeral /tmp directory.
func (p *BwrapProvider) Ensure(_ context.Context, spec Spec) (Instance, error) {
	if runtime.GOOS != "linux" {
		return nil, fmt.Errorf("bwrap sandbox is only available on Linux/WSL2 (current OS: %s)", runtime.GOOS)
	}
	if strings.TrimSpace(spec.WorkspaceDir) == "" {
		return nil, errors.New("sandbox: WorkspaceDir is required")
	}
	bwrapPath, err := p.resolvePath()
	if err != nil {
		return nil, fmt.Errorf("sandbox: bwrap not found on PATH: %w", err)
	}

	absWS, err := filepath.Abs(spec.WorkspaceDir)
	if err != nil {
		return nil, fmt.Errorf("sandbox: resolve workspace path: %w", err)
	}
	absWS = filepath.Clean(absWS)
	realWS := absWS
	if resolved, rerr := filepath.EvalSymlinks(absWS); rerr == nil && resolved != "" {
		realWS = filepath.Clean(resolved)
	}

	privTmp, err := createPrivateTempDir()
	if err != nil {
		return nil, err
	}

	tc := detectHostToolchains(spec.ROPaths)
	netPolicy := normalizeNetworkPolicy(spec.Network.DefaultPolicy)
	name := DisplayName(absWS, BackendBwrap)

	return &bwrapInstance{
		id:            name,
		displayName:   name,
		bwrapPath:     bwrapPath,
		workDir:       absWS,
		realWorkDir:   realWS,
		privTmp:       privTmp,
		networkPolicy: netPolicy,
		toolchains:    tc,
	}, nil
}

type bwrapInstance struct {
	mu            sync.Mutex
	stopped       bool
	id            string
	displayName   string
	bwrapPath     string
	workDir       string
	realWorkDir   string
	privTmp       string
	networkPolicy string
	toolchains    hostToolchainInfo
}

func (b *bwrapInstance) ID() string          { return b.id }
func (b *bwrapInstance) DisplayName() string { return b.displayName }
func (b *bwrapInstance) Backend() Backend    { return BackendBwrap }
func (b *bwrapInstance) Mode() Mode          { return ModeDirect }
func (b *bwrapInstance) WorkDir() string     { return b.workDir }

func (b *bwrapInstance) Status() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stopped {
		return "stopped"
	}
	return "running"
}

func (b *bwrapInstance) NetworkPolicy(context.Context) (NetworkSummary, error) {
	return NetworkSummary{Mode: b.networkPolicy}, nil
}

func (b *bwrapInstance) Stop(context.Context) error {
	b.mu.Lock()
	if b.stopped {
		b.mu.Unlock()
		return nil
	}
	b.stopped = true
	tmp := b.privTmp
	b.mu.Unlock()
	if tmp != "" {
		return os.RemoveAll(tmp)
	}
	return nil
}

func (b *bwrapInstance) Delete(ctx context.Context) error {
	return b.Stop(ctx)
}

func (b *bwrapInstance) Exec(ctx context.Context, req ExecRequest) (*ExecResult, error) {
	b.mu.Lock()
	stopped := b.stopped
	b.mu.Unlock()
	if stopped {
		return nil, errors.New("sandbox: bwrap instance has been stopped")
	}
	if strings.TrimSpace(req.Command) == "" {
		return nil, errors.New("sandbox: command must not be empty")
	}

	args := b.buildArgs(req)
	cmd := exec.Command(b.bwrapPath, args...)
	// Environment is passed cleanly inside bwrap via --clearenv + --setenv;
	// keep host exec.Cmd.Env empty so no host secrets ever enter bwrap's child env.
	cmd.Env = []string{}
	return runCommand(ctx, cmd, req)
}

var bwrapSystemPrefixes = []string{"/usr", "/bin", "/sbin", "/lib", "/lib64", "/lib32", "/opt", "/nix"}

// buildArgs constructs an allowlist-only bubblewrap invocation:
//   - Empty root namespace (host $HOME, ~/.oval, ~/.ssh, /mnt/c, and sibling repos do NOT exist)
//   - Read-only system binaries/libs + safe allowlisted host toolchain dirs
//   - Read-write ONLY for workspaceDir and private per-session /tmp
//   - Network namespace isolated (--unshare-net) unless networkPolicy == allow_all
//   - Clean environment (--clearenv) with only sanitized non-secret variables
func (b *bwrapInstance) buildArgs(req ExecRequest) []string {
	args := []string{
		"--unshare-user-try",
		"--unshare-pid",
		"--unshare-ipc",
		"--unshare-uts",
		"--unshare-cgroup-try",
		"--die-with-parent",
		"--new-session",
		"--clearenv",
	}

	if b.networkPolicy != NetworkAllowAll {
		args = append(args, "--unshare-net")
	}

	args = append(args,
		"--proc", "/proc",
		"--dev", "/dev",
		"--bind", b.privTmp, "/tmp",
		"--tmpfs", "/var/tmp",
	)

	// Mount standard Linux system directories read-only, faithfully preserving
	// merged-/usr symlinks (e.g. /bin -> usr/bin on Debian/Ubuntu/WSL2/Fedora/Arch).
	for _, sysPath := range []string{"/usr", "/bin", "/sbin", "/lib", "/lib64", "/lib32", "/opt", "/etc"} {
		args = appendSystemMount(args, sysPath)
	}

	// On WSL2 (/etc/resolv.conf -> /mnt/wsl/resolv.conf) and systemd-resolved
	// (/etc/resolv.conf -> /run/systemd/resolve/stub-resolv.conf), bind the resolved
	// resolv.conf target read-only when outbound network is explicitly enabled so DNS works.
	if b.networkPolicy == NetworkAllowAll {
		if target, err := filepath.EvalSymlinks("/etc/resolv.conf"); err == nil && target != "" && target != "/etc/resolv.conf" {
			if _, serr := os.Stat(target); serr == nil {
				args = append(args, "--ro-bind", target, target)
			}
		}
	}

	// Mount allowlisted read-only host toolchain/cache paths (skipping anything overlapping workspaceDir).
	for _, ro := range b.toolchains.ROPaths {
		if pathWithinOrEqual(b.workDir, ro) || pathWithinOrEqual(ro, b.workDir) {
			continue
		}
		if b.realWorkDir != "" && (pathWithinOrEqual(b.realWorkDir, ro) || pathWithinOrEqual(ro, b.realWorkDir)) {
			continue
		}
		args = append(args, "--ro-bind-try", ro, ro)
	}

	// Mount ONLY the active workspace directory read-write.
	if b.realWorkDir != "" && b.realWorkDir != b.workDir {
		args = append(args, "--bind", b.realWorkDir, b.realWorkDir)
	}
	args = append(args, "--bind", b.workDir, b.workDir)

	dir := resolveExecDir(b.workDir, req.Dir)
	args = append(args, "--chdir", dir)

	envList := buildSandboxedEnv("/tmp", b.workDir, b.networkPolicy, b.toolchains, bwrapSystemPrefixes, req.Env)
	for _, kv := range envList {
		if k, v, ok := strings.Cut(kv, "="); ok {
			args = append(args, "--setenv", k, v)
		}
	}

	args = append(args, "--", req.Command)
	args = append(args, req.Args...)
	return args
}

func appendSystemMount(args []string, path string) []string {
	fi, err := os.Lstat(path)
	if err != nil {
		return args
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(path)
		if err != nil || target == "" {
			return args
		}
		return append(args, "--symlink", target, path)
	}
	if fi.IsDir() {
		return append(args, "--ro-bind", path, path)
	}
	return args
}
