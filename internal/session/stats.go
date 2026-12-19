package session

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Totals aggregates token, cache, cost, and turn counts across one or more sessions.
type Totals struct {
	Sessions         int       `json:"sessions"`
	Turns            int       `json:"turns"`
	InputTokens      int       `json:"input_tokens"`
	OutputTokens     int       `json:"output_tokens"`
	CacheReadTokens  int       `json:"cache_read_tokens"`
	CacheWriteTokens int       `json:"cache_write_tokens"`
	CostUSD          float64   `json:"cost_usd"`
	FirstTS          time.Time `json:"first_ts,omitzero"`
	LastTS           time.Time `json:"last_ts,omitzero"`
}

// Add merges other into t.
func (t *Totals) Add(other Totals) {
	t.Sessions += other.Sessions
	t.Turns += other.Turns
	t.InputTokens += other.InputTokens
	t.OutputTokens += other.OutputTokens
	t.CacheReadTokens += other.CacheReadTokens
	t.CacheWriteTokens += other.CacheWriteTokens
	t.CostUSD += other.CostUSD
	if !other.FirstTS.IsZero() && (t.FirstTS.IsZero() || other.FirstTS.Before(t.FirstTS)) {
		t.FirstTS = other.FirstTS
	}
	if !other.LastTS.IsZero() && (t.LastTS.IsZero() || other.LastTS.After(t.LastTS)) {
		t.LastTS = other.LastTS
	}
}

// CacheHitPercent returns prompt cache read hit percentage (0-100).
func (t Totals) CacheHitPercent() int {
	if t.InputTokens <= 0 || t.CacheReadTokens <= 0 {
		return 0
	}
	return min(100, (t.CacheReadTokens*100)/t.InputTokens)
}

// SessionStats summarizes one JSONL transcript.
type SessionStats struct {
	ID          string `json:"id"`
	Path        string `json:"path"`
	Workspace   string `json:"workspace"`
	SandboxName string `json:"sandbox_name,omitempty"`
	Mode        string `json:"mode,omitempty"`
	Model       string `json:"model,omitempty"`
	Totals      Totals `json:"totals"`
}

// BucketStats groups totals by a named dimension (project/workspace, sandbox, or model).
type BucketStats struct {
	Key    string `json:"key"`
	Detail string `json:"detail,omitempty"`
	Totals Totals `json:"totals"`
}

// StatsReport holds cumulative rollups across sessions, projects, sandboxes, and models.
type StatsReport struct {
	Totals    Totals         `json:"totals"`
	Sessions  []SessionStats `json:"sessions,omitempty"`
	Projects  []BucketStats  `json:"projects,omitempty"`
	Sandboxes []BucketStats  `json:"sandboxes,omitempty"`
	Models    []BucketStats  `json:"models,omitempty"`
}

// ReplayTotals sums all assistant UsageRecords from a parsed JSONL record slice
// (used when resuming an existing session so cumulative cost & token tallies continue seamlessly).
func ReplayTotals(records []Record) Totals {
	var t Totals
	for _, r := range records {
		if r.Type == TypeMessage && r.Role == "assistant" && r.Usage != nil {
			t.Turns++
			t.InputTokens += r.Usage.PromptTokens
			t.OutputTokens += r.Usage.CompletionTokens
			t.CacheReadTokens += r.Usage.CacheReadTokens
			t.CacheWriteTokens += r.Usage.CacheWriteTokens
			t.CostUSD += r.Usage.CostUSD
			if !r.TS.IsZero() {
				if t.FirstTS.IsZero() || r.TS.Before(t.FirstTS) {
					t.FirstTS = r.TS
				}
				if t.LastTS.IsZero() || r.TS.After(t.LastTS) {
					t.LastTS = r.TS
				}
			}
		}
	}
	return t
}

// ComputeWorkspaceStats aggregates all JSONL sessions for one workspace directory.
func ComputeWorkspaceStats(globalDir, absWorkspace string) (*StatsReport, error) {
	dir := SessionsDir(globalDir, absWorkspace)
	return computeFromDirs([]string{dir})
}

// ComputeGlobalStats aggregates all JSONL sessions across every workspace under ~/.oval/sessions.
func ComputeGlobalStats(globalDir string) (*StatsReport, error) {
	root := filepath.Join(globalDir, "sessions")
	entries, err := os.ReadDir(root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &StatsReport{}, nil
		}
		return nil, err
	}
	var dirs []string
	for _, e := range entries {
		if e.IsDir() {
			dirs = append(dirs, filepath.Join(root, e.Name()))
		}
	}
	return computeFromDirs(dirs)
}

