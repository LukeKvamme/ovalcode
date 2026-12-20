package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/LukeKvamme/ovalcode/internal/sandbox"
)

// RegisterBuiltins registers the standard sandbox-only MVP toolset.
func RegisterBuiltins(reg *Registry) error {
	builtins := []Tool{
		bashTool{},
		readFileTool{},
		writeFileTool{},
		editFileTool{},
		listFilesTool{},
		grepTool{},
	}
	for _, t := range builtins {
		if err := reg.Register(t); err != nil {
			return err
		}
	}
	return nil
}

// resolveSandboxPath resolves a user/model path relative to the sandbox workspace and
// rejects traversal outside the workspace boundary.
func resolveSandboxPath(workDir, userPath string) (string, error) {
	base := path.Clean(filepath.ToSlash(workDir))
	if !strings.HasPrefix(base, "/") {
		return "", fmt.Errorf("sandbox workDir must be absolute, got %q", workDir)
	}
	p := strings.TrimSpace(userPath)
	if p == "" || p == "." {
		return base, nil
	}
	p = filepath.ToSlash(p)
	var target string
	if strings.HasPrefix(p, "/") {
		target = path.Clean(p)
	} else {
		target = path.Clean(base + "/" + p)
	}
	if target != base && !strings.HasPrefix(target, base+"/") {
		return "", fmt.Errorf("path %q escapes workspace root %q", userPath, base)
	}
	return target, nil
}

// --- 1. bash ---

type bashTool struct{}

func (bashTool) Name() string            { return "bash" }
func (bashTool) Target() ExecutionTarget { return TargetSandbox }
func (bashTool) ReadOnly() bool          { return false }
func (bashTool) Description() string {
	return "Execute a shell command inside the isolated sandbox microVM. Use for running tests, builds, linters, git inside sandbox, or shell utilities."
}
func (bashTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "command": {"type": "string", "description": "Shell command to run via sh -c inside the sandbox"},
    "workdir": {"type": "string", "description": "Optional working directory relative to workspace root"},
    "timeout_seconds": {"type": "integer", "description": "Optional command timeout in seconds"}
  },
  "required": ["command"]
}`)
}

func (bashTool) Execute(ctx context.Context, env ExecEnv, rawArgs json.RawMessage) Result {
	var args struct {
		Command        string `json:"command"`
		Workdir        string `json:"workdir"`
		TimeoutSeconds int    `json:"timeout_seconds"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return Result{Content: fmt.Sprintf("error: invalid bash arguments: %v", err), IsError: true}
	}
	if strings.TrimSpace(args.Command) == "" {
		return Result{Content: "error: bash command must not be empty", IsError: true}
	}

	dir := env.Sandbox.WorkDir()
	if strings.TrimSpace(args.Workdir) != "" {
		resolved, err := resolveSandboxPath(env.Sandbox.WorkDir(), args.Workdir)
		if err != nil {
			return Result{Content: "error: " + err.Error(), IsError: true}
		}
		dir = resolved
	}

	timeout := env.defaultTimeout()
	if args.TimeoutSeconds > 0 {
		timeout = time.Duration(args.TimeoutSeconds) * time.Second
	}

	execRes, err := env.Sandbox.Exec(ctx, sandbox.ExecRequest{
		Command: "sh",
		Args:    []string{"-c", args.Command},
		Dir:     dir,
		Timeout: timeout,
		OnStdout: func(b []byte) {
			if env.OnOutput != nil {
				env.OnOutput("stdout", b)
			}
		},
		OnStderr: func(b []byte) {
			if env.OnOutput != nil {
				env.OnOutput("stderr", b)
			}
		},
	})
	if err != nil {
		return Result{Content: fmt.Sprintf("error executing command in sandbox: %v", err), IsError: true}
	}

	var out strings.Builder
	if execRes.Stdout != "" {
		out.WriteString(execRes.Stdout)
		if !strings.HasSuffix(execRes.Stdout, "\n") {
			out.WriteByte('\n')
		}
	}
	if execRes.Stderr != "" {
		if out.Len() > 0 {
			out.WriteString("--- stderr ---\n")
		}
		out.WriteString(execRes.Stderr)
		if !strings.HasSuffix(execRes.Stderr, "\n") {
			out.WriteByte('\n')
		}
	}
	if execRes.TimedOut {
		fmt.Fprintf(&out, "[command timed out after %s]\n", timeout)
	}
	if out.Len() == 0 {
		fmt.Fprintf(&out, "(no output; exit code %d)", execRes.ExitCode)
	} else if execRes.ExitCode != 0 {
		fmt.Fprintf(&out, "[exit code %d]", execRes.ExitCode)
	}

	return Result{
		Content:  strings.TrimRight(out.String(), "\n"),
		ExitCode: execRes.ExitCode,
		IsError:  execRes.ExitCode != 0 || execRes.TimedOut,
	}
}

