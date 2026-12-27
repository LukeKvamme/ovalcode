package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LukeKvamme/ovalcode/internal/config"
	dockersbx "github.com/docker/sandbox-sdk/go"
)

// SDKProvider implements Provider using the official Docker Sandboxes Go SDK.
type SDKProvider struct {
	client          *dockersbx.Client
	socketPath      string
	stateDir        string
	approvedKitRoot string
	cli             cliRunner
	sbxBin          string
}

// SetStateDir configures the default host-owned directory for sandbox provisioning manifests.
func (p *SDKProvider) SetStateDir(dir string) {
	p.stateDir = strings.TrimSpace(dir)
}

// SetApprovedKitRoot restricts local feature source paths to subdirectories of root.
func (p *SDKProvider) SetApprovedKitRoot(root string) {
	p.approvedKitRoot = strings.TrimSpace(root)
}

func (p *SDKProvider) cliRunner() cliRunner {
	if p.cli != nil {
		return p.cli
	}
	return execCLIRunner{}
}

func (p *SDKProvider) sbxBinPath() string {
	if strings.TrimSpace(p.sbxBin) != "" {
		return p.sbxBin
	}
	return "sbx"
}

func (p *SDKProvider) manifestStoreFor(spec Spec) (*ManifestStore, error) {
	dir := strings.TrimSpace(spec.StateDir)
	if dir == "" {
		dir = p.stateDir
	}
	if dir == "" {
		return nil, nil
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("sandbox: resolve manifest state dir: %w", err)
	}
	if ws := strings.TrimSpace(spec.WorkspaceDir); ws != "" {
		if absWS, wsErr := filepath.Abs(ws); wsErr == nil && isPathWithin(absDir, absWS) {
			return nil, fmt.Errorf("sandbox: manifest state dir %q must be host-owned and outside workspace %q", absDir, absWS)
		}
	}
	return NewManifestStore(absDir), nil
}

// NewSDKProvider connects to the local Docker Sandboxes daemon over Unix socket or Windows named pipe.
func NewSDKProvider(socketPath string) (*SDKProvider, error) {
	var opts []dockersbx.LocalOption
	if strings.TrimSpace(socketPath) != "" {
		opts = append(opts, dockersbx.WithLocalSocketPath(socketPath))
	}
	client, err := dockersbx.NewLocalClient(opts...)
	if err != nil {
		return nil, fmt.Errorf("initialize Docker Sandboxes local client: %w", err)
	}
	return &SDKProvider{
		client:     client,
		socketPath: socketPath,
	}, nil
}

// HostEnvStatus summarizes host prerequisites for running local Docker Sandboxes.
type HostEnvStatus struct {
	GOOS               string
	SBXPath            string
	SBXInstalled       bool
	PolicyInitialized  bool
	KVMRequired        bool
	KVMDeviceExists    bool
	KVMAvailable       bool
	KVMGroupConfigured bool
	DaemonRunning      bool
	DaemonHasKVM       bool
	KVMAccessErr       string
}

// InspectHostEnv checks whether sbx, its local policy, and KVM (on Linux/WSL2) are ready on the host.
func InspectHostEnv() HostEnvStatus {
	st := HostEnvStatus{GOOS: runtime.GOOS}
	if p, err := exec.LookPath("sbx"); err == nil {
		st.SBXPath = p
		st.SBXInstalled = true
		st.PolicyInitialized = checkSBXPolicyInitialized(p)
	}
	if runtime.GOOS == "linux" {
		st.KVMRequired = true
		if _, statErr := os.Stat("/dev/kvm"); statErr == nil {
			st.KVMDeviceExists = true
		}
		f, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0)
		if err == nil {
			_ = f.Close()
			st.KVMAvailable = true
			st.KVMGroupConfigured = true
		} else {
			st.KVMAccessErr = err.Error()
			st.KVMGroupConfigured = userInGroup("kvm")
		}
		st.DaemonRunning, st.DaemonHasKVM = checkSandboxdKVMGroup()
	}
	return st
}

