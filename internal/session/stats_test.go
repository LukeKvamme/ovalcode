package session

import (
	"testing"
)

func TestComputeWorkspaceAndGlobalStats(t *testing.T) {
	globalDir := t.TempDir()
	wsA := "/home/oval/code/project-a"
	wsB := "/home/oval/code/project-b"

	// Project A, Session 1 (uses two models mid-session!)
	s1, err := New(globalDir, wsA, Meta{
		Workspace:   wsA,
		Mode:        "direct",
		Model:       "openrouter",
		Agent:       "default",
		SandboxName: "ovalcode-project-a-direct-1111",
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = s1.Append(Record{
		Type:  TypeMessage,
		Role:  "assistant",
		Model: "openrouter/meta/muse-ember-1.1",
		Usage: &UsageRecord{PromptTokens: 1000, CompletionTokens: 200, CacheReadTokens: 500, CostUSD: 0.01},
	})
	_ = s1.Append(Record{
		Type:  TypeMessage,
		Role:  "assistant",
		Model: "local-omlx/qwen3-coder",
		Usage: &UsageRecord{PromptTokens: 2000, CompletionTokens: 400},
	})
	_ = s1.Close()

	// Project B, Session 1
	s2, err := New(globalDir, wsB, Meta{
		Workspace:   wsB,
		Mode:        "direct",
		Model:       "openrouter",
		Agent:       "default",
		SandboxName: "ovalcode-project-b-direct-2222",
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = s2.Append(Record{
		Type:  TypeMessage,
		Role:  "assistant",
		Model: "openrouter/meta/muse-ember-1.1",
		Usage: &UsageRecord{PromptTokens: 3000, CompletionTokens: 600, CacheReadTokens: 1500, CostUSD: 0.03},
	})
	_ = s2.Close()

	wsReport, err := ComputeWorkspaceStats(globalDir, wsA)
	if err != nil {
		t.Fatal(err)
	}
	if wsReport.Totals.Sessions != 1 || wsReport.Totals.Turns != 2 || wsReport.Totals.InputTokens != 3000 || wsReport.Totals.OutputTokens != 600 {
		t.Fatalf("unexpected workspace totals: %+v", wsReport.Totals)
	}
	if len(wsReport.Models) != 2 {
		t.Fatalf("expected 2 models in wsA, got %+v", wsReport.Models)
	}

	globalReport, err := ComputeGlobalStats(globalDir)
	if err != nil {
		t.Fatal(err)
	}
	if globalReport.Totals.Sessions != 2 || globalReport.Totals.Turns != 3 || globalReport.Totals.InputTokens != 6000 || globalReport.Totals.OutputTokens != 1200 {
		t.Fatalf("unexpected global totals: %+v", globalReport.Totals)
	}
	if globalReport.Totals.CostUSD < 0.0399 || globalReport.Totals.CostUSD > 0.0401 {
		t.Fatalf("expected global CostUSD=0.04, got %f", globalReport.Totals.CostUSD)
	}
	if len(globalReport.Projects) != 2 || len(globalReport.Sandboxes) != 2 {
		t.Fatalf("expected 2 projects and 2 sandboxes, got projects=%d sandboxes=%d", len(globalReport.Projects), len(globalReport.Sandboxes))
	}
}
