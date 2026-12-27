package sandbox

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/LukeKvamme/ovalcode/internal/config"
)

// ProvisioningSchemaVersion identifies the canonical fingerprint schema.
// Bump this when adding security- or lifecycle-relevant fields to ProvisioningIdentity.
const ProvisioningSchemaVersion = "v1"

// ErrProvisioningMismatch is returned when an existing persistent sandbox does not
// match the desired ProvisioningIdentity (or lacks a host-owned manifest).
// Callers must never silently delete the existing sandbox on this error; explicit
// user-initiated recreation is required.
var ErrProvisioningMismatch = errors.New("sandbox provisioning mismatch: explicit recreation required")

// FeatureSource identifies one trusted, host-owned kit mixin requested for a sandbox.
// SourcePath is never written into secret-free diffs or untrusted repo state.
type FeatureSource struct {
	Name        string
	Version     string
	SourcePath  string
	ContentHash string
	MarkerPath  string
	MarkerValue string
}

// FeatureIdentity is the canonical, secret-free identity of a FeatureSource.
type FeatureIdentity struct {
	Name        string `json:"name"`
	Version     string `json:"version,omitempty"`
	ContentHash string `json:"content_hash"`
}

// ProvisioningIdentity captures all security- and lifecycle-relevant desired state
// for a workspace sandbox.
type ProvisioningIdentity struct {
	SchemaVersion string            `json:"schema_version"`
	WorkspaceDir  string            `json:"workspace_dir"`
	Mode          Mode              `json:"mode"`
	Kit           string            `json:"kit"`
	Features      []FeatureIdentity `json:"features"`
	CPUs          int               `json:"cpus"`
	MemoryMiB     int               `json:"memory_mib"`
	NetworkPolicy string            `json:"network_policy"`
	AllowHosts    []string          `json:"allow_hosts"`
}

// ProvisioningManifest is stored in host-owned state (e.g. ~/.oval/sandboxes/<name>.json)
// to record the exact configuration used when a sandbox was created.
type ProvisioningManifest struct {
	DisplayName   string               `json:"display_name"`
	SandboxID     string               `json:"sandbox_id,omitempty"`
	Fingerprint   string               `json:"fingerprint"`
	Identity      ProvisioningIdentity `json:"identity"`
	Adapter       string               `json:"adapter"`
	ScopedRuleIDs []string             `json:"scoped_rule_ids,omitempty"`
	CreatedAt     time.Time            `json:"created_at"`
}

// ProvisioningMismatchError describes why an existing sandbox cannot be reused as-is.
type ProvisioningMismatchError struct {
	DisplayName string
	Legacy      bool
	Existing    *ProvisioningManifest
	Desired     ProvisioningIdentity
	DesiredHash string
	Differences []string
}

func (e *ProvisioningMismatchError) Unwrap() error {
	return ErrProvisioningMismatch
}

func (e *ProvisioningMismatchError) Error() string {
	var b strings.Builder
	if e.Legacy {
		fmt.Fprintf(&b, "sandbox %q has no host provisioning manifest (legacy sandbox with unknown configuration); explicit recreation required", e.DisplayName)
	} else {
		fmt.Fprintf(&b, "sandbox %q configuration mismatch; explicit recreation required", e.DisplayName)
	}
	for _, diff := range e.Differences {
		fmt.Fprintf(&b, "\n  - %s", diff)
	}
	if ws := strings.TrimSpace(e.Desired.WorkspaceDir); ws != "" {
		fmt.Fprintf(&b, "\nexisting sandbox was left untouched; run `oval --reset-sandbox -w %q`, press `R` on this worktree in `/git`, or run `/sandbox reset` when active", ws)
	} else {
		b.WriteString("\nexisting sandbox was left untouched; run `oval --reset-sandbox` or `/sandbox reset` to recreate it")
	}
	return b.String()
}