func checkSBXPolicyInitialized(sbxPath string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, sbxPath, "policy", "ls").CombinedOutput()
	if err == nil {
		return true
	}
	// If daemon isn't running yet, policy status is unknown (treat as not ready).
	return !strings.Contains(strings.ToLower(string(out)), "has not been initialized") && err == nil
}

// checkSandboxdKVMGroup inspects /proc/<sandboxd.pid>/status on Linux to detect when
// sandboxd was started before the user's kvm supplementary group took effect.
func checkSandboxdKVMGroup() (running bool, hasKVM bool) {
	home, err := os.UserHomeDir()
	if err != nil {
		return false, false
	}
	stateBase := os.Getenv("XDG_STATE_HOME")
	if stateBase == "" {
		stateBase = filepath.Join(home, ".local", "state")
	}
	pidBytes, err := os.ReadFile(filepath.Join(stateBase, "sandboxes", "sandboxes", "sandboxd", "sandboxd.pid"))
	if err != nil {
		return false, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(pidBytes)))
	if err != nil || pid <= 0 {
		return false, false
	}
	statusBytes, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return false, false
	}
	kvmGID, ok := groupGID("kvm")
	if !ok {
		return true, true
	}
	for _, line := range strings.Split(string(statusBytes), "\n") {
		if rest, found := strings.CutPrefix(line, "Groups:"); found {
			for _, tok := range strings.Fields(rest) {
				if tok == kvmGID {
					return true, true
				}
			}
			return true, false
		}
	}
	return true, false
}

func groupGID(groupName string) (string, bool) {
	out, err := exec.Command("getent", "group", groupName).Output()
	if err != nil {
		return "", false
	}
	parts := strings.Split(strings.TrimSpace(string(out)), ":")
	if len(parts) < 3 || parts[2] == "" {
		return "", false
	}
	return parts[2], true
}

// userInGroup checks /etc/group (via getent) so we can detect when `usermod -aG kvm`
// has already been applied even before the user opens a new login shell.
func userInGroup(groupName string) bool {
	u, err := user.Current()
	if err != nil || u.Username == "" {
		return false
	}
	out, err := exec.Command("getent", "group", groupName).Output()
	if err != nil {
		return false
	}
	// Format: kvm:x:108:user1,user2
	parts := strings.Split(strings.TrimSpace(string(out)), ":")
	if len(parts) < 4 {
		return false
	}
	for _, member := range strings.Split(parts[3], ",") {
		if strings.TrimSpace(member) == u.Username {
			return true
		}
	}
	return false
}

