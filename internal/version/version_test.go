package version

import (
	"context"
	"strings"
	"testing"
)

func TestParseAndCompareSemver(t *testing.T) {
	cases := []struct {
		raw  string
		want string
		ok   bool
	}{
		{"sbx version v0.57.0 9d19048e5ee8fb (build 49778848696.1)", "0.57.0", true},
		{"git version 2.53.0", "2.53.0", true},
		{"git version 2.39.5 (Apple Git-154)", "2.39.5", true},
		{"git version 2.47.1.windows.1", "2.47.1", true},
		{"v1.2", "1.2.0", true},
		{"no version here", "", false},
	}
	for _, tc := range cases {
		got, ok := ParseSemver(tc.raw)
		if ok != tc.ok || got != tc.want {
			t.Errorf("ParseSemver(%q) = (%q, %v), want (%q, %v)", tc.raw, got, ok, tc.want, tc.ok)
		}
	}

	if CompareSemver("0.57.0", "0.57.0") != 0 {
		t.Errorf("expected 0.57.0 == 0.57.0")
	}
	if CompareSemver("0.58.0", "0.57.0") <= 0 {
		t.Errorf("expected 0.58.0 > 0.57.0")
	}
	if CompareSemver("0.56.9", "0.57.0") >= 0 {
		t.Errorf("expected 0.56.9 < 0.57.0")
	}
	if CompareSemver("2.53.0", "2.38.0") <= 0 {
		t.Errorf("expected 2.53.0 > 2.38.0")
	}
	if CompareSemver("2.37.9", "2.38.0") >= 0 {
		t.Errorf("expected 2.37.9 < 2.38.0")
	}
}

func TestCurrentAndOneLineFormatting(t *testing.T) {
	oldV, oldC, oldD := Version, Commit, Dirty
	t.Cleanup(func() {
		Version, Commit, Dirty = oldV, oldC, oldD
	})

	Version = "v0.202701.0"
	Commit = "d0a1f123456789abcdef"
	Dirty = "false"

	if got := Short(); got != "v0.202701.0" {
		t.Fatalf("Short() = %q, want v0.202701.0", got)
	}
	if got := UserAgent(); got != "ovalcode/v0.202701.0" {
		t.Fatalf("UserAgent() = %q, want ovalcode/v0.202701.0", got)
	}
	line := OneLine()
	for _, want := range []string{"ovalcode v0.202701.0", "d0a1f12", "go"} {
		if !strings.Contains(line, want) {
			t.Errorf("OneLine() = %q, missing %q", line, want)
		}
	}

	Dirty = "true"
	if got := Short(); got != "v0.202701.0-dirty" {
		t.Fatalf("dirty Short() = %q, want v0.202701.0-dirty", got)
	}
}

func TestDetectToolGit(t *testing.T) {
	info := DetectTool(context.Background(), "git", []string{"--version"}, TestedMinGit)
	if info.Error != "" {
		t.Skipf("git not available in test environment: %s", info.Error)
	}
	if info.Version == "" || info.Path == "" {
		t.Fatalf("expected non-empty git path and version, got %+v", info)
	}
}
