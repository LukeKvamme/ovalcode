package selfdocs

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/LukeKvamme/ovalcode"
)

const (
	dirName      = "documentation"
	manifestName = ".manifest.json"
	defaultLimit = 250
	maxReadLimit = 1000
	defaultHits  = 30
)

// DocSummary describes one Markdown file available in ~/.oval/documentation/.
type DocSummary struct {
	Name  string
	Title string
	Lines int
	Bytes int
}

type manifest struct {
	Files []string `json:"files"`
}

// Dir returns <globalDir>/documentation (e.g. ~/.oval/documentation).
func Dir(globalDir string) string {
	return filepath.Join(globalDir, dirName)
}

// Sync mirrors the binary's embedded documentation into <globalDir>/documentation/.
// Only files that are missing or whose bytes changed are written. Stale previously-managed
// files removed from the repo are pruned via .manifest.json, while user-added .md files
// are never deleted.
func Sync(globalDir string) (updated []string, err error) {
	if strings.TrimSpace(globalDir) == "" {
		return nil, errors.New("selfdocs: globalDir must not be empty")
	}
	targetDir := Dir(globalDir)
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		return nil, fmt.Errorf("create documentation dir %s: %w", targetDir, err)
	}

	embeddedFiles := make(map[string][]byte)
	walkErr := fs.WalkDir(ovalcode.EmbeddedDocs, ".", func(path string, d fs.DirEntry, werr error) error {
		if werr != nil || d.IsDir() {
			return werr
		}
		if !strings.HasSuffix(strings.ToLower(d.Name()), ".md") {
			return nil
		}
		data, rerr := ovalcode.EmbeddedDocs.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		embeddedFiles[d.Name()] = data
		return nil
	})
	if walkErr != nil {
		return nil, fmt.Errorf("walk embedded docs: %w", walkErr)
	}

	// Read previous manifest so removed/renamed embedded docs are pruned cleanly without touching user files.
	manifestPath := filepath.Join(targetDir, manifestName)
	var prev manifest
	if raw, rerr := os.ReadFile(manifestPath); rerr == nil {
		_ = json.Unmarshal(raw, &prev)
	}
	for _, oldName := range prev.Files {
		if _, stillPresent := embeddedFiles[oldName]; !stillPresent {
			_ = os.Remove(filepath.Join(targetDir, filepath.Base(oldName)))
		}
	}

	names := make([]string, 0, len(embeddedFiles))
	for name := range embeddedFiles {
		names = append(names, name)
	}
	slices.Sort(names)

	for _, name := range names {
		want := embeddedFiles[name]
		dst := filepath.Join(targetDir, name)
		existing, rerr := os.ReadFile(dst)
		if rerr == nil && bytes.Equal(existing, want) {
			continue
		}
		if werr := os.WriteFile(dst, want, 0o644); werr != nil {
			return updated, fmt.Errorf("write %s: %w", dst, werr)
		}
		updated = append(updated, dst)
	}

	curManifest := manifest{Files: names}
	if !slices.Equal(prev.Files, curManifest.Files) {
		if mBytes, merr := json.MarshalIndent(curManifest, "", "  "); merr == nil {
			_ = os.WriteFile(manifestPath, append(mBytes, '\n'), 0o644)
		}
	}

	return updated, nil
}

// List lists all Markdown documentation files in <globalDir>/documentation/.
func List(globalDir string) ([]DocSummary, error) {
	dir := Dir(globalDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}

	var out []DocSummary
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(strings.ToLower(ent.Name()), ".md") {
			continue
		}
		full, err := resolveJailedPath(dir, ent.Name())
		if err != nil {
			continue
		}
		data, err := os.ReadFile(full)
		if err != nil {
			continue
		}
		text := string(data)
		out = append(out, DocSummary{
			Name:  ent.Name(),
			Title: extractFirstHeading(text),
			Lines: strings.Count(text, "\n") + 1,
			Bytes: len(data),
		})
	}
	slices.SortFunc(out, func(a, b DocSummary) int {
		return strings.Compare(a.Name, b.Name)
	})
	return out, nil
}

// Read returns a numbered, paginated slice of one documentation file strictly inside
// <globalDir>/documentation/. Accepts exact names or friendly aliases (e.g. "git", "api", "kits").
func Read(globalDir, doc string, offset, limit int) (string, error) {
	dir := Dir(globalDir)
	name, err := resolveDocAlias(dir, doc)
	if err != nil {
		return "", err
	}
	full, err := resolveJailedPath(dir, name)
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(full)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", name, err)
	}

	if offset < 1 {
		offset = 1
	}
	if limit <= 0 {
		limit = defaultLimit
	}
	if limit > maxReadLimit {
		limit = maxReadLimit
	}

	allLines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	total := len(allLines)
	if offset > total {
		return fmt.Sprintf("%s has %d lines (requested offset %d).", name, total, offset), nil
	}
	end := min(total, offset-1+limit)

	var b strings.Builder
	fmt.Fprintf(&b, "# %s (lines %d-%d of %d)\n", name, offset, end, total)
	for i := offset - 1; i < end; i++ {
		fmt.Fprintf(&b, "%4d | %s\n", i+1, allLines[i])
	}
	if end < total {
		fmt.Fprintf(&b, "... (%d more lines; call with offset=%d to continue)", total-end, end+1)
	}
	return strings.TrimRight(b.String(), "\n"), nil
}