// Preflight checks daemon connectivity and required API capabilities via Features.Get.
// If sbx is installed on PATH but the local daemon is simply stopped, Preflight attempts
// to start it automatically once before reporting failure.
func (p *SDKProvider) Preflight(ctx context.Context) (*PreflightReport, error) {
	report := &PreflightReport{}

	features, err := p.client.Features.Get(ctx)
	if err != nil && p.socketPath == "" {
		if tryAutoStartSBXDaemon(ctx) {
			features, err = p.client.Features.Get(ctx)
		}
	}
	if err != nil {
		report.Err = err
		env := InspectHostEnv()
		if !env.SBXInstalled {
			report.Remediation = append(report.Remediation,
				"Install standalone sbx CLI (Ubuntu/WSL2): curl -fsSL https://get.docker.com | sudo REPO_ONLY=1 sh && sudo apt-get install docker-sbx",
			)
		}
		if env.KVMRequired && !env.KVMAvailable && !env.KVMGroupConfigured {
			report.Remediation = append(report.Remediation,
				`Grant KVM access on Linux/WSL2: sudo usermod -aG kvm "$USER"`,
			)
		}
		report.Remediation = append(report.Remediation,
			"Sign in, initialize local policy, and enable the local SDK runtime:",
			"  sbx login",
			"  sbx policy init deny-all",
			"  sbx settings set platform.allowExperimentalFeatures true",
			"  sbx settings set feature.runtime-backend true",
			`  sudo -u "$USER" sbx daemon restart`,
		)
		return report, err
	}

	requiredActions := []string{
		"sandbox.create",
		"sandbox.get",
		"sandbox.start",
		"sandbox.stop",
		"sandbox.delete",
		"process.interact",
	}
	for _, actionName := range requiredActions {
		action, ok := features.Actions[actionName]
		if !ok || !action.Served {
			report.MissingCapabilities = append(report.MissingCapabilities, actionName)
		}
	}

	if createAction, ok := features.Actions["sandbox.create"]; ok && createAction.Served {
		report.SupportsHostPath = slices.Contains(createAction.Inputs, "storage.host_path")
		if !report.SupportsHostPath {
			report.MissingCapabilities = append(report.MissingCapabilities, "sandbox.create input storage.host_path")
		}
		policyCreate, hasPolicyCreate := features.Actions["policy.create"]
		report.SupportsPolicies = hasPolicyCreate && policyCreate.Served && slices.Contains(createAction.Inputs, "policy_ids")
	}

	if len(report.MissingCapabilities) > 0 {
		report.Remediation = []string{
			"Enable the local experimental runtime on sbx >= v0.56.0:",
			"  sbx settings set platform.allowExperimentalFeatures true",
			"  sbx settings set feature.runtime-backend true",
			"  sbx daemon restart",
		}
		report.Err = fmt.Errorf("local sandbox daemon missing capabilities: %s", strings.Join(report.MissingCapabilities, ", "))
		return report, report.Err
	}

	// Local sandboxd refuses all host_path mounts with 403 until global policy is initialized,
	// and on Linux/WSL2 microVM creation hangs if sandboxd was started without the kvm group.
	if p.socketPath == "" {
		if runtime.GOOS == "linux" {
			if running, hasKVM := checkSandboxdKVMGroup(); running && !hasKVM {
				report.MissingCapabilities = append(report.MissingCapabilities, "sandboxd kvm group")
				report.Remediation = []string{
					"The running sandboxd daemon was started without the kvm group (microVMs cannot boot).",
					"Restart it from a new WSL terminal (or with refreshed groups):",
					`  sudo -u "$USER" sbx daemon restart`,
				}
				report.Err = errors.New("sandboxd is running without the kvm group; restart it from a new terminal or run `sudo -u \"$USER\" sbx daemon restart`")
				return report, report.Err
			}
		}
		if sbxPath, err := exec.LookPath("sbx"); err == nil && !checkSBXPolicyInitialized(sbxPath) {
			report.MissingCapabilities = append(report.MissingCapabilities, "local global policy (not initialized)")
			report.Remediation = []string{
				"Initialize Docker Sandboxes local policy (required before mounting host workspaces):",
				"  sbx policy init deny-all",
				"  (or `sbx policy init balanced` / `sbx policy init allow-all`)",
			}
			report.Err = errors.New("Docker Sandboxes global policy is not initialized; run `sbx policy init deny-all`")
			return report, report.Err
		}
	}

	report.Ready = true
	return report, nil
}

