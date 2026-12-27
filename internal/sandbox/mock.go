package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
)

// MockProvider is an in-memory/temp-directory sandbox provider for unit tests.
// When ExecuteLocally is true, commands execute directly in a temporary directory
// so tool and engine tests can run without bwrap/sandbox-exec.
type MockProvider struct {
	mu             sync.Mutex
	PreflightErr   error
	EnsureErr      error
	ExecuteLocally bool
	BackendKind    Backend
	ExecHandler    func(ctx context.Context, req ExecRequest) (*ExecResult, error)
	Instances      map[string]*MockInstance
	EnsureCount    int
}

// NewMockProvider creates a MockProvider configured for unit testing.
func NewMockProvider() *MockProvider {
	return &MockProvider{
		ExecuteLocally: true,
		BackendKind:    BackendBwrap,
		Instances:      make(map[string]*MockInstance),
	}
}

func (m *MockProvider) Backend() Backend {
	if m.BackendKind != "" {
		return m.BackendKind
	}
	return BackendBwrap
}

func (m *MockProvider) Preflight(context.Context) (*PreflightReport, error) {
	if m.PreflightErr != nil {
		return &PreflightReport{Ready: false, Backend: m.Backend(), Err: m.PreflightErr}, m.PreflightErr
	}
	return &PreflightReport{Ready: true, Backend: m.Backend()}, nil
}

func (m *MockProvider) Ensure(_ context.Context, spec Spec) (Instance, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.EnsureCount++

	if m.EnsureErr != nil {
		return nil, m.EnsureErr
	}
	if strings.TrimSpace(spec.WorkspaceDir) == "" {
		return nil, errors.New("mock sandbox: WorkspaceDir is required")
	}
	absDir, err := filepath.Abs(spec.WorkspaceDir)
	if err != nil {
		return nil, err
	}
	backend := spec.Backend
	if backend == "" || backend == BackendAuto {
		backend = m.Backend()
	}
	name := DisplayName(absDir, backend)
	netPolicy := normalizeNetworkPolicy(spec.Network.DefaultPolicy)
	if backend == BackendNone {
		netPolicy = "host"
	}
	status := "running"
	if backend == BackendNone {
		status = "unsandboxed"
	}

	inst := &MockInstance{
		id:             "mock-" + name,
		displayName:    name,
		backend:        backend,
		mode:           ModeDirect,
		workDir:        absDir,
		status:         status,
		networkPolicy:  netPolicy,
		executeLocally: m.ExecuteLocally,
		execHandler:    m.ExecHandler,
	}
	m.Instances[name] = inst
	return inst, nil
}

// MockInstance implements Instance for tests.
type MockInstance struct {
	mu             sync.Mutex
	id             string
	displayName    string
	backend        Backend
	mode           Mode
	workDir        string
	status         string
	networkPolicy  string
	executeLocally bool
	execHandler    func(ctx context.Context, req ExecRequest) (*ExecResult, error)
	ExecHistory    []ExecRequest
	Stopped        bool
	Deleted        bool
}

func (i *MockInstance) ID() string          { return i.id }
func (i *MockInstance) DisplayName() string { return i.displayName }
func (i *MockInstance) Backend() Backend    { return i.backend }
func (i *MockInstance) Mode() Mode          { return i.mode }
func (i *MockInstance) WorkDir() string     { return i.workDir }

func (i *MockInstance) Status() string {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.status
}

func (i *MockInstance) NetworkPolicy(context.Context) (NetworkSummary, error) {
	return NetworkSummary{Mode: i.networkPolicy}, nil
}

func (i *MockInstance) Stop(context.Context) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.Stopped = true
	i.status = "stopped"
	return nil
}

func (i *MockInstance) Delete(context.Context) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.Deleted = true
	i.status = "deleted"
	return nil
}

func (i *MockInstance) Exec(ctx context.Context, req ExecRequest) (*ExecResult, error) {
	i.mu.Lock()
	i.ExecHistory = append(i.ExecHistory, req)
	handler := i.execHandler
	local := i.executeLocally
	workDir := i.workDir
	i.mu.Unlock()

	if handler != nil {
		return handler(ctx, req)
	}
	if !local {
		return &ExecResult{Stdout: "", ExitCode: 0}, nil
	}

	dir := resolveExecDir(workDir, req.Dir)
	if _, err := os.Stat(dir); err != nil {
		return nil, fmt.Errorf("mock exec dir %q: %w", dir, err)
	}

	cmd := exec.Command(req.Command, req.Args...)
	cmd.Dir = dir
	if len(req.Env) > 0 {
		cmd.Env = append(os.Environ(), req.Env...)
	}
	if req.Stdin != nil {
		// Copy stdin defensively so ExecHistory retains no exhausted reader side effects.
		data, err := io.ReadAll(req.Stdin)
		if err != nil {
			return nil, err
		}
		req.Stdin = strings.NewReader(string(data))
	}
	return runCommand(ctx, cmd, req)
}