// --- 2. read_file ---

type readFileTool struct{}

func (readFileTool) Name() string            { return "read_file" }
func (readFileTool) Target() ExecutionTarget { return TargetSandbox }
func (readFileTool) ReadOnly() bool          { return true }
func (readFileTool) Description() string {
	return "Read a text file from the sandbox workspace with 1-indexed line numbers. Use offset and limit for large files."
}
func (readFileTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "path": {"type": "string", "description": "File path relative to workspace root"},
    "offset": {"type": "integer", "description": "1-indexed starting line number (default 1)"},
    "limit": {"type": "integer", "description": "Maximum number of lines to return (default 500)"}
  },
  "required": ["path"]
}`)
}

func (readFileTool) Execute(ctx context.Context, env ExecEnv, rawArgs json.RawMessage) Result {
	var args struct {
		Path   string `json:"path"`
		Offset int    `json:"offset"`
		Limit  int    `json:"limit"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return Result{Content: fmt.Sprintf("error: invalid read_file arguments: %v", err), IsError: true}
	}
	if strings.TrimSpace(args.Path) == "" {
		return Result{Content: "error: path is required", IsError: true}
	}
	target, err := resolveSandboxPath(env.Sandbox.WorkDir(), args.Path)
	if err != nil {
		return Result{Content: "error: " + err.Error(), IsError: true}
	}

	res, err := env.Sandbox.Exec(ctx, sandbox.ExecRequest{
		Command: "cat",
		Args:    []string{"--", target},
		Dir:     env.Sandbox.WorkDir(),
		Timeout: 30 * time.Second,
	})
	if err != nil {
		return Result{Content: fmt.Sprintf("error reading %s: %v", args.Path, err), IsError: true}
	}
	if res.ExitCode != 0 {
		msg := strings.TrimSpace(res.Stderr)
		if msg == "" {
			msg = fmt.Sprintf("exit code %d", res.ExitCode)
		}
		return Result{Content: fmt.Sprintf("error reading %s: %s", args.Path, msg), ExitCode: res.ExitCode, IsError: true}
	}

	if bytes.IndexByte([]byte(res.Stdout), 0) >= 0 {
		return Result{Content: fmt.Sprintf("error: %s appears to be a binary file (%d bytes)", args.Path, len(res.Stdout)), IsError: true}
	}

	content := res.Stdout
	if content == "" {
		return Result{Content: "(empty file)"}
	}

	lines := strings.Split(strings.TrimSuffix(content, "\n"), "\n")
	offset := args.Offset
	if offset <= 0 {
		offset = 1
	}
	limit := args.Limit
	if limit <= 0 {
		limit = 500
	}

	if offset > len(lines) {
		return Result{Content: fmt.Sprintf("(file has %d lines; offset %d is past EOF)", len(lines), offset)}
	}
	end := min(offset-1+limit, len(lines))

	var b strings.Builder
	for i := offset - 1; i < end; i++ {
		fmt.Fprintf(&b, "%6d\t%s\n", i+1, lines[i])
	}
	if end < len(lines) {
		fmt.Fprintf(&b, "... (%d more lines; pass offset=%d to continue)", len(lines)-end, end+1)
	}
	return Result{Content: strings.TrimRight(b.String(), "\n")}
}

// --- 3. write_file ---

type writeFileTool struct{}