// Ensure finds and starts an existing persistent sandbox for spec, or creates a new one.
func (p *SDKProvider) Ensure(ctx context.Context, spec Spec) (Instance, error) {
	absDir, err := filepath.Abs(spec.WorkspaceDir)
	if err != nil {
		return nil, fmt.Errorf("resolve workspace path: %w", err)
	}
	spec.WorkspaceDir = absDir
	if spec.Mode == "" {
		spec.Mode = ModeDirect
	}
	if spec.DisplayName == "" {
		spec.DisplayName = DisplayName(absDir, spec.Mode)
	}

	strategy, err := StrategyFor(spec.Mode)
	if err != nil {
		return nil, err
	}

	desiredID, err := CanonicalizeIdentity(spec)
	if err != nil {
		return nil, err
	}
	desiredFP, err := desiredID.Fingerprint()
	if err != nil {
		return nil, err
	}
	store, err := p.manifestStoreFor(spec)
	if err != nil {
		return nil, err
	}

	// Reuse existing persistent workspace sandbox when present and configuration matches.
	existing, err := p.client.Sandboxes.GetByDisplayName(ctx, spec.DisplayName)
	if err == nil {
		var existingManifest *ProvisioningManifest
		if store != nil {
			manifest, loadErr := store.Load(spec.DisplayName)
			if loadErr != nil {
				return nil, fmt.Errorf("load provisioning manifest for %q: %w", spec.DisplayName, loadErr)
			}
			if cmpErr := CompareManifest(spec.DisplayName, manifest, desiredID); cmpErr != nil {
				// Never delete, stop, or modify the existing sandbox on mismatch.
				return nil, cmpErr
			}
			existingManifest = manifest
		}
		if existing.Status() == dockersbx.SandboxStatusFailed {
			if existingManifest != nil && len(existingManifest.ScopedRuleIDs) > 0 {
				_ = RevokeScopedNetworkRules(ctx, p.cliRunner(), p.sbxBinPath(), spec.DisplayName, existingManifest.ScopedRuleIDs)
			}
			_ = existing.Delete(ctx)
			if store != nil {
				_ = store.Delete(spec.DisplayName)
			}
		} else {
			if existing.Status() != dockersbx.SandboxStatusRunning {
				if err := existing.Start(ctx); err != nil {
					return nil, fmt.Errorf("start existing sandbox %q: %w", spec.DisplayName, err)
				}
			}
			workDir := absDir
			if spec.Mode == ModeClone {
				workDir = "/workspace"
			}
			var ruleIDs []string
			if existingManifest != nil {
				ruleIDs = slices.Clone(existingManifest.ScopedRuleIDs)
			}
			inst := &SDKInstance{
				box:           existing,
				mode:          spec.Mode,
				workDir:       workDir,
				manifestStore: store,
				cli:           p.cliRunner(),
				sbxBin:        p.sbxBinPath(),
				scopedRuleIDs: ruleIDs,
			}
			inst.workDir = detectWorkspaceDir(ctx, inst, workDir)
			return inst, nil
		}
	} else if !errors.Is(err, dockersbx.ErrNotFound) {
		return nil, fmt.Errorf("lookup sandbox %q: %w", spec.DisplayName, err)
	}

	if len(spec.Features) > 0 {
		return p.ensureHybrid(ctx, spec, desiredID, desiredFP, store)
	}

	createOpts, workDir, err := strategy.CreateOptions(spec)
	if err != nil {
		return nil, err
	}

	kit := strings.TrimSpace(spec.Kit)
	if kit == "" {
		kit = config.DefaultKit
	}

	opts := []dockersbx.CreateOption{
		dockersbx.WithCreateDisplayName(spec.DisplayName),
		dockersbx.WithSpecKit(kit),
		// Never automatically inject account secrets into the microVM; credentials remain host-side.
		dockersbx.WithoutSpecAutomaticBinding(),
	}
	opts = append(opts, createOpts...)

	if spec.CPUs > 0 {
		opts = append(opts, dockersbx.WithSpecCPUs(spec.CPUs))
	}
	if spec.MemoryMiB > 0 {
		opts = append(opts, dockersbx.WithSpecMemoryMiB(spec.MemoryMiB))
	}

	// Attach a managed egress policy when the daemon serves policy creation.
	var createdPolicy *dockersbx.Policy
	if policyID, pol, polErr := p.ensureNetworkPolicy(ctx, spec); polErr == nil && policyID != "" {
		opts = append(opts, dockersbx.WithSpecPolicyIDs(policyID))
		createdPolicy = pol
	}

	box, err := p.client.Sandboxes.Create(ctx, opts...)
	if err != nil {
		if createdPolicy != nil {
			_ = createdPolicy.Delete(ctx)
		}
		return nil, fmt.Errorf("create sandbox %q: %w", spec.DisplayName, err)
	}

	inst := &SDKInstance{
		box:           box,
		mode:          spec.Mode,
		workDir:       workDir,
		policy:        createdPolicy,
		manifestStore: store,
	}
	inst.workDir = detectWorkspaceDir(ctx, inst, workDir)
	if err := strategy.Prepare(ctx, inst, spec); err != nil {
		_ = inst.Delete(ctx)
		return nil, fmt.Errorf("prepare sandbox workspace: %w", err)
	}
	if store != nil {
		if saveErr := store.Save(&ProvisioningManifest{
			DisplayName: spec.DisplayName,
			SandboxID:   box.ID(),
			Fingerprint: desiredFP,
			Identity:    desiredID,
			Adapter:     "sdk",
			CreatedAt:   time.Now().UTC(),
		}); saveErr != nil {
			_ = inst.Delete(ctx)
			return nil, fmt.Errorf("save sandbox provisioning manifest: %w", saveErr)
		}
	}
	return inst, nil
}