func computeFromDirs(dirs []string) (*StatsReport, error) {
	report := &StatsReport{}
	projectBuckets := map[string]*BucketStats{}
	sandboxBuckets := map[string]*BucketStats{}
	modelBuckets := map[string]*BucketStats{}

	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, err
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
				continue
			}
			fullPath := filepath.Join(dir, e.Name())
			records, err := ReadAll(fullPath)
			if err != nil || len(records) == 0 {
				continue
			}

			ss := SessionStats{
				ID:   strings.TrimSuffix(e.Name(), ".jsonl"),
				Path: fullPath,
			}
			for _, r := range records {
				if r.Type == TypeSessionMeta {
					if r.SessionID != "" {
						ss.ID = r.SessionID
					}
					ss.Workspace = r.Workspace
					ss.SandboxName = r.SandboxName
					ss.Mode = r.Mode
					ss.Model = r.Model
					break
				}
			}
			if ss.Workspace == "" {
				ss.Workspace = filepath.Base(dir)
			}

			ss.Totals = ReplayTotals(records)
			ss.Totals.Sessions = 1
			if ss.Totals.FirstTS.IsZero() && !records[0].TS.IsZero() {
				ss.Totals.FirstTS = records[0].TS
				ss.Totals.LastTS = records[len(records)-1].TS
			}

			report.Totals.Add(ss.Totals)
			report.Sessions = append(report.Sessions, ss)

			// Project bucket
			pb, ok := projectBuckets[ss.Workspace]
			if !ok {
				pb = &BucketStats{Key: ss.Workspace, Detail: ss.SandboxName}
				projectBuckets[ss.Workspace] = pb
			}
			if pb.Detail == "" && ss.SandboxName != "" {
				pb.Detail = ss.SandboxName
			}
			pb.Totals.Add(ss.Totals)

			// Sandbox bucket
			if ss.SandboxName != "" {
				sb, ok := sandboxBuckets[ss.SandboxName]
				if !ok {
					sb = &BucketStats{Key: ss.SandboxName, Detail: ss.Workspace}
					sandboxBuckets[ss.SandboxName] = sb
				}
				sb.Totals.Add(ss.Totals)
			}

			// Per-model bucket (attribute each assistant turn to its recorded model, falling back to session meta model)
			seenModelsInSession := map[string]bool{}
			for _, r := range records {
				if r.Type != TypeMessage || r.Role != "assistant" || r.Usage == nil {
					continue
				}
				modelKey := strings.TrimSpace(r.Model)
				if modelKey == "" {
					modelKey = ss.Model
				}
				if modelKey == "" {
					modelKey = "unknown"
				}
				mb, ok := modelBuckets[modelKey]
				if !ok {
					mb = &BucketStats{Key: modelKey}
					modelBuckets[modelKey] = mb
				}
				turnTot := Totals{
					Turns:            1,
					InputTokens:      r.Usage.PromptTokens,
					OutputTokens:     r.Usage.CompletionTokens,
					CacheReadTokens:  r.Usage.CacheReadTokens,
					CacheWriteTokens: r.Usage.CacheWriteTokens,
					CostUSD:          r.Usage.CostUSD,
					FirstTS:          r.TS,
					LastTS:           r.TS,
				}
				if !seenModelsInSession[modelKey] {
					seenModelsInSession[modelKey] = true
					turnTot.Sessions = 1
				}
				mb.Totals.Add(turnTot)
			}
		}
	}

	slices.SortFunc(report.Sessions, func(a, b SessionStats) int {
		if a.Totals.LastTS.After(b.Totals.LastTS) {
			return -1
		}
		if a.Totals.LastTS.Before(b.Totals.LastTS) {
			return 1
		}
		return strings.Compare(b.ID, a.ID)
	})

	report.Projects = sortedBuckets(projectBuckets)
	report.Sandboxes = sortedBuckets(sandboxBuckets)
	report.Models = sortedBuckets(modelBuckets)
	return report, nil
}

func sortedBuckets(m map[string]*BucketStats) []BucketStats {
	out := make([]BucketStats, 0, len(m))
	for _, b := range m {
		out = append(out, *b)
	}
	slices.SortFunc(out, func(a, b BucketStats) int {
		if a.Totals.CostUSD != b.Totals.CostUSD {
			if a.Totals.CostUSD > b.Totals.CostUSD {
				return -1
			}
			return 1
		}
		totA := a.Totals.InputTokens + a.Totals.OutputTokens
		totB := b.Totals.InputTokens + b.Totals.OutputTokens
		if totA != totB {
			if totA > totB {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Key, b.Key)
	})
	return out
}
