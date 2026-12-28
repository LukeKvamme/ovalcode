package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/LukeKvamme/ovalcode/internal/config"
	"github.com/LukeKvamme/ovalcode/internal/core"
	"github.com/LukeKvamme/ovalcode/internal/sandbox"
	"github.com/LukeKvamme/ovalcode/internal/selfdocs"
	"github.com/LukeKvamme/ovalcode/internal/session"
	"github.com/LukeKvamme/ovalcode/internal/setup"
	"github.com/LukeKvamme/ovalcode/internal/tui"
	"github.com/LukeKvamme/ovalcode/internal/version"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		if !errors.Is(err, errAlreadyReported) {
			fmt.Fprintf(os.Stderr, "oval: %v\n", err)
		}
		os.Exit(1)
	}
}

var errAlreadyReported = errors.New("already reported")

func run(args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "setup":
			return runSetup(args[1:])
		case "init":
			return runInit(args[1:])
		case "doctor", "check":
			return runDoctor(args[1:])
		case "sessions":
			return runSessions(args[1:])
		case "stats":
			return runStats(args[1:])
		case "version":
			return runVersion(args[1:])
		case "help":
			printUsage()
			return nil
		}
	}

	fs := flag.NewFlagSet("oval", flag.ContinueOnError)
	fs.Usage = printUsage

	var (
		workspace    string
		modelName    string
		agentName    string
		noSandbox    bool
		sandboxNet   bool
		continueLast bool
		forceNew     bool
		resumeID     string
		resumePath   string
		globalDirArg string
		modelID      string
		thinking     string
		showVersion  bool
	)

	fs.StringVar(&globalDirArg, "global-dir", "", "Override the global ~/.oval directory (used by /refresh)")
	fs.StringVar(&workspace, "workspace", ".", "Path to workspace directory")
	fs.StringVar(&workspace, "w", ".", "Shorthand for --workspace")
	fs.StringVar(&modelName, "model", "", "Override active LLM model profile")
	fs.StringVar(&modelName, "m", "", "Shorthand for --model")
	fs.StringVar(&agentName, "agent", "", "Override active agent persona")
	fs.StringVar(&agentName, "a", "", "Shorthand for --agent")
	fs.BoolVar(&noSandbox, "no-sandbox", false, "Disable OS-native sandbox and run file/shell tools directly on host")
	fs.BoolVar(&sandboxNet, "sandbox-net", false, "Allow outbound network inside the sandbox for this session (allow_all)")
	fs.BoolVar(&continueLast, "continue", false, "Resume most recent JSONL session in this workspace")
	fs.BoolVar(&continueLast, "c", false, "Shorthand for --continue")
	fs.BoolVar(&forceNew, "new", false, "Start a fresh session (overrides sessions.auto_resume)")
	fs.BoolVar(&forceNew, "n", false, "Shorthand for --new")
	fs.StringVar(&resumeID, "resume", "", "Resume specific session ID or prefix")
	fs.StringVar(&resumeID, "r", "", "Shorthand for --resume")
	fs.StringVar(&resumePath, "resume-file", "", "Resume an exact JSONL session file (used by /refresh)")
	fs.StringVar(&modelID, "model-id", "", "Override active model ID within the selected profile (used by /refresh)")
	fs.StringVar(&thinking, "thinking", "", "Override active thinking level (used by /refresh)")
	fs.BoolVar(&showVersion, "version", false, "Print ovalcode version and exit")
	fs.BoolVar(&showVersion, "v", false, "Shorthand for --version")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if showVersion {
		fmt.Println(version.OneLine())
		return nil
	}

	// Optional positional workspace path: `oval ./my-project`
	if fs.NArg() > 0 && workspace == "." {
		workspace = fs.Arg(0)
	}

	// Auto-bootstrap ~/.oval on first run so `oval` works with zero manual setup steps.
	globalDir := globalDirArg
	if globalDir == "" {
		var err error
		globalDir, err = config.GlobalDir()
		if err != nil {
			return err
		}
	}
	if created, initErr := config.InitGlobal(globalDir); initErr != nil {
		return initErr
	} else if len(created) > 0 {
		fmt.Fprintf(os.Stderr, "oval: initialized %s (edit settings.json to customize models)\n", globalDir)
	}
	_, _ = selfdocs.Sync(globalDir)

	cfg, err := config.Load(globalDir, workspace)
	if err != nil {
		return err
	}

	backend := sandbox.Backend(cfg.Settings.Sandbox.Backend)
	if noSandbox {
		backend = sandbox.BackendNone
	}
	sandboxProvider, err := sandbox.NewProvider(backend)
	if err != nil {
		sandboxProvider = sandbox.NewUnavailableProvider(backend, err)
	}

	netOverride := ""
	if sandboxNet {
		netOverride = config.NetworkPolicyAllowAll
	}

	if resumePath != "" && resumeID != "" {
		return errors.New("use only one of --resume or --resume-file")
	}
	if resumePath != "" {
		resumePath, err = filepath.Abs(resumePath)
		if err != nil {
			return fmt.Errorf("resolve session file: %w", err)
		}
		info, statErr := os.Stat(resumePath)
		if statErr != nil || info.IsDir() {
			return fmt.Errorf("session file %q is not readable: %w", resumePath, statErr)
		}
	} else if resumeID != "" {
		resumePath, err = session.FindByID(cfg.GlobalDir, cfg.WorkspaceDir, resumeID)
		if err != nil {
			return fmt.Errorf("locate session %q: %w", resumeID, err)
		}
	} else if !forceNew && (continueLast || cfg.Settings.Sessions.AutoResume) {
		resumePath, err = session.FindLatest(cfg.GlobalDir, cfg.WorkspaceDir)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				if continueLast {
					fmt.Fprintf(os.Stderr, "oval: no prior session for %s; starting fresh\n", cfg.WorkspaceDir)
				}
			} else {
				return err
			}
		}
	}

	ctx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()

	engine, err := core.NewEngine(core.Options{
		Config:            cfg,
		SandboxProvider:   sandboxProvider,
		ResumeSessionPath: resumePath,
		ModelOverride:     modelName,
		ModelIDOverride:   modelID,
		ThinkingOverride:  thinking,
		AgentOverride:     agentName,
		NetworkOverride:   netOverride,
	})
	if err != nil {
		return err
	}

	startCtx, cancelStart := context.WithTimeout(ctx, 15*time.Second)
	if err := engine.Start(startCtx); err != nil {
		cancelStart()
		reportStartupFailure(ctx, sandboxProvider, err)
		return errAlreadyReported
	}
	cancelStart()

	shutdownDone := false
	defer func() {
		if shutdownDone {
			return
		}
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := engine.Shutdown(shutdownCtx); err != nil {
			fmt.Fprintf(os.Stderr, "oval: shutdown warning: %v\n", err)
		}
	}()

	var restartRequest *tui.RestartRequest
	restartCmd := func(request tui.RestartRequest) tea.Cmd {
		requestCopy := request
		restartRequest = &requestCopy
		return tea.Quit
	}
	if err := tui.RunWithRestart(engine, restartCmd); err != nil {
		return err
	}
	if restartRequest == nil {
		return nil
	}

	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate current oval executable: %w", err)
	}
	plan, err := makeRestartPlan(executable, *restartRequest)
	if err != nil {
		return err
	}
	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancelShutdown()
	shutdownDone = true
	if err := engine.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shutdown before refresh: %w", err)
	}
	return replaceProcess(plan)
}