// detectWorkspaceDir verifies where the host storage mount appears inside the microVM:
// if expected exists inside the VM it is used directly; otherwise we fall back to the
// sandbox's default working directory (e.g. /home/agent/workspace or /workspace).
func detectWorkspaceDir(ctx context.Context, inst *SDKInstance, expected string) string {
	probeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := inst.box.Command("sh", "-c", `if [ -d "$1" ]; then printf '%s' "$1"; else pwd; fi`, "_", expected)
	out, err := cmd.Output(probeCtx)
	if err != nil {
		return expected
	}
	if detected := strings.TrimSpace(string(out)); detected != "" && strings.HasPrefix(detected, "/") {
		return detected
	}
	return expected
}

// Reset deletes any existing sandbox for spec and recreates a clean instance.
// All spec/feature/approval checks run BEFORE deleting the existing sandbox so
// validation failures never destroy a working workspace sandbox.
func (p *SDKProvider) Reset(ctx context.Context, spec Spec) (Instance, error) {
	absDir, err := filepath.Abs(spec.WorkspaceDir)
	if err != nil {
		return nil, fmt.Errorf("resolve workspace path: %w", err)
	}
	spec.WorkspaceDir = absDir
	if spec.Mode == "" {
		spec.Mode = ModeDirect
	}
	if spec.DisplayName == "" {
		spec.DisplayName = DisplayName(absDir, spec.Mode)
	}

	// Pre-validate everything before touching the existing sandbox.
	if _, err := StrategyFor(spec.Mode); err != nil {
		return nil, err
	}
	if _, err := CanonicalizeIdentity(spec); err != nil {
		return nil, err
	}
	if len(spec.Features) > 0 {
		if !spec.AllowHybridCreate {
			return nil, ErrHybridCreateNotApproved
		}
		if err := ValidateFeatureSources(spec.Features, spec.WorkspaceDir, p.approvedKitRoot); err != nil {
			return nil, err
		}
		if _, err := buildHybridCreateArgs(spec); err != nil {
			return nil, err
		}
	}

	store, err := p.manifestStoreFor(spec)
	if err != nil {
		return nil, err
	}
	var oldRuleIDs []string
	if store != nil {
		if m, loadErr := store.Load(spec.DisplayName); loadErr == nil && m != nil {
			oldRuleIDs = m.ScopedRuleIDs
		}
	}

	if existing, err := p.client.Sandboxes.GetByDisplayName(ctx, spec.DisplayName); err == nil {
		if delErr := existing.Delete(ctx); delErr != nil {
			return nil, fmt.Errorf("delete existing sandbox %q: %w", spec.DisplayName, delErr)
		}
	} else if !errors.Is(err, dockersbx.ErrNotFound) {
		return nil, fmt.Errorf("lookup sandbox %q for reset: %w", spec.DisplayName, err)
	}
	if len(oldRuleIDs) > 0 {
		_ = RevokeScopedNetworkRules(ctx, p.cliRunner(), p.sbxBinPath(), spec.DisplayName, oldRuleIDs)
	}
	if store != nil {
		_ = store.Delete(spec.DisplayName)
	}

	p.deletePoliciesByName(ctx, policyDisplayName(spec.DisplayName))
	return p.Ensure(ctx, spec)
}

