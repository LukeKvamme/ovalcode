package tui

import (
	"strings"
	"testing"
)

func TestMermaidSystemArchitectureWithSubgraphs(t *testing.T) {
	th := defaultTheme()
	code := `flowchart TD
    subgraph Host["Host Machine (Trusted)"]
        UI[Bubble Tea TUI] --> Engine[core.Engine]
        Engine --> LLM[(Cloud / Local LLM)]
    end
    subgraph Box["OS-Native Sandbox (Isolated)"]
        Tools[Built-in Tools]
        FS[(Workspace Files)]
        Tools --> FS
    end
    Engine -->|Sandbox Exec| Tools`

	out, ok := renderMermaidDiagram(code, 84, th)
	if !ok {
		t.Fatal("expected architecture flowchart with subgraphs to render")
	}
	plain := stripANSI(out)
	for _, want := range []string{"Host Machine (Trusted)", "OS-Native Sandbox (Isolated)", "Bubble Tea TUI", "core.Engine", "Cloud / Local LLM", "Built-in Tools", "Workspace Files", "Sandbox Exec", "▼"} {
		if !strings.Contains(plain, want) {
			t.Errorf("expected %q in rendered architecture diagram:\n%s", want, plain)
		}
	}
	assertMaxWidth(t, out, 84)
	t.Logf("\n=== Rendered 84-col System Architecture Flowchart ===\n%s", plain)
}

func TestMermaidFlowchartLRAndAutoReflow(t *testing.T) {
	th := defaultTheme()
	code := `flowchart LR
    Client([Browser]) <-->|HTTPS| GW{API Gateway}
    GW --> Auth[Auth Service]
    GW --> Orders[Order Service]
    Orders -.->|events| Queue[(Kafka)]
    Orders ==> DB[(Postgres)]`

	// Wide pane (110 cols): renders cleanly left-to-right!
	wide, ok := renderMermaidDiagram(code, 110, th)
	if !ok {
		t.Fatal("expected LR flowchart to render")
	}
	plainWide := stripANSI(wide)
	if !strings.Contains(plainWide, "▶") || !strings.Contains(plainWide, "Browser") || !strings.Contains(plainWide, "Postgres") {
		t.Fatalf("unexpected LR diagram:\n%s", plainWide)
	}
	assertMaxWidth(t, wide, 110)
	t.Logf("\n=== Rendered 110-col LR Flowchart ===\n%s", plainWide)

	// Narrow pane (48 cols): auto-reflows LR -> TD with caption and NEVER overflows 48 cols!
	narrow, ok := renderMermaidDiagram(code, 48, th)
	if !ok {
		t.Fatal("expected narrow LR flowchart to auto-reflow to TD")
	}
	plainNarrow := stripANSI(narrow)
	if !strings.Contains(plainNarrow, "auto-reflowed LR→TD") {
		t.Fatalf("expected auto-reflow caption in narrow pane:\n%s", plainNarrow)
	}
	assertMaxWidth(t, narrow, 48)
}

func TestMermaidCycleSafety(t *testing.T) {
	th := defaultTheme()
	code := `graph TD
    A[Request] --> B{Valid?}
    B -->|No| A
    B -->|Yes| C[Execute]`

	out, ok := renderMermaidDiagram(code, 72, th)
	if !ok {
		t.Fatal("expected cyclic graph to render cleanly without hanging")
	}
	plain := stripANSI(out)
	for _, want := range []string{"Request", "Valid?", "Execute"} {
		if !strings.Contains(plain, want) {
			t.Errorf("expected %q in cyclic graph:\n%s", want, plain)
		}
	}
	assertMaxWidth(t, out, 72)
}

func TestMermaidSequenceDiagramAndCompactFallback(t *testing.T) {
	th := defaultTheme()
	code := `sequenceDiagram
    actor User
    participant Engine as core.Engine
    participant LLM as LLM API
    participant Box as Sandbox
    User->>Engine: Send prompt
    Engine->>LLM: POST /chat/completions
    LLM-->>Engine: ToolCall(read_file)
    Engine->>Box: Sandbox Exec(cat)
    Box-->>Engine: file contents
    Note over Engine,LLM: Stream final response`

	// Wide pane (84 cols): renders participant header boxes + vertical lifelines + arrows!
	wide, ok := renderMermaidDiagram(code, 84, th)
	if !ok {
		t.Fatal("expected sequenceDiagram to render")
	}
	plainWide := stripANSI(wide)
	for _, want := range []string{"User", "core.Engine", "LLM API", "Sandbox", "▶", "◀", "Stream final response"} {
		if !strings.Contains(plainWide, want) {
			t.Errorf("expected %q in sequence diagram:\n%s", want, plainWide)
		}
	}
	assertMaxWidth(t, wide, 84)
	t.Logf("\n=== Rendered 84-col Sequence Diagram ===\n%s", plainWide)

	// Narrow pane (38 cols): gracefully switches to compact numbered vertical trace!
	narrow, ok := renderMermaidDiagram(code, 38, th)
	if !ok {
		t.Fatal("expected compact narrow sequence diagram")
	}
	plainNarrow := stripANSI(narrow)
	if !strings.Contains(plainNarrow, "1.") || !strings.Contains(plainNarrow, "Send prompt") {
		t.Fatalf("expected compact numbered sequence trace:\n%s", plainNarrow)
	}
	assertMaxWidth(t, narrow, 38)
}

func TestMermaidStateDiagramAndUnsupportedFallback(t *testing.T) {
	th := defaultTheme()
	stateCode := `stateDiagram-v2
    [*] --> Idle
    Idle --> Running : SendMessage
    Running --> Approval : NeedsApproval
    Approval --> Running : Allow
    Running --> Idle : TurnFinished`

	out, ok := renderMermaidDiagram(stateCode, 76, th)
	if !ok {
		t.Fatal("expected stateDiagram-v2 to render")
	}
	plain := stripANSI(out)
	for _, want := range []string{"Start", "Idle", "Running", "Approval"} {
		if !strings.Contains(plain, want) {
			t.Errorf("expected %q in state diagram:\n%s", want, plain)
		}
	}
	assertMaxWidth(t, out, 76)

	// Unsupported gantt falls back cleanly to raw highlighted source via renderMarkdown!
	ganttMD := "```mermaid\ngantt\n    title Release\n    section Core\n    Build :a1, 2026-01-01, 5d\n```"
	fallback := renderMarkdown(ganttMD, 72, th, false)
	plainFB := stripANSI(fallback)
	if !strings.Contains(plainFB, "mermaid (raw source — /copy code)") || !strings.Contains(plainFB, "gantt") {
		t.Fatalf("expected clean fallback code frame for unsupported mermaid type:\n%s", plainFB)
	}
	assertMaxWidth(t, fallback, 72)
}