func runSetup(args []string) error {
	fs := flag.NewFlagSet("oval setup", flag.ContinueOnError)
	var sandboxOnly bool
	fs.BoolVar(&sandboxOnly, "sandbox", false, "Jump straight to OS-native sandbox checks and guided installation")
	fs.BoolVar(&sandboxOnly, "s", false, "Shorthand for --sandbox")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	globalDir, err := config.GlobalDir()
	if err != nil {
		return err
	}

	res, err := setup.Run(setup.Options{
		GlobalDir:   globalDir,
		SandboxOnly: sandboxOnly,
	})
	if err != nil {
		return err
	}
	if !res.Saved {
		fmt.Println("Setup cancelled (no changes written).")
		return nil
	}

	fmt.Printf("✓ Saved configuration to %s\n", res.SettingsPath)
	fmt.Printf("  Default model: %s (%s / %s)\n", res.ProfileName, res.Profile.Dialect, res.Profile.Model)
	if src := res.Profile.APIKeySource(); src != "" {
		fmt.Printf("  API key:       %s\n", src)
	}
	fmt.Printf("  Sandbox:       backend=%s, network=%s\n", res.Sandbox.Backend, res.Sandbox.Network.DefaultPolicy)
	if len(res.Sandbox.ROPaths) > 0 {
		fmt.Printf("  Extra RO dirs: %s\n", strings.Join(res.Sandbox.ROPaths, ", "))
	}

	if envName := res.Profile.ConfiguredEnvVar(); envName != "" && res.Profile.ResolveAPIKey() == "" {
		fmt.Printf("\n! Export your API key before launching (or re-run `oval setup` to save a key in ~/.oval/settings.json):\n  export %s=<your-key>\n", envName)
	}

	if res.PreflightErr != nil && res.PreflightReport != nil && len(res.PreflightReport.Remediation) > 0 {
		fmt.Printf("\nOS-native sandbox is not ready yet. Re-run `oval setup --sandbox` anytime or run:\n")
		for _, step := range res.PreflightReport.Remediation {
			fmt.Printf("  %s\n", step)
		}
		fmt.Printf("\nThen verify with `oval doctor` and launch with `oval` (or `ov`, or `oval --no-sandbox`).\n")
	} else {
		fmt.Printf("\nReady! Launch anytime with `oval` (or `ov`).\n")
	}
	return nil
}

