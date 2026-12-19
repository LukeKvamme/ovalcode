package session

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestStoreLifecycleAndResume(t *testing.T) {
	globalDir := t.TempDir()
	ws := "/tmp/My Cool Game_Proj"

	store, err := New(globalDir, ws, Meta{
		Workspace:   ws,
		Mode:        "direct",
		Model:       "local-qwen",
		Agent:       "default",
		SandboxName: "ovalcode-my-cool-game-proj-1234",
	})
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}

	if err := store.Append(Record{
		Type:    TypeMessage,
		Role:    "user",
		Content: "Hello world",
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Append(Record{
		Type:     TypeMessage,
		Role:     "assistant",
		Thinking: "Thinking...",
		Content:  "Hi!",
		ToolCalls: []ToolCallRecord{{
			ID:        "c1",
			Name:      "list_files",
			Arguments: json.RawMessage(`{"path":"."}`),
		}},
		Usage: &UsageRecord{PromptTokens: 100, CompletionTokens: 20},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Append(Record{
		Type:       TypeToolResult,
		CallID:     "c1",
		Name:       "list_files",
		Target:     "sandbox",
		DurationMs: 12,
		Content:    "main.go\n",
	}); err != nil {
		t.Fatal(err)
	}
	if store.LineCount() != 4 {
		t.Fatalf("LineCount = %d, want 4", store.LineCount())
	}

	path := store.Path()
	id := store.ID()
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	// Simulate an interrupted partial trailing line from a hard crash.
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"v":1,"type":"message","role":"us`)
	_ = f.Close()

	reopened, records, err := Open(path)
	if err != nil {
		t.Fatalf("Open() error: %v", err)
	}
	defer func() { _ = reopened.Close() }()

	if reopened.ID() != id {
		t.Errorf("reopened ID = %q, want %q", reopened.ID(), id)
	}
	if len(records) != 4 {
		t.Fatalf("expected 4 valid records, got %d", len(records))
	}
	if records[0].Type != TypeSessionMeta || records[0].Model != "local-qwen" {
		t.Errorf("unexpected meta record: %+v", records[0])
	}
	if records[2].ToolCalls[0].Name != "list_files" {
		t.Errorf("unexpected tool call record: %+v", records[2])
	}

	latest, err := FindLatest(globalDir, ws)
	if err != nil || latest != path {
		t.Fatalf("FindLatest() = (%q, %v), want %q", latest, err, path)
	}

	found, err := FindByID(globalDir, ws, id[:10])
	if err != nil || found != path {
		t.Fatalf("FindByID(prefix) = (%q, %v), want %q", found, err, path)
	}

	key := WorkspaceKey(ws)
	if !strings.HasPrefix(key, "my-cool-game-proj-") {
		t.Errorf("unexpected workspace key: %q", key)
	}

	items, err := List(globalDir, ws)
	if err != nil || len(items) != 1 {
		t.Fatalf("List() = (%d, %v), want 1", len(items), err)
	}
	if items[0].Preview != "Hello world" || items[0].MessageCount != 2 {
		t.Errorf("unexpected summary preview/count: %+v", items[0])
	}
	if !items[0].MatchesQuery("hello") || !items[0].MatchesQuery("hi!") || items[0].MatchesQuery("nonexistent-topic") {
		t.Errorf("MatchesQuery behaved unexpectedly for %+v", items[0])
	}
}
