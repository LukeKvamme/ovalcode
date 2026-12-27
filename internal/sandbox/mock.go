package sandbox

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"sync"
	"time"
)

// MockProvider is an in-process test implementation of Provider that executes commands
// inside a controlled local directory without requiring a live Docker Sandboxes daemon.
type MockProvider struct {
	mu               sync.Mutex
	instances        map[string]*MockInstance
	manifests        map[string]*ProvisioningManifest
	PreflightErr     error
	NetworkMode      string
	NetworkPolicyErr error
	CreateCount      int
	ResetCount       int
}

func NewMockProvider() *MockProvider {
	return &MockProvider{
		instances:   map[string]*MockInstance{},
		manifests:   map[string]*ProvisioningManifest{},
		NetworkMode: "deny_all",
	}
}

// SeedLegacyInstance registers a pre-existing sandbox with no provisioning manifest
// so tests can verify conservative legacy mismatch handling.
func (p *MockProvider) SeedLegacyInstance(workspaceDir string, mode Mode) *MockInstance {
	p.mu.Lock()
	defer p.mu.Unlock()
	absDir, _ := filepath.Abs(workspaceDir)
	if mode == "" {
		mode = ModeDirect
	}
	name := DisplayName(absDir, mode)
	inst := &MockInstance{
		id:          "legacy-" + name,
		displayName: name,
		mode:        mode,
		workDir:     absDir,
		status:      "stopped",
		networkMode: p.NetworkMode,
	}
	p.instances[name] = inst
	delete(p.manifests, name)
	return inst
}

func (p *MockProvider) Preflight(context.Context) (*PreflightReport, error) {
	if p.PreflightErr != nil {
		return &PreflightReport{Ready: false, Err: p.PreflightErr}, p.PreflightErr
	}
	return &PreflightReport{
		Ready:            true,
		SupportsHostPath: true,
		SupportsPolicies: true,
	}, nil
}

func (p *MockProvider) Ensure(_ context.Context, spec Spec) (Instance, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	absDir, err := filepath.Abs(spec.WorkspaceDir)
	if err != nil {
		return nil, err
	}
	mode := spec.Mode
	if mode == "" {
		mode = ModeDirect
	}
	if mode == ModeClone {
		return nil, errors.New("sandbox: clone mode is scheduled for Phase 2; use --mode direct for the Phase 1 MVP")
	}
	name := spec.DisplayName
	if name == "" {
		name = DisplayName(absDir, mode)
	}

	desiredID, err := CanonicalizeIdentity(spec)
	if err != nil {
		return nil, err
	}
	desiredFP, err := desiredID.Fingerprint()
	if err != nil {
		return nil, err
	}

	if existing, ok := p.instances[name]; ok {
		if cmpErr := CompareManifest(name, p.manifests[name], desiredID); cmpErr != nil {
			// Never delete or mutate the existing sandbox on mismatch.
			return nil, cmpErr
		}
		existing.mu.Lock()
		existing.status = "running"
		existing.mu.Unlock()
		return existing, nil
	}

	p.CreateCount++
	inst := &MockInstance{
		id:               "mock-" + name,
		displayName:      name,
		mode:             mode,
		workDir:          absDir,
		status:           "running",
		networkMode:      p.NetworkMode,
		networkPolicyErr: p.NetworkPolicyErr,
	}
	p.instances[name] = inst
	p.manifests[name] = &ProvisioningManifest{
		DisplayName: name,
		SandboxID:   inst.id,
		Fingerprint: desiredFP,
		Identity:    desiredID,
		Adapter:     "mock",
		CreatedAt:   time.Now().UTC(),
	}
	return inst, nil
}

func (p *MockProvider) Reset(ctx context.Context, spec Spec) (Instance, error) {
	p.mu.Lock()
	absDir, err := filepath.Abs(spec.WorkspaceDir)
	if err != nil {
		p.mu.Unlock()
		return nil, err
	}
	mode := spec.Mode
	if mode == "" {
		mode = ModeDirect
	}
	name := spec.DisplayName
	if name == "" {
		name = DisplayName(absDir, mode)
	}
	delete(p.instances, name)
	delete(p.manifests, name)
	p.ResetCount++
	p.mu.Unlock()
	return p.Ensure(ctx, spec)
}

// MockInstance executes commands inside workDir for deterministic unit and integration tests.
type MockInstance struct {
	mu               sync.Mutex
	id               string
	displayName      string
	mode             Mode
	workDir          string
	status           string
	networkMode      string
	networkPolicyErr error
	StopCalls        int
	DeleteCalls      int
}

func (m *MockInstance) ID() string          { return m.id }
func (m *MockInstance) DisplayName() string { return m.displayName }
func (m *MockInstance) Mode() Mode          { return m.mode }
func (m *MockInstance) WorkDir() string     { return m.workDir }

func (m *MockInstance) Status() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.status
}

func (m *MockInstance) Exec(ctx context.Context, req ExecRequest) (*ExecResult, error) {
	execCtx := ctx
	var cancel context.CancelFunc
	if req.Timeout > 0 {
		execCtx, cancel = context.WithTimeout(ctx, req.Timeout)
		defer cancel()
	}

	cmd := exec.CommandContext(execCtx, req.Command, req.Args...)
	if req.Dir != "" {
		cmd.Dir = req.Dir
	} else {
		cmd.Dir = m.workDir
	}
	if len(req.Env) > 0 {
		cmd.Env = append(cmd.Environ(), req.Env...)
	}
	cmd.Stdin = req.Stdin

	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &streamWriter{buf: &stdoutBuf, cb: req.OnStdout}
	cmd.Stderr = &streamWriter{buf: &stderrBuf, cb: req.OnStderr}

	start := time.Now()
	err := cmd.Run()
	dur := time.Since(start)

	res := &ExecResult{
		Stdout:   stdoutBuf.String(),
		Stderr:   stderrBuf.String(),
		Duration: dur,
	}
	if err == nil {
		return res, nil
	}
	if errors.Is(execCtx.Err(), context.DeadlineExceeded) {
		res.TimedOut = true
		res.ExitCode = 124
		return res, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		res.ExitCode = exitErr.ExitCode()
		return res, nil
	}
	return res, err
}

func (m *MockInstance) NetworkPolicy(context.Context) (NetworkSummary, error) {
	if m.networkPolicyErr != nil {
		return NetworkSummary{}, m.networkPolicyErr
	}
	mode := m.networkMode
	if mode == "" {
		mode = "deny_all"
	}
	return NetworkSummary{Mode: mode, Verified: true}, nil
}

func (m *MockInstance) Stop(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.status = "stopped"
	m.StopCalls++
	return nil
}

func (m *MockInstance) Delete(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.status = "deleted"
	m.DeleteCalls++
	return nil
}