func runInit(args []string) error {
	fs := flag.NewFlagSet("oval init", flag.ContinueOnError)
	var (
		project   bool
		workspace string
	)
	fs.BoolVar(&project, "project", false, "Initialize a project-local ./.oval/ directory")
	fs.BoolVar(&project, "p", false, "Shorthand for --project")
	fs.StringVar(&workspace, "workspace", ".", "Workspace directory for --project")
	fs.StringVar(&workspace, "w", ".", "Shorthand for --workspace")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	if project {
		created, err := config.InitProject(workspace)
		if err != nil {
			return err
		}
		if len(created) == 0 {
			fmt.Println("Project .oval/ is already initialized.")
		} else {
			fmt.Println("Initialized project .oval/:")
			for _, p := range created {
				fmt.Printf("  + %s\n", p)
			}
		}
		return nil
	}

	globalDir, err := config.GlobalDir()
	if err != nil {
		return err
	}
	created, err := config.InitGlobal(globalDir)
	if err != nil {
		return err
	}
	if synced, serr := selfdocs.Sync(globalDir); serr == nil {
		created = append(created, synced...)
	}
	if len(created) == 0 {
		fmt.Printf("Global %s is already initialized.\n", globalDir)
	} else {
		fmt.Printf("Initialized %s:\n", globalDir)
		for _, p := range created {
			fmt.Printf("  + %s\n", p)
		}
	}
	return nil
}

func runSessions(args []string) error {
	fs := flag.NewFlagSet("oval sessions", flag.ContinueOnError)
	var workspace string
	fs.StringVar(&workspace, "workspace", ".", "Workspace directory")
	fs.StringVar(&workspace, "w", ".", "Shorthand for --workspace")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	query := strings.TrimSpace(strings.Join(fs.Args(), " "))

	cfg, err := config.Load("", workspace)
	if err != nil {
		return err
	}
	items, err := session.List(cfg.GlobalDir, cfg.WorkspaceDir)
	if err != nil {
		return err
	}
	var filtered []session.Summary
	for _, item := range items {
		if item.MatchesQuery(query) {
			filtered = append(filtered, item)
		}
	}
	if len(filtered) == 0 {
		if query != "" {
			fmt.Printf("No sessions matching %q in %s\n", query, cfg.WorkspaceDir)
		} else {
			fmt.Printf("No saved sessions for %s\n", cfg.WorkspaceDir)
		}
		return nil
	}
	if query != "" {
		fmt.Printf("Sessions matching %q in %s (%d/%d):\n", query, cfg.WorkspaceDir, len(filtered), len(items))
	} else {
		fmt.Printf("Sessions for %s (%d):\n", cfg.WorkspaceDir, len(filtered))
	}
	for _, item := range filtered {
		costPart := ""
		if item.Totals.CostUSD > 0 {
			costPart = fmt.Sprintf("  $%.4f", item.Totals.CostUSD)
		}
		fmt.Printf("  %-22s  %2dt  ↑%-6s ↓%-6s%s  %s\n",
			item.ID, item.Totals.Turns,
			formatCompactTokens(item.Totals.InputTokens),
			formatCompactTokens(item.Totals.OutputTokens),
			costPart,
			item.Preview,
		)
	}
	fmt.Printf("\nResume with: oval -r <session-id>  (or open `/sessions` inside the TUI)\n")
	return nil
}

