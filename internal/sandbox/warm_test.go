package sandbox

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestDetectWarmPlans(t *testing.T) {
	ws := t.TempDir()

	// Empty workspace returns no plans.
	plans, err := DetectWarmPlans(ws, "auto")
	if err != nil || len(plans) != 0 {
		t.Fatalf("DetectWarmPlans(empty) = (%+v, %v), want empty", plans, err)
	}

	// Unknown ecosystem rejected.
	if _, err := DetectWarmPlans(ws, "ruby"); err == nil {
		t.Fatalf("expected error for unsupported ecosystem")
	}

	// Populate multiple manifests and verify curated commands & hosts.
	for _, fname := range []string{"go.mod", "package-lock.json", "Cargo.toml", "uv.lock"} {
		if err := os.WriteFile(filepath.Join(ws, fname), []byte("# test\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	plans, err = DetectWarmPlans(ws, "auto")
	if err != nil {
		t.Fatal(err)
	}
	if len(plans) != 4 {
		t.Fatalf("len(plans) = %d, want 4", len(plans))
	}
	if plans[0].Ecosystem != "go" || plans[0].Command != "go" || !slices.Equal(plans[0].Args, []string{"mod", "download"}) {
		t.Errorf("unexpected go plan: %+v", plans[0])
	}
	if plans[1].Ecosystem != "node" || plans[1].Command != "npm" || !slices.Equal(plans[1].Args, []string{"ci", "--ignore-scripts"}) {
		t.Errorf("unexpected node plan: %+v", plans[1])
	}
	if plans[2].Ecosystem != "rust" || plans[2].Command != "cargo" || !slices.Equal(plans[2].Args, []string{"fetch"}) {
		t.Errorf("unexpected rust plan: %+v", plans[2])
	}
	if plans[3].Ecosystem != "python" || plans[3].Command != "uv" || !slices.Equal(plans[3].Args, []string{"sync", "--frozen", "--no-install-project"}) {
		t.Errorf("unexpected python plan: %+v", plans[3])
	}

	// Filtering to a single ecosystem returns only that plan.
	goOnly, err := DetectWarmPlans(ws, "go")
	if err != nil || len(goOnly) != 1 || goOnly[0].Ecosystem != "go" {
		t.Fatalf("DetectWarmPlans(go) = (%+v, %v), want [go]", goOnly, err)
	}
}

func TestAddTemporaryScopedAllowRulesPreservesPreExistingAndRevokesOnlyNew(t *testing.T) {
	ctx := context.Background()
	const sbxName = "ovalcode-warm-direct-11223344"

	runner := &fakeCLIRunner{
		rules: []sbxPolicyRule{
			defaultDenyRule(),
			{
				ID:           "user-permanent-go-proxy",
				Scope:        "sandbox:" + sbxName,
				AppliesTo:    "sandbox:" + sbxName,
				ResourceType: "network",
				Decision:     "allow",
				Resources:    []string{"proxy.golang.org"},
				Status:       "active",
				Actions:      []string{"net:connect:tcp"},
			},
		},
	}

	ids, opened, err := addTemporaryScopedAllowRules(ctx, runner, "sbx", sbxName, []string{"proxy.golang.org", "sum.golang.org"})
	if err != nil {
		t.Fatal(err)
	}
	// proxy.golang.org was already present, so only sum.golang.org should be added & tracked for revocation!
	if !slices.Equal(opened, []string{"sum.golang.org"}) {
		t.Fatalf("opened = %v, want [sum.golang.org]", opened)
	}
	if !slices.Equal(ids, []string{"rule-sum.golang.org"}) {
		t.Fatalf("ids = %v, want [rule-sum.golang.org]", ids)
	}

	if err := RevokeScopedNetworkRules(ctx, runner, "sbx", sbxName, ids); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(runner.rmCalls, []string{"rule-sum.golang.org"}) {
		t.Fatalf("rmCalls = %v, want only [rule-sum.golang.org] (preserving user-permanent-go-proxy)", runner.rmCalls)
	}
}
