package sandbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMaterializeBuiltinGoFeature(t *testing.T) {
	kitsRoot := filepath.Join(t.TempDir(), "kits")
	ws := t.TempDir()

	sources, err := MaterializeFeatures(kitsRoot, []string{"go", "go"})
	if err != nil {
		t.Fatalf("MaterializeFeatures: %v", err)
	}
	if len(sources) != 1 {
		t.Fatalf("len(sources) = %d, want 1 (deduplicated)", len(sources))
	}
	src := sources[0]
	if src.Name != "go" || src.Version != goFeatureVersion || len(src.ContentHash) != 64 {
		t.Fatalf("unexpected FeatureSource: %+v", src)
	}
	if src.MarkerPath != goFeatureMarkerPath || src.MarkerValue != "go@"+goFeatureVersion {
		t.Fatalf("unexpected marker config: %+v", src)
	}

	// Must pass ValidateFeatureSources under kitsRoot and outside ws.
	if err := ValidateFeatureSources(sources, ws, kitsRoot); err != nil {
		t.Fatalf("ValidateFeatureSources failed: %v", err)
	}

	// Verify schema-v3 header and SHA-256 verification + build smoke test in files.
	yamlRaw, err := os.ReadFile(filepath.Join(src.SourcePath, "oval-go.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(yamlRaw), "# syntax=docker/sandbox-kit:3\n") {
		t.Fatalf("unexpected YAML header:\n%s", yamlRaw)
	}
	dfRaw, err := os.ReadFile(filepath.Join(src.SourcePath, "oval-go.dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	df := string(dfRaw)
	if !strings.Contains(df, goAMD64SHA256) || !strings.Contains(df, "sha256sum -c -") || !strings.Contains(df, "go version | grep -q") {
		t.Fatalf("dockerfile missing SHA-256 verification or build smoke test:\n%s", df)
	}

	// Stale file in feature dir is pruned on re-materialization so hash stays deterministic.
	stale := filepath.Join(src.SourcePath, "stale.txt")
	if err := os.WriteFile(stale, []byte("junk"), 0o600); err != nil {
		t.Fatal(err)
	}
	sources2, err := MaterializeFeatures(kitsRoot, []string{"go"})
	if err != nil {
		t.Fatal(err)
	}
	if sources2[0].ContentHash != src.ContentHash {
		t.Fatalf("hash drifted after pruning stale file: %q vs %q", sources2[0].ContentHash, src.ContentHash)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("expected stale file to be pruned")
	}

	// Unknown feature is rejected cleanly.
	if _, err := MaterializeFeatures(kitsRoot, []string{"unknown-lang"}); err == nil {
		t.Fatalf("expected error for unknown feature")
	}
}

func TestMaterializeAllBuiltinFeatures(t *testing.T) {
	kitsRoot := filepath.Join(t.TempDir(), "kits")
	ws := t.TempDir()

	builtins := BuiltinFeatures()
	if len(builtins) != 8 {
		t.Fatalf("expected 8 built-in features (go, c-toolchain, java, node, rust, python-uv, godot, agent-tools), got %d", len(builtins))
	}
	names := make([]string, 0, len(builtins))
	for _, f := range builtins {
		names = append(names, f.Name)
	}

	sources, err := MaterializeFeatures(kitsRoot, names)
	if err != nil {
		t.Fatalf("MaterializeFeatures(%v): %v", names, err)
	}
	if len(sources) != len(builtins) {
		t.Fatalf("len(sources) = %d, want %d", len(sources), len(builtins))
	}
	if err := ValidateFeatureSources(sources, ws, kitsRoot); err != nil {
		t.Fatalf("ValidateFeatureSources: %v", err)
	}
	for i, src := range sources {
		if src.Name != builtins[i].Name {
			t.Errorf("source[%d].Name = %q, want %q (order preserved)", i, src.Name, builtins[i].Name)
		}
		if len(src.ContentHash) != 64 {
			t.Errorf("source[%d] (%s) invalid ContentHash %q", i, src.Name, src.ContentHash)
		}
	}
}
