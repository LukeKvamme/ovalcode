package sandbox

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

// Backend identifies the OS-native isolation mechanism (or explicit opt-out).
type Backend string

const (
	BackendAuto     Backend = "auto"
	BackendBwrap    Backend = "bwrap"
	BackendSeatbelt Backend = "seatbelt"
	BackendNone     Backend = "none"
)

// Mode identifies how the workspace directory is exposed to tool execution.
type Mode string

const (
	ModeDirect Mode = "direct"
)

const (
	NetworkDenyAll  = "deny_all"
	NetworkAllowAll = "allow_all"
)

// Spec defines how a workspace sandbox should be configured.
type Spec struct {
	WorkspaceDir string
	Backend      Backend
	Mode         Mode
	ROPaths      []string
	Network      NetworkSpec
}

// NetworkSpec defines the desired sandbox outbound network policy.
type NetworkSpec struct {
	DefaultPolicy string // "deny_all" (default) or "allow_all"
}

// PreflightReport summarizes local OS-native sandbox readiness checks.
type PreflightReport struct {
	Ready       bool
	Backend     Backend
	ToolPath    string
	Remediation []string
	Err         error
}

// HostEnvStatus summarizes local OS sandbox tool availability for `oval doctor` and `oval setup`.
type HostEnvStatus struct {
	GOOS              string
	GOARCH            string
	Recommended       Backend
	BwrapInstalled    bool
	BwrapPath         string
	BwrapUsable       bool
	BwrapErr          string
	SeatbeltAvailable bool
	SeatbeltPath      string
}

// ExecRequest configures a single command invocation inside a sandbox.
type ExecRequest struct {
	Command  string
	Args     []string
	Dir      string
	Env      []string
	Stdin    io.Reader
	Timeout  time.Duration
	OnStdout func(chunk []byte)
	OnStderr func(chunk []byte)
}

// ExecResult holds the outcome of a completed sandbox command.
type ExecResult struct {
	Stdout   string
	Stderr   string
	ExitCode int
	Duration time.Duration
	TimedOut bool
}

// NetworkSummary describes the sandbox's active network policy for UI telemetry.
type NetworkSummary struct {
	Mode string
}

// Provider manages lightweight OS-native sandbox instances.
type Provider interface {
	Backend() Backend
	Preflight(ctx context.Context) (*PreflightReport, error)
	Ensure(ctx context.Context, spec Spec) (Instance, error)
}

// Instance represents an active workspace sandbox configuration and its ephemeral temp storage.
type Instance interface {
	ID() string
	DisplayName() string
	Backend() Backend
	Mode() Mode
	WorkDir() string
	Status() string
	Exec(ctx context.Context, req ExecRequest) (*ExecResult, error)
	NetworkPolicy(ctx context.Context) (NetworkSummary, error)
	Stop(ctx context.Context) error
	Delete(ctx context.Context) error
}

// ResolveBackend resolves BackendAuto (or empty) to the native backend for the current OS.
func ResolveBackend(requested Backend) Backend {
	switch Backend(strings.ToLower(strings.TrimSpace(string(requested)))) {
	case "", BackendAuto:
		switch runtime.GOOS {
		case "linux":
			return BackendBwrap
		case "darwin":
			return BackendSeatbelt
		default:
			return ""
		}
	case BackendBwrap:
		return BackendBwrap
	case BackendSeatbelt:
		return BackendSeatbelt
	case BackendNone:
		return BackendNone
	default:
		return requested
	}
}

// NewProvider constructs the sandbox Provider for backend (resolving "auto" by GOOS).
func NewProvider(backend Backend) (Provider, error) {
	resolved := ResolveBackend(backend)
	switch resolved {
	case BackendBwrap:
		return NewBwrapProvider(), nil
	case BackendSeatbelt:
		return NewSeatbeltProvider(), nil
	case BackendNone:
		return NewHostProvider(), nil
	case "":
		return nil, fmt.Errorf("no OS-native sandbox backend is available for %s/%s (launch with --no-sandbox or set sandbox.backend=\"none\" to run directly on host)", runtime.GOOS, runtime.GOARCH)
	default:
		return nil, fmt.Errorf("unsupported sandbox backend %q (expected auto, bwrap, seatbelt, or none)", backend)
	}
}

