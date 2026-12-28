package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const hostMakeMaxTimeout = 15 * time.Minute

// validMakeTargetRe restricts host_make target arguments to plain target names,
// blocking flag injection (leading '-'), variable assignments ('='), paths, and shell chars.
var validMakeTargetRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

var defaultSecretEnvNames = map[string]bool{
	"ANTHROPIC_API_KEY":  true,
	"OPENROUTER_API_KEY": true,
	"OPENAI_API_KEY":     true,
}

// IsHostMakeAllowed reports whether workspaceDir exactly matches a canonical path in the
// trusted global tools.host_make_workspaces allowlist.
func IsHostMakeAllowed(workspaceDir string, allowlist []string) bool {
	if len(allowlist) == 0 {
		return false
	}
	ws, ok := canonicalWorkspacePath(workspaceDir)
	if !ok {
		return false
	}
	for _, entry := range allowlist {
		allowed, ok := canonicalWorkspacePath(entry)
		if ok && ws == allowed {
			return true
		}
	}
	return false
}

func canonicalWorkspacePath(p string) (string, bool) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", false
	}
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if p == "~" {
				p = home
			} else {
				p = filepath.Join(home, p[2:])
			}
		}
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", false
	}
	abs = filepath.Clean(abs)
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(resolved), true
	}
	return abs, true
}

func hasMakefile(workspaceDir string) bool {
	dir := filepath.Clean(workspaceDir)
	for _, name := range []string{"GNUmakefile", "makefile", "Makefile"} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err == nil && !info.IsDir() {
			return true
		}
	}
	return false
}

