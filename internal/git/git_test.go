package git

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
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
