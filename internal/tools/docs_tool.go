package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/LukeKvamme/ovalcode/internal/selfdocs"
)

// RegisterBuiltinDocsTool registers the strictly read-only `oval_docs` tool,
// jailed exclusively to <globalDir>/documentation/*.md.
func RegisterBuiltinDocsTool(reg *Registry) error {
	return reg.registerAuditedHostTool(ovalDocsTool{})
}

type ovalDocsTool struct{}

func (ovalDocsTool) Name() string { return "oval_docs" }
func (ovalDocsTool) Description() string {
	return "Read or search ovalcode's own documentation in ~/.oval/documentation/ (architecture, API reference, Git/worktree workflows, OS-native sandbox isolation, settings, slash commands, roadmap). Strictly read-only."
}
func (ovalDocsTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"action": {
				"type": "string",
				"enum": ["list", "read", "search"],
				"description": "Operation: list available docs, read one doc (paginated), or search across all docs"
			},
			"doc": {
				"type": "string",
				"description": "For action=read: filename or alias (e.g. README.md, architecture, api, git, sandbox, web, roadmap, agents)"
			},
			"query": {
				"type": "string",
				"description": "For action=search: case-insensitive search keywords"
			},
			"offset": {
				"type": "integer",
				"description": "For action=read: 1-indexed starting line number (default 1)"
			},
			"limit": {
				"type": "integer",
				"description": "For action=read: max lines (default 250); for action=search: max hits (default 30)"
			}
		},
		"required": ["action"]
	}`)
}
func (ovalDocsTool) Target() ExecutionTarget { return TargetHost }
func (ovalDocsTool) ReadOnly() bool          { return true }
func (ovalDocsTool) NeedsApproval() bool     { return false }

func (ovalDocsTool) Execute(_ context.Context, env ExecEnv, rawArgs json.RawMessage) Result {
	if strings.TrimSpace(env.GlobalDir) == "" {
		return Result{Content: "oval_docs: global .oval directory not configured", IsError: true}
	}
	var args struct {
		Action string `json:"action"`
		Doc    string `json:"doc"`
		Query  string `json:"query"`
		Offset int    `json:"offset"`
		Limit  int    `json:"limit"`
	}
	if len(rawArgs) > 0 {
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return Result{Content: "invalid arguments: " + err.Error(), IsError: true}
		}
	}

	// Ensure documentation directory is synced if not present yet.
	if docs, err := selfdocs.List(env.GlobalDir); err != nil || len(docs) == 0 {
		_, _ = selfdocs.Sync(env.GlobalDir)
	}

	switch strings.ToLower(strings.TrimSpace(args.Action)) {
	case "", "list":
		docs, err := selfdocs.List(env.GlobalDir)
		if err != nil {
			return Result{Content: err.Error(), IsError: true}
		}
		if len(docs) == 0 {
			return Result{Content: "No documentation files found in " + selfdocs.Dir(env.GlobalDir)}
		}
		var b strings.Builder
		fmt.Fprintf(&b, "ovalcode documentation (%s):\n", selfdocs.Dir(env.GlobalDir))
		for _, d := range docs {
			if d.Title != "" {
				fmt.Fprintf(&b, "- %-18s (%d lines) — %s\n", d.Name, d.Lines, d.Title)
			} else {
				fmt.Fprintf(&b, "- %-18s (%d lines)\n", d.Name, d.Lines)
			}
		}
		return Result{Content: strings.TrimRight(b.String(), "\n")}

	case "read":
		if strings.TrimSpace(args.Doc) == "" {
			return Result{Content: "oval_docs read requires 'doc' parameter (use action=\"list\" to see available files)", IsError: true}
		}
		out, err := selfdocs.Read(env.GlobalDir, args.Doc, args.Offset, args.Limit)
		if err != nil {
			return Result{Content: err.Error(), IsError: true}
		}
		return Result{Content: out}

	case "search":
		if strings.TrimSpace(args.Query) == "" {
			return Result{Content: "oval_docs search requires 'query' parameter", IsError: true}
		}
		out, err := selfdocs.Search(env.GlobalDir, args.Query, args.Limit)
		if err != nil {
			return Result{Content: err.Error(), IsError: true}
		}
		return Result{Content: out}

	default:
		return Result{Content: fmt.Sprintf("unknown action %q (expected list, read, or search)", args.Action), IsError: true}
	}
}