func runStats(args []string) error {
	fs := flag.NewFlagSet("oval stats", flag.ContinueOnError)
	var (
		allProjects bool
		asJSON      bool
		workspace   string
	)
	fs.BoolVar(&allProjects, "all", false, "Aggregate stats across all projects, sandboxes, and models")
	fs.BoolVar(&allProjects, "a", false, "Shorthand for --all")
	fs.BoolVar(&asJSON, "json", false, "Output raw JSON report")
	fs.StringVar(&workspace, "workspace", ".", "Workspace directory (ignored when --all is set)")
	fs.StringVar(&workspace, "w", ".", "Shorthand for --workspace")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	globalDir, err := config.GlobalDir()
	if err != nil {
		return err
	}

	var (
		rep   *session.StatsReport
		title string
	)
	if allProjects {
		rep, err = session.ComputeGlobalStats(globalDir)
		title = "All Projects (Global)"
	} else {
		absWS, aerr := filepath.Abs(workspace)
		if aerr != nil {
			return aerr
		}
		rep, err = session.ComputeWorkspaceStats(globalDir, absWS)
		title = "Project: " + absWS
	}
	if err != nil {
		return err
	}

	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(rep)
	}

	fmt.Printf("ovalcode stats — %s\n", title)
	fmt.Printf("  Sessions: %d  |  Turns: %d\n", rep.Totals.Sessions, rep.Totals.Turns)
	fmt.Printf("  Tokens:   in %s  out %s", formatCompactTokens(rep.Totals.InputTokens), formatCompactTokens(rep.Totals.OutputTokens))
	if pct := rep.Totals.CacheHitPercent(); pct > 0 {
		fmt.Printf("  (cache read %d%% / %s)", pct, formatCompactTokens(rep.Totals.CacheReadTokens))
	}
	fmt.Println()
	if rep.Totals.CostUSD > 0 {
		fmt.Printf("  Cost:     $%.4f\n", rep.Totals.CostUSD)
	}

	if allProjects && len(rep.Projects) > 0 {
		fmt.Printf("\nBy Project:\n")
		for _, p := range rep.Projects {
			fmt.Printf("  %-36s  %2ds %3dt  ↑%-7s ↓%-7s  R%2d%%  $%.4f\n",
				p.Key, p.Totals.Sessions, p.Totals.Turns,
				formatCompactTokens(p.Totals.InputTokens), formatCompactTokens(p.Totals.OutputTokens),
				p.Totals.CacheHitPercent(), p.Totals.CostUSD)
		}
	}

	if len(rep.Sandboxes) > 0 {
		fmt.Printf("\nBy Sandbox:\n")
		for _, s := range rep.Sandboxes {
			fmt.Printf("  %-36s  %2ds %3dt  ↑%-7s ↓%-7s  R%2d%%  $%.4f\n",
				s.Key, s.Totals.Sessions, s.Totals.Turns,
				formatCompactTokens(s.Totals.InputTokens), formatCompactTokens(s.Totals.OutputTokens),
				s.Totals.CacheHitPercent(), s.Totals.CostUSD)
		}
	}

	if len(rep.Models) > 0 {
		fmt.Printf("\nBy Model:\n")
		for _, m := range rep.Models {
			fmt.Printf("  %-36s  %2ds %3dt  ↑%-7s ↓%-7s  R%2d%%  $%.4f\n",
				m.Key, m.Totals.Sessions, m.Totals.Turns,
				formatCompactTokens(m.Totals.InputTokens), formatCompactTokens(m.Totals.OutputTokens),
				m.Totals.CacheHitPercent(), m.Totals.CostUSD)
		}
	}

	if !allProjects && len(rep.Sessions) > 0 {
		fmt.Printf("\nRecent Sessions:\n")
		for i, s := range rep.Sessions {
			if i >= 10 {
				fmt.Printf("  … +%d more sessions\n", len(rep.Sessions)-10)
				break
			}
			fmt.Printf("  %-24s  %3dt  ↑%-7s ↓%-7s  R%2d%%  $%.4f\n",
				s.ID, s.Totals.Turns,
				formatCompactTokens(s.Totals.InputTokens), formatCompactTokens(s.Totals.OutputTokens),
				s.Totals.CacheHitPercent(), s.Totals.CostUSD)
		}
	}
	return nil
}