// InspectHostEnv probes local OS-native sandbox availability without mutating host state.
func InspectHostEnv() HostEnvStatus {
	st := HostEnvStatus{
		GOOS:        runtime.GOOS,
		GOARCH:      runtime.GOARCH,
		Recommended: ResolveBackend(BackendAuto),
	}
	if p, err := exec.LookPath("bwrap"); err == nil {
		st.BwrapInstalled = true
		st.BwrapPath = p
		if runtime.GOOS == "linux" {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			err := probeBwrapUsable(ctx, p)
			cancel()
			if err == nil {
				st.BwrapUsable = true
			} else {
				st.BwrapErr = err.Error()
			}
		}
	}
	if runtime.GOOS == "darwin" {
		if p, err := exec.LookPath("sandbox-exec"); err == nil {
			st.SeatbeltAvailable = true
			st.SeatbeltPath = p
		} else if _, statErr := os.Stat("/usr/bin/sandbox-exec"); statErr == nil {
			st.SeatbeltAvailable = true
			st.SeatbeltPath = "/usr/bin/sandbox-exec"
		}
	}
	return st
}

// DisplayName builds a deterministic, readable sandbox label for session records and telemetry.
func DisplayName(absWorkspace string, backend Backend) string {
	b := ResolveBackend(backend)
	if b == "" {
		b = BackendAuto
	}
	cleaned := filepath.Clean(absWorkspace)
	sum := sha256.Sum256([]byte(string(b) + ":" + cleaned))
	shortHash := hex.EncodeToString(sum[:4])

	base := strings.ToLower(filepath.Base(cleaned))
	var slug strings.Builder
	for _, r := range base {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			slug.WriteRune(r)
		case r == '-' || r == '_' || r == ' ':
			if slug.Len() > 0 && !strings.HasSuffix(slug.String(), "-") {
				slug.WriteByte('-')
			}
		}
		if slug.Len() >= 24 {
			break
		}
	}
	s := strings.Trim(slug.String(), "-")
	if s == "" {
		s = "ws"
	}
	return fmt.Sprintf("%s-%s-%s", b, s, shortHash)
}

// ResolveNetworkMode chooses the network policy label shown in UI telemetry.
func ResolveNetworkMode(summary NetworkSummary, err error, configured string) string {
	mode := strings.TrimSpace(summary.Mode)
	if err == nil && mode != "" && !strings.EqualFold(mode, "unknown") {
		return mode
	}
	if cfg := strings.TrimSpace(configured); cfg != "" {
		return cfg
	}
	return NetworkDenyAll
}

func normalizeNetworkPolicy(policy string) string {
	switch strings.ToLower(strings.TrimSpace(policy)) {
	case NetworkAllowAll:
		return NetworkAllowAll
	default:
		return NetworkDenyAll
	}
}

// UnavailableProvider lets ovalcode open in degraded chat-only mode when the
// configured OS sandbox tool (such as bwrap on Linux) is missing or unusable.
type UnavailableProvider struct {
	backend Backend
	err     error
}

// NewUnavailableProvider returns a Provider that always fails Preflight/Ensure with err.
func NewUnavailableProvider(backend Backend, err error) Provider {
	if err == nil {
		err = errors.New("sandbox unavailable")
	}
	return &UnavailableProvider{backend: backend, err: err}
}

func (u *UnavailableProvider) Backend() Backend { return u.backend }

func (u *UnavailableProvider) Preflight(context.Context) (*PreflightReport, error) {
	return &PreflightReport{
		Ready:   false,
		Backend: u.backend,
		Err:     u.err,
	}, u.err
}

func (u *UnavailableProvider) Ensure(context.Context, Spec) (Instance, error) {
	return nil, u.err
}