func (writeFileTool) Name() string            { return "write_file" }
func (writeFileTool) Target() ExecutionTarget { return TargetSandbox }
func (writeFileTool) ReadOnly() bool          { return false }
func (writeFileTool) Description() string {
	return "Create or overwrite a file inside the sandbox workspace, automatically creating parent directories."
}
func (writeFileTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "path": {"type": "string", "description": "File path relative to workspace root"},
    "content": {"type": "string", "description": "Full text content to write to the file"}
  },
  "required": ["path", "content"]
}`)
}

func (writeFileTool) Execute(ctx context.Context, env ExecEnv, rawArgs json.RawMessage) Result {
	var args struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return Result{Content: fmt.Sprintf("error: invalid write_file arguments: %v", err), IsError: true}
	}
	if strings.TrimSpace(args.Path) == "" {
		return Result{Content: "error: path is required", IsError: true}
	}
	target, err := resolveSandboxPath(env.Sandbox.WorkDir(), args.Path)
	if err != nil {
		return Result{Content: "error: " + err.Error(), IsError: true}
	}

	res, err := env.Sandbox.Exec(ctx, sandbox.ExecRequest{
		Command: "sh",
		Args:    []string{"-c", `mkdir -p -- "$(dirname -- "$1")" && cat > "$1"`, "_", target},
		Dir:     env.Sandbox.WorkDir(),
		Stdin:   strings.NewReader(args.Content),
		Timeout: 30 * time.Second,
	})
	if err != nil {
		return Result{Content: fmt.Sprintf("error writing %s: %v", args.Path, err), IsError: true}
	}
	if res.ExitCode != 0 {
		return Result{Content: fmt.Sprintf("error writing %s: %s", args.Path, strings.TrimSpace(res.Stderr)), ExitCode: res.ExitCode, IsError: true}
	}

	lineCount := strings.Count(args.Content, "\n")
	if len(args.Content) > 0 && !strings.HasSuffix(args.Content, "\n") {
		lineCount++
	}
	return Result{Content: fmt.Sprintf("wrote %s (%d bytes, %d lines)", args.Path, len(args.Content), lineCount)}
}

// --- 4. edit_file ---

type editFileTool struct{}

func (editFileTool) Name() string            { return "edit_file" }
func (editFileTool) Target() ExecutionTarget { return TargetSandbox }
func (editFileTool) ReadOnly() bool          { return false }
func (editFileTool) Description() string {
	return "Replace a unique exact text block in an existing file inside the sandbox workspace."
}
func (editFileTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "path": {"type": "string", "description": "File path relative to workspace root"},
    "old_text": {"type": "string", "description": "Exact existing text to replace (must occur uniquely)"},
    "new_text": {"type": "string", "description": "Replacement text"}
  },
  "required": ["path", "old_text", "new_text"]
}`)
}

func (editFileTool) Execute(ctx context.Context, env ExecEnv, rawArgs json.RawMessage) Result {
	var args struct {
		Path    string `json:"path"`
		OldText string `json:"old_text"`
		NewText string `json:"new_text"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return Result{Content: fmt.Sprintf("error: invalid edit_file arguments: %v", err), IsError: true}
	}
	if strings.TrimSpace(args.Path) == "" {
		return Result{Content: "error: path is required", IsError: true}
	}
	if args.OldText == "" {
		return Result{Content: "error: old_text must not be empty (use write_file to create or overwrite a file)", IsError: true}
	}
	target, err := resolveSandboxPath(env.Sandbox.WorkDir(), args.Path)
	if err != nil {
		return Result{Content: "error: " + err.Error(), IsError: true}
	}

	readRes, err := env.Sandbox.Exec(ctx, sandbox.ExecRequest{
		Command: "cat",
		Args:    []string{"--", target},
		Dir:     env.Sandbox.WorkDir(),
		Timeout: 30 * time.Second,
	})
	if err != nil {
		return Result{Content: fmt.Sprintf("error reading %s: %v", args.Path, err), IsError: true}
	}
	if readRes.ExitCode != 0 {
		return Result{Content: fmt.Sprintf("error reading %s: %s", args.Path, strings.TrimSpace(readRes.Stderr)), ExitCode: readRes.ExitCode, IsError: true}
	}

	orig := readRes.Stdout
	matches := strings.Count(orig, args.OldText)
	if matches == 0 {
		return Result{Content: fmt.Sprintf("error: old_text was not found in %s", args.Path), IsError: true}
	}
	if matches > 1 {
		return Result{Content: fmt.Sprintf("error: old_text matched %d places in %s; include more surrounding context so the match is unique", matches, args.Path), IsError: true}
	}

	idx := strings.Index(orig, args.OldText)
	startLine := strings.Count(orig[:idx], "\n") + 1
	updated := strings.Replace(orig, args.OldText, args.NewText, 1)

	writeRes, err := env.Sandbox.Exec(ctx, sandbox.ExecRequest{
		Command: "sh",
		Args:    []string{"-c", `cat > "$1"`, "_", target},
		Dir:     env.Sandbox.WorkDir(),
		Stdin:   strings.NewReader(updated),
		Timeout: 30 * time.Second,
	})
	if err != nil {
		return Result{Content: fmt.Sprintf("error writing updated %s: %v", args.Path, err), IsError: true}
	}
	if writeRes.ExitCode != 0 {
		return Result{Content: fmt.Sprintf("error writing updated %s: %s", args.Path, strings.TrimSpace(writeRes.Stderr)), ExitCode: writeRes.ExitCode, IsError: true}
	}

	oldLines := strings.Count(args.OldText, "\n") + 1
	newLines := strings.Count(args.NewText, "\n") + 1
	return Result{Content: fmt.Sprintf("edited %s at line %d (%d lines -> %d lines)", args.Path, startLine, oldLines, newLines)}
}

// --- 5. list_files ---

type listFilesTool struct{}

func (listFilesTool) Name() string            { return "list_files" }
func (listFilesTool) Target() ExecutionTarget { return TargetSandbox }
func (listFilesTool) ReadOnly() bool          { return true }
func (listFilesTool) Description() string {
	return "List files and directories inside the sandbox workspace (skips .git metadata)."
}
func (listFilesTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "path": {"type": "string", "description": "Directory relative to workspace root (default '.')"},
    "max_depth": {"type": "integer", "description": "Maximum recursion depth (default 3)"},
    "limit": {"type": "integer", "description": "Maximum entries to return (default 200)"}
  }
}`)
}