func (p *SDKProvider) ensureNetworkPolicy(ctx context.Context, spec Spec) (string, *dockersbx.Policy, error) {
	features, err := p.client.Features.Get(ctx)
	if err != nil {
		return "", nil, err
	}
	polAction, hasPol := features.Actions["policy.create"]
	createAction, hasCreate := features.Actions["sandbox.create"]
	if !hasPol || !polAction.Served || !hasCreate || !slices.Contains(createAction.Inputs, "policy_ids") {
		return "", nil, nil
	}

	name := policyDisplayName(spec.DisplayName)
	p.deletePoliciesByName(ctx, name)

	var rules []dockersbx.PolicyRuleWrite
	defaultPolicy := spec.Network.DefaultPolicy
	if defaultPolicy == "" {
		defaultPolicy = config.NetworkPolicyDenyAll
	}
	if defaultPolicy == config.NetworkPolicyAllowAll {
		rules = append(rules, dockersbx.PolicyRuleWrite{
			DisplayName: "ovalcode-allow-all",
			Decision:    dockersbx.PolicyRuleDecisionAllow,
			Actions:     []dockersbx.PolicyAction{dockersbx.PolicyActionConnectTCP},
			Targets:     []string{"*"},
		})
	} else {
		for _, host := range spec.Network.AllowHosts {
			host = strings.TrimSpace(host)
			if host == "" {
				continue
			}
			rules = append(rules, dockersbx.PolicyRuleWrite{
				DisplayName: "allow-" + host,
				Decision:    dockersbx.PolicyRuleDecisionAllow,
				Actions:     []dockersbx.PolicyAction{dockersbx.PolicyActionConnectTCP},
				Targets:     []string{host},
			})
		}
		rules = append(rules, dockersbx.PolicyRuleWrite{
			DisplayName: "ovalcode-deny-all",
			Decision:    dockersbx.PolicyRuleDecisionDeny,
			Actions:     []dockersbx.PolicyAction{dockersbx.PolicyActionConnectTCP, dockersbx.PolicyActionConnectUDP},
			Targets:     []string{"*"},
		})
	}

	pol, err := p.client.Policies.Create(
		ctx,
		name,
		dockersbx.WithPolicyDescription("Managed egress policy for ovalcode sandbox "+spec.DisplayName),
		dockersbx.WithPolicyAppliesTo(dockersbx.PolicyAppliesToAttachedSandboxes),
		dockersbx.WithPolicyApproval(dockersbx.PolicyApprovalNone),
		dockersbx.WithPolicyRules(rules...),
	)
	if err != nil {
		return "", nil, err
	}
	return pol.ID(), pol, nil
}

func (p *SDKProvider) deletePoliciesByName(ctx context.Context, name string) {
	for pol, err := range p.client.Policies.List(ctx, dockersbx.ListPoliciesOptions{DisplayName: name}) {
		if err != nil {
			return
		}
		if pol.DisplayName() == name {
			_ = pol.Delete(ctx)
		}
	}
}

func policyDisplayName(sandboxName string) string {
	return "policy-" + sandboxName
}

// SDKInstance wraps a live *dockersbx.Sandbox handle.
type SDKInstance struct {
	box           *dockersbx.Sandbox
	mode          Mode
	workDir       string
	policy        *dockersbx.Policy
	manifestStore *ManifestStore
	cli           cliRunner
	sbxBin        string
	scopedRuleIDs []string
}