func formatCompactTokens(n int) string {
	if n >= 1_000_000 {
		return fmt.Sprintf("%.2fM", float64(n)/1_000_000.0)
	}
	if n >= 1000 {
		return fmt.Sprintf("%.1fk", float64(n)/1000.0)
	}
	return fmt.Sprintf("%d", n)
}

func runVersion(args []string) error {
	fs := flag.NewFlagSet("oval version", flag.ContinueOnError)
	var (
		verbose bool
		allDeps bool
		asJSON  bool
	)
	fs.BoolVar(&verbose, "verbose", false, "Show build metadata, direct Go modules, and host tool versions")
	fs.BoolVar(&verbose, "v", false, "Shorthand for --verbose")
	fs.BoolVar(&allDeps, "all", false, "Include all transitive Go module dependencies")
	fs.BoolVar(&asJSON, "json", false, "Output version and dependency metadata as JSON")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	if !verbose && !allDeps && !asJSON {
		fmt.Println(version.OneLine())
		return nil
	}

	info := version.Current()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	info.HostTools = version.DetectHostTools(ctx)

	if asJSON {
		if !allDeps {
			info.AllDeps = nil
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(info)
	}

	fmt.Printf("ovalcode %s\n", version.Short())
	if info.Commit != "" {
		commitLine := info.Commit
		if info.Dirty {
			commitLine += " (dirty)"
		}
		fmt.Printf("  Commit:     %s\n", commitLine)
	}
	if info.BuildDate != "" {
		fmt.Printf("  Built:      %s\n", info.BuildDate)
	}
	fmt.Printf("  Go:         %s (%s/%s)\n", info.GoVersion, info.OS, info.Arch)

	if len(info.DirectDeps) > 0 {
		fmt.Println("\nDirect Go dependencies (compiled-in):")
		for _, d := range info.DirectDeps {
			fmt.Printf("  %-38s %s\n", d.Path, d.Version)
		}
	}
	if allDeps && len(info.AllDeps) > 0 {
		fmt.Printf("\nAll Go modules (%d compiled-in):\n", len(info.AllDeps))
		for _, d := range info.AllDeps {
			extra := ""
			if d.Replace != "" {
				extra = " => " + d.Replace
			}
			fmt.Printf("  %-46s %s%s\n", d.Path, d.Version, extra)
		}
	}
	if len(info.HostTools) > 0 {
		fmt.Println("\nHost runtime tools:")
		for _, tool := range info.HostTools {
			switch {
			case tool.Error != "":
				fmt.Printf("  %-6s %s\n", tool.Name+":", tool.Error)
			case tool.Version != "":
				status := ""
				if tool.MinVersion != "" {
					if tool.MeetsMin {
						status = fmt.Sprintf(" (min %s ✓)", tool.MinVersion)
					} else {
						status = fmt.Sprintf(" (older than tested min %s !)", tool.MinVersion)
					}
				}
				fmt.Printf("  %-6s %s (%s)%s\n", tool.Name+":", tool.Version, tool.Path, status)
			default:
				fmt.Printf("  %-6s %s (%s)\n", tool.Name+":", tool.RawOutput, tool.Path)
			}
		}
	}
	return nil
}

func runDoctor(args []string) error {
	fs := flag.NewFlagSet("oval doctor", flag.ContinueOnError)
	var (
		workspace string
		verbose   bool
	)
	fs.StringVar(&workspace, "workspace", ".", "Workspace directory")
	fs.StringVar(&workspace, "w", ".", "Shorthand for --workspace")
	fs.BoolVar(&verbose, "verbose", false, "Also show compiled-in Go module dependency versions")
	fs.BoolVar(&verbose, "v", false, "Shorthand for --verbose")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	globalDir, err := config.GlobalDir()
	if err != nil {
		return err
	}
	if created, err := config.InitGlobal(globalDir); err == nil && len(created) > 0 {
		fmt.Printf("✓ Initialized %s\n", globalDir)
	}
	_, _ = selfdocs.Sync(globalDir)

	cfg, err := config.Load(globalDir, workspace)
	if err != nil {
		fmt.Printf("✗ Config error: %v\n", err)
		return errAlreadyReported
	}

	verInfo := version.Current()
	fmt.Printf("ovalcode doctor (%s)\n\n", cfg.WorkspaceDir)
	fmt.Printf("✓ ovalcode:    %s\n", strings.TrimPrefix(version.OneLine(), "ovalcode "))
	fmt.Printf("✓ Config:      %s (backend=%s, network=%s, auto_resume=%v, auto_compact=%s, host_allowlist=%v)\n",
		cfg.GlobalDir, cfg.Settings.Sandbox.Backend, cfg.Settings.Sandbox.Network.DefaultPolicy, cfg.Settings.Sessions.AutoResume, config.FormatAutoCompactPercent(cfg.Settings.Sessions.AutoCompactPercent), cfg.Settings.Tools.HostAllowlist)
	fmt.Printf("✓ Prompt:      %s\n", cfg.PromptSummary(cfg.Settings.DefaultAgent))
	if docs, derr := selfdocs.List(globalDir); derr == nil && len(docs) > 0 {
		fmt.Printf("✓ Docs:        %s (%d files synced)\n", selfdocs.Dir(globalDir), len(docs))
	}
	for _, w := range cfg.Warnings {
		fmt.Printf("! Config warn: %s\n", w)
	}

	// Check active LLM profile readiness (API key or local server ping).
	prof, _ := cfg.Model(cfg.Settings.DefaultModel)
	checkLLMProfile(cfg.Settings.DefaultModel, prof)

	// Check host Git binary and minimum version (>= 2.38.0 for merge-tree --write-tree).
	toolCtx, toolCancel := context.WithTimeout(context.Background(), 5*time.Second)
	gitTool := version.DetectTool(toolCtx, "git", []string{"--version"}, version.TestedMinGit)
	toolCancel()
	switch {
	case gitTool.Error != "":
		fmt.Printf("! Git:         %s (host Git features require git >= %s)\n", gitTool.Error, version.TestedMinGit)
	case gitTool.Version != "" && !gitTool.MeetsMin:
		fmt.Printf("! Git:         %s (v%s — older than tested min v%s needed for merge-tree preview)\n", gitTool.Path, gitTool.Version, version.TestedMinGit)
	case gitTool.Version != "":
		fmt.Printf("✓ Git:         %s (v%s)\n", gitTool.Path, gitTool.Version)
	default:
		fmt.Printf("✓ Git:         %s\n", gitTool.Path)
	}

	// Check OS-native sandbox backend (bwrap on Linux/WSL2, Seatbelt on macOS, or opt-in none).
	backend := sandbox.Backend(cfg.Settings.Sandbox.Backend)
	sandboxProvider, err := sandbox.NewProvider(backend)
	if err != nil {
		fmt.Printf("✗ Sandbox:     %v\n", err)
		return errAlreadyReported
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	report, err := sandboxProvider.Preflight(ctx)
	if err != nil {
		fmt.Printf("✗ Sandbox:     %s not ready (%v)\n", sandboxProvider.Backend(), err)
		if report != nil && len(report.Remediation) > 0 {
			fmt.Printf("\nNext steps:\n")
			for _, step := range report.Remediation {
				fmt.Printf("  %s\n", step)
			}
		}
		return errAlreadyReported
	}
	if sandboxProvider.Backend() == sandbox.BackendNone {
		fmt.Printf("! Sandbox:     UNSANDBOXED (backend=none; commands execute directly on host)\n")
	} else {
		toolNote := ""
		if report != nil && report.ToolPath != "" {
			toolNote = " (" + report.ToolPath + ")"
		}
		fmt.Printf("✓ Sandbox:     %s ready%s (network=%s)\n", sandboxProvider.Backend(), toolNote, cfg.Settings.Sandbox.Network.DefaultPolicy)
	}

	if verbose && len(verInfo.DirectDeps) > 0 {
		fmt.Printf("\nCompiled-in Go modules:\n")
		for _, d := range verInfo.DirectDeps {
			fmt.Printf("  %-38s %s\n", d.Path, d.Version)
		}
	}

	fmt.Printf("\nEverything is ready. Run `oval` (or `ov`) to start!\n")
	return nil
}

func checkLLMProfile(name string, prof config.ModelProfile) {
	if src := prof.APIKeySource(); src != "" {
		fmt.Printf("✓ LLM profile: %s (%s / %s, key from %s)\n", name, prof.Dialect, prof.Model, src)
		return
	}
	if envName := prof.ConfiguredEnvVar(); envName != "" {
		fmt.Printf("! LLM profile: %s (%s / %s) — env %s is not set (or paste a key via `oval setup`)\n", name, prof.Dialect, prof.Model, envName)
		return
	}

	// Local / keyless endpoint: quick reachability check.
	probeURL := strings.TrimRight(prof.BaseURL, "/")
	if prof.Dialect == config.DialectOllama {
		probeURL += "/api/tags"
	} else {
		probeURL += "/models"
	}
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get(probeURL)
	if err != nil {
		fmt.Printf("! LLM profile: %s (%s / %s) — endpoint %s not reachable right now\n", name, prof.Dialect, prof.Model, prof.BaseURL)
		return
	}
	_ = resp.Body.Close()
	fmt.Printf("✓ LLM profile: %s (%s / %s, endpoint reachable)\n", name, prof.Dialect, prof.Model)
}

func reportStartupFailure(ctx context.Context, prov sandbox.Provider, startErr error) {
	fmt.Fprintf(os.Stderr, "oval: failed to start workspace session\n  %v\n", startErr)
	checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if report, err := prov.Preflight(checkCtx); err != nil && report != nil && len(report.Remediation) > 0 {
		fmt.Fprintln(os.Stderr, "\nNext steps (or run `oval setup` / `oval doctor`):")
		for _, step := range report.Remediation {
			fmt.Fprintf(os.Stderr, "  %s\n", step)
		}
	}
}

func printUsage() {
	fmt.Print(`ovalcode — personal AI coding agent harness with OS-native sandboxing
(CLI shorthands: oval, ov)

Usage:
  oval [flags] [workspace]        Launch TUI in current directory (auto-initializes ~/.oval/)
  oval setup [--sandbox]          Interactive setup wizard (LLM, models, OS-native sandbox)
  oval doctor [--verbose]         Check versions, config, LLM endpoint, git, and OS sandbox
  oval version [--verbose|--json] Show ovalcode version, compiled Go modules, and host tools
  oval init [--project]           Create starter ~/.oval/ (or ./.oval/ with --project)
  oval sessions [query]           List or search saved JSONL sessions for the current workspace
  oval stats [--all] [--json]     Show cumulative token & cost stats per project, sandbox, and model

Flags:
  -v, --version                   Print ovalcode version and exit
  -c, --continue                  Resume the most recent session in this workspace
  -n, --new                       Start a fresh session (overrides sessions.auto_resume)
  -r, --resume <id>               Resume a specific session ID (or unique prefix)
      --resume-file <path>        Resume an exact JSONL session file (used by /refresh)
      --global-dir <dir>          Override the global ~/.oval directory (used by /refresh)
  -m, --model <profile>           Select model profile from ~/.oval/settings.json
      --model-id <id>             Select a model ID within the active profile
      --thinking <level>          Set thinking level for this process
  -a, --agent <name>              Select agent persona from .oval/agents.json
  -w, --workspace <dir>           Workspace directory (default ".")
      --no-sandbox                Disable OS-native sandbox and run commands directly on host
      --sandbox-net               Allow outbound network inside the sandbox for this session
`)
}