func (listFilesTool) Execute(ctx context.Context, env ExecEnv, rawArgs json.RawMessage) Result {
	var args struct {
		Path     string `json:"path"`
		MaxDepth int    `json:"max_depth"`
		Limit    int    `json:"limit"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return Result{Content: fmt.Sprintf("error: invalid list_files arguments: %v", err), IsError: true}
	}
	target, err := resolveSandboxPath(env.Sandbox.WorkDir(), args.Path)
	if err != nil {
		return Result{Content: "error: " + err.Error(), IsError: true}
	}
	depth := args.MaxDepth
	if depth <= 0 {
		depth = 3
	}
	limit := args.Limit
	if limit <= 0 {
		limit = 200
	}

	// Pass path & depth strictly as argv parameters; mark directories with trailing '/'.
	script := `find "$1" -maxdepth "$2" \( -name .git -o -name node_modules \) -prune -o \( -type d -printf '%P/\n' -o -printf '%P\n' \)`
	res, err := env.Sandbox.Exec(ctx, sandbox.ExecRequest{
		Command: "sh",
		Args:    []string{"-c", script, "_", target, strconv.Itoa(depth)},
		Dir:     env.Sandbox.WorkDir(),
		Timeout: 30 * time.Second,
	})
	if err != nil {
		return Result{Content: fmt.Sprintf("error listing files: %v", err), IsError: true}
	}
	if res.ExitCode != 0 && res.Stdout == "" {
		// Fallback for non-GNU find without -printf.
		fallback := `find "$1" -maxdepth "$2" \( -name .git -o -name node_modules \) -prune -o -print`
		res, err = env.Sandbox.Exec(ctx, sandbox.ExecRequest{
			Command: "sh",
			Args:    []string{"-c", fallback, "_", target, strconv.Itoa(depth)},
			Dir:     env.Sandbox.WorkDir(),
			Timeout: 30 * time.Second,
		})
		if err != nil {
			return Result{Content: fmt.Sprintf("error listing files: %v", err), IsError: true}
		}
		if res.ExitCode != 0 && res.Stdout == "" {
			return Result{Content: fmt.Sprintf("error listing %s: %s", args.Path, strings.TrimSpace(res.Stderr)), ExitCode: res.ExitCode, IsError: true}
		}
	}

	var entries []string
	prefix := strings.TrimSuffix(target, "/") + "/"
	for _, raw := range strings.Split(res.Stdout, "\n") {
		line := strings.TrimSpace(raw)
		line = strings.TrimPrefix(line, prefix)
		if line == "" || line == "/" || line == "." || line == target {
			continue
		}
		entries = append(entries, line)
	}
	slices.Sort(entries)

	if len(entries) == 0 {
		return Result{Content: "(no entries)"}
	}
	truncatedNote := ""
	if len(entries) > limit {
		truncatedNote = fmt.Sprintf("\n... (%d more entries omitted)", len(entries)-limit)
		entries = entries[:limit]
	}
	return Result{Content: strings.Join(entries, "\n") + truncatedNote}
}

// --- 6. grep ---

type grepTool struct{}

func (grepTool) Name() string            { return "grep" }
func (grepTool) Target() ExecutionTarget { return TargetSandbox }
func (grepTool) ReadOnly() bool          { return true }
func (grepTool) Description() string {
	return "Search file contents inside the sandbox workspace for a text or regex pattern."
}
func (grepTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "pattern": {"type": "string", "description": "Search regex or literal pattern"},
    "path": {"type": "string", "description": "Optional file or directory relative to workspace root"},
    "glob": {"type": "string", "description": "Optional filename glob filter (e.g. '*.go')"},
    "ignore_case": {"type": "boolean", "description": "Case-insensitive search"},
    "limit": {"type": "integer", "description": "Maximum matching lines to return (default 100)"}
  },
  "required": ["pattern"]
}`)
}

