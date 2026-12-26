package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestValidateFeatureSources(t *testing.T) {
	ws := t.TempDir()
	approvedRoot := t.TempDir()
	kitA := filepath.Join(approvedRoot, "go")
	kitB := filepath.Join(approvedRoot, "c-toolchain")
	if err := os.MkdirAll(kitA, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(kitB, 0o755); err != nil {
		t.Fatal(err)
	}

	// Valid host-owned sources under approvedRoot.
	if err := ValidateFeatureSources([]FeatureSource{
		{Name: "go", SourcePath: kitA},
		{Name: "c-toolchain", SourcePath: kitB},
	}, ws, approvedRoot); err != nil {
		t.Fatalf("expected valid sources, got %v", err)
	}

	// Duplicate feature name rejected.
	if err := ValidateFeatureSources([]FeatureSource{
		{Name: "go", SourcePath: kitA},
		{Name: "go", SourcePath: kitB},
	}, ws, approvedRoot); err == nil {
		t.Fatalf("expected error on duplicate feature name")
	}

	// Relative path rejected.
	if err := ValidateFeatureSources([]FeatureSource{
		{Name: "go", SourcePath: "./kits/go"},
	}, ws, approvedRoot); err == nil {
		t.Fatalf("expected error on relative SourcePath")
	}

	// Path inside workspace rejected (even when approvedRoot is empty).
	repoKit := filepath.Join(ws, ".oval", "kits", "evil")
	if err := os.MkdirAll(repoKit, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := ValidateFeatureSources([]FeatureSource{
		{Name: "evil", SourcePath: repoKit},
	}, ws, ""); err == nil {
		t.Fatalf("expected error on workspace-owned SourcePath")
	}

	// Symlink inside approvedRoot pointing outside approvedRoot rejected.
	outside := t.TempDir()
	escapeLink := filepath.Join(approvedRoot, "escape")
	if err := os.Symlink(outside, escapeLink); err != nil {
		t.Fatal(err)
	}
	if err := ValidateFeatureSources([]FeatureSource{
		{Name: "escape", SourcePath: escapeLink},
	}, ws, approvedRoot); err == nil {
		t.Fatalf("expected error on symlink escaping approvedRoot")
	}
}

func TestHashFeatureDirDeterminismAndSymlinkRejection(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.yaml"), []byte("schemaVersion: \"3\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "go.dockerfile"), []byte("FROM scratch\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	h1, err := HashFeatureDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	h2, err := HashFeatureDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if h1 != h2 || len(h1) != 64 {
		t.Fatalf("unexpected hashes: h1=%q h2=%q", h1, h2)
	}

	// Modifying content changes hash.
	if err := os.WriteFile(filepath.Join(dir, "go.dockerfile"), []byte("FROM scratch\n# v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	h3, err := HashFeatureDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if h3 == h1 {
		t.Fatalf("expected hash to change after file modification")
	}

	// Symlink inside feature dir is rejected.
	if err := os.Symlink("/etc/passwd", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := HashFeatureDir(dir); err == nil {
		t.Fatalf("expected HashFeatureDir to reject symlink")
	}
}

func TestBuildHybridCreateArgs(t *testing.T) {
	ws := t.TempDir()
	args, err := buildHybridCreateArgs(Spec{
		WorkspaceDir: ws,
		Mode:         ModeDirect,
		DisplayName:  "ovalcode-demo-direct-12345678",
		Kit:          "sbx/shell",
		CPUs:         4,
		MemoryMiB:    8192,
		Features: []FeatureSource{
			{Name: "go", SourcePath: "/opt/kits/go"},
			{Name: "c", SourcePath: "/opt/kits/c"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"--no-input", "create",
		"--name", "ovalcode-demo-direct-12345678",
		"--pull", "missing",
		"--no-progress",
		"--cpus", "4",
		"--memory", "8192m",
		"shell", ws,
		"--kit", "/opt/kits/go",
		"--kit", "/opt/kits/c",
	}
	if !slices.Equal(args, want) {
		t.Fatalf("args =\n  %q\nwant\n  %q", args, want)
	}

	if _, err := buildHybridCreateArgs(Spec{WorkspaceDir: ws, Mode: ModeClone}); err == nil {
		t.Fatalf("expected error for non-direct mode")
	}
}

func TestLimitedBufferTruncation(t *testing.T) {
	b := &limitedBuffer{max: 8}
	_, _ = b.Write([]byte("1234567890"))
	got := b.String()
	if !strings.HasPrefix(got, "12345678") || !strings.Contains(got, "truncated") {
		t.Fatalf("unexpected limitedBuffer output: %q", got)
	}
}

type fakeCLIRunner struct {
	rules       []sbxPolicyRule
	allowCalls  []string
	rmCalls     []string
	failOnHost  string
	nextRuleSeq int
}

func (f *fakeCLIRunner) Run(_ context.Context, _ string, args ...string) (string, string, error) {
	// Strip leading --no-input
	if len(args) > 0 && args[0] == "--no-input" {
		args = args[1:]
	}
	if len(args) >= 4 && args[0] == "policy" && args[1] == "ls" && args[3] == "--json" {
		raw, _ := json.Marshal(sbxPolicyList{Rules: f.rules})
		return string(raw), "", nil
	}
	if len(args) >= 6 && args[0] == "policy" && args[1] == "allow" && args[2] == "network" && args[3] == "--sandbox" {
		sbxName := args[4]
		host := args[5]
		f.allowCalls = append(f.allowCalls, host)
		if f.failOnHost == host {
			return "", "simulated allow failure", errors.New("exit status 1")
		}
		f.nextRuleSeq++
		f.rules = append(f.rules, sbxPolicyRule{
			ID:           "rule-" + host,
			Scope:        "sandbox:" + sbxName,
			AppliesTo:    "sandbox:" + sbxName,
			ResourceType: "network",
			Decision:     "allow",
			Resources:    []string{host},
			Status:       "active",
			Actions:      []string{"net:connect:tcp"},
		})
		return "", "", nil
	}
	if len(args) >= 7 && args[0] == "policy" && args[1] == "rm" && args[2] == "network" && args[3] == "--sandbox" && args[5] == "--id" {
		id := args[6]
		f.rmCalls = append(f.rmCalls, id)
		filtered := f.rules[:0]
		for _, r := range f.rules {
			if r.ID != id {
				filtered = append(filtered, r)
			}
		}
		f.rules = filtered
		return "", "", nil
	}
	return "", "unexpected command", errors.New("unexpected command")
}

func defaultDenyRule() sbxPolicyRule {
	return sbxPolicyRule{
		ID:           "default-deny-all",
		Scope:        "global",
		AppliesTo:    "all",
		ResourceType: "network",
		Decision:     "deny",
		Resources:    []string{"**"},
		Status:       "active",
		Actions:      []string{"net:connect:tcp", "net:connect:udp"},
	}
}

func TestReconcileAndRevokeScopedNetworkPolicy(t *testing.T) {
	ctx := context.Background()
	const sbxName = "ovalcode-test-direct-aabbccdd"

	t.Run("requires active global default-deny-all when configured deny_all", func(t *testing.T) {
		runner := &fakeCLIRunner{rules: []sbxPolicyRule{}}
		_, err := ReconcileScopedNetworkPolicy(ctx, runner, "sbx", sbxName, NetworkSpec{
			DefaultPolicy: "deny_all",
			AllowHosts:    []string{"proxy.golang.org"},
		})
		if err == nil || !strings.Contains(err.Error(), "default-deny-all") {
			t.Fatalf("expected default-deny-all error, got %v", err)
		}
	})

	t.Run("adds normalized hosts, captures exact IDs, and revokes only strictly scoped IDs", func(t *testing.T) {
		runner := &fakeCLIRunner{
			rules: []sbxPolicyRule{
				defaultDenyRule(),
				{
					ID:           "other-sandbox-rule",
					Scope:        "sandbox:someone-else",
					AppliesTo:    "sandbox:someone-else",
					ResourceType: "network",
					Decision:     "allow",
					Resources:    []string{"example.com"},
					Status:       "active",
					Actions:      []string{"net:connect:tcp"},
				},
			},
		}

		ids, err := ReconcileScopedNetworkPolicy(ctx, runner, "sbx", sbxName, NetworkSpec{
			DefaultPolicy: "deny_all",
			AllowHosts:    []string{"Proxy.Golang.org", "go.dev", "go.dev"},
		})
		if err != nil {
			t.Fatal(err)
		}
		wantIDs := []string{"rule-go.dev", "rule-proxy.golang.org"}
		if !slices.Equal(ids, wantIDs) {
			t.Fatalf("ids = %q, want %q", ids, wantIDs)
		}

		// Attempting to revoke our IDs plus global/other-sandbox IDs must ONLY revoke our scoped IDs.
		err = RevokeScopedNetworkRules(ctx, runner, "sbx", sbxName, []string{
			"rule-go.dev",
			"rule-proxy.golang.org",
			"default-deny-all",
			"other-sandbox-rule",
		})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(runner.rmCalls, wantIDs) {
			t.Fatalf("rmCalls = %q, want only %q", runner.rmCalls, wantIDs)
		}
	})

	t.Run("partial failure rolls back already-created rules by exact ID", func(t *testing.T) {
		runner := &fakeCLIRunner{
			rules:      []sbxPolicyRule{defaultDenyRule()},
			failOnHost: "proxy.golang.org",
		}
		_, err := ReconcileScopedNetworkPolicy(ctx, runner, "sbx", sbxName, NetworkSpec{
			DefaultPolicy: "deny_all",
			AllowHosts:    []string{"go.dev", "proxy.golang.org"},
		})
		if err == nil {
			t.Fatalf("expected error on second host")
		}
		if !slices.Equal(runner.rmCalls, []string{"rule-go.dev"}) {
			t.Fatalf("expected rollback of rule-go.dev, got rmCalls=%q", runner.rmCalls)
		}
	})
}

func TestVerifyFeatureMarkersAndApprovalGate(t *testing.T) {
	ctx := context.Background()
	ws := t.TempDir()
	markerFile := filepath.Join(ws, "marker.txt")
	if err := os.WriteFile(markerFile, []byte("go-1.27.0-ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	p := NewMockProvider()
	inst, err := p.Ensure(ctx, Spec{WorkspaceDir: ws, Mode: ModeDirect})
	if err != nil {
		t.Fatal(err)
	}

	if err := verifyFeatureMarkers(ctx, inst, []FeatureSource{
		{Name: "go", MarkerPath: markerFile, MarkerValue: "go-1.27.0-ok"},
	}); err != nil {
		t.Fatalf("expected marker verification to pass, got %v", err)
	}

	if err := verifyFeatureMarkers(ctx, inst, []FeatureSource{
		{Name: "go", MarkerPath: markerFile, MarkerValue: "wrong-value"},
	}); err == nil {
		t.Fatalf("expected marker mismatch error")
	}

	// SDKProvider.ensureHybrid refuses when AllowHybridCreate is false.
	sdkProv := &SDKProvider{}
	_, err = sdkProv.ensureHybrid(ctx, Spec{
		WorkspaceDir:      ws,
		AllowHybridCreate: false,
		Features:          []FeatureSource{{Name: "go", SourcePath: ws}},
	}, ProvisioningIdentity{}, "sha256:test", nil)
	if !errors.Is(err, ErrHybridCreateNotApproved) {
		t.Fatalf("expected ErrHybridCreateNotApproved, got %v", err)
	}
}
