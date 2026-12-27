package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
)

// SeatbeltProvider runs commands inside macOS Seatbelt (`sandbox-exec`) profiles.
type SeatbeltProvider struct {
	execPath string
}

// NewSeatbeltProvider returns a Provider backed by macOS `sandbox-exec`.
func NewSeatbeltProvider() *SeatbeltProvider {
	return &SeatbeltProvider{}
}

func (p *SeatbeltProvider) Backend() Backend { return BackendSeatbelt }

func (p *SeatbeltProvider) resolvePath() (string, error) {
	if p.execPath != "" {
		return p.execPath, nil
	}
	if found, err := exec.LookPath("sandbox-exec"); err == nil {
		return found, nil
	}
	if _, err := os.Stat("/usr/bin/sandbox-exec"); err == nil {
		return "/usr/bin/sandbox-exec", nil
	}
	return "", errors.New("sandbox-exec not found")
}

// Preflight verifies that macOS sandbox-exec is present and operational.
func (p *SeatbeltProvider) Preflight(ctx context.Context) (*PreflightReport, error) {
	rep := &PreflightReport{Backend: BackendSeatbelt}
	if runtime.GOOS != "darwin" {
		err := fmt.Errorf("macOS Seatbelt (sandbox-exec) is only supported on macOS (current OS: %s)", runtime.GOOS)
		rep.Err = err
		rep.Remediation = []string{
			"On Linux/WSL2, set sandbox.backend=\"auto\" (uses bubblewrap) or launch with --no-sandbox.",
		}
		return rep, err
	}

	bin, err := p.resolvePath()
	if err != nil {
		rep.Err = err
		rep.Remediation = []string{
			"Expected macOS built-in /usr/bin/sandbox-exec.",
			"Or launch unsandboxed with: oval --no-sandbox",
		}
		return rep, err
	}
	rep.ToolPath = bin

	if out, err := exec.CommandContext(ctx, bin, "-p", "(version 1)(allow default)", "/usr/bin/true").CombinedOutput(); err != nil {
		probeErr := fmt.Errorf("sandbox-exec preflight failed: %s (%w)", strings.TrimSpace(string(out)), err)
		rep.Err = probeErr
		rep.Remediation = []string{
			"macOS Seatbelt failed its preflight probe.",
			"You can launch unsandboxed with: oval --no-sandbox",
		}
		return rep, probeErr
	}

	rep.Ready = true
	return rep, nil
}

