package git

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func initTestRepoWithCommit(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	if err := InitRepo(ctx, dir); err != nil {
		t.Fatalf("InitRepo: %v", err)
	}
	if _, err := runGitChecked(ctx, dir, false, "config", "user.email", "test@ovalcode.dev"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGitChecked(ctx, dir, false, "config", "user.name", "Oval Test"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := StageAll(ctx, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := Commit(ctx, dir, "initial commit"); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestBranchCreateSwitchListDiffAndSafeDelete(t *testing.T) {
	ctx := context.Background()
	dir := initTestRepoWithCommit(t)

	// 1. Flag injection & invalid ref rejection on both name and baseRef.
	if err := BranchCreate(ctx, dir, "--orphan", "", false); err == nil {
		t.Fatal("expected flag-like branch name to fail")
	}
	if err := BranchCreate(ctx, dir, "feat/ok", "--track", false); err == nil {
		t.Fatal("expected flag-like baseRef to fail")
	}
	if err := BranchCreate(ctx, dir, "feat/ok", "nonexistent-ref", false); err == nil {
		t.Fatal("expected unknown baseRef to fail")
	}

	// 2. Create feature branch & switch immediately.
	if err := BranchCreate(ctx, dir, "feat/ai", "", true); err != nil {
		t.Fatalf("BranchCreate(switch=true): %v", err)
	}
	info, _ := Inspect(ctx, dir)
	if info.Branch != "feat/ai" {
		t.Fatalf("expected current branch feat/ai, got %q", info.Branch)
	}

	// Commit on feat/ai.
	if err := os.WriteFile(filepath.Join(dir, "ai.txt"), []byte("patrol\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = StageAll(ctx, dir)
	if _, err := Commit(ctx, dir, "feat: add enemy patrol"); err != nil {
		t.Fatal(err)
	}

	// 3. Untracked file should NOT block branch switch; tracked edit MUST block!
	if err := os.WriteFile(filepath.Join(dir, "scratch.tmp"), []byte("note\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	branches, err := BranchList(ctx, dir)
	if err != nil {
		t.Fatalf("BranchList: %v", err)
	}
	if len(branches) != 2 {
		t.Fatalf("expected 2 branches, got %d: %+v", len(branches), branches)
	}
	mainBranch := ""
	for _, b := range branches {
		if b.Name != "feat/ai" {
			mainBranch = b.Name
		}
	}
	if mainBranch == "" {
		t.Fatalf("could not locate default branch in %+v", branches)
	}

	// Dirty tracked file refuses switch with affected filename!
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("dirty edit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := BranchSwitch(ctx, dir, mainBranch); err == nil || !strings.Contains(err.Error(), "README.md") {
		t.Fatalf("expected dirty-tree refusal citing README.md, got: %v", err)
	}
	_ = Discard(ctx, dir, "README.md", false)

	// Clean tracked tree (with scratch.tmp untracked) switches smoothly!
	if err := BranchSwitch(ctx, dir, mainBranch); err != nil {
		t.Fatalf("BranchSwitch to %s with untracked scratch file failed: %v", mainBranch, err)
	}

	// 4. BranchDiff shows changes introduced on feat/ai relative to main.
	diff, err := BranchDiff(ctx, dir, "feat/ai")
	if err != nil {
		t.Fatalf("BranchDiff: %v", err)
	}
	if !strings.Contains(diff, "patrol") {
		t.Fatalf("expected diff to contain patrol:\n%s", diff)
	}

	// 5. Safe delete refuses deleting current branch AND refuses deleting unmerged feat/ai!
	if err := BranchDelete(ctx, dir, mainBranch, false); err == nil {
		t.Fatal("expected deleting current branch to fail")
	}
	if err := BranchDelete(ctx, dir, "feat/ai", false); err == nil {
		t.Fatal("expected safe delete (-d) of unmerged branch feat/ai to fail")
	}

	// 6. Merge preview detects fast-forward & commit list, then BranchMerge succeeds, then safe delete succeeds!
	prev, err := BranchMergePreview(ctx, dir, "feat/ai")
	if err != nil {
		t.Fatalf("BranchMergePreview: %v", err)
	}
	if !prev.Clean || !prev.FastForward || prev.UpToDate || len(prev.Commits) != 1 {
		t.Fatalf("unexpected fast-forward preview: %+v", prev)
	}
	if _, err := BranchMerge(ctx, dir, "feat/ai"); err != nil {
		t.Fatalf("BranchMerge: %v", err)
	}
	// Already up-to-date preview after merge.
	prev2, err := BranchMergePreview(ctx, dir, "feat/ai")
	if err != nil || !prev2.UpToDate {
		t.Fatalf("expected UpToDate after merge, got %+v err=%v", prev2, err)
	}
	// Now safe delete (-d) succeeds!
	if err := BranchDelete(ctx, dir, "feat/ai", false); err != nil {
		t.Fatalf("expected safe delete after merge to succeed, got: %v", err)
	}
}

func TestBranchCheckedOutInOtherWorktreeAndConflictPreview(t *testing.T) {
	ctx := context.Background()
	dir := initTestRepoWithCommit(t)
	globalDir := t.TempDir()

	// Create a linked worktree on branch wt/branch.
	wt, err := WorktreeAdd(ctx, globalDir, dir, "wt/branch", "")
	if err != nil {
		t.Fatalf("WorktreeAdd: %v", err)
	}

	// BranchList must annotate wt/branch with WorktreePath.
	branches, err := BranchList(ctx, dir)
	if err != nil {
		t.Fatalf("BranchList: %v", err)
	}
	foundWT := false
	for _, b := range branches {
		if b.Name == "wt/branch" {
			foundWT = true
			if filepath.Clean(b.WorktreePath) != filepath.Clean(wt.Path) {
				t.Fatalf("expected WorktreePath %q, got %q", wt.Path, b.WorktreePath)
			}
		}
	}
	if !foundWT {
		t.Fatalf("wt/branch missing from BranchList: %+v", branches)
	}

	// BranchSwitch must return typed BranchCheckedOutElsewhereError!
	err = BranchSwitch(ctx, dir, "wt/branch")
	var elsewhere *BranchCheckedOutElsewhereError
	if !errors.As(err, &elsewhere) || filepath.Clean(elsewhere.WorktreePath) != filepath.Clean(wt.Path) {
		t.Fatalf("expected BranchCheckedOutElsewhereError for %s, got %v", wt.Path, err)
	}

	// BranchDelete must refuse deleting a branch checked out in another worktree even with force=true!
	if err := BranchDelete(ctx, dir, "wt/branch", true); err == nil || !strings.Contains(err.Error(), "worktree") {
		t.Fatalf("expected worktree deletion refusal, got %v", err)
	}

	// Conflicting changes on main vs wt/branch: BranchMergePreview must detect conflict,
	// CheckMerge must return real error on nonexistent ref (NOT conflate as conflict!).
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("main side\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = StageAll(ctx, dir)
	if _, err := Commit(ctx, dir, "main edit"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt.Path, "README.md"), []byte("wt side\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = StageAll(ctx, wt.Path)
	if _, err := Commit(ctx, wt.Path, "wt edit"); err != nil {
		t.Fatal(err)
	}

	prev, err := BranchMergePreview(ctx, dir, "wt/branch")
	if err != nil {
		t.Fatalf("BranchMergePreview conflict: %v", err)
	}
	if prev.Clean || len(prev.Conflicts) == 0 {
		t.Fatalf("expected conflict in merge preview, got %+v", prev)
	}
	if _, err := BranchMerge(ctx, dir, "wt/branch"); err == nil || !strings.Contains(err.Error(), "conflict") {
		t.Fatalf("expected BranchMerge to refuse conflicting merge, got %v", err)
	}

	// Invalid ref passed to CheckMerge must return an error (not clean=false, err=nil!).
	if _, _, _, err := CheckMerge(ctx, dir, "HEAD", "does-not-exist-xyz"); err == nil {
		t.Fatal("expected CheckMerge to return error for nonexistent ref rather than conflating as conflict")
	}
}

func TestBranchListUnbornRepo(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	if err := InitRepo(ctx, dir); err != nil {
		t.Fatalf("InitRepo: %v", err)
	}
	branches, err := BranchList(ctx, dir)
	if err != nil {
		t.Fatalf("BranchList on unborn repo: %v", err)
	}
	if len(branches) != 1 || !branches[0].Current {
		t.Fatalf("expected 1 unborn current branch, got %+v", branches)
	}
}