func (i *SDKInstance) ID() string          { return i.box.ID() }
func (i *SDKInstance) DisplayName() string { return i.box.DisplayName() }
func (i *SDKInstance) Mode() Mode          { return i.mode }
func (i *SDKInstance) WorkDir() string     { return i.workDir }
func (i *SDKInstance) Status() string      { return string(i.box.Status()) }

func (i *SDKInstance) Exec(ctx context.Context, req ExecRequest) (*ExecResult, error) {
	execCtx := ctx
	var cancel context.CancelFunc
	if req.Timeout > 0 {
		execCtx, cancel = context.WithTimeout(ctx, req.Timeout)
		defer cancel()
	}

	cmd := i.box.Command(req.Command, req.Args...)
	if req.Dir != "" {
		cmd.Dir = req.Dir
	} else {
		cmd.Dir = i.workDir
	}
	cmd.Env = req.Env
	cmd.Stdin = req.Stdin

	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &streamWriter{buf: &stdoutBuf, cb: req.OnStdout}
	cmd.Stderr = &streamWriter{buf: &stderrBuf, cb: req.OnStderr}

	start := time.Now()
	err := cmd.Run(execCtx)
	dur := time.Since(start)

	res := &ExecResult{
		Stdout:   stdoutBuf.String(),
		Stderr:   stderrBuf.String(),
		Duration: dur,
	}

	if err == nil {
		return res, nil
	}

	var exitErr *dockersbx.ExitError
	if errors.As(err, &exitErr) {
		res.ExitCode = exitErr.ExitCode
		return res, nil
	}
	if errors.Is(execCtx.Err(), context.DeadlineExceeded) {
		res.TimedOut = true
		res.ExitCode = 124
		return res, nil
	}
	return res, err
}

func (i *SDKInstance) NetworkPolicy(ctx context.Context) (NetworkSummary, error) {
	return networkSummaryFromSDK(i.box.NetworkPolicy(ctx))
}

func networkSummaryFromSDK(pol dockersbx.NetworkPolicy, err error) (NetworkSummary, error) {
	if err != nil {
		return NetworkSummary{}, err
	}
	mode := strings.TrimSpace(string(pol.Effective.Mode))
	if mode == "" {
		mode = "unspecified"
	}
	return NetworkSummary{
		Mode:       mode,
		Verified:   true,
		AllowCount: len(pol.Effective.AllowNetworks),
		DenyCount:  len(pol.Effective.DenyNetworks),
	}, nil
}

func (i *SDKInstance) Stop(ctx context.Context) error {
	return i.box.Stop(ctx)
}

func (i *SDKInstance) Delete(ctx context.Context) error {
	name := i.box.DisplayName()
	if len(i.scopedRuleIDs) > 0 && i.cli != nil {
		_ = RevokeScopedNetworkRules(ctx, i.cli, i.sbxBin, name, i.scopedRuleIDs)
	}
	err := i.box.Delete(ctx)
	if i.policy != nil {
		_ = i.policy.Delete(ctx)
	}
	if err == nil && i.manifestStore != nil {
		_ = i.manifestStore.Delete(name)
	}
	return err
}

type streamWriter struct {
	mu  sync.Mutex
	buf *bytes.Buffer
	cb  func([]byte)
}

func (w *streamWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	_, _ = w.buf.Write(p)
	cb := w.cb
	w.mu.Unlock()

	if cb != nil && len(p) > 0 {
		cp := make([]byte, len(p))
		copy(cp, p)
		cb(cp)
	}
	return len(p), nil
}

func tryAutoStartSBXDaemon(ctx context.Context) bool {
	sbxPath, err := exec.LookPath("sbx")
	if err != nil {
		return false
	}
	startCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(startCtx, sbxPath, "daemon", "start")
	if err := cmd.Run(); err != nil {
		return false
	}
	return true
}