// Ensure creates a lightweight Seatbelt Instance with a generated SBPL policy and private temp dir.
func (p *SeatbeltProvider) Ensure(_ context.Context, spec Spec) (Instance, error) {
	if runtime.GOOS != "darwin" {
		return nil, fmt.Errorf("seatbelt sandbox is only available on macOS (current OS: %s)", runtime.GOOS)
	}
	if strings.TrimSpace(spec.WorkspaceDir) == "" {
		return nil, errors.New("sandbox: WorkspaceDir is required")
	}
	bin, err := p.resolvePath()
	if err != nil {
		return nil, fmt.Errorf("sandbox: %w", err)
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
	realTmp := privTmp
	if resolved, rerr := filepath.EvalSymlinks(privTmp); rerr == nil && resolved != "" {
		realTmp = filepath.Clean(resolved)
	}

	tc := detectHostToolchains(spec.ROPaths)
	netPolicy := normalizeNetworkPolicy(spec.Network.DefaultPolicy)
	profile := buildSeatbeltProfile(seatbeltProfileConfig{
		HomeDir:       tc.HomeDir,
		WorkspaceDir:  absWS,
		RealWorkDir:   realWS,
		TempDir:       privTmp,
		RealTempDir:   realTmp,
		ROPaths:       tc.ROPaths,
		NetworkPolicy: netPolicy,
	})

	name := DisplayName(absWS, BackendSeatbelt)
	return &seatbeltInstance{
		id:            name,
		displayName:   name,
		execPath:      bin,
		workDir:       absWS,
		privTmp:       privTmp,
		networkPolicy: netPolicy,
		toolchains:    tc,
		profile:       profile,
	}, nil
}

type seatbeltProfileConfig struct {
	HomeDir       string
	WorkspaceDir  string
	RealWorkDir   string
	TempDir       string
	RealTempDir   string
	ROPaths       []string
	NetworkPolicy string
}

var seatbeltSystemPrefixes = []string{
	"/System",
	"/usr",
	"/bin",
	"/sbin",
	"/Library",
	"/opt",
	"/Applications",
	"/private/etc",
	"/etc",
	"/private/var/db",
	"/private/var/select",
	"/dev",
}

// buildSeatbeltProfile generates a strict deny-by-default macOS SBPL profile:
//   - Writes are allowed ONLY inside WorkspaceDir (+ RealWorkDir) and TempDir (+ RealTempDir)
//   - System/toolchain paths and allowlisted ROPaths are read-only
//   - Host home sensitive dirs (~/.oval, ~/.ssh, ~/.aws, etc.) are explicitly denied BEFORE
//     workspace allows so a managed worktree under ~/.oval/worktrees/<repo>/<branch> works
//     while ~/.oval/settings.json stays blocked (SBPL last-matching-rule-wins semantics)
//   - Network is denied by default unless NetworkPolicy == allow_all
func buildSeatbeltProfile(cfg seatbeltProfileConfig) string {
	var b strings.Builder
	b.WriteString("(version 1)\n")
	b.WriteString("(deny default)\n\n")

	// Minimal OS/process primitives needed by POSIX shells, Go, Python, Node, Rust, Clang, Godot.
	b.WriteString("(allow process-exec process-fork signal)\n")
	b.WriteString("(allow sysctl-read)\n")
	b.WriteString("(allow mach-lookup)\n")
	b.WriteString("(allow ipc-posix-shm*)\n")
	b.WriteString("(allow file-ioctl)\n\n")

	// Allow stat/getcwd traversal on ancestor directories without exposing directory listings or files.
	metaDirs := collectAncestorDirs(cfg.WorkspaceDir, cfg.RealWorkDir, cfg.TempDir, cfg.RealTempDir, cfg.HomeDir)
	if len(metaDirs) > 0 {
		b.WriteString("(allow file-read-metadata\n")
		for _, d := range metaDirs {
			fmt.Fprintf(&b, "  (literal %s)\n", sbplQuote(d))
		}
		b.WriteString(")\n\n")
	}

	// Read-only OS & toolchain trees.
	b.WriteString("(allow file-read*\n")
	for _, sys := range seatbeltSystemPrefixes {
		fmt.Fprintf(&b, "  (subpath %s)\n", sbplQuote(sys))
	}
	for _, ro := range cfg.ROPaths {
		fmt.Fprintf(&b, "  (subpath %s)\n", sbplQuote(ro))
	}
	b.WriteString(")\n\n")

	// Defense-in-depth: explicitly deny sensitive credential paths under $HOME BEFORE
	// the workspace RW rule (so managed worktrees under ~/.oval/worktrees/<repo>/<branch>
	// remain usable while ~/.oval/settings.json, ~/.ssh, ~/.aws stay inaccessible).
	if cfg.HomeDir != "" {
		b.WriteString("(deny file-read* file-write*\n")
		for _, rel := range sensitiveHomeRelPaths {
			target := filepath.Join(cfg.HomeDir, rel)
			fmt.Fprintf(&b, "  (subpath %s)\n", sbplQuote(target))
		}
		b.WriteString(")\n\n")
	}

	// Read-write strictly scoped to the active workspace + private per-session temp directory.
	rwDirs := uniqueNonEmpty(cfg.WorkspaceDir, cfg.RealWorkDir, cfg.TempDir, cfg.RealTempDir)
	b.WriteString("(allow file-read* file-write*\n")
	for _, rw := range rwDirs {
		fmt.Fprintf(&b, "  (subpath %s)\n", sbplQuote(rw))
	}
	for _, dev := range []string{"/dev/null", "/dev/zero", "/dev/tty", "/dev/random", "/dev/urandom"} {
		fmt.Fprintf(&b, "  (literal %s)\n", sbplQuote(dev))
	}
	b.WriteString(")\n\n")

	if normalizeNetworkPolicy(cfg.NetworkPolicy) == NetworkAllowAll {
		b.WriteString("(allow network-outbound network-inbound system-socket)\n")
	}
	return b.String()
}

func collectAncestorDirs(paths ...string) []string {
	seen := make(map[string]struct{})
	var out []string
	add := func(d string) {
		if d == "" {
			return
		}
		if _, dup := seen[d]; dup {
			return
		}
		seen[d] = struct{}{}
		out = append(out, d)
	}
	add("/")
	for _, p := range paths {
		if strings.TrimSpace(p) == "" {
			continue
		}
		cur := filepath.Clean(p)
		for {
			parent := filepath.Dir(cur)
			add(parent)
			if parent == cur || parent == "/" || parent == "." {
				break
			}
			cur = parent
		}
	}
	slices.Sort(out)
	return out
}

func uniqueNonEmpty(vals ...string) []string {
	seen := make(map[string]struct{}, len(vals))
	var out []string
	for _, v := range vals {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		if _, dup := seen[v]; dup {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}

func sbplQuote(s string) string {
	escaped := strings.ReplaceAll(s, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `"`, `\"`)
	return `"` + escaped + `"`
}

type seatbeltInstance struct {
	mu            sync.Mutex
	stopped       bool
	id            string
	displayName   string
	execPath      string
	workDir       string
	privTmp       string
	networkPolicy string
	toolchains    hostToolchainInfo
	profile       string
}

func (s *seatbeltInstance) ID() string          { return s.id }
func (s *seatbeltInstance) DisplayName() string { return s.displayName }
func (s *seatbeltInstance) Backend() Backend    { return BackendSeatbelt }
func (s *seatbeltInstance) Mode() Mode          { return ModeDirect }
func (s *seatbeltInstance) WorkDir() string     { return s.workDir }

func (s *seatbeltInstance) Status() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return "stopped"
	}
	return "running"
}

func (s *seatbeltInstance) NetworkPolicy(context.Context) (NetworkSummary, error) {
	return NetworkSummary{Mode: s.networkPolicy}, nil
}

func (s *seatbeltInstance) Stop(context.Context) error {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return nil
	}
	s.stopped = true
	tmp := s.privTmp
	s.mu.Unlock()
	if tmp != "" {
		return os.RemoveAll(tmp)
	}
	return nil
}

func (s *seatbeltInstance) Delete(ctx context.Context) error {
	return s.Stop(ctx)
}

func (s *seatbeltInstance) Exec(ctx context.Context, req ExecRequest) (*ExecResult, error) {
	s.mu.Lock()
	stopped := s.stopped
	s.mu.Unlock()
	if stopped {
		return nil, errors.New("sandbox: seatbelt instance has been stopped")
	}
	if strings.TrimSpace(req.Command) == "" {
		return nil, errors.New("sandbox: command must not be empty")
	}

	args := append([]string{"-p", s.profile, "--", req.Command}, req.Args...)
	cmd := exec.Command(s.execPath, args...)
	cmd.Dir = resolveExecDir(s.workDir, req.Dir)
	cmd.Env = buildSandboxedEnv(s.privTmp, s.workDir, s.networkPolicy, s.toolchains, seatbeltSystemPrefixes, req.Env)
	return runCommand(ctx, cmd, req)
}