func (grepTool) Execute(ctx context.Context, env ExecEnv, rawArgs json.RawMessage) Result {
	var args struct {
		Pattern    string `json:"pattern"`
		Path       string `json:"path"`
		Glob       string `json:"glob"`
		IgnoreCase bool   `json:"ignore_case"`
		Limit      int    `json:"limit"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return Result{Content: fmt.Sprintf("error: invalid grep arguments: %v", err), IsError: true}
	}
	if args.Pattern == "" {
		return Result{Content: "error: pattern is required", IsError: true}
	}
	target, err := resolveSandboxPath(env.Sandbox.WorkDir(), args.Path)
	if err != nil {
		return Result{Content: "error: " + err.Error(), IsError: true}
	}
	limit := args.Limit
	if limit <= 0 {
		limit = 100
	}
	icase := "0"
	if args.IgnoreCase {
		icase = "1"
	}

	// Prefer ripgrep when available in the sandbox image; fall back to standard POSIX grep.
	script := `
pat="$1"
target="$2"
glob="$3"
icase="$4"
if command -v rg >/dev/null 2>&1; then
  set -- --line-number --no-heading --color never
  [ "$icase" = "1" ] && set -- "$@" -i
  [ -n "$glob" ] && set -- "$@" -g "$glob"
  rg "$@" -- "$pat" "$target"
else
  set -- -rnE --exclude-dir=.git --exclude-dir=node_modules
  [ "$icase" = "1" ] && set -- "$@" -i
  [ -n "$glob" ] && set -- "$@" --include="$glob"
  grep "$@" -- "$pat" "$target"
fi
`
	res, err := env.Sandbox.Exec(ctx, sandbox.ExecRequest{
		Command: "sh",
		Args:    []string{"-c", script, "_", args.Pattern, target, args.Glob, icase},
		Dir:     env.Sandbox.WorkDir(),
		Timeout: 30 * time.Second,
	})
	if err != nil {
		return Result{Content: fmt.Sprintf("error running grep: %v", err), IsError: true}
	}
	// Both rg and grep return exit code 1 for "no matches".
	if res.ExitCode == 1 && res.Stdout == "" {
		return Result{Content: "(no matches)"}
	}
	if res.ExitCode > 1 {
		return Result{Content: fmt.Sprintf("error running grep: %s", strings.TrimSpace(res.Stderr)), ExitCode: res.ExitCode, IsError: true}
	}

	prefix := strings.TrimSuffix(path.Clean(filepath.ToSlash(env.Sandbox.WorkDir())), "/") + "/"
	rawLines := strings.Split(strings.TrimRight(res.Stdout, "\n"), "\n")
	var out []string
	for _, line := range rawLines {
		if line == "" {
			continue
		}
		out = append(out, strings.TrimPrefix(line, prefix))
	}
	if len(out) == 0 {
		return Result{Content: "(no matches)"}
	}
	extra := ""
	if len(out) > limit {
		extra = fmt.Sprintf("\n... (%d more matches omitted)", len(out)-limit)
		out = out[:limit]
	}
	return Result{Content: strings.Join(out, "\n") + extra}
}