// Search performs a case-insensitive substring search across all Markdown files in
// <globalDir>/documentation/ and returns matching `FILE:LINE: snippet` rows.
func Search(globalDir, query string, limit int) (string, error) {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return "", errors.New("search query must not be empty")
	}
	if limit <= 0 {
		limit = defaultHits
	}
	if limit > 200 {
		limit = 200
	}

	docs, err := List(globalDir)
	if err != nil {
		return "", err
	}
	dir := Dir(globalDir)
	tokens := strings.Fields(q)

	var hits []string
	truncated := false
	for _, d := range docs {
		full, err := resolveJailedPath(dir, d.Name)
		if err != nil {
			continue
		}
		data, err := os.ReadFile(full)
		if err != nil {
			continue
		}
		lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
		for idx, line := range lines {
			lower := strings.ToLower(line)
			matched := true
			for _, tok := range tokens {
				if !strings.Contains(lower, tok) {
					matched = false
					break
				}
			}
			if !matched {
				continue
			}
			snippet := strings.TrimSpace(line)
			if len(snippet) > 180 {
				snippet = snippet[:177] + "..."
			}
			hits = append(hits, fmt.Sprintf("%s:%d: %s", d.Name, idx+1, snippet))
			if len(hits) >= limit {
				truncated = true
				break
			}
		}
		if truncated {
			break
		}
	}

	if len(hits) == 0 {
		return fmt.Sprintf("No matches for %q in %s.", query, dir), nil
	}
	out := strings.Join(hits, "\n")
	if truncated {
		out += fmt.Sprintf("\n... (capped at %d matches)", limit)
	}
	return out, nil
}

var docAliases = map[string]string{
	"readme":       "README.md",
	"overview":     "README.md",
	"agents":       "AGENTS.md",
	"guide":        "AGENTS.md",
	"arch":         "ARCHITECTURE.md",
	"architecture": "ARCHITECTURE.md",
	"api":          "API_REFERENCE.md",
	"apis":         "API_REFERENCE.md",
	"reference":    "API_REFERENCE.md",
	"git":          "GIT_DESIGN.md",
	"worktrees":    "GIT_DESIGN.md",
	"roadmap":      "ROADMAP.md",
	"sandbox":      "SANDBOX.md",
	"bwrap":        "SANDBOX.md",
	"seatbelt":     "SANDBOX.md",
	"web":          "WEB_TOOLS.md",
	"search":       "WEB_TOOLS.md",
}

func resolveDocAlias(dir, raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("doc name must not be empty")
	}
	// Reject any path separator or parent traversal up front.
	if strings.ContainsAny(trimmed, `/\`) || strings.Contains(trimmed, "..") {
		return "", fmt.Errorf("invalid doc name %q (must be a filename inside documentation/)", raw)
	}

	lower := strings.ToLower(trimmed)
	if mapped, ok := docAliases[lower]; ok {
		return mapped, nil
	}
	stem := strings.TrimSuffix(lower, ".md")
	if mapped, ok := docAliases[stem]; ok {
		return mapped, nil
	}

	// Case-insensitive exact or stem match against actual files in documentation/.
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(strings.ToLower(ent.Name()), ".md") {
			continue
		}
		el := strings.ToLower(ent.Name())
		if el == lower || strings.TrimSuffix(el, ".md") == stem {
			return ent.Name(), nil
		}
	}
	return "", fmt.Errorf("documentation file %q not found (use action=\"list\" to see available docs)", raw)
}

// resolveJailedPath guarantees that target resides strictly inside dir (even across symlinks)
// and has a .md extension.
func resolveJailedPath(dir, name string) (string, error) {
	if !strings.HasSuffix(strings.ToLower(name), ".md") {
		return "", fmt.Errorf("only .md files may be read from documentation/ (got %q)", name)
	}
	if strings.ContainsAny(name, `/\`) || strings.Contains(name, "..") {
		return "", fmt.Errorf("path %q escapes documentation directory", name)
	}
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	candidate := filepath.Join(realDir, name)
	realCandidate, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(realDir, realCandidate)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("path %q escapes documentation directory", name)
	}
	return realCandidate, nil
}

func extractFirstHeading(text string) string {
	for _, line := range strings.Split(text, "\n") {
		l := strings.TrimSpace(line)
		if strings.HasPrefix(l, "# ") {
			return strings.TrimSpace(strings.TrimPrefix(l, "# "))
		}
	}
	return ""
}
