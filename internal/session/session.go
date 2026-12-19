package session

import (
	"bufio"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const SchemaVersion = 1

type RecordType string

const (
	TypeSessionMeta  RecordType = "session_meta"
	TypeMessage      RecordType = "message"
	TypeToolResult   RecordType = "tool_result"
	TypeCompaction   RecordType = "compaction"
	TypeSandboxEvent RecordType = "sandbox_event"
	TypeError        RecordType = "error"
)

// ToolCallRecord stores a model-issued tool invocation in JSONL.
type ToolCallRecord struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// UsageRecord stores token, cache, cost, and speed telemetry for an assistant turn.
type UsageRecord struct {
	PromptTokens     int     `json:"prompt_tokens,omitempty"`
	CompletionTokens int     `json:"completion_tokens,omitempty"`
	CacheReadTokens  int     `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int     `json:"cache_write_tokens,omitempty"`
	CostUSD          float64 `json:"cost_usd,omitempty"`
	TTFTMs           int64   `json:"ttft_ms,omitempty"`
	GenTPS           float64 `json:"gen_tps,omitempty"`
	PromptTPS        float64 `json:"prompt_tps,omitempty"`
	Estimated        bool    `json:"estimated,omitempty"`
}

// Record is one append-only line in a session JSONL file.
type Record struct {
	V  int        `json:"v"`
	TS time.Time  `json:"ts"`
	Type RecordType `json:"type"`

	// session_meta fields
	SessionID   string `json:"session_id,omitempty"`
	Workspace   string `json:"workspace,omitempty"`
	Mode        string `json:"mode,omitempty"`
	Model       string `json:"model,omitempty"`
	Agent       string `json:"agent,omitempty"`
	SandboxName string `json:"sandbox_name,omitempty"`

	// message fields
	Role      string           `json:"role,omitempty"`
	Content   string           `json:"content,omitempty"`
	Thinking  string           `json:"thinking,omitempty"`
	ToolCalls []ToolCallRecord `json:"tool_calls,omitempty"`
	Usage     *UsageRecord     `json:"usage,omitempty"`

	// tool_result fields
	CallID     string `json:"call_id,omitempty"`
	Name       string `json:"name,omitempty"`
	Target     string `json:"target,omitempty"`
	DurationMs int64  `json:"duration_ms,omitempty"`
	ExitCode   int    `json:"exit_code,omitempty"`
	IsError    bool   `json:"is_error,omitempty"`
	Truncated  bool   `json:"truncated,omitempty"`

	// compaction fields
	DroppedUntilLine int    `json:"dropped_until_line,omitempty"`
	Summary          string `json:"summary,omitempty"`

	// sandbox_event fields
	State  string `json:"state,omitempty"`
	Detail string `json:"detail,omitempty"`

	// error fields
	Error string `json:"error,omitempty"`
}

// Meta carries initial session metadata written on line 1.
type Meta struct {
	Workspace   string
	Mode        string
	Model       string
	Agent       string
	SandboxName string
}

// Summary describes an existing session file on disk with preview and searchable text.
type Summary struct {
	ID           string
	Path         string
	ModTime      time.Time
	Model        string
	Agent        string
	Mode         string
	LineCount    int
	MessageCount int
	Preview      string // first user prompt (single-line)
	SearchText   string // bounded lowercased text from messages for full-text search
	Totals       Totals
}

// MatchesQuery performs case-insensitive multi-token search across session ID, model,
// preview, and message content.
func (s Summary) MatchesQuery(query string) bool {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return true
	}
	tokens := strings.Fields(q)
	haystack := strings.ToLower(s.ID+" "+s.Model+" "+s.Agent+" "+s.Preview) + " " + s.SearchText
	for _, tok := range tokens {
		if !strings.Contains(haystack, tok) {
			return false
		}
	}
	return true
}

// Store manages an append-only JSONL session file.
type Store struct {
	mu        sync.Mutex
	id        string
	path      string
	file      *os.File
	lineCount int
}

// WorkspaceKey returns a stable, filesystem-safe identifier for a workspace directory.
func WorkspaceKey(absWorkspace string) string {
	cleaned := filepath.Clean(absWorkspace)
	sum := sha256.Sum256([]byte(cleaned))
	shortHash := hex.EncodeToString(sum[:4])

	base := strings.ToLower(filepath.Base(cleaned))
	var slug strings.Builder
	for _, r := range base {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			slug.WriteRune(r)
		case r == '-' || r == '_' || r == ' ':
			slug.WriteByte('-')
		}
		if slug.Len() >= 24 {
			break
		}
	}
	s := strings.Trim(slug.String(), "-")
	if s == "" {
		s = "workspace"
	}
	return s + "-" + shortHash
}

// SessionsDir returns the directory holding JSONL sessions for a workspace.
func SessionsDir(globalDir, absWorkspace string) string {
	return filepath.Join(globalDir, "sessions", WorkspaceKey(absWorkspace))
}

// New creates a new JSONL session file and writes the initial session_meta record.
func New(globalDir, absWorkspace string, meta Meta) (*Store, error) {
	dir := SessionsDir(globalDir, absWorkspace)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create sessions dir %s: %w", dir, err)
	}

	id := newSessionID()
	path := filepath.Join(dir, id+".jsonl")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("create session file %s: %w", path, err)
	}

	s := &Store{
		id:   id,
		path: path,
		file: f,
	}

	if err := s.Append(Record{
		Type:        TypeSessionMeta,
		SessionID:   id,
		Workspace:   absWorkspace,
		Mode:        meta.Mode,
		Model:       meta.Model,
		Agent:       meta.Agent,
		SandboxName: meta.SandboxName,
	}); err != nil {
		_ = f.Close()
		return nil, err
	}

	return s, nil
}

// Open opens an existing JSONL session file for appending and returns all valid records read so far.
func Open(path string) (*Store, []Record, error) {
	records, err := ReadAll(path)
	if err != nil {
		return nil, nil, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, nil, fmt.Errorf("open session file %s: %w", path, err)
	}

	id := strings.TrimSuffix(filepath.Base(path), ".jsonl")
	for _, r := range records {
		if r.Type == TypeSessionMeta && r.SessionID != "" {
			id = r.SessionID
			break
		}
	}

	return &Store{
		id:        id,
		path:      path,
		file:      f,
		lineCount: len(records),
	}, records, nil
}

// ReadAll reads all valid JSONL records from path. A truncated trailing line is tolerated gracefully.
func ReadAll(path string) ([]Record, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("read session %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()

	var records []Record
	reader := bufio.NewReaderSize(f, 64*1024)
	for {
		line, err := reader.ReadBytes('\n')
		trimmed := strings.TrimSpace(string(line))
		if trimmed != "" {
			var rec Record
			if jerr := json.Unmarshal([]byte(trimmed), &rec); jerr == nil {
				records = append(records, rec)
			} else if !errors.Is(err, io.EOF) {
				// Corrupt mid-file line: skip without crashing resume, or return?
				// Return error on non-EOF corrupt lines so corruption is visible.
				return nil, fmt.Errorf("parse session line %d in %s: %w", len(records)+1, path, jerr)
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("scan session %s: %w", path, err)
		}
	}
	return records, nil
}

// List returns sessions for a workspace sorted newest-first.
func List(globalDir, absWorkspace string) ([]Summary, error) {
	dir := SessionsDir(globalDir, absWorkspace)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}

	var out []Summary
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		fullPath := filepath.Join(dir, e.Name())
		info, err := e.Info()
		if err != nil {
			continue
		}
		sum := Summary{
			ID:      strings.TrimSuffix(e.Name(), ".jsonl"),
			Path:    fullPath,
			ModTime: info.ModTime(),
		}
		if recs, err := ReadAll(fullPath); err == nil {
			sum.LineCount = len(recs)
			sum.Totals = ReplayTotals(recs)
			var searchBuf strings.Builder
			const maxSearchBytes = 16 * 1024
			for _, r := range recs {
				switch r.Type {
				case TypeSessionMeta:
					if r.SessionID != "" {
						sum.ID = r.SessionID
					}
					sum.Model = r.Model
					sum.Agent = r.Agent
					sum.Mode = r.Mode
				case TypeMessage:
					sum.MessageCount++
					if r.Model != "" {
						sum.Model = r.Model
					}
					if r.Role == "user" && sum.Preview == "" && strings.TrimSpace(r.Content) != "" {
						sum.Preview = singleLinePreview(r.Content, 100)
					}
					if searchBuf.Len() < maxSearchBytes && r.Content != "" {
						rem := maxSearchBytes - searchBuf.Len()
						chunk := r.Content
						if len(chunk) > rem {
							chunk = chunk[:rem]
						}
						searchBuf.WriteString(strings.ToLower(chunk))
						searchBuf.WriteByte(' ')
					}
				}
			}
			sum.SearchText = searchBuf.String()
		}
		if sum.Preview == "" {
			sum.Preview = "(empty session)"
		}
		out = append(out, sum)
	}

	slices.SortFunc(out, func(a, b Summary) int {
		if a.ModTime.After(b.ModTime) {
			return -1
		}
		if a.ModTime.Before(b.ModTime) {
			return 1
		}
		return strings.Compare(b.ID, a.ID)
	})

	return out, nil
}

// FindLatest returns the newest session path for a workspace.
func FindLatest(globalDir, absWorkspace string) (string, error) {
	items, err := List(globalDir, absWorkspace)
	if err != nil {
		return "", err
	}
	if len(items) == 0 {
		return "", os.ErrNotExist
	}
	return items[0].Path, nil
}

// FindByID resolves a session ID or unique prefix within a workspace.
func FindByID(globalDir, absWorkspace, idOrPrefix string) (string, error) {
	items, err := List(globalDir, absWorkspace)
	if err != nil {
		return "", err
	}
	var matches []Summary
	for _, item := range items {
		if item.ID == idOrPrefix {
			return item.Path, nil
		}
		if strings.HasPrefix(item.ID, idOrPrefix) {
			matches = append(matches, item)
		}
	}
	switch len(matches) {
	case 0:
		return "", fmt.Errorf("session %q not found: %w", idOrPrefix, os.ErrNotExist)
	case 1:
		return matches[0].Path, nil
	default:
		return "", fmt.Errorf("session prefix %q is ambiguous (%d matches)", idOrPrefix, len(matches))
	}
}

// Append encodes rec as one JSON line and appends it to the file.
func (s *Store) Append(rec Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.file == nil {
		return errors.New("session store is closed")
	}
	if rec.V == 0 {
		rec.V = SchemaVersion
	}
	if rec.TS.IsZero() {
		rec.TS = time.Now().UTC()
	}

	line, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("marshal session record: %w", err)
	}
	line = append(line, '\n')
	if _, err := s.file.Write(line); err != nil {
		return fmt.Errorf("write session record: %w", err)
	}
	s.lineCount++
	return nil
}

func (s *Store) ID() string   { return s.id }
func (s *Store) Path() string { return s.path }

func (s *Store) LineCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lineCount
}

func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.file == nil {
		return nil
	}
	err := s.file.Close()
	s.file = nil
	return err
}

func newSessionID() string {
	var b [3]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%s-%s", time.Now().UTC().Format("20060102-150405"), hex.EncodeToString(b[:]))
}

func singleLinePreview(s string, maxLen int) string {
	s = strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	if len(s) <= maxLen {
		return s
	}
	if maxLen <= 3 {
		return s[:maxLen]
	}
	return s[:maxLen-1] + "…"
}
