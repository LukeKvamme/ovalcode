package git

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHistoryGraphShowsBranchesForksAndMerges(t *testing.T) {
	ctx := context.Background()
	dir := initTestRepoWithCommit(t)
	mainBranch, mainBranchOK := runGit(ctx, dir, "branch", "--show-current")
	if !mainBranchOK || mainBranch == "" {
		t.Fatalf("could not determine initial branch: %q", mainBranch)
	}

	writeAndCommit := func(name, contents, subject string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := StageAll(ctx, dir); err != nil {
			t.Fatal(err)
		}
		if _, err := Commit(ctx, dir, subject); err != nil {
			t.Fatal(err)
		}
	}
	writeAndCommit("base.txt", "base\n", "base change")

	if err := BranchCreate(ctx, dir, "feature", mainBranch, false); err != nil {
		t.Fatal(err)
	}
	if err := BranchSwitch(ctx, dir, "feature"); err != nil {
		t.Fatal(err)
	}
	writeAndCommit("feature.txt", "feature\n", "feature work")
	if err := BranchSwitch(ctx, dir, mainBranch); err != nil {
		t.Fatal(err)
	}
	writeAndCommit("main.txt", "main\n", "main work")
	if _, err := BranchMerge(ctx, dir, "feature"); err != nil {
		t.Fatal(err)
	}

	entries, err := HistoryGraph(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	var commits int
	var sawFork, sawMerge, sawFeature, sawMainBranch bool
	for _, entry := range entries {
		if entry.SHA != "" {
			commits++
		}
		for _, ref := range entry.Refs {
			switch ref {
			case "feature":
				sawFeature = true
			case mainBranch:
				sawMainBranch = true
			}
		}
		if strings.Contains(entry.Graph, "|") || strings.Contains(entry.Graph, "\\") {
			sawFork = true
		}
		if strings.HasPrefix(entry.Subject, "Merge branch 'feature'") {
			sawMerge = true
		}
	}
	if commits < 4 {
		t.Fatalf("expected commits from main and feature, got %d: %+v", commits, entries)
	}
	if !sawFork || !sawMerge {
		t.Fatalf("expected fork/merge graph rows, sawFork=%v sawMerge=%v:\n%+v", sawFork, sawMerge, entries)
	}
	if !sawFeature || !sawMainBranch {
		t.Fatalf("expected local branch refs, feature=%v main=%v: %+v", sawFeature, sawMainBranch, entries)
	}
}

func TestHistoryGraphUnbornAndNonRepo(t *testing.T) {
	ctx := context.Background()
	if _, err := HistoryGraph(ctx, t.TempDir()); err == nil {
		t.Fatal("expected non-repository error")
	}

	dir := t.TempDir()
	if err := InitRepo(ctx, dir); err != nil {
		t.Fatal(err)
	}
	entries, err := HistoryGraph(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected no entries for unborn HEAD, got %+v", entries)
	}
}

func TestSplitHistoryRefs(t *testing.T) {
	refs := splitHistoryRefs(" (HEAD -> main, origin/main, origin/HEAD, tag: v1.0.0)")
	if got, want := strings.Join(refs, "|"), "main|origin/main|origin/HEAD|tag: v1.0.0"; got != want {
		t.Fatalf("splitHistoryRefs() = %q, want %q", got, want)
	}
}
