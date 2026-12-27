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
	"time"

	dockersbx "github.com/docker/sandbox-sdk/go"
)

const (
	startRecoveryAttempts = 3
	startRecoveryWindow   = 2 * time.Minute
	startPollInterval     = 2 * time.Second
	daemonLogTailBytes    = 128 * 1024
)

func normalizeSpec(spec Spec) (Spec, error) {
	absDir, err := filepath.Abs(spec.WorkspaceDir)
	if err != nil {
		return Spec{}, fmt.Errorf("resolve workspace path: %w", err)
	}
	spec.WorkspaceDir = absDir
	if spec.Mode == "" {
		spec.Mode = ModeDirect
	}
	if spec.DisplayName == "" {
		spec.DisplayName = DisplayName(absDir, spec.Mode)
	}
	return spec, nil
}

var errSandboxStartFailed = errors.New("sandbox start capability failed")

func makeStartTimeoutError(spec Spec, err error) *StartTimeoutError {
	timeout := &StartTimeoutError{
		SandboxName:  spec.DisplayName,
		WorkspaceDir: spec.WorkspaceDir,
		Err:          err,
		DaemonHint:   daemonLogHint(spec.DisplayName),
	}
	var apiErr *dockersbx.Error
	if errors.As(err, &apiErr) {
		timeout.StatusCode = apiErr.StatusCode
	}
	return timeout
}

func newStartTimeoutError(spec Spec, err error) error {
	if !IsStartTimeout(err) {
		return err
	}
	return makeStartTimeoutError(spec, err)
}

func failedStartError(spec Spec) error {
	return makeStartTimeoutError(spec, fmt.Errorf("%w (sandbox status is failed)", errSandboxStartFailed))
}

// EnsureWithRetry handles an uncertain start outcome without immediately
// deleting or recreating anything. It first observes the daemon's current
// state, returns if the original start finished, and only retries a settled
// stopped sandbox. The caller's context always bounds the recovery window.
func (p *SDKProvider) EnsureWithRetry(ctx context.Context, spec Spec) (Instance, error) {
	spec, err := normalizeSpec(spec)
	if err != nil {
		return nil, err
	}
	retryCtx, cancel := context.WithTimeout(ctx, startRecoveryWindow)
	defer cancel()
	var lastErr error
	for attempt := 0; attempt < startRecoveryAttempts; attempt++ {
		// Observe first: a previous 504 may have started successfully in the
		// background, and a failed workload must never be deleted implicitly.
		box, waitErr := p.waitForStartOutcome(retryCtx, spec.DisplayName)
		if waitErr != nil {
			if retryCtx.Err() != nil {
				if lastErr != nil {
					return nil, fmt.Errorf("start recovery did not complete: %w", lastErr)
				}
				return nil, makeStartTimeoutError(spec, fmt.Errorf("start recovery window elapsed: %w", retryCtx.Err()))
			}
			return nil, fmt.Errorf("lookup sandbox %q during start recovery: %w", spec.DisplayName, waitErr)
		}
		if box != nil {
			switch box.Status() {
			case dockersbx.SandboxStatusRunning:
				return p.instanceForExisting(retryCtx, box, spec), nil
			case dockersbx.SandboxStatusFailed:
				if lastErr != nil {
					return nil, lastErr
				}
				return nil, failedStartError(spec)
			}
		}

		inst, ensureErr := p.ensure(retryCtx, spec, false)
		if ensureErr == nil {
			return inst, nil
		}
		lastErr = ensureErr
		if errors.Is(ensureErr, errSandboxStartFailed) || !IsStartTimeout(ensureErr) {
			return nil, ensureErr
		}
		if attempt+1 < startRecoveryAttempts {
			select {
			case <-retryCtx.Done():
				return nil, fmt.Errorf("start recovery did not complete: %w", lastErr)
			case <-time.After(startPollInterval):
			}
		}
	}
	return nil, fmt.Errorf("start recovery exhausted %d attempts: %w", startRecoveryAttempts, lastErr)
}

