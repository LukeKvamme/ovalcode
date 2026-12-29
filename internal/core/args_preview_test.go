package core

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestFormatToolArgsPreviewLayer1AndLayer2(t *testing.T) {
	cases := []struct {
		name string
		tool string
		args string
		want string
	}{
		{
			name: "model summary takes priority",
			tool: "grep",
			args: `{"pattern":"jdshffdj","path":"internal/tui","summary":"Find mouse wheel handlers"}`,
			want: "Find mouse wheel handlers",
		},
		{
			name: "bash strips leading cd boilerplate",
			tool: "bash",
			args: `{"command":"cd /repo && go test -race ./internal/tui"}`,
			want: "go test -race ./internal/tui",
		},
		{
			name: "read_file includes line range",
			tool: "read_file",
			args: `{"path":"internal/tui/focus.go","offset":40,"limit":20}`,
			want: "read internal/tui/focus.go (L40–59)",
		},
		{
			name: "write_file includes line count",
			tool: "write_file",
			args: `{"path":"a.go","content":"package a\nfunc F() {}\n"}`,
			want: "write a.go (2 lines)",
		},
		{
			name: "grep formats pattern path and glob",
			tool: "grep",
			args: `{"pattern":"mouse","path":"internal/tui","glob":"*.go"}`,
			want: `search "mouse" in internal/tui (*.go)`,
		},
		{
			name: "git_diff marks staged",
			tool: "git_diff",
			args: `{"path":"internal/tui/model.go","staged":true}`,
			want: "internal/tui/model.go (staged)",
		},
		{
			name: "git_commit shows first line only",
			tool: "git_commit",
			args: `{"message":"feat(tui): polish\n\nmore details"}`,
			want: `"feat(tui): polish"`,
		},
		{
			name: "git_branch_create shows base ref",
			tool: "git_branch_create",
			args: `{"name":"feat/x","base_ref":"main"}`,
			want: "feat/x from main",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := formatToolArgsPreview(tc.tool, json.RawMessage(tc.args))
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}

	// Long UTF-8 summary truncates cleanly on rune boundary.
	longSum := strings.Repeat("語", 100)
	got := formatToolArgsPreview("bash", json.RawMessage(`{"summary":"`+longSum+`"}`))
	if !utf8.ValidString(got) || len([]rune(got)) > 80 {
		t.Fatalf("expected valid UTF-8 <= 80 runes, got len=%d valid=%v", len([]rune(got)), utf8.ValidString(got))
	}
}
