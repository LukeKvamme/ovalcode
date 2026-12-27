package sandbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCanonicalizeIdentityNormalizationAndOrdering(t *testing.T) {
	ws := t.TempDir()

	idA, err := CanonicalizeIdentity(Spec{
		WorkspaceDir: ws + string(filepath.Separator) + ".",
		Kit:          "", // defaults to sbx/shell
		CPUs:         4,
		MemoryMiB:    8192,
		Network: NetworkSpec{
			DefaultPolicy: "", // defaults to deny_all
			AllowHosts:    []string{"  Proxy.Golang.org ", "go.dev", "proxy.golang.org", ""},
		},
		Features: []FeatureSource{
			{Name: "go", Version: "1.27.0", ContentHash: "aaa111"},
			{Name: "c-toolchain", Version: "14", ContentHash: "bbb222"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	idB, err := CanonicalizeIdentity(Spec{
		WorkspaceDir: ws,
		Mode:         ModeDirect,
		Kit:          "sbx/shell",
		CPUs:         4,
		MemoryMiB:    8192,
		Network: NetworkSpec{
			DefaultPolicy: "deny_all",
			AllowHosts:    []string{"go.dev", "proxy.golang.org"},
		},
		Features: []FeatureSource{
			{Name: "go", Version: "1.27.0", ContentHash: "aaa111"},
			{Name: "c-toolchain", Version: "14", ContentHash: "bbb222"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	fpA, err := idA.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	fpB, err := idB.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if fpA != fpB {
		t.Fatalf("normalized specs produced different fingerprints:\n  A=%s (%+v)\n  B=%s (%+v)", fpA, idA, fpB, idB)
	}
	if !strings.HasPrefix(fpA, "sha256:") || len(fpA) != len("sha256:")+64 {
		t.Fatalf("unexpected fingerprint format: %q", fpA)
	}

	// Feature order MUST be preserved and change the fingerprint.
	idSwapped, err := CanonicalizeIdentity(Spec{
		WorkspaceDir: ws,
		Mode:         ModeDirect,
		Kit:          "sbx/shell",
		CPUs:         4,
		MemoryMiB:    8192,
		Network: NetworkSpec{
			DefaultPolicy: "deny_all",
			AllowHosts:    []string{"go.dev", "proxy.golang.org"},
		},
		Features: []FeatureSource{
			{Name: "c-toolchain", Version: "14", ContentHash: "bbb222"},
			{Name: "go", Version: "1.27.0", ContentHash: "aaa111"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	fpSwapped, err := idSwapped.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if fpSwapped == fpA {
		t.Fatalf("swapped feature order must produce a different fingerprint")
	}
}

func TestManifestStoreRoundTripAndSecurity(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sandboxes")
	store := NewManifestStore(dir)

	// Missing manifest returns (nil, nil).
	m, err := store.Load("ovalcode-test-direct-12345678")
	if err != nil || m != nil {
		t.Fatalf("Load missing = (%+v, %v), want (nil, nil)", m, err)
	}

	// Reject path traversal in display name.
	if _, err := store.Load("../escape"); err == nil {
		t.Fatalf("expected error for path-traversal display name")
	}

	id, err := CanonicalizeIdentity(Spec{WorkspaceDir: t.TempDir(), CPUs: 2, MemoryMiB: 4096})
	if err != nil {
		t.Fatal(err)
	}
	fp, err := id.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}

	want := &ProvisioningManifest{
		DisplayName:   "ovalcode-test-direct-12345678",
		SandboxID:     "sbx-1",
		Fingerprint:   fp,
		Identity:      id,
		Adapter:       "sdk",
		ScopedRuleIDs: []string{"rule-1"},
		CreatedAt:     time.Now().UTC().Truncate(time.Second),
	}
	if err := store.Save(want); err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(filepath.Join(dir, want.DisplayName+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("manifest file mode = %o, want 0600", perm)
	}

	got, err := store.Load(want.DisplayName)
	if err != nil || got == nil {
		t.Fatalf("Load saved = (%+v, %v)", got, err)
	}
	if got.Fingerprint != want.Fingerprint || got.Adapter != "sdk" || len(got.ScopedRuleIDs) != 1 {
		t.Fatalf("loaded manifest mismatch: got=%+v want=%+v", got, want)
	}

	if err := store.Delete(want.DisplayName); err != nil {
		t.Fatal(err)
	}
	after, err := store.Load(want.DisplayName)
	if err != nil || after != nil {
		t.Fatalf("Load after Delete = (%+v, %v), want (nil, nil)", after, err)
	}

	// SDKProvider must refuse a manifest StateDir inside WorkspaceDir.
	ws := t.TempDir()
	sdkProv := &SDKProvider{}
	if _, err := sdkProv.manifestStoreFor(Spec{
		WorkspaceDir: ws,
		StateDir:     filepath.Join(ws, ".oval", "sandboxes"),
	}); err == nil {
		t.Fatalf("expected error when StateDir resides inside WorkspaceDir")
	}
}

func TestMockProviderProvisioningMatchMismatchAndLegacyRefusal(t *testing.T) {
	ctx := context.Background()
	ws := t.TempDir()

	t.Run("legacy sandbox without manifest is refused without deletion", func(t *testing.T) {
		p := NewMockProvider()
		legacy := p.SeedLegacyInstance(ws, ModeDirect)

		_, err := p.Ensure(ctx, Spec{WorkspaceDir: ws, Mode: ModeDirect})
		if !errors.Is(err, ErrProvisioningMismatch) {
			t.Fatalf("Ensure legacy err = %v, want ErrProvisioningMismatch", err)
		}
		var mm *ProvisioningMismatchError
		if !errors.As(err, &mm) || !mm.Legacy {
			t.Fatalf("expected ProvisioningMismatchError with Legacy=true, got %T (%v)", err, err)
		}
		if legacy.DeleteCalls != 0 || legacy.Status() != "stopped" {
			t.Fatalf("legacy sandbox was mutated/deleted: deleteCalls=%d status=%q", legacy.DeleteCalls, legacy.Status())
		}
		if p.CreateCount != 0 {
			t.Fatalf("CreateCount = %d, want 0", p.CreateCount)
		}
	})

	t.Run("config mismatch refuses reuse, reports diff, preserves existing sandbox, and allows explicit Reset", func(t *testing.T) {
		p := NewMockProvider()
		baseSpec := Spec{
			WorkspaceDir: ws,
			Mode:         ModeDirect,
			CPUs:         4,
			MemoryMiB:    8192,
			Network:      NetworkSpec{DefaultPolicy: "deny_all"},
		}
		inst1, err := p.Ensure(ctx, baseSpec)
		if err != nil {
			t.Fatal(err)
		}

		// Matching Ensure reuses the existing sandbox.
		inst2, err := p.Ensure(ctx, baseSpec)
		if err != nil || inst2.ID() != inst1.ID() || p.CreateCount != 1 {
			t.Fatalf("matching Ensure failed: id=%q want=%q creates=%d err=%v", inst2.ID(), inst1.ID(), p.CreateCount, err)
		}

		// Adding a feature causes mismatch refusal without deleting inst1.
		withGo := baseSpec
		withGo.Features = []FeatureSource{
			{Name: "go", Version: "1.27.0", ContentHash: "deadbeef1234567890"},
		}
		_, err = p.Ensure(ctx, withGo)
		if !errors.Is(err, ErrProvisioningMismatch) {
			t.Fatalf("Ensure mismatch err = %v, want ErrProvisioningMismatch", err)
		}
		msg := err.Error()
		if !strings.Contains(msg, "features: none -> [go@1.27.0(deadbeef1234)]") {
			t.Fatalf("mismatch error missing feature diff:\n%s", msg)
		}
		if !strings.Contains(msg, "explicit recreation required") {
			t.Fatalf("mismatch error missing explicit recreation guidance:\n%s", msg)
		}
		mockInst1 := inst1.(*MockInstance)
		if mockInst1.DeleteCalls != 0 || p.CreateCount != 1 {
			t.Fatalf("existing sandbox must not be deleted or recreated on mismatch: deleteCalls=%d creates=%d", mockInst1.DeleteCalls, p.CreateCount)
		}

		// Explicit Reset recreates with the new configuration and updates the manifest.
		inst3, err := p.Reset(ctx, withGo)
		if err != nil {
			t.Fatalf("Reset with new features failed: %v", err)
		}
		if p.ResetCount != 1 || p.CreateCount != 2 {
			t.Fatalf("Reset counts = (reset=%d, create=%d), want (1, 2)", p.ResetCount, p.CreateCount)
		}

		// Subsequent Ensure with the new spec now matches and reuses inst3.
		inst4, err := p.Ensure(ctx, withGo)
		if err != nil || inst4.ID() != inst3.ID() || p.CreateCount != 2 {
			t.Fatalf("post-Reset matching Ensure failed: id=%q want=%q creates=%d err=%v", inst4.ID(), inst3.ID(), p.CreateCount, err)
		}
	})
}
