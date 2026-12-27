package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// WarmPlan describes one curated dependency-cache warming operation for a detected
// project manifest inside the workspace.
type WarmPlan struct {
	Ecosystem string
	Manifest  string
	Hosts     []string
	Command   string
	Args      []string
}

// WarmResult summarizes a completed dependency-cache warming run.
type WarmResult struct {
	Plans          []WarmPlan
	TemporaryHosts []string
	Revoked        bool
	Output         string
}

// DetectWarmPlans inspects workspaceDir for supported dependency manifests and returns
// the curated warm plans. ecosystem may be "", "auto", "go", "node", "rust", or "python".
func DetectWarmPlans(workspaceDir, ecosystem string) ([]WarmPlan, error) {
	ws := strings.TrimSpace(workspaceDir)
	if ws == "" {
		return nil, errors.New("sandbox: WorkspaceDir is required for dependency warming")
	}
	absWS, err := filepath.Abs(ws)
	if err != nil {
		return nil, fmt.Errorf("sandbox: resolve workspace path: %w", err)
	}

	eco := strings.ToLower(strings.TrimSpace(ecosystem))
	if eco == "" || eco == "auto" {
		eco = "auto"
	} else if !slices.Contains([]string{"go", "node", "rust", "python"}, eco) {
		return nil, fmt.Errorf("sandbox: unsupported warm ecosystem %q (supported: auto, go, node, rust, python)", ecosystem)
	}

	fileExists := func(name string) bool {
		info, statErr := os.Stat(filepath.Join(absWS, name))
		return statErr == nil && !info.IsDir()
	}

	var plans []WarmPlan

	if eco == "auto" || eco == "go" {
		if fileExists("go.mod") {
			plans = append(plans, WarmPlan{
				Ecosystem: "go",
				Manifest:  "go.mod",
				Hosts:     []string{"proxy.golang.org", "sum.golang.org"},
				Command:   "go",
				Args:      []string{"mod", "download"},
			})
		}
	}

	if eco == "auto" || eco == "node" {
		if fileExists("package-lock.json") {
			plans = append(plans, WarmPlan{
				Ecosystem: "node",
				Manifest:  "package-lock.json",
				Hosts:     []string{"registry.npmjs.org"},
				Command:   "npm",
				Args:      []string{"ci", "--ignore-scripts"},
			})
		} else if fileExists("package.json") {
			plans = append(plans, WarmPlan{
				Ecosystem: "node",
				Manifest:  "package.json",
				Hosts:     []string{"registry.npmjs.org"},
				Command:   "npm",
				Args:      []string{"install", "--ignore-scripts"},
			})
		}
	}

	if eco == "auto" || eco == "rust" {
		if fileExists("Cargo.toml") {
			plans = append(plans, WarmPlan{
				Ecosystem: "rust",
				Manifest:  "Cargo.toml",
				Hosts:     []string{"crates.io", "index.crates.io", "static.crates.io"},
				Command:   "cargo",
				Args:      []string{"fetch"},
			})
		}
	}

	if eco == "auto" || eco == "python" {
		if fileExists("uv.lock") {
			plans = append(plans, WarmPlan{
				Ecosystem: "python",
				Manifest:  "uv.lock",
				Hosts:     []string{"files.pythonhosted.org", "pypi.org"},
				Command:   "uv",
				Args:      []string{"sync", "--frozen", "--no-install-project"},
			})
		} else if fileExists("pyproject.toml") {
			plans = append(plans, WarmPlan{
				Ecosystem: "python",
				Manifest:  "pyproject.toml",
				Hosts:     []string{"files.pythonhosted.org", "pypi.org"},
				Command:   "uv",
				Args:      []string{"sync", "--no-install-project"},
			})
		}
	}

	return plans, nil
}

// addTemporaryScopedAllowRules adds sandbox-scoped TCP allow rules ONLY for hosts that
// are not already allowed for displayName, returning the exact newly-added rule IDs
// and the list of newly-opened hosts. Any partial failure rolls back newly-added rules
// using a fresh cleanup context.
func addTemporaryScopedAllowRules(ctx context.Context, runner cliRunner, sbxBin, displayName string, hosts []string) (addedIDs []string, openedHosts []string, err error) {
	normHosts := normalizeAllowHosts(hosts)
	if len(normHosts) == 0 {
		return nil, nil, nil
	}

	stdout, stderr, err := runner.Run(ctx, sbxBin, "--no-input", "policy", "ls", displayName, "--json")
	if err != nil {
		return nil, nil, fmt.Errorf("sandbox: inspect policy before warm for %q: %w (stderr: %s)", displayName, err, strings.TrimSpace(stderr))
	}
	doc, err := parseSBXPolicyList(stdout)
	if err != nil {
		return nil, nil, err
	}

	rollback := func() {
		if len(addedIDs) == 0 {
			return
		}
		cleanCtx, cancel := context.WithTimeout(context.Background(), hybridCleanupTimeout)
		defer cancel()
		_ = RevokeScopedNetworkRules(cleanCtx, runner, sbxBin, displayName, addedIDs)
	}

	for _, host := range normHosts {
		// Preserve any pre-existing user-configured rule; only track rules we create.
		if _, already := findScopedAllowRuleID(doc.Rules, displayName, host); already {
			continue
		}
		_, allowStderr, runErr := runner.Run(ctx, sbxBin, "--no-input", "policy", "allow", "network", "--sandbox", displayName, host)
		if runErr != nil {
			rollback()
			return nil, nil, fmt.Errorf("sandbox: add temporary warm rule %q for %q: %w (stderr: %s)", host, displayName, runErr, strings.TrimSpace(allowStderr))
		}
		afterOut, afterErr, lsErr := runner.Run(ctx, sbxBin, "--no-input", "policy", "ls", displayName, "--json")
		if lsErr != nil {
			rollback()
			return nil, nil, fmt.Errorf("sandbox: verify temporary warm rule %q for %q: %w (stderr: %s)", host, displayName, lsErr, strings.TrimSpace(afterErr))
		}
		doc, err = parseSBXPolicyList(afterOut)
		if err != nil {
			rollback()
			return nil, nil, err
		}
		id, ok := findScopedAllowRuleID(doc.Rules, displayName, host)
		if !ok {
			rollback()
			return nil, nil, fmt.Errorf("sandbox: temporary warm rule for %q on %q was not observed in policy JSON", host, displayName)
		}
		addedIDs = append(addedIDs, id)
		openedHosts = append(openedHosts, host)
	}

	return addedIDs, openedHosts, nil
}