// hostToolchainInfo captures read-only host developer toolchain paths detected once at Ensure.
type hostToolchainInfo struct {
	HomeDir    string
	ROPaths    []string
	GoRoot     string
	GoPath     string
	GoModCache string
}

// sensitiveHomeRelPaths are NEVER auto-mounted as toolchain dirs and are explicitly
// denied in Seatbelt profiles to keep credentials isolated on the host.
var sensitiveHomeRelPaths = []string{
	".oval",
	".ssh",
	".aws",
	".gnupg",
	".kube",
	".docker",
	".netrc",
	".git-credentials",
}

// standardToolchainRelPaths are safe, read-only developer runtime/package cache locations
// under $HOME that are auto-mounted when they exist on the host.
var standardToolchainRelPaths = []string{
	"go/pkg/mod",
	"go/bin",
	".local/bin",
	".local/lib",
	".local/share/uv",
	".local/share/mise",
	".local/share/fnm",
	".local/share/pyenv",
	".cargo",
	".rustup",
	".nvm",
	".pyenv",
	".rbenv",
	".volta",
	".bun",
	".deno",
	".sdkman",
	".asdf",
	".nix-profile",
	".cache/uv",
	".cache/pip",
	".npm",
}

func detectHostToolchains(extraRO []string) hostToolchainInfo {
	home, _ := os.UserHomeDir()
	info := hostToolchainInfo{HomeDir: home}

	seen := make(map[string]struct{})
	addPath := func(raw string, allowSensitive bool) {
		p := expandHome(strings.TrimSpace(raw), home)
		if p == "" {
			return
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			return
		}
		abs = filepath.Clean(abs)
		if abs == "/" || abs == home {
			return
		}
		if !allowSensitive && isSensitivePath(abs, home) {
			return
		}
		if _, err := os.Stat(abs); err != nil {
			return
		}
		if _, dup := seen[abs]; dup {
			return
		}
		seen[abs] = struct{}{}
		info.ROPaths = append(info.ROPaths, abs)
	}

	// Probe Go environment once so GOTOOLCHAIN and module caches work seamlessly offline.
	if goBin, err := exec.LookPath("go"); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		out, gerr := exec.CommandContext(ctx, goBin, "env", "GOROOT", "GOPATH", "GOMODCACHE").Output()
		cancel()
		if gerr == nil {
			lines := strings.Split(strings.TrimSpace(string(out)), "\n")
			if len(lines) >= 1 {
				info.GoRoot = strings.TrimSpace(lines[0])
			}
			if len(lines) >= 2 {
				info.GoPath = strings.TrimSpace(lines[1])
			}
			if len(lines) >= 3 {
				info.GoModCache = strings.TrimSpace(lines[2])
			}
		}
	}

	if info.GoRoot != "" {
		addPath(info.GoRoot, false)
	}
	if info.GoModCache != "" {
		addPath(info.GoModCache, false)
	}
	if info.GoPath != "" {
		addPath(filepath.Join(info.GoPath, "bin"), false)
	}

	if home != "" {
		for _, rel := range standardToolchainRelPaths {
			addPath(filepath.Join(home, rel), false)
		}
	}
	for _, sysOpt := range []string{"/usr/local/go", "/opt/homebrew", "/nix"} {
		addPath(sysOpt, false)
	}

	// Trusted user-configured global sandbox.ro_paths.
	for _, userPath := range extraRO {
		addPath(userPath, true)
	}

	return info
}

func expandHome(p, home string) string {
	if p == "" || home == "" {
		return p
	}
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home, p[2:])
	}
	return p
}

