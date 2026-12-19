package git

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestInspectNonRepoAndRepo(t *testing.T) {
	ctx := context.Background()

	nonRepo := t.TempDir()
	info, err := Inspect(ctx, nonRepo)
	if err != nil {
		t.Fatalf("Inspect(nonRepo) error: %v", err)
	}
	if info.IsGitRepo {
		t.Fatalf("expected IsGitRepo=false for plain temp dir")
	}

	repo := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	run("init", "-b", "main")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Test")

	// Unborn HEAD should still detect repo and branch.
	info, err = Inspect(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	if !info.IsGitRepo || info.Branch != "main" || info.Dirty {
		t.Fatalf("unexpected unborn repo info: %+v", info)
	}

	if err := os.WriteFile(filepath.Join(repo, "hello.txt"), []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	info, err = Inspect(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Dirty || info.ChangedCount != 1 {
		t.Fatalf("expected dirty repo with 1 change, got %+v", info)
	}

	run("add", "hello.txt")
	run("commit", "-m", "initial")

	info, err = Inspect(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	if info.Dirty || info.HeadSHA == "" {
		t.Fatalf("expected clean committed repo with SHA, got %+v", info)
	}
}

func TestStageCommitDiffRemoteAndWorktrees(t *testing.T) {
	ctx := context.Background()
	globalDir := t.TempDir()
	remoteDir := filepath.Join(t.TempDir(), "origin.git")
	repoDir := filepath.Join(t.TempDir(), "my-game")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}

	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, out)
		}
	}

	// Create bare local remote and local repo tracking origin/main.
	run(filepath.Dir(remoteDir), "init", "--bare", "-b", "main", remoteDir)
	run(repoDir, "init", "-b", "main")
	run(repoDir, "config", "user.email", "dev@ovalcode.local")
	run(repoDir, "config", "user.name", "Oval Dev")
	run(repoDir, "remote", "add", "origin", remoteDir)

	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("# My Game\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Untracked diff preview + stage + unstage (unborn HEAD) + re-stage + commit.
	diffOut, err := Diff(ctx, repoDir, false, "README.md")
	if err != nil || !strings.Contains(diffOut, "+# My Game") {
		t.Fatalf("expected untracked diff preview, got (%q, %v)", diffOut, err)
	}
	if err := Stage(ctx, repoDir, "README.md"); err != nil {
		t.Fatalf("Stage() error: %v", err)
	}
	if err := Unstage(ctx, repoDir, "README.md"); err != nil {
		t.Fatalf("Unstage() on unborn HEAD error: %v", err)
	}
	if err := StageAll(ctx, repoDir); err != nil {
		t.Fatalf("StageAll() error: %v", err)
	}
	cRes, err := Commit(ctx, repoDir, "feat: initial game setup")
	if err != nil || cRes.ShortSHA == "" {
		t.Fatalf("Commit() failed: (%+v, %v)", cRes, err)
	}

	// Push preview + initial push with -u.
	plan, err := PushPreview(ctx, repoDir, "", "")
	if err != nil {
		t.Fatalf("PushPreview() error: %v", err)
	}
	if plan.Remote != "origin" || plan.Branch != "main" || !plan.SetUpstream || !plan.IsProtected || len(plan.Commits) != 1 {
		t.Fatalf("unexpected PushPlan: %+v", plan)
	}
	if _, err := Push(ctx, repoDir, "origin", "main"); err != nil {
		t.Fatalf("Push() error: %v", err)
	}

	// Reject arbitrary URL remote (security guard).
	if _, err := Push(ctx, repoDir, "https://evil.example/repo.git", "main"); err == nil {
		t.Fatal("expected Push() to reject arbitrary URL remote")
	}
	if _, err := Fetch(ctx, repoDir, "https://evil.example/repo.git"); err == nil {
		t.Fatal("expected Fetch() to reject arbitrary URL remote")
	}

	// Local commit puts branch ahead by 1; Status reports Upstream + Ahead=1.
	if err := os.WriteFile(filepath.Join(repoDir, "player.gd"), []byte("extends Node\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Stage(ctx, repoDir, "player.gd"); err != nil {
		t.Fatal(err)
	}
	if _, err := Commit(ctx, repoDir, "feat: add player script"); err != nil {
		t.Fatal(err)
	}
	rep, err := Status(ctx, repoDir)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Repo.Upstream != "origin/main" || rep.Repo.Ahead != 1 || rep.Repo.Behind != 0 {
		t.Fatalf("expected origin/main ahead=1 behind=0, got %+v", rep.Repo)
	}
	if len(rep.RecentCommits) < 2 {
		t.Fatalf("expected >=2 recent commits, got %+v", rep.RecentCommits)
	}
	if _, err := Fetch(ctx, repoDir, "origin"); err != nil {
		t.Fatalf("Fetch() error: %v", err)
	}

	// Worktree under ~/.oval/worktrees/<repo>/<branch>.
	wt, err := WorktreeAdd(ctx, globalDir, repoDir, "feat/enemy-ai", "")
	if err != nil {
		t.Fatalf("WorktreeAdd() error: %v", err)
	}
	if !wt.Managed || !strings.HasPrefix(wt.Path, filepath.Join(globalDir, "worktrees")) {
		t.Fatalf("expected managed worktree under globalDir/worktrees, got %+v", wt)
	}

	// Make a commit inside the worktree and test dry-run CheckMerge + MergeBranch!
	if err := os.WriteFile(filepath.Join(wt.Path, "enemy.gd"), []byte("extends CharacterBody2D\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := StageAll(ctx, wt.Path); err != nil {
		t.Fatal(err)
	}
	if _, err := Commit(ctx, wt.Path, "feat: enemy AI patrol"); err != nil {
		t.Fatal(err)
	}

	wts, err := WorktreeList(ctx, globalDir, repoDir)
	if err != nil || len(wts) != 2 {
		t.Fatalf("WorktreeList() = (%+v, %v), want 2 entries", wts, err)
	}
	if !wts[0].IsMain || !wts[1].Managed || wts[1].Branch != "feat/enemy-ai" {
		t.Fatalf("unexpected worktree entries: %+v", wts)
	}

	clean, conflicts, stat, err := CheckMerge(ctx, repoDir, "HEAD", "feat/enemy-ai")
	if err != nil || !clean || len(conflicts) != 0 || !strings.Contains(stat, "enemy.gd") {
		t.Fatalf("CheckMerge() = (clean=%v, conflicts=%v, stat=%q, err=%v)", clean, conflicts, stat, err)
	}
	if _, err := MergeBranch(ctx, repoDir, "feat/enemy-ai"); err != nil {
		t.Fatalf("MergeBranch() error: %v", err)
	}

	// Refusing to remove main worktree; removing linked worktree succeeds.
	if err := WorktreeRemove(ctx, repoDir, repoDir, false); err == nil {
		t.Fatal("expected WorktreeRemove to refuse removing main worktree")
	}
	if err := WorktreeRemove(ctx, repoDir, wt.Path, false); err != nil {
		t.Fatalf("WorktreeRemove(linked) error: %v", err)
	}

	// Verify PullFF succeeds against remote.
	if _, err := Push(ctx, repoDir, "origin", "main"); err != nil {
		t.Fatalf("second Push() error: %v", err)
	}
	if _, err := PullFF(ctx, repoDir, "origin"); err != nil {
		t.Fatalf("PullFF() error: %v", err)
	}
}
