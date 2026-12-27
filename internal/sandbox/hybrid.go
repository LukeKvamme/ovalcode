package sandbox

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/LukeKvamme/ovalcode/internal/config"
	dockersbx "github.com/docker/sandbox-sdk/go"
)

const (
	// maxCLIOutputBytes caps captured stdout/stderr per stream from external sbx CLI invocations.
	maxCLIOutputBytes = 64 * 1024
	// hybridCleanupTimeout bounds fresh-context cleanup after failure or cancellation.
	hybridCleanupTimeout = 45 * time.Second
)

// ErrHybridCreateNotApproved is returned when a spec requests custom kit features
// without explicit user initiation (AllowHybridCreate == false).
var ErrHybridCreateNotApproved = errors.New("sandbox: creating a sandbox with custom features requires explicit user initiation")

// cliRunner abstracts external CLI execution (e.g. sbx) for deterministic unit testing.
type cliRunner interface {
	Run(ctx context.Context, name string, args ...string) (stdout, stderr string, err error)
}

type execCLIRunner struct{}

func (execCLIRunner) Run(ctx context.Context, name string, args ...string) (string, string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	stdout := &limitedBuffer{max: maxCLIOutputBytes}
	stderr := &limitedBuffer{max: maxCLIOutputBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

type limitedBuffer struct {
	buf       bytes.Buffer
	max       int
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.max <= 0 {
		return len(p), nil
	}
	rem := b.max - b.buf.Len()
	if rem <= 0 {
		b.truncated = true
		return len(p), nil
	}
	if len(p) > rem {
		_, _ = b.buf.Write(p[:rem])
		b.truncated = true
		return len(p), nil
	}
	_, _ = b.buf.Write(p)
	return len(p), nil
}

func (b *limitedBuffer) String() string {
	s := b.buf.String()
	if b.truncated {
		return s + "\n... [output truncated]"
	}
	return s
}

// ValidateFeatureSources verifies that every requested feature points to a trusted,
// host-owned directory outside workspaceDir (and inside approvedRoot when set) without
// symlink escapes or relative path traversal.
func ValidateFeatureSources(features []FeatureSource, workspaceDir, approvedRoot string) error {
	var absWS string
	if strings.TrimSpace(workspaceDir) != "" {
		var err error
		absWS, err = filepath.Abs(workspaceDir)
		if err != nil {
			return fmt.Errorf("sandbox: resolve workspace path: %w", err)
		}
		if resolved, err := filepath.EvalSymlinks(absWS); err == nil {
			absWS = resolved
		}
	}

	var absRoot string
	if strings.TrimSpace(approvedRoot) != "" {
		var err error
		absRoot, err = filepath.Abs(approvedRoot)
		if err != nil {
			return fmt.Errorf("sandbox: resolve approved kit root: %w", err)
		}
		resolved, err := filepath.EvalSymlinks(absRoot)
		if err != nil {
			return fmt.Errorf("sandbox: approved kit root %q is not accessible: %w", approvedRoot, err)
		}
		absRoot = resolved
	}

	seen := make(map[string]struct{}, len(features))
	for i, f := range features {
		name := strings.TrimSpace(f.Name)
		if name == "" {
			return fmt.Errorf("sandbox: feature[%d] name must not be empty", i)
		}
		if _, dup := seen[name]; dup {
			return fmt.Errorf("sandbox: duplicate feature %q", name)
		}
		seen[name] = struct{}{}

		rawPath := strings.TrimSpace(f.SourcePath)
		if rawPath == "" {
			return fmt.Errorf("sandbox: feature %q has empty SourcePath", name)
		}
		if !filepath.IsAbs(rawPath) {
			return fmt.Errorf("sandbox: feature %q SourcePath %q must be an absolute host-owned path", name, rawPath)
		}
		if strings.Contains(rawPath, "..") {
			return fmt.Errorf("sandbox: feature %q SourcePath %q must not contain '..'", name, rawPath)
		}

		resolved, err := filepath.EvalSymlinks(rawPath)
		if err != nil {
			return fmt.Errorf("sandbox: feature %q SourcePath %q: %w", name, rawPath, err)
		}
		info, err := os.Stat(resolved)
		if err != nil {
			return fmt.Errorf("sandbox: feature %q stat %q: %w", name, resolved, err)
		}
		if !info.IsDir() {
			return fmt.Errorf("sandbox: feature %q SourcePath %q must be a directory", name, resolved)
		}

		if absWS != "" && isPathWithin(resolved, absWS) {
			return fmt.Errorf("sandbox: feature %q SourcePath %q must not reside inside repository workspace %q", name, resolved, absWS)
		}
		if absRoot != "" && !isPathWithin(resolved, absRoot) {
			return fmt.Errorf("sandbox: feature %q SourcePath %q escapes approved root %q", name, resolved, absRoot)
		}
	}
	return nil
}

func isPathWithin(path, parent string) bool {
	rel, err := filepath.Rel(parent, path)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// HashFeatureDir computes a deterministic SHA-256 hex digest over all regular files
// inside dir in sorted relative-path order. Symlinks are rejected so kit content
// cannot reference host files outside the approved feature directory.
func HashFeatureDir(dir string) (string, error) {
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", fmt.Errorf("sandbox: resolve feature dir %q: %w", dir, err)
	}
	var relFiles []string
	err = filepath.WalkDir(resolved, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("sandbox: symlinks are not allowed inside feature source %q (%s)", dir, p)
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("sandbox: unsupported non-regular file in feature source %q (%s)", dir, p)
		}
		rel, err := filepath.Rel(resolved, p)
		if err != nil {
			return err
		}
		relFiles = append(relFiles, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return "", err
	}
	if len(relFiles) == 0 {
		return "", fmt.Errorf("sandbox: feature source %q contains no files", dir)
	}
	slices.Sort(relFiles)

	h := sha256.New()
	for _, rel := range relFiles {
		data, err := os.ReadFile(filepath.Join(resolved, filepath.FromSlash(rel)))
		if err != nil {
			return "", fmt.Errorf("sandbox: read feature file %q: %w", rel, err)
		}
		_, _ = fmt.Fprintf(h, "file:%s\nlen:%d\n", rel, len(data))
		_, _ = h.Write(data)
		_, _ = h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// buildHybridCreateArgs constructs the exact `sbx` CLI arguments for hybrid creation.
func buildHybridCreateArgs(spec Spec) ([]string, error) {
	if spec.Mode != "" && spec.Mode != ModeDirect {
		return nil, fmt.Errorf("sandbox: hybrid creation currently supports only direct mode (got %q)", spec.Mode)
	}
	absWS, err := filepath.Abs(strings.TrimSpace(spec.WorkspaceDir))
	if err != nil || strings.TrimSpace(spec.WorkspaceDir) == "" {
		return nil, errors.New("sandbox: WorkspaceDir is required for hybrid creation")
	}
	name := strings.TrimSpace(spec.DisplayName)
	if name == "" {
		name = DisplayName(absWS, ModeDirect)
	}

	workload := strings.TrimSpace(spec.Kit)
	if workload == "" || workload == config.DefaultKit {
		workload = "shell"
	}

	args := []string{
		"--no-input",
		"create",
		"--name", name,
		"--pull", "missing",
		"--no-progress",
	}
	if spec.CPUs > 0 {
		args = append(args, "--cpus", strconv.Itoa(spec.CPUs))
	}
	if spec.MemoryMiB > 0 {
		args = append(args, "--memory", fmt.Sprintf("%dm", spec.MemoryMiB))
	}
	args = append(args, workload, absWS)
	for _, f := range spec.Features {
		args = append(args, "--kit", f.SourcePath)
	}
	return args, nil
}

// sbxPolicyList mirrors the structured JSON output of `sbx policy ls <NAME> --json`.
type sbxPolicyList struct {
	Rules []sbxPolicyRule `json:"rules"`
}

type sbxPolicyRule struct {
	ID           string   `json:"id"`
	Scope        string   `json:"scope"`
	AppliesTo    string   `json:"applies_to"`
	ResourceType string   `json:"resource_type"`
	Decision     string   `json:"decision"`
	Resources    []string `json:"resources"`
	Status       string   `json:"status"`
	Actions      []string `json:"actions"`
}

func parseSBXPolicyList(raw string) (*sbxPolicyList, error) {
	var doc sbxPolicyList
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		return nil, fmt.Errorf("sandbox: parse sbx policy JSON: %w", err)
	}
	if doc.Rules == nil {
		return nil, errors.New("sandbox: sbx policy JSON missing rules array")
	}
	return &doc, nil
}

func hasGlobalDefaultDenyAll(rules []sbxPolicyRule) bool {
	for _, r := range rules {
		if r.ID == "default-deny-all" &&
			r.Scope == "global" &&
			r.AppliesTo == "all" &&
			r.ResourceType == "network" &&
			r.Decision == "deny" &&
			r.Status == "active" &&
			slices.Contains(r.Resources, "**") &&
			slices.Contains(r.Actions, "net:connect:tcp") &&
			slices.Contains(r.Actions, "net:connect:udp") {
			return true
		}
	}
	return false
}

func findScopedAllowRuleID(rules []sbxPolicyRule, displayName, host string) (string, bool) {
	scoped := "sandbox:" + displayName
	for _, r := range rules {
		if r.Scope == scoped &&
			r.AppliesTo == scoped &&
			r.ResourceType == "network" &&
			r.Decision == "allow" &&
			r.Status == "active" &&
			slices.Contains(r.Resources, host) &&
			slices.Contains(r.Actions, "net:connect:tcp") &&
			strings.TrimSpace(r.ID) != "" {
			return r.ID, true
		}
	}
	return "", false
}

// ReconcileScopedNetworkPolicy inspects `sbx policy ls <name> --json` and applies
// sandbox-scoped TCP allow rules for each normalized allow host, returning the exact
// rule IDs owned by this operation. On partial failure, it revokes any rules added
// during this call using a fresh cleanup context.
func ReconcileScopedNetworkPolicy(ctx context.Context, runner cliRunner, sbxBin, displayName string, netSpec NetworkSpec) ([]string, error) {
	defaultPolicy := strings.TrimSpace(netSpec.DefaultPolicy)
	if defaultPolicy == "" {
		defaultPolicy = config.NetworkPolicyDenyAll
	}
	hosts := normalizeAllowHosts(netSpec.AllowHosts)

	// Always inspect baseline policy JSON so we verify default-deny-all when configured.
	stdout, stderr, err := runner.Run(ctx, sbxBin, "--no-input", "policy", "ls", displayName, "--json")
	if err != nil {
		return nil, fmt.Errorf("sandbox: inspect scoped policy for %q: %w (stderr: %s)", displayName, err, strings.TrimSpace(stderr))
	}
	doc, err := parseSBXPolicyList(stdout)
	if err != nil {
		return nil, err
	}
	if defaultPolicy == config.NetworkPolicyDenyAll && !hasGlobalDefaultDenyAll(doc.Rules) {
		return nil, fmt.Errorf("sandbox: expected active global default-deny-all fallback for %q before applying scoped rules", displayName)
	}
	if len(hosts) == 0 {
		return nil, nil
	}

	var createdIDs []string
	rollback := func() {
		if len(createdIDs) == 0 {
			return
		}
		cleanCtx, cancel := context.WithTimeout(context.Background(), hybridCleanupTimeout)
		defer cancel()
		_ = RevokeScopedNetworkRules(cleanCtx, runner, sbxBin, displayName, createdIDs)
	}

	for _, host := range hosts {
		if existingID, ok := findScopedAllowRuleID(doc.Rules, displayName, host); ok {
			createdIDs = append(createdIDs, existingID)
			continue
		}
		_, allowStderr, err := runner.Run(ctx, sbxBin, "--no-input", "policy", "allow", "network", "--sandbox", displayName, host)
		if err != nil {
			rollback()
			return nil, fmt.Errorf("sandbox: add scoped network allow rule %q for %q: %w (stderr: %s)", host, displayName, err, strings.TrimSpace(allowStderr))
		}
		afterOut, afterErr, err := runner.Run(ctx, sbxBin, "--no-input", "policy", "ls", displayName, "--json")
		if err != nil {
			rollback()
			return nil, fmt.Errorf("sandbox: verify scoped network allow rule %q for %q: %w (stderr: %s)", host, displayName, err, strings.TrimSpace(afterErr))
		}
		doc, err = parseSBXPolicyList(afterOut)
		if err != nil {
			rollback()
			return nil, err
		}
		id, ok := findScopedAllowRuleID(doc.Rules, displayName, host)
		if !ok {
			rollback()
			return nil, fmt.Errorf("sandbox: added scoped allow rule for %q on %q was not observed in structured policy JSON", host, displayName)
		}
		createdIDs = append(createdIDs, id)
	}
	return createdIDs, nil
}

// RevokeScopedNetworkRules removes only exact rule IDs after revalidating in structured
// JSON that each ID still belongs strictly to sandbox:<displayName>.
func RevokeScopedNetworkRules(ctx context.Context, runner cliRunner, sbxBin, displayName string, ruleIDs []string) error {
	if len(ruleIDs) == 0 {
		return nil
	}
	stdout, stderr, err := runner.Run(ctx, sbxBin, "--no-input", "policy", "ls", displayName, "--json")
	if err != nil {
		return fmt.Errorf("sandbox: list scoped rules for %q before revoke: %w (stderr: %s)", displayName, err, strings.TrimSpace(stderr))
	}
	doc, err := parseSBXPolicyList(stdout)
	if err != nil {
		return err
	}

	scoped := "sandbox:" + displayName
	validIDs := make(map[string]struct{}, len(doc.Rules))
	for _, r := range doc.Rules {
		if r.Scope == scoped && r.AppliesTo == scoped && r.ResourceType == "network" && strings.TrimSpace(r.ID) != "" {
			validIDs[r.ID] = struct{}{}
		}
	}

	var errs []error
	for _, id := range ruleIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, ok := validIDs[id]; !ok {
			continue // Already absent or no longer matches this sandbox's scope.
		}
		_, rmStderr, err := runner.Run(ctx, sbxBin, "--no-input", "policy", "rm", "network", "--sandbox", displayName, "--id", id, "--force")
		if err != nil {
			errs = append(errs, fmt.Errorf("revoke rule %q on %q: %w (stderr: %s)", id, displayName, err, strings.TrimSpace(rmStderr)))
		}
	}
	return errors.Join(errs...)
}

// verifyFeatureMarkers checks inside the running sandbox that every feature with a
// declared MarkerPath contains the exact expected MarkerValue.
func verifyFeatureMarkers(ctx context.Context, inst Instance, features []FeatureSource) error {
	for _, f := range features {
		if strings.TrimSpace(f.MarkerPath) == "" {
			continue
		}
		res, err := inst.Exec(ctx, ExecRequest{
			Command: "cat",
			Args:    []string{f.MarkerPath},
			Dir:     "/",
			Timeout: 15 * time.Second,
		})
		if err != nil {
			return fmt.Errorf("sandbox: verify feature %q marker %s: %w", f.Name, f.MarkerPath, err)
		}
		if res.ExitCode != 0 {
			return fmt.Errorf("sandbox: verify feature %q marker %s failed (exit %d): %s", f.Name, f.MarkerPath, res.ExitCode, strings.TrimSpace(res.Stderr))
		}
		got := strings.TrimSpace(res.Stdout)
		want := strings.TrimSpace(f.MarkerValue)
		if want != "" && got != want {
			return fmt.Errorf("sandbox: feature %q marker %s = %q, want %q", f.Name, f.MarkerPath, got, want)
		}
	}
	return nil
}

// ensureHybrid creates a sandbox with trusted local kit mixins via `sbx create`,
// attaches with the Go SDK by exact display name, verifies workspace and feature
// markers, reconciles sandbox-scoped network rules, and persists the host manifest.
func (p *SDKProvider) ensureHybrid(ctx context.Context, spec Spec, desiredID ProvisioningIdentity, desiredFP string, store *ManifestStore) (Instance, error) {
	if !spec.AllowHybridCreate {
		return nil, ErrHybridCreateNotApproved
	}
	if err := ValidateFeatureSources(spec.Features, spec.WorkspaceDir, p.approvedKitRoot); err != nil {
		return nil, err
	}
	args, err := buildHybridCreateArgs(spec)
	if err != nil {
		return nil, err
	}

	sbxBin := p.sbxBinPath()
	runner := p.cliRunner()

	// Create via CLI. If creation returns an error, outcome is ambiguous; never auto-delete.
	_, stderr, err := runner.Run(ctx, sbxBin, args...)
	if err != nil {
		return nil, fmt.Errorf("sandbox: hybrid CLI create failed for %q (automatic deletion disabled; inspect with `sbx ls`): %w (stderr: %s)",
			spec.DisplayName, err, strings.TrimSpace(stderr))
	}

	// From this point on, sbx create reported success for spec.DisplayName.
	// Any failure in attach, marker verification, or policy reconciliation cleans up
	// ONLY resources proven to belong to this operation using a fresh context.
	var (
		attachedBox    *dockersbx.Sandbox
		createdRuleIDs []string
		succeeded      bool
	)
	defer func() {
		if succeeded {
			return
		}
		cleanCtx, cancel := context.WithTimeout(context.Background(), hybridCleanupTimeout)
		defer cancel()
		if len(createdRuleIDs) > 0 {
			_ = RevokeScopedNetworkRules(cleanCtx, runner, sbxBin, spec.DisplayName, createdRuleIDs)
		}
		box := attachedBox
		if box == nil {
			b, lookupErr := p.client.Sandboxes.GetByDisplayName(cleanCtx, spec.DisplayName)
			if lookupErr == nil {
				box = b
			}
		}
		if box != nil && box.DisplayName() == spec.DisplayName {
			_ = box.Delete(cleanCtx)
		}
	}()

	box, err := p.client.Sandboxes.GetByDisplayName(ctx, spec.DisplayName)
	if err != nil {
		return nil, fmt.Errorf("sandbox: SDK attach after hybrid create for %q: %w", spec.DisplayName, err)
	}
	if box.DisplayName() != spec.DisplayName {
		return nil, fmt.Errorf("sandbox: SDK attach name mismatch: got %q, want %q", box.DisplayName(), spec.DisplayName)
	}
	attachedBox = box

	if box.Status() != dockersbx.SandboxStatusRunning {
		if err := box.Start(ctx); err != nil {
			return nil, fmt.Errorf("sandbox: start hybrid sandbox %q: %w", spec.DisplayName, err)
		}
	}

	inst := &SDKInstance{
		box:           box,
		mode:          spec.Mode,
		workDir:       spec.WorkspaceDir,
		manifestStore: store,
		cli:           runner,
		sbxBin:        sbxBin,
	}
	inst.workDir = detectWorkspaceDir(ctx, inst, spec.WorkspaceDir)

	if err := verifyFeatureMarkers(ctx, inst, spec.Features); err != nil {
		return nil, err
	}

	ruleIDs, err := ReconcileScopedNetworkPolicy(ctx, runner, sbxBin, spec.DisplayName, spec.Network)
	if err != nil {
		return nil, err
	}
	createdRuleIDs = ruleIDs
	inst.scopedRuleIDs = slices.Clone(ruleIDs)

	if store != nil {
		if err := store.Save(&ProvisioningManifest{
			DisplayName:   spec.DisplayName,
			SandboxID:     box.ID(),
			Fingerprint:   desiredFP,
			Identity:      desiredID,
			Adapter:       "hybrid-cli",
			ScopedRuleIDs: ruleIDs,
			CreatedAt:     time.Now().UTC(),
		}); err != nil {
			return nil, err
		}
	}

	succeeded = true
	return inst, nil
}