// CanonicalizeIdentity builds a normalized, deterministic ProvisioningIdentity from spec.
// Feature order is preserved because mixin layering order is significant; AllowHosts are
// lowercased, trimmed, deduplicated, and sorted because host allowlists are order-independent.
func CanonicalizeIdentity(spec Spec) (ProvisioningIdentity, error) {
	ws := strings.TrimSpace(spec.WorkspaceDir)
	if ws == "" {
		return ProvisioningIdentity{}, errors.New("sandbox: WorkspaceDir is required for provisioning identity")
	}
	absWS, err := filepath.Abs(ws)
	if err != nil {
		return ProvisioningIdentity{}, fmt.Errorf("sandbox: resolve workspace path: %w", err)
	}

	schemaVer := strings.TrimSpace(spec.AdapterVersion)
	if schemaVer == "" {
		schemaVer = ProvisioningSchemaVersion
	}

	mode := spec.Mode
	if mode == "" {
		mode = ModeDirect
	}

	kit := strings.TrimSpace(spec.Kit)
	if kit == "" {
		kit = config.DefaultKit
	}

	features := make([]FeatureIdentity, 0, len(spec.Features))
	for _, f := range spec.Features {
		name := strings.TrimSpace(f.Name)
		if name == "" {
			return ProvisioningIdentity{}, errors.New("sandbox: feature name must not be empty")
		}
		features = append(features, FeatureIdentity{
			Name:        name,
			Version:     strings.TrimSpace(f.Version),
			ContentHash: strings.TrimSpace(f.ContentHash),
		})
	}

	cpus := spec.CPUs
	if cpus < 0 {
		cpus = 0
	}
	mem := spec.MemoryMiB
	if mem < 0 {
		mem = 0
	}

	netPolicy := strings.TrimSpace(spec.Network.DefaultPolicy)
	if netPolicy == "" {
		netPolicy = config.NetworkPolicyDenyAll
	}

	allowHosts := normalizeAllowHosts(spec.Network.AllowHosts)

	return ProvisioningIdentity{
		SchemaVersion: schemaVer,
		WorkspaceDir:  filepath.Clean(absWS),
		Mode:          mode,
		Kit:           kit,
		Features:      features,
		CPUs:          cpus,
		MemoryMiB:     mem,
		NetworkPolicy: netPolicy,
		AllowHosts:    allowHosts,
	}, nil
}

