package git

import (
	"context"
	"strconv"
	"strings"
)

const historyCommitLimit = 200

// HistoryEntry is one row in the read-only all-refs commit graph returned by HistoryGraph.
// Graph is Git's ASCII ancestry rendering; Refs contains branch/tag names at this commit.
// SHA is the full object ID so callers can reliably match abbreviated worktree HEADs.
type HistoryEntry struct {
	Graph   string
	SHA     string
	Refs    []string
	Author  string
	When    string
	Subject string
}

// HistoryGraph returns up to 200 commits reachable from any local branch, remote-tracking
// branch, or tag. Git's graph renderer preserves forks and merges instead of flattening them
// into the linear recent-commit list used by Status.
func HistoryGraph(ctx context.Context, dir string) ([]HistoryEntry, error) {
	root, err := requireRepoRoot(ctx, dir)
	if err != nil {
		return nil, err
	}
	if !hasHeadCommit(ctx, root) {
		return nil, nil
	}

	// Record and field separators cannot occur in pretty-format text. Graph-only connector
	// rows have an empty record marker and are retained to keep ancestry lines aligned.
	const recordSeparator = "\x1e"
	format := recordSeparator + "%H%x1f%h%x1f%an%x1f%ar%x1f%s%x1f%D"
	out, err := runGitChecked(ctx, root, false,
		"log", "--all", "--graph", "--decorate=short", "--date-order",
		"-n", strconv.Itoa(historyCommitLimit), "--pretty=format:"+format,
	)
	if err != nil {
		return nil, err
	}

	var entries []HistoryEntry
	for _, line := range strings.Split(out, "\n") {
		graph, payload, hasRecord := strings.Cut(line, recordSeparator)
		if !hasRecord || payload == "" {
			entries = append(entries, HistoryEntry{Graph: strings.TrimSpace(graph)})
			continue
		}
		parts := strings.Split(payload, "\x1f")
		if len(parts) != 6 {
			entries = append(entries, HistoryEntry{Graph: strings.TrimSpace(line)})
			continue
		}
		entry := HistoryEntry{
			Graph:   strings.TrimRight(graph, " "),
			SHA:     parts[0],
			Author:  parts[2],
			When:    parts[3],
			Subject: parts[4],
		}
		entry.Refs = splitHistoryRefs(parts[5])
		entries = append(entries, entry)
	}
	return entries, nil
}

func splitHistoryRefs(raw string) []string {
	raw = strings.TrimSpace(raw)
	raw = strings.TrimPrefix(raw, "(")
	raw = strings.TrimSuffix(raw, ")")
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ", ")
	refs := make([]string, 0, len(parts))
	for _, ref := range parts {
		ref = strings.TrimSpace(ref)
		if ref == "" || ref == "HEAD" {
			continue
		}
		if target, ok := strings.CutPrefix(ref, "HEAD -> "); ok {
			ref = target
		}
		refs = append(refs, ref)
	}
	return refs
}
