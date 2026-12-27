package sandbox

import (
	"bufio"
	"context"
	"encoding/json"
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
	Packages  []string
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
				Packages:  parseGoModPackages(filepath.Join(absWS, "go.mod")),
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
				Packages:  parsePackageJSONPackages(filepath.Join(absWS, "package.json")),
			})
		} else if fileExists("package.json") {
			plans = append(plans, WarmPlan{
				Ecosystem: "node",
				Manifest:  "package.json",
				Hosts:     []string{"registry.npmjs.org"},
				Command:   "npm",
				Args:      []string{"install", "--ignore-scripts"},
				Packages:  parsePackageJSONPackages(filepath.Join(absWS, "package.json")),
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
				Packages:  parseCargoTomlPackages(filepath.Join(absWS, "Cargo.toml")),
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
				Packages:  parsePyprojectPackages(filepath.Join(absWS, "pyproject.toml")),
			})
		} else if fileExists("pyproject.toml") {
			plans = append(plans, WarmPlan{
				Ecosystem: "python",
				Manifest:  "pyproject.toml",
				Hosts:     []string{"files.pythonhosted.org", "pypi.org"},
				Command:   "uv",
				Args:      []string{"sync", "--no-install-project"},
				Packages:  parsePyprojectPackages(filepath.Join(absWS, "pyproject.toml")),
			})
		}
	}

	return plans, nil
}

// parseGoModPackages extracts require (and replace) entries from go.mod for user audit.
func parseGoModPackages(path string) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()

	var pkgs []string
	inRequire := false
	inReplace := false
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "//") {
			continue
		}
		if idx := strings.Index(line, "//"); idx >= 0 {
			comment := strings.TrimSpace(line[idx+2:])
			line = strings.TrimSpace(line[:idx])
			if line == "" {
				continue
			}
			_ = comment
		}
		if strings.HasPrefix(line, "require (") || line == "require(" {
			inRequire = true
			continue
		}
		if strings.HasPrefix(line, "replace (") || line == "replace(" {
			inReplace = true
			continue
		}
		if line == ")" {
			inRequire = false
			inReplace = false
			continue
		}
		if strings.HasPrefix(line, "require ") {
			rest := strings.TrimSpace(strings.TrimPrefix(line, "require "))
			if rest != "" {
				pkgs = append(pkgs, rest)
			}
			continue
		}
		if strings.HasPrefix(line, "replace ") {
			rest := strings.TrimSpace(strings.TrimPrefix(line, "replace "))
			if rest != "" {
				pkgs = append(pkgs, "replace "+rest)
			}
			continue
		}
		if inRequire {
			pkgs = append(pkgs, line)
		} else if inReplace {
			pkgs = append(pkgs, "replace "+line)
		}
	}
	return pkgs
}

// parsePackageJSONPackages extracts dependency names and version specs from package.json.
func parsePackageJSONPackages(path string) []string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var doc struct {
		Dependencies         map[string]string `json:"dependencies"`
		DevDependencies      map[string]string `json:"devDependencies"`
		OptionalDependencies map[string]string `json:"optionalDependencies"`
		PeerDependencies     map[string]string `json:"peerDependencies"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil
	}
	seen := make(map[string]string)
	for _, m := range []map[string]string{doc.Dependencies, doc.DevDependencies, doc.OptionalDependencies, doc.PeerDependencies} {
		for k, v := range m {
			if _, exists := seen[k]; !exists {
				seen[k] = v
			}
		}
	}
	names := make([]string, 0, len(seen))
	for k := range seen {
		names = append(names, k)
	}
	slices.Sort(names)
	out := make([]string, 0, len(names))
	for _, k := range names {
		out = append(out, k+"@"+seen[k])
	}
	return out
}

// parseCargoTomlPackages extracts crate names from [dependencies], [dev-dependencies], and [build-dependencies].
func parseCargoTomlPackages(path string) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()

	var pkgs []string
	inDeps := false
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if idx := strings.Index(line, "#"); idx >= 0 {
			line = strings.TrimSpace(line[:idx])
		}
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			sec := strings.TrimSpace(line[1 : len(line)-1])
			inDeps = sec == "dependencies" || sec == "dev-dependencies" || sec == "build-dependencies" ||
				strings.HasSuffix(sec, ".dependencies") || strings.HasSuffix(sec, ".dev-dependencies")
			continue
		}
		if !inDeps {
			continue
		}
		if eq := strings.Index(line, "="); eq > 0 {
			name := strings.TrimSpace(line[:eq])
			val := strings.TrimSpace(line[eq+1:])
			if name != "" {
				pkgs = append(pkgs, name+" = "+val)
			}
		}
	}
	return pkgs
}

// parsePyprojectPackages extracts quoted dependency strings from pyproject.toml's dependencies array.
func parsePyprojectPackages(path string) []string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var pkgs []string
	inArray := false
	sc := bufio.NewScanner(strings.NewReader(string(raw)))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if idx := strings.Index(line, "#"); idx >= 0 {
			line = strings.TrimSpace(line[:idx])
		}
		if line == "" {
			continue
		}
		if !inArray {
			if strings.HasPrefix(line, "dependencies") && strings.Contains(line, "=") && strings.Contains(line, "[") {
				rest := line[strings.Index(line, "[")+1:]
				if end := strings.Index(rest, "]"); end >= 0 {
					pkgs = append(pkgs, extractQuotedStrings(rest[:end])...)
				} else {
					pkgs = append(pkgs, extractQuotedStrings(rest)...)
					inArray = true
				}
			}
			continue
		}
		if end := strings.Index(line, "]"); end >= 0 {
			pkgs = append(pkgs, extractQuotedStrings(line[:end])...)
			inArray = false
		} else {
			pkgs = append(pkgs, extractQuotedStrings(line)...)
		}
	}
	return pkgs
}

func extractQuotedStrings(s string) []string {
	var out []string
	for i := 0; i < len(s); i++ {
		q := s[i]
		if q != '"' && q != '\'' {
			continue
		}
		end := strings.IndexByte(s[i+1:], q)
		if end < 0 {
			break
		}
		val := strings.TrimSpace(s[i+1 : i+1+end])
		if val != "" {
			out = append(out, val)
		}
		i = i + 1 + end
	}
	return out
}

// FormatWarmApprovalPreview formats a human-auditable summary of hosts, commands,
// and every package declared in the detected manifests for the TUI approval banner.
func FormatWarmApprovalPreview(plans []WarmPlan) (summary string, details string) {
	if len(plans) == 0 {
		return "Warm sandbox dependency cache (no supported manifests detected)", ""
	}
	var ecos []string
	var hosts []string
	var lines []string
	for _, p := range plans {
		ecos = append(ecos, fmt.Sprintf("%s (%s)", p.Ecosystem, p.Manifest))
		hosts = append(hosts, p.Hosts...)
		lines = append(lines, fmt.Sprintf("%s [%s %s] — %d package(s):", p.Manifest, p.Command, strings.Join(p.Args, " "), len(p.Packages)))
		if len(p.Packages) == 0 {
			lines = append(lines, "  (no direct packages listed in manifest)")
		} else {
			for _, pkg := range p.Packages {
				lines = append(lines, "  "+pkg)
			}
		}
	}
	hosts = normalizeAllowHosts(hosts)
	summary = fmt.Sprintf("Warm cache: %s — temp hosts: %s", strings.Join(ecos, ", "), strings.Join(hosts, ", "))
	return summary, strings.Join(lines, "\n")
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