// Fingerprint returns a deterministic "sha256:<hex>" digest of the canonical identity.
func (id ProvisioningIdentity) Fingerprint() (string, error) {
	// Defensive copy ensuring empty slices marshal as [] rather than null.
	norm := id
	if norm.Features == nil {
		norm.Features = []FeatureIdentity{}
	}
	if norm.AllowHosts == nil {
		norm.AllowHosts = []string{}
	}
	raw, err := json.Marshal(norm)
	if err != nil {
		return "", fmt.Errorf("sandbox: marshal provisioning identity: %w", err)
	}
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

func normalizeAllowHosts(hosts []string) []string {
	seen := make(map[string]struct{}, len(hosts))
	out := make([]string, 0, len(hosts))
	for _, h := range hosts {
		h = strings.ToLower(strings.TrimSpace(h))
		if h == "" {
			continue
		}
		if _, ok := seen[h]; ok {
			continue
		}
		seen[h] = struct{}{}
		out = append(out, h)
	}
	slices.Sort(out)
	return out
}

// DiffIdentities returns human-readable, secret-free descriptions of all differences
// between existing and desired provisioning identities.
func DiffIdentities(existing, desired ProvisioningIdentity) []string {
	var diffs []string
	if existing.SchemaVersion != desired.SchemaVersion {
		diffs = append(diffs, fmt.Sprintf("schema_version: %q -> %q", existing.SchemaVersion, desired.SchemaVersion))
	}
	if existing.WorkspaceDir != desired.WorkspaceDir {
		diffs = append(diffs, fmt.Sprintf("workspace: %q -> %q", existing.WorkspaceDir, desired.WorkspaceDir))
	}
	if existing.Mode != desired.Mode {
		diffs = append(diffs, fmt.Sprintf("mode: %q -> %q", existing.Mode, desired.Mode))
	}
	if existing.Kit != desired.Kit {
		diffs = append(diffs, fmt.Sprintf("kit: %q -> %q", existing.Kit, desired.Kit))
	}
	if !slices.Equal(existing.Features, desired.Features) {
		diffs = append(diffs, fmt.Sprintf("features: %s -> %s", formatFeatureList(existing.Features), formatFeatureList(desired.Features)))
	}
	if existing.CPUs != desired.CPUs {
		diffs = append(diffs, fmt.Sprintf("cpus: %d -> %d", existing.CPUs, desired.CPUs))
	}
	if existing.MemoryMiB != desired.MemoryMiB {
		diffs = append(diffs, fmt.Sprintf("memory_mib: %d -> %d", existing.MemoryMiB, desired.MemoryMiB))
	}
	if existing.NetworkPolicy != desired.NetworkPolicy {
		diffs = append(diffs, fmt.Sprintf("network.default_policy: %q -> %q", existing.NetworkPolicy, desired.NetworkPolicy))
	}
	if !slices.Equal(existing.AllowHosts, desired.AllowHosts) {
		diffs = append(diffs, fmt.Sprintf("network.allow_hosts: [%s] -> [%s]", strings.Join(existing.AllowHosts, ", "), strings.Join(desired.AllowHosts, ", ")))
	}
	return diffs
}

func formatFeatureList(features []FeatureIdentity) string {
	if len(features) == 0 {
		return "none"
	}
	parts := make([]string, 0, len(features))
	for _, f := range features {
		s := f.Name
		if f.Version != "" {
			s += "@" + f.Version
		}
		if f.ContentHash != "" {
			short := f.ContentHash
			if len(short) > 12 {
				short = short[:12]
			}
			s += "(" + short + ")"
		}
		parts = append(parts, s)
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

// CompareManifest checks whether an existing sandbox's manifest matches desired.
// If manifest is nil (a legacy sandbox with no host manifest), it returns a
// conservative *ProvisioningMismatchError rather than assuming a match.
func CompareManifest(displayName string, manifest *ProvisioningManifest, desired ProvisioningIdentity) error {
	desiredFP, err := desired.Fingerprint()
	if err != nil {
		return err
	}
	if manifest == nil {
		diffs := []string{
			"manifest: none (legacy sandbox; provisioned kit/features/resources/network are unknown)",
			fmt.Sprintf("desired: kit=%q features=%s mode=%q cpus=%d memory_mib=%d network=%q allow_hosts=[%s]",
				desired.Kit, formatFeatureList(desired.Features), desired.Mode, desired.CPUs, desired.MemoryMiB,
				desired.NetworkPolicy, strings.Join(desired.AllowHosts, ", ")),
		}
		return &ProvisioningMismatchError{
			DisplayName: displayName,
			Legacy:      true,
			Desired:     desired,
			DesiredHash: desiredFP,
			Differences: diffs,
		}
	}
	if manifest.Fingerprint == desiredFP {
		return nil
	}
	diffs := DiffIdentities(manifest.Identity, desired)
	if len(diffs) == 0 {
		diffs = []string{fmt.Sprintf("fingerprint: %s -> %s", manifest.Fingerprint, desiredFP)}
	}
	return &ProvisioningMismatchError{
		DisplayName: displayName,
		Existing:    manifest,
		Desired:     desired,
		DesiredHash: desiredFP,
		Differences: diffs,
	}
}

// ManifestStore persists ProvisioningManifest files in a host-owned directory.
type ManifestStore struct {
	dir string
}

// NewManifestStore creates a store backed by dir (typically ~/.oval/sandboxes).
func NewManifestStore(dir string) *ManifestStore {
	return &ManifestStore{dir: strings.TrimSpace(dir)}
}

func (s *ManifestStore) manifestPath(displayName string) (string, error) {
	if s == nil || s.dir == "" {
		return "", errors.New("sandbox: manifest store directory is not configured")
	}
	name := strings.TrimSpace(displayName)
	if name == "" || strings.ContainsAny(name, `/\`) || name == "." || name == ".." || strings.Contains(name, "..") {
		return "", fmt.Errorf("sandbox: invalid display name %q for manifest", displayName)
	}
	return filepath.Join(s.dir, name+".json"), nil
}

// Load reads the manifest for displayName. Returns (nil, nil) if no manifest exists.
func (s *ManifestStore) Load(displayName string) (*ProvisioningManifest, error) {
	path, err := s.manifestPath(displayName)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("sandbox: read manifest %q: %w", displayName, err)
	}
	var m ProvisioningManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("sandbox: parse manifest %q: %w", displayName, err)
	}
	return &m, nil
}

// Save atomically writes manifest with mode 0600 inside the host-owned store directory.
func (s *ManifestStore) Save(m *ProvisioningManifest) error {
	if m == nil {
		return errors.New("sandbox: manifest must not be nil")
	}
	path, err := s.manifestPath(m.DisplayName)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return fmt.Errorf("sandbox: create manifest dir: %w", err)
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return fmt.Errorf("sandbox: marshal manifest: %w", err)
	}
	raw = append(raw, '\n')

	tmp, err := os.CreateTemp(s.dir, ".manifest-*.tmp")
	if err != nil {
		return fmt.Errorf("sandbox: create temp manifest: %w", err)
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("sandbox: write temp manifest: %w", err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("sandbox: chmod temp manifest: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("sandbox: close temp manifest: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("sandbox: install manifest: %w", err)
	}
	return nil
}

// Delete removes the manifest for displayName if it exists.
func (s *ManifestStore) Delete(displayName string) error {
	path, err := s.manifestPath(displayName)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("sandbox: remove manifest %q: %w", displayName, err)
	}
	return nil
}