func (p *SDKProvider) waitForStartOutcome(ctx context.Context, displayName string) (*dockersbx.Sandbox, error) {
	for {
		box, err := p.client.Sandboxes.GetByDisplayName(ctx, displayName)
		if errors.Is(err, dockersbx.ErrNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		switch box.Status() {
		case dockersbx.SandboxStatusCreating, dockersbx.SandboxStatusStarting:
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(startPollInterval):
				continue
			}
		default:
			return box, nil
		}
	}
}

func (p *SDKProvider) instanceForExisting(ctx context.Context, box *dockersbx.Sandbox, spec Spec) Instance {
	workDir := spec.WorkspaceDir
	if spec.Mode == ModeClone {
		workDir = "/workspace"
	}
	inst := &SDKInstance{box: box, mode: spec.Mode, workDir: workDir}
	inst.workDir = detectWorkspaceDir(ctx, inst, workDir)
	return inst
}

// RestartDaemon restarts the local sbx daemon and waits until its SDK
// preflight is ready. Custom socket paths are refused because they may refer
// to a remote or independently managed daemon.
func (p *SDKProvider) RestartDaemon(ctx context.Context) error {
	if strings.TrimSpace(p.socketPath) != "" {
		return errors.New("refusing to restart a custom-configured sandbox daemon socket")
	}
	sbxPath, err := exec.LookPath("sbx")
	if err != nil {
		return errors.New("sbx CLI not found on PATH")
	}
	commandCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	out, err := exec.CommandContext(commandCtx, sbxPath, "daemon", "restart").CombinedOutput()
	cancel()
	if err != nil {
		return fmt.Errorf("sbx daemon restart: %w%s", err, formatCommandOutput(out))
	}

	readyCtx, readyCancel := context.WithTimeout(ctx, 30*time.Second)
	defer readyCancel()
	var lastErr error
	for {
		report, preflightErr := p.Preflight(readyCtx)
		if preflightErr == nil && report != nil && report.Ready {
			return nil
		}
		lastErr = preflightErr
		select {
		case <-readyCtx.Done():
			if lastErr != nil {
				return fmt.Errorf("sbx daemon restarted but preflight did not become ready: %w", lastErr)
			}
			return fmt.Errorf("sbx daemon restarted but preflight did not become ready: %w", readyCtx.Err())
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func formatCommandOutput(out []byte) string {
	const maxOutput = 4096
	text := strings.TrimSpace(string(out))
	if len(text) > maxOutput {
		text = text[:maxOutput] + "…"
	}
	if text == "" {
		return ""
	}
	return ": " + text
}

func daemonLogHint(displayName string) string {
	stateBase := os.Getenv("XDG_STATE_HOME")
	if stateBase == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		stateBase = filepath.Join(home, ".local", "state")
	}
	path := filepath.Join(stateBase, "sandboxes", "sandboxes", "sandboxd", "daemon.log")
	return daemonHintFromLog(path, displayName)
}

func daemonHintFromLog(path, displayName string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Size() == 0 {
		return ""
	}
	start := max(int64(0), info.Size()-daemonLogTailBytes)
	if _, err := f.Seek(start, 0); err != nil {
		return ""
	}
	data, err := io.ReadAll(io.LimitReader(f, daemonLogTailBytes))
	if err != nil {
		return ""
	}
	lines := strings.Split(string(data), "\n")
	hints := []struct {
		cause string
		text  string
	}{
		{"ProxyCAInstallUnconfirmed", "daemon.log: ProxyCAInstallUnconfirmed (sandbox proxy CA installation was not confirmed)"},
		{"CapabilityFatal", "daemon.log: CapabilityFatal (a sandbox startup capability failed)"},
	}
	for _, hint := range hints {
		for i := len(lines) - 1; i >= 0; i-- {
			if strings.Contains(lines[i], displayName) && strings.Contains(lines[i], hint.cause) {
				return hint.text
			}
		}
	}
	return ""
}
