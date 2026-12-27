package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
)

// HostProvider executes commands directly on the host without OS sandboxing.
// It is ONLY constructed when the user explicitly opts in via `--no-sandbox`
// or global ~/.oval/settings.json `sandbox.backend: "none"`.
type HostProvider struct{}

// NewHostProvider returns an explicit unsandboxed host execution Provider.
func NewHostProvider() *HostProvider {
	return &HostProvider{}
}

func (*HostProvider) Backend() Backend { return BackendNone }

func (*HostProvider) Preflight(context.Context) (*PreflightReport, error) {
	return &PreflightReport{
		Ready:   true,
		Backend: BackendNone,
	}, nil
}

func (*HostProvider) Ensure(_ context.Context, spec Spec) (Instance, error) {
	if strings.TrimSpace(spec.WorkspaceDir) == "" {
		return nil, errors.New("sandbox: WorkspaceDir is required")
	}
	absWS, err := filepath.Abs(spec.WorkspaceDir)
	if err != nil {
		return nil, fmt.Errorf("sandbox: resolve workspace path: %w", err)
	}
	absWS = filepath.Clean(absWS)
	name := DisplayName(absWS, BackendNone)
	return &hostInstance{
		id:          name,
		displayName: name,
		workDir:     absWS,
	}, nil
}

type hostInstance struct {
	mu          sync.Mutex
	stopped     bool
	id          string
	displayName string
	workDir     string
}

func (h *hostInstance) ID() string          { return h.id }
func (h *hostInstance) DisplayName() string { return h.displayName }
func (h *hostInstance) Backend() Backend    { return BackendNone }
func (h *hostInstance) Mode() Mode          { return ModeDirect }
func (h *hostInstance) WorkDir() string     { return h.workDir }

func (h *hostInstance) Status() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.stopped {
		return "stopped"
	}
	return "unsandboxed"
}

func (*hostInstance) NetworkPolicy(context.Context) (NetworkSummary, error) {
	return NetworkSummary{Mode: "host"}, nil
}

func (h *hostInstance) Stop(context.Context) error {
	h.mu.Lock()
	h.stopped = true
	h.mu.Unlock()
	return nil
}

func (h *hostInstance) Delete(ctx context.Context) error {
	return h.Stop(ctx)
}

func (h *hostInstance) Exec(ctx context.Context, req ExecRequest) (*ExecResult, error) {
	h.mu.Lock()
	stopped := h.stopped
	h.mu.Unlock()
	if stopped {
		return nil, errors.New("sandbox: host instance has been stopped")
	}
	if strings.TrimSpace(req.Command) == "" {
		return nil, errors.New("sandbox: command must not be empty")
	}

	cmd := exec.Command(req.Command, req.Args...)
	cmd.Dir = resolveExecDir(h.workDir, req.Dir)
	cmd.Env = buildHostEnv(req.Env)
	return runCommand(ctx, cmd, req)
}

// secretEnvNames are stripped even in explicit `--no-sandbox` host mode so
// accidental `env` prints inside bash don't leak LLM API keys into transcripts.
var secretEnvNames = map[string]bool{
	"ANTHROPIC_API_KEY":  true,
	"OPENROUTER_API_KEY": true,
	"OPENAI_API_KEY":     true,
}

func buildHostEnv(extra []string) []string {
	var out []string
	for _, kv := range os.Environ() {
		if k, _, ok := strings.Cut(kv, "="); ok && secretEnvNames[k] {
			continue
		}
		out = append(out, kv)
	}
	out = append(out, extra...)
	return out
}