func isSensitivePath(absPath, home string) bool {
	if home == "" {
		return false
	}
	cleaned := filepath.Clean(absPath)
	for _, rel := range sensitiveHomeRelPaths {
		sec := filepath.Clean(filepath.Join(home, rel))
		if cleaned == sec || strings.HasPrefix(cleaned, sec+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func pathWithinOrEqual(base, candidate string) bool {
	if base == "" || candidate == "" {
		return false
	}
	b := filepath.Clean(base)
	c := filepath.Clean(candidate)
	if b == c {
		return true
	}
	if b == "/" {
		return strings.HasPrefix(c, "/")
	}
	return strings.HasPrefix(c, b+string(filepath.Separator))
}

// buildSandboxPath constructs a clean PATH containing only accessible system/toolchain/workspace dirs
// (dropping unmounted Windows /mnt/c paths on WSL2 and keeping Go/Cargo/local bins ahead of /usr/bin).
func buildSandboxPath(hostPath string, workDir string, tc hostToolchainInfo, allowedSystemPrefixes []string) string {
	var out []string
	seen := make(map[string]struct{})
	add := func(dir string) {
		dir = filepath.Clean(strings.TrimSpace(dir))
		if dir == "" || dir == "." {
			return
		}
		if _, dup := seen[dir]; dup {
			return
		}
		seen[dir] = struct{}{}
		out = append(out, dir)
	}

	isMounted := func(dir string) bool {
		if pathWithinOrEqual(workDir, dir) {
			return true
		}
		for _, pfx := range allowedSystemPrefixes {
			if pathWithinOrEqual(pfx, dir) {
				return true
			}
		}
		for _, ro := range tc.ROPaths {
			if pathWithinOrEqual(ro, dir) {
				return true
			}
		}
		return false
	}

	// Put detected GOROOT/bin first so GOTOOLCHAIN (e.g. Go 1.27.0) matches host `go version` offline.
	if tc.GoRoot != "" {
		goBinDir := filepath.Join(tc.GoRoot, "bin")
		if isMounted(goBinDir) {
			add(goBinDir)
		}
	}

	for _, entry := range filepath.SplitList(hostPath) {
		entry = strings.TrimSpace(entry)
		if entry == "" || strings.HasPrefix(entry, "/mnt/") {
			continue
		}
		if isMounted(entry) {
			add(entry)
		}
	}

	// Ensure standard POSIX paths are always present.
	for _, std := range []string{"/usr/local/sbin", "/usr/local/bin", "/usr/sbin", "/usr/bin", "/sbin", "/bin"} {
		add(std)
	}
	return strings.Join(out, string(os.PathListSeparator))
}

// buildSandboxedEnv returns a strict allowlist of environment variables for isolated execution.
// Host secrets (LLM API keys, cloud credentials, GitHub tokens, etc.) are NEVER forwarded.
func buildSandboxedEnv(sandboxTmp string, workDir string, networkPolicy string, tc hostToolchainInfo, allowedSystemPrefixes []string, extra []string) []string {
	envMap := map[string]string{
		"PATH":            buildSandboxPath(os.Getenv("PATH"), workDir, tc, allowedSystemPrefixes),
		"HOME":            filepath.Join(sandboxTmp, "home"),
		"TMPDIR":          sandboxTmp,
		"XDG_CACHE_HOME":  filepath.Join(sandboxTmp, "cache"),
		"XDG_CONFIG_HOME": filepath.Join(sandboxTmp, "config"),
		"GOCACHE":         filepath.Join(sandboxTmp, "go-build"),
		"TERM":            nonEmptyOr(os.Getenv("TERM"), "xterm-256color"),
		"LANG":            nonEmptyOr(os.Getenv("LANG"), "C.UTF-8"),
	}
	if lc := strings.TrimSpace(os.Getenv("LC_ALL")); lc != "" {
		envMap["LC_ALL"] = lc
	}
	if user := strings.TrimSpace(os.Getenv("USER")); user != "" {
		envMap["USER"] = user
	}
	if tc.GoRoot != "" {
		envMap["GOROOT"] = tc.GoRoot
	}
	if tc.GoPath != "" {
		envMap["GOPATH"] = tc.GoPath
	}
	if normalizeNetworkPolicy(networkPolicy) == NetworkAllowAll {
		// In allow_all mode, point Go/uv/pip caches at the ephemeral writable temp dir
		// so `go get` / `uv` / `pip` can download packages without mutating host $HOME.
		envMap["GOMODCACHE"] = filepath.Join(sandboxTmp, "gomodcache")
	} else {
		// In deny_all (offline) mode, reuse the host read-only Go module cache and prevent
		// Go from attempting toolchain auto-downloads over the disabled network.
		if tc.GoModCache != "" {
			envMap["GOMODCACHE"] = tc.GoModCache
		}
		envMap["GOTOOLCHAIN"] = "local"
	}

	if tc.HomeDir != "" {
		cargoDir := filepath.Join(tc.HomeDir, ".cargo")
		if slices.Contains(tc.ROPaths, cargoDir) {
			envMap["CARGO_HOME"] = cargoDir
		}
		rustupDir := filepath.Join(tc.HomeDir, ".rustup")
		if slices.Contains(tc.ROPaths, rustupDir) {
			envMap["RUSTUP_HOME"] = rustupDir
		}
	}

	// Apply caller-provided per-request overrides.
	for _, kv := range extra {
		if k, v, ok := strings.Cut(kv, "="); ok && strings.TrimSpace(k) != "" {
			envMap[k] = v
		}
	}

	keys := make([]string, 0, len(envMap))
	for k := range envMap {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+envMap[k])
	}
	return out
}

func nonEmptyOr(val, fallback string) string {
	if s := strings.TrimSpace(val); s != "" {
		return s
	}
	return fallback
}

func resolveExecDir(workDir, requested string) string {
	dir := strings.TrimSpace(requested)
	if dir == "" {
		return workDir
	}
	if filepath.IsAbs(dir) {
		return filepath.Clean(dir)
	}
	return filepath.Clean(filepath.Join(workDir, dir))
}

func createPrivateTempDir() (string, error) {
	dir, err := os.MkdirTemp("", "oval-sbx-*")
	if err != nil {
		return "", fmt.Errorf("create sandbox temp dir: %w", err)
	}
	for _, sub := range []string{"home", "cache", "config", "go-build", "gomodcache"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			_ = os.RemoveAll(dir)
			return "", fmt.Errorf("create sandbox temp subdir %s: %w", sub, err)
		}
	}
	return dir, nil
}

type streamingWriter struct {
	mu      sync.Mutex
	buf     bytes.Buffer
	onChunk func([]byte)
}

func (w *streamingWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	w.buf.Write(p)
	cb := w.onChunk
	w.mu.Unlock()
	if cb != nil && len(p) > 0 {
		cp := make([]byte, len(p))
		copy(cp, p)
		cb(cp)
	}
	return len(p), nil
}

func (w *streamingWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

// runCommand executes cmd with streaming stdout/stderr capture, timeout handling,
// and process-group termination on cancellation or timeout.
func runCommand(ctx context.Context, cmd *exec.Cmd, req ExecRequest) (*ExecResult, error) {
	execCtx := ctx
	var cancel context.CancelFunc
	if req.Timeout > 0 {
		execCtx, cancel = context.WithTimeout(ctx, req.Timeout)
		defer cancel()
	}

	stdout := &streamingWriter{onChunk: req.OnStdout}
	stderr := &streamingWriter{onChunk: req.OnStderr}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if req.Stdin != nil {
		cmd.Stdin = req.Stdin
	}
	setProcGroup(cmd)

	start := time.Now()
	if err := cmd.Start(); err != nil {
		return nil, err
	}

	waitDone := make(chan struct{})
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		select {
		case <-execCtx.Done():
			killProcGroup(cmd)
		case <-waitDone:
		}
	}()

	waitErr := cmd.Wait()
	close(waitDone)
	<-watchDone
	dur := time.Since(start)

	res := &ExecResult{
		Stdout:   stdout.String(),
		Stderr:   stderr.String(),
		Duration: dur,
	}

	if waitErr != nil {
		if errors.Is(execCtx.Err(), context.DeadlineExceeded) {
			res.TimedOut = true
			res.ExitCode = -1
			return res, nil
		}
		if errors.Is(ctx.Err(), context.Canceled) {
			return nil, ctx.Err()
		}
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			res.ExitCode = exitErr.ExitCode()
			return res, nil
		}
		return nil, waitErr
	}

	return res, nil
}