// WarmDependencies temporarily opens curated registry egress for the detected workspace
// ecosystems, runs the offline-safe dependency download commands inside inst, and
// unconditionally revokes all newly-added scoped rules in a defer using a fresh context.
func WarmDependencies(ctx context.Context, inst Instance, workspaceDir, ecosystem string) (res *WarmResult, retErr error) {
	if inst == nil {
		return nil, errors.New("sandbox: cannot warm dependencies while sandbox is unavailable")
	}
	plans, err := DetectWarmPlans(workspaceDir, ecosystem)
	if err != nil {
		return nil, err
	}
	if len(plans) == 0 {
		return nil, fmt.Errorf("sandbox: no supported dependency manifests found in %s (checked go.mod, package.json, Cargo.toml, pyproject.toml/uv.lock)", workspaceDir)
	}

	var allHosts []string
	for _, p := range plans {
		allHosts = append(allHosts, p.Hosts...)
	}
	allHosts = normalizeAllowHosts(allHosts)

	var (
		addedRuleIDs []string
		openedHosts  []string
		revokeRunner cliRunner
		revokeBin    string
		displayName  = inst.DisplayName()
	)

	if sdkInst, ok := inst.(*SDKInstance); ok {
		runner := sdkInst.cli
		if runner == nil {
			runner = execCLIRunner{}
		}
		sbxBin := strings.TrimSpace(sdkInst.sbxBin)
		if sbxBin == "" {
			sbxBin = "sbx"
		}
		addedRuleIDs, openedHosts, err = addTemporaryScopedAllowRules(ctx, runner, sbxBin, displayName, allHosts)
		if err != nil {
			return nil, err
		}
		revokeRunner = runner
		revokeBin = sbxBin
	}

	revoked := len(addedRuleIDs) == 0
	defer func() {
		if len(addedRuleIDs) == 0 || revokeRunner == nil {
			return
		}
		cleanCtx, cancel := context.WithTimeout(context.Background(), hybridCleanupTimeout)
		defer cancel()
		if revokeErr := RevokeScopedNetworkRules(cleanCtx, revokeRunner, revokeBin, displayName, addedRuleIDs); revokeErr != nil {
			retErr = errors.Join(retErr, fmt.Errorf("sandbox: failed to revoke temporary warm rules: %w", revokeErr))
		} else {
			revoked = true
			if res != nil {
				res.Revoked = true
			}
		}
	}()

	var out strings.Builder
	for _, p := range plans {
		execRes, execErr := inst.Exec(ctx, ExecRequest{
			Command: p.Command,
			Args:    p.Args,
			Timeout: 5 * time.Minute,
		})
		if execErr != nil {
			return nil, fmt.Errorf("sandbox: warm %s (%s %s): %w", p.Ecosystem, p.Command, strings.Join(p.Args, " "), execErr)
		}
		fmt.Fprintf(&out, "[%s] %s %s (exit %d, %s)\n", p.Ecosystem, p.Command, strings.Join(p.Args, " "), execRes.ExitCode, execRes.Duration.Round(time.Millisecond))
		if trimmed := strings.TrimSpace(execRes.Stdout); trimmed != "" {
			out.WriteString(trimmed + "\n")
		}
		if trimmed := strings.TrimSpace(execRes.Stderr); trimmed != "" {
			out.WriteString(trimmed + "\n")
		}
		if execRes.ExitCode != 0 {
			return nil, fmt.Errorf("sandbox: warm %s failed (exit %d): %s", p.Ecosystem, execRes.ExitCode, strings.TrimSpace(execRes.Stdout+"\n"+execRes.Stderr))
		}
	}

	res = &WarmResult{
		Plans:          plans,
		TemporaryHosts: openedHosts,
		Revoked:        revoked,
		Output:         strings.TrimSpace(out.String()),
	}
	return res, nil
}
