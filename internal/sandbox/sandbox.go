package sandbox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/LukeKvamme/ovalcode/internal/config"
	dockersbx "github.com/docker/sandbox-sdk/go"
)

type Mode string

const (
	ModeDirect Mode = "direct"
	ModeClone  Mode = "clone"
)

// Spec defines how a workspace sandbox should be provisioned.
type Spec struct {
	WorkspaceDir   string
	Mode           Mode
	Kit            string
	Features       []FeatureSource
	CPUs           int
	MemoryMiB      int
	Network        NetworkSpec
	DisplayName    string
	AdapterVersion string
	// StateDir is the host-owned directory where provisioning manifests are stored
	// (e.g. ~/.oval/sandboxes). Never set this inside a repository's .oval/ directory.
	StateDir string
	// AllowHybridCreate must be set to true only for explicit user-initiated creation
	// or recreation of sandboxes with custom kit Features. Normal startup leaves this false
	// so custom kit builds never run silently.
	AllowHybridCreate bool
}

// NetworkSpec defines the desired sandbox egress policy.
type NetworkSpec struct {
	DefaultPolicy string // "deny_all" or "allow_all"
	AllowHosts    []string
}

// PreflightReport summarizes local Docker Sandboxes daemon capability checks.
type PreflightReport struct {
	Ready               bool
	SupportsHostPath    bool
	SupportsPolicies    bool
	MissingCapabilities []string
	Remediation         []string
	Err                 error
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

// NetworkSummary describes the sandbox's network policy telemetry.
// Verified is true only when Mode was directly observed from the sandbox
// daemon/runtime. When inspection is unsupported or fails, Verified is false
// and Mode is empty so callers never mistake configured policy for observed state.
type NetworkSummary struct {
	Mode       string
	Verified   bool
	AllowCount int
	DenyCount  int
}

// ResolveNetworkMode formats a network telemetry label that distinguishes
// observed runtime policy from a configured-but-unverified fallback.
// It preserves deny_all as the safe default when configuredDefault is empty.
func ResolveNetworkMode(sum NetworkSummary, inspectErr error, configuredDefault string) string {
	if inspectErr == nil && sum.Verified && strings.TrimSpace(sum.Mode) != "" {
		return strings.TrimSpace(sum.Mode)
	}
	desired := strings.TrimSpace(configuredDefault)
	if desired == "" {
		desired = config.NetworkPolicyDenyAll
	}
	return desired + " (configured; unverified)"
}

// StartTimeoutError reports an uncertain sandbox start outcome. The daemon may
// still be starting the microVM after its HTTP gateway deadline expires.
type StartTimeoutError struct {
	SandboxName  string
	WorkspaceDir string
	StatusCode   int
	DaemonHint   string
	Err          error
}

func (e *StartTimeoutError) Error() string {
	var msg string
	switch e.StatusCode {
	case http.StatusInternalServerError:
		msg = fmt.Sprintf("start sandbox %q failed (HTTP 500 Internal Server Error)", e.SandboxName)
	case 0:
		msg = fmt.Sprintf("start sandbox %q timed out (start deadline exceeded); the daemon outcome is unknown", e.SandboxName)
	default:
		msg = fmt.Sprintf("start sandbox %q timed out (HTTP %d %s); the daemon outcome is unknown", e.SandboxName, e.StatusCode, http.StatusText(e.StatusCode))
	}
	if e.DaemonHint != "" {
		msg += "; " + e.DaemonHint
	}
	if e.Err != nil {
		msg += ": " + e.Err.Error()
	}
	return msg
}

func (e *StartTimeoutError) Unwrap() error { return e.Err }

// IsStartTimeout reports whether err represents a recoverable sandbox start failure
// (HTTP 504 / deadline exceeded, or HTTP 500 internal error from a wedged workload).
func IsStartTimeout(err error) bool {
	if err == nil {
		return false
	}
	var timeout *StartTimeoutError
	if errors.As(err, &timeout) {
		return true
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, dockersbx.ErrDeadlineExceeded) || errors.Is(err, dockersbx.ErrOutcomeUnknown) || errors.Is(err, dockersbx.ErrInternal) {
		return true
	}
	var apiErr *dockersbx.Error
	return errors.As(err, &apiErr) && (apiErr.StatusCode == http.StatusGatewayTimeout || apiErr.StatusCode == http.StatusInternalServerError)
}

// SandboxDescriptor is read-only inventory metadata used for repo-scoped
// lifecycle operations. WorkspaceDirs contains host paths when the daemon
// exposes them; it is never used as a command execution path.
type SandboxDescriptor struct {
	ID            string
	DisplayName   string
	Status        string
	WorkspaceDirs []string
}

// Provider manages sandbox microVM lifecycles. Recovery operations are exposed
// only to human frontends; agent-callable tools never receive this interface.
type Provider interface {
	Preflight(ctx context.Context) (*PreflightReport, error)
	Ensure(ctx context.Context, spec Spec) (Instance, error)
	EnsureWithRetry(ctx context.Context, spec Spec) (Instance, error)
	Reset(ctx context.Context, spec Spec) (Instance, error)
	RestartDaemon(ctx context.Context) error
	List(ctx context.Context) ([]SandboxDescriptor, error)
	StopByID(ctx context.Context, id string) error
}

// UnavailableProvider is a Provider that always reports an initialization error so
// the host Engine can still launch in degraded chat-only mode when sbx is unavailable.
type UnavailableProvider struct {
	Err error
}

// NewUnavailableProvider returns a Provider that reports err on all sandbox operations.
func NewUnavailableProvider(err error) *UnavailableProvider {
	if err == nil {
		err = errors.New("sandbox provider is unavailable")
	}
	return &UnavailableProvider{Err: err}
}

func (u *UnavailableProvider) Preflight(context.Context) (*PreflightReport, error) {
	return &PreflightReport{Ready: false, Err: u.Err}, u.Err
}

func (u *UnavailableProvider) Ensure(context.Context, Spec) (Instance, error) {
	return nil, u.Err
}

func (u *UnavailableProvider) EnsureWithRetry(context.Context, Spec) (Instance, error) {
	return nil, u.Err
}

func (u *UnavailableProvider) Reset(context.Context, Spec) (Instance, error) {
	return nil, u.Err
}

func (u *UnavailableProvider) RestartDaemon(context.Context) error { return u.Err }

func (u *UnavailableProvider) List(context.Context) ([]SandboxDescriptor, error) {
	return nil, u.Err
}

func (u *UnavailableProvider) StopByID(context.Context, string) error { return u.Err }

// Instance represents a running workspace sandbox microVM.
type Instance interface {
	ID() string
	DisplayName() string
	Mode() Mode
	WorkDir() string
	Status() string
	Exec(ctx context.Context, req ExecRequest) (*ExecResult, error)
	NetworkPolicy(ctx context.Context) (NetworkSummary, error)
	Stop(ctx context.Context) error
	Delete(ctx context.Context) error
}

// WorkspaceStrategy configures how the host workspace is exposed inside the microVM.
type WorkspaceStrategy interface {
	Mode() Mode
	CreateOptions(spec Spec) (opts []dockersbx.CreateOption, workDir string, err error)
	Prepare(ctx context.Context, inst Instance, spec Spec) error
}

// StrategyFor returns the WorkspaceStrategy implementation for mode.
func StrategyFor(mode Mode) (WorkspaceStrategy, error) {
	switch mode {
	case "", ModeDirect:
		return DirectStrategy{}, nil
	case ModeClone:
		return CloneStrategy{}, nil
	default:
		return nil, fmt.Errorf("unsupported sandbox mode %q", mode)
	}
}

// DirectStrategy mounts the host repository read-write as the sandbox workspace (Phase 1 MVP).
type DirectStrategy struct{}

func (DirectStrategy) Mode() Mode { return ModeDirect }

func (DirectStrategy) CreateOptions(spec Spec) ([]dockersbx.CreateOption, string, error) {
	if strings.TrimSpace(spec.WorkspaceDir) == "" {
		return nil, "", errors.New("sandbox: WorkspaceDir is required for direct mode")
	}
	absDir, err := filepath.Abs(spec.WorkspaceDir)
	if err != nil {
		return nil, "", fmt.Errorf("sandbox: resolve workspace path: %w", err)
	}
	opts := []dockersbx.CreateOption{
		dockersbx.WithSpecStorageMount(dockersbx.StorageMount{
			Role:     dockersbx.StorageRoleWorkspace,
			HostPath: absDir,
		}),
	}
	return opts, absDir, nil
}

func (DirectStrategy) Prepare(context.Context, Instance, Spec) error { return nil }

// CloneStrategy is the Phase 2 seam for read-only host mounts + isolated in-VM Git clones.
type CloneStrategy struct{}

func (CloneStrategy) Mode() Mode { return ModeClone }

func (CloneStrategy) CreateOptions(Spec) ([]dockersbx.CreateOption, string, error) {
	return nil, "", errors.New("sandbox: clone mode is scheduled for Phase 2; use --mode direct for the Phase 1 MVP")
}

func (CloneStrategy) Prepare(context.Context, Instance, Spec) error { return nil }

// DisplayName builds a deterministic, valid Docker Sandboxes display name (<= 63 ASCII chars).
func DisplayName(absWorkspace string, mode Mode) string {
	if mode == "" {
		mode = ModeDirect
	}
	cleaned := filepath.Clean(absWorkspace)
	sum := sha256.Sum256([]byte(string(mode) + ":" + cleaned))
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
	name := fmt.Sprintf("ovalcode-%s-%s-%s", s, mode, shortHash)
	if len(name) > 63 {
		name = name[:63]
	}
	return strings.TrimRight(name, "-")
}