func sanitizedHostMakeEnv(baseEnv, extraSecretNames []string) []string {
	blocked := make(map[string]bool, len(defaultSecretEnvNames)+len(extraSecretNames))
	for k := range defaultSecretEnvNames {
		blocked[k] = true
	}
	for _, k := range extraSecretNames {
		if name := strings.TrimSpace(k); name != "" {
			blocked[name] = true
		}
	}
	out := make([]string, 0, len(baseEnv))
	for _, kv := range baseEnv {
		if k, _, ok := strings.Cut(kv, "="); ok && blocked[k] {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// RegisterBuiltinHostMakeTool registers the host_make tool.
// Callers must gate registration on the trusted global tools.host_make_workspaces allowlist;
// Execute also re-verifies the allowlist as defense-in-depth, and every call prompts per-call.
func RegisterBuiltinHostMakeTool(reg *Registry) error {
	return reg.registerAuditedHostTool(hostMakeTool{})
}

type hostMakeTool struct{}

func (hostMakeTool) Name() string { return "host_make" }
func (hostMakeTool) Description() string {
	return "Run one Makefile target UNSANDBOXED on the host (only available in workspaces allowlisted in global ~/.oval/settings.json tools.host_make_workspaces; secret API-key env vars stripped) and return its output. Requires per-call user approval; does not restart oval."
}
func (hostMakeTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
  "type":"object",
  "properties": {
    "target": {"type":"string","pattern":"^[A-Za-z0-9][A-Za-z0-9_.-]*$","description":"Plain Makefile target name (no flags, variable assignments, paths, or shell syntax)"},
    "timeout_seconds": {"type":"integer","minimum":1,"maximum":900,"description":"Optional timeout; defaults to the tool timeout and is capped at 900 seconds"}
  },
  "required":["target"]
}`)
}
func (hostMakeTool) Target() ExecutionTarget { return TargetHost }
func (hostMakeTool) ReadOnly() bool          { return false }
func (hostMakeTool) NeedsApproval() bool     { return true }
func (hostMakeTool) AlwaysPrompt() bool      { return true }

func (hostMakeTool) Execute(ctx context.Context, env ExecEnv, rawArgs json.RawMessage) Result {
	var args struct {
		Target         string `json:"target"`
		TimeoutSeconds int    `json:"timeout_seconds"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return Result{Content: "host_make: invalid arguments: " + err.Error(), IsError: true}
	}
	target := strings.TrimSpace(args.Target)
	if !validMakeTargetRe.MatchString(target) {
		return Result{Content: fmt.Sprintf("host_make: invalid target %q (expected plain target name matching ^[A-Za-z0-9][A-Za-z0-9_.-]*$)", target), IsError: true}
	}
	if strings.TrimSpace(env.WorkspaceDir) == "" {
		return Result{Content: "host_make: workspace directory not configured", IsError: true}
	}
	if !IsHostMakeAllowed(env.WorkspaceDir, env.HostMakeWorkspaces) {
		return Result{Content: "host_make: workspace is not allowlisted in global tools.host_make_workspaces", IsError: true}
	}
	if !hasMakefile(env.WorkspaceDir) {
		return Result{Content: "host_make: no Makefile found in workspace", IsError: true}
	}
	if _, err := exec.LookPath("make"); err != nil {
		return Result{Content: "host_make: make binary not found on PATH", IsError: true}
	}

	timeout := env.defaultTimeout()
	if args.TimeoutSeconds > 0 {
		timeout = time.Duration(args.TimeoutSeconds) * time.Second
	}
	timeout = min(timeout, hostMakeMaxTimeout)
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.Command("make", "--no-print-directory", "--", target)
	cmd.Dir = filepath.Clean(env.WorkspaceDir)
	cmd.Env = sanitizedHostMakeEnv(os.Environ(), env.SecretEnvNames)
	limit := env.maxBytes()
	var stdoutOnChunk, stderrOnChunk func([]byte)
	if env.OnOutput != nil {
		stdoutOnChunk = func(p []byte) { env.OnOutput("stdout", p) }
		stderrOnChunk = func(p []byte) { env.OnOutput("stderr", p) }
	}
	stdout := &cappedBuffer{limit: limit, onChunk: stdoutOnChunk}
	stderr := &cappedBuffer{limit: limit, onChunk: stderrOnChunk}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	setHostMakeProcGroup(cmd)

	if err := cmd.Start(); err != nil {
		return Result{Content: "host_make: " + err.Error(), IsError: true, ExitCode: -1}
	}

	waitDone := make(chan struct{})
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		select {
		case <-runCtx.Done():
			killHostMakeProcGroup(cmd)
		case <-waitDone:
		}
	}()

	err := cmd.Wait()
	close(waitDone)
	<-watchDone
	exitCode := 0
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		exitCode = exitErr.ExitCode()
	} else if err != nil && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		return Result{Content: "host_make: " + err.Error(), IsError: true, ExitCode: -1}
	}
	timedOut := errors.Is(runCtx.Err(), context.DeadlineExceeded)
	if timedOut {
		exitCode = -1
	}

	var out strings.Builder
	fmt.Fprintf(&out, "$ make %s\n", target)
	out.WriteString(stdout.String())
	if stderr.hasOutput() {
		out.WriteString("--- stderr ---\n")
		out.WriteString(stderr.String())
	}
	if timedOut {
		fmt.Fprintf(&out, "\n[timed out after %s]\n", timeout)
	}
	if !stdout.hasOutput() && !stderr.hasOutput() && !timedOut {
		fmt.Fprintf(&out, "(no output; exit code %d)\n", exitCode)
	}
	isError := exitCode != 0 || timedOut
	if isError && !timedOut {
		fmt.Fprintf(&out, "\n[exit code %d]\n", exitCode)
	}
	return Result{Content: strings.TrimRight(out.String(), "\n"), ExitCode: exitCode, IsError: isError}
}

type cappedBuffer struct {
	buf     bytes.Buffer
	limit   int
	omitted int
	onChunk func([]byte)
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if b.limit <= 0 {
		b.buf.Write(p)
	} else if rem := b.limit - b.buf.Len(); rem > 0 {
		if len(p) <= rem {
			b.buf.Write(p)
		} else {
			b.buf.Write(p[:rem])
			b.omitted += len(p) - rem
		}
	} else {
		b.omitted += len(p)
	}
	if b.onChunk != nil && len(p) > 0 {
		b.onChunk(p)
	}
	return len(p), nil
}

func (b *cappedBuffer) hasOutput() bool {
	return b.buf.Len() > 0 || b.omitted > 0
}

func (b *cappedBuffer) String() string {
	if b.omitted == 0 {
		return b.buf.String()
	}
	return b.buf.String() + fmt.Sprintf("\n... [buffered output capped; %d bytes omitted] ...\n", b.omitted)
}
