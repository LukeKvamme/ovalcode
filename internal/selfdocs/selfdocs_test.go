package selfdocs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSyncListReadSearchAndSecurityJail(t *testing.T) {
	globalDir := t.TempDir()

	// 1. First Sync writes all embedded Markdown docs.
	updated, err := Sync(globalDir)
	if err != nil {
		t.Fatalf("Sync() error: %v", err)
	}
	if len(updated) < 7 {
		t.Fatalf("expected >=7 synced docs, got %d: %v", len(updated), updated)
	}

	// 2. Second Sync is a fast no-op.
	updated2, err := Sync(globalDir)
	if err != nil {
		t.Fatalf("second Sync() error: %v", err)
	}
	if len(updated2) != 0 {
		t.Fatalf("expected 0 updated docs on second Sync, got %v", updated2)
	}

	// 3. User-added custom .md note is preserved across Sync and readable!
	customNote := filepath.Join(Dir(globalDir), "MY_NOTES.md")
	if err := os.WriteFile(customNote, []byte("# My Notes\nCustom workflow details.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Sync(globalDir); err != nil {
		t.Fatalf("Sync() with custom note error: %v", err)
	}
	if _, err := os.Stat(customNote); err != nil {
		t.Fatalf("expected custom note preserved after Sync: %v", err)
	}

	// 4. Stale managed file listed in manifest gets pruned on Sync.
	stalePath := filepath.Join(Dir(globalDir), "OLD_REMOVED.md")
	if err := os.WriteFile(stalePath, []byte("# Old"), 0o644); err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(Dir(globalDir), manifestName)
	if err := os.WriteFile(manifestPath, []byte(`{"files":["OLD_REMOVED.md"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Sync(globalDir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stalePath); !os.IsNotExist(err) {
		t.Fatalf("expected stale managed doc OLD_REMOVED.md to be pruned")
	}

	// 5. List includes core embedded docs + custom note.
	docs, err := List(globalDir)
	if err != nil {
		t.Fatal(err)
	}
	foundGit := false
	foundCustom := false
	for _, d := range docs {
		if d.Name == "GIT_DESIGN.md" && d.Title != "" {
			foundGit = true
		}
		if d.Name == "MY_NOTES.md" {
			foundCustom = true
		}
	}
	if !foundGit || !foundCustom {
		t.Fatalf("expected GIT_DESIGN.md and MY_NOTES.md in List(): %+v", docs)
	}

	// 6. Read supports aliases and pagination.
	page1, err := Read(globalDir, "git", 1, 10)
	if err != nil {
		t.Fatalf("Read(git) error: %v", err)
	}
	if !strings.Contains(page1, "GIT_DESIGN.md") || !strings.Contains(page1, "offset=11") {
		t.Fatalf("unexpected paginated Read output:\n%s", page1)
	}

	// 7. Search finds cross-doc keywords.
	hits, err := Search(globalDir, "approved_tools", 10)
	if err != nil {
		t.Fatalf("Search() error: %v", err)
	}
	if !strings.Contains(hits, "GIT_DESIGN.md:") {
		t.Fatalf("expected Search('approved_tools') to hit GIT_DESIGN.md:\n%s", hits)
	}

	// 8. SECURITY: Path traversal & symlink escapes MUST be rejected!
	secretFile := filepath.Join(globalDir, "settings.json")
	if err := os.WriteFile(secretFile, []byte(`{"api_key":"TOP-SECRET"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"../settings.json", "/etc/passwd", "..\\settings.json", "settings.json"} {
		if _, err := Read(globalDir, bad, 1, 10); err == nil {
			t.Fatalf("SECURITY FAILURE: Read(%q) succeeded!", bad)
		}
	}
	evilLink := filepath.Join(Dir(globalDir), "escape.md")
	if err := os.Symlink(secretFile, evilLink); err == nil {
		if _, err := Read(globalDir, "escape.md", 1, 10); err == nil {
			t.Fatalf("SECURITY FAILURE: Read('escape.md') followed symlink outside documentation/!")
		}
	}
}
