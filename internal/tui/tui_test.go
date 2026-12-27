package tui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/LukeKvamme/ovalcode/internal/config"
	"github.com/LukeKvamme/ovalcode/internal/core"
	"github.com/LukeKvamme/ovalcode/internal/git"
	"github.com/LukeKvamme/ovalcode/internal/llm"
	"github.com/LukeKvamme/ovalcode/internal/sandbox"
	"github.com/LukeKvamme/ovalcode/internal/session"
	"github.com/LukeKvamme/ovalcode/internal/tools"
)

type stubEngine struct {
	cfg                   *config.Resolved
	events                chan core.Event
	sent                  []string
	switched              string
	selectedProfile       string
	selectedModel         string
	catalog               *core.ModelCatalog
	sessions              []session.Summary
	switchedSession       string
	savedDefaultModel     int
	savedDefaultThink     int
	savedDefaultBoth      int
	savedUITheme          string
	thinking              string
	reloadedPrompts       int
	canceled              bool
	compactStarted        chan context.Context
	compactRelease        chan struct{}
	compactErr            error
	approvalID            string
	approvalDecision      core.ApprovalDecision
	gitStatus             *git.StatusReport
	gitBranches           []git.Branch
	gitWorktrees          []git.Worktree
	gitDiffOut            string
	gitCommitDraft        string
	gitCommittedMsg       string
	gitPushed             string
	gitCreatedWT          string
	gitSwitchedBranch     string
	gitCreatedBranch      string
	gitDeletedBranch      string
	gitDeletedForce       bool
	gitMergedBranch       string
	switchedWorkspace     string
	switchWorkspaceErr    error
	switchWorkspaceRecErr error
	recoveryAction        core.SandboxRecoveryAction
	restartDaemonCalls    int
	restartDaemonErr      error
	exitPlan              core.ExitPlan
	exitPlanErr           error
	approvedExit          *core.ExitPlan
}

func (s *stubEngine) Events() <-chan core.Event  { return s.events }
func (s *stubEngine) Config() *config.Resolved   { return s.cfg }
func (s *stubEngine) SendMessage(t string) error { s.sent = append(s.sent, t); return nil }
func (s *stubEngine) CancelTurn()                { s.canceled = true }
func (s *stubEngine) RespondApproval(id string, dec core.ApprovalDecision) {
	s.approvalID = id
	s.approvalDecision = dec
}
func (s *stubEngine) SwitchModel(n string) error { s.switched = n; return nil }
func (s *stubEngine) SelectModel(prof, model string) error {
	s.selectedProfile = prof
	s.selectedModel = model
	return nil
}
func (s *stubEngine) DiscoverAllModels(context.Context) (*core.ModelCatalog, error) {
	if s.catalog != nil {
		return s.catalog, nil
	}
	return &core.ModelCatalog{}, nil
}
func (s *stubEngine) SaveDefaultModel() (string, error) {
	s.savedDefaultModel++
	return "/tmp/settings.json", nil
}
func (s *stubEngine) SaveDefaultThinking() (string, error) {
	s.savedDefaultThink++
	return "/tmp/settings.json", nil
}
func (s *stubEngine) SaveDefaults() (string, error) {
	s.savedDefaultBoth++
	return "/tmp/settings.json", nil
}
func (s *stubEngine) SetAutoResume(enabled bool) error {
	s.cfg.Settings.Sessions.AutoResume = enabled
	return nil
}
func (s *stubEngine) SetAutoCompactPercent(pct int) error {
	s.cfg.Settings.Sessions.AutoCompactPercent = pct
	return nil
}
func (s *stubEngine) SetUIPrefs(showThinking, showTools bool) error {
	s.cfg.Settings.UI.ShowThinking = showThinking
	s.cfg.Settings.UI.ShowTools = showTools
	return nil
}
func (s *stubEngine) SetUITheme(themeName string) error {
	s.savedUITheme = themeName
	if s.cfg != nil {
		s.cfg.Settings.UI.Theme = themeName
	}
	return nil
}
func (s *stubEngine) SetSandboxLifecycle(lifecycle string) error {
	s.cfg.Settings.Sandbox.Lifecycle = lifecycle
	return nil
}
func (s *stubEngine) SetSandboxFeatures(features []string) error {
	s.cfg.Settings.Sandbox.Features = append([]string(nil), features...)
	return nil
}
func (s *stubEngine) ReloadPrompts() (string, error) {
	s.reloadedPrompts++
	gp, rp, am, pi, err := config.LoadPromptFiles(s.cfg.GlobalDir, s.cfg.WorkspaceDir)
	if err != nil {
		return "", err
	}
	s.cfg.GlobalSystemPrompt = gp
	s.cfg.RepoSystemPrompt = rp
	s.cfg.AgentsMD = am
	s.cfg.ProjectInstructions = pi
	return s.cfg.PromptSummary(s.cfg.Settings.DefaultAgent), nil
}
func (s *stubEngine) SetThinking(level string) error {
	norm, err := config.NormalizeThinkingLevel(level)
	if err != nil {
		return err
	}
	s.thinking = norm
	return nil
}
func (s *stubEngine) Thinking() string         { return s.thinking }
func (s *stubEngine) SwitchAgent(string) error { return nil }
func (s *stubEngine) ListModels(context.Context) ([]string, []llm.ModelInfo, error) {
	return s.cfg.ModelNames(), nil, nil
}
func (s *stubEngine) CompactHistory(ctx context.Context) error {
	if s.compactStarted != nil {
		s.compactStarted <- ctx
	}
	if s.compactRelease != nil {
		select {
		case <-s.compactRelease:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return s.compactErr
}
func (s *stubEngine) ResetSandbox(context.Context) error { return nil }
func (s *stubEngine) WarmSandbox(_ context.Context, _ string) (*sandbox.WarmResult, error) {
	return &sandbox.WarmResult{Revoked: true}, nil
}
func (s *stubEngine) StopSandbox(context.Context) error { return nil }
func (s *stubEngine) RestartSandboxDaemon(context.Context) error {
	s.restartDaemonCalls++
	return s.restartDaemonErr
}
func (s *stubEngine) SandboxStatus(context.Context) (core.SandboxStatusEvent, error) {
	return core.SandboxStatusEvent{State: "running", DisplayName: "ovalcode-test", NetworkMode: "deny_all"}, nil
}
func (s *stubEngine) PlanExit(context.Context) (core.ExitPlan, error) {
	return s.exitPlan, s.exitPlanErr
}
func (s *stubEngine) ApproveExit(plan core.ExitPlan) {
	cp := plan
	s.approvedExit = &cp
}
func (s *stubEngine) ClearHistory() error                { return nil }
func (s *stubEngine) SessionInfo() (string, string, int) { return "sess-1", "/tmp/sess-1.jsonl", 2 }
func (s *stubEngine) ListSessions() ([]session.Summary, error) {
	return s.sessions, nil
}
func (s *stubEngine) SwitchSession(path string) error {
	s.switchedSession = path
	return nil
}
func (s *stubEngine) WorkspaceStats() (*session.StatsReport, error) {
	return &session.StatsReport{
		Totals: session.Totals{Sessions: 2, Turns: 5, InputTokens: 25000, OutputTokens: 3200, CacheReadTokens: 12000, CostUSD: 0.042},
		Sandboxes: []session.BucketStats{
			{Key: "ovalcode-my-game-direct-1234", Totals: session.Totals{Sessions: 2, Turns: 5, InputTokens: 25000, OutputTokens: 3200, CostUSD: 0.042}},
		},
	}, nil
}
func (s *stubEngine) GlobalStats() (*session.StatsReport, error) {
	return &session.StatsReport{
		Totals: session.Totals{Sessions: 4, Turns: 12, InputTokens: 80000, OutputTokens: 9000, CacheReadTokens: 40000, CostUSD: 0.125},
		Projects: []session.BucketStats{
			{Key: "/tmp/my-game", Totals: session.Totals{Sessions: 2, Turns: 5, InputTokens: 25000, OutputTokens: 3200, CostUSD: 0.042}},
		},
		Models: []session.BucketStats{
			{Key: "openrouter/meta/muse-ember-1.1", Totals: session.Totals{Sessions: 4, Turns: 12, InputTokens: 80000, OutputTokens: 9000, CostUSD: 0.125}},
		},
	}, nil
}
func (s *stubEngine) GitStatus(context.Context) (*git.StatusReport, error) {
	if s.gitStatus != nil {
		return s.gitStatus, nil
	}
	return &git.StatusReport{Repo: git.RepoInfo{IsGitRepo: true, Branch: "main"}}, nil
}
func (s *stubEngine) GitInit(context.Context) error { return nil }
func (s *stubEngine) GitDiff(context.Context, bool, string) (string, error) {
	if s.gitDiffOut != "" {
		return s.gitDiffOut, nil
	}
	return "diff --git a/a.go b/a.go\n@@ -1 +1 @@\n-old\n+new\n", nil
}
func (s *stubEngine) GitStage(context.Context, ...string) error      { return nil }
func (s *stubEngine) GitStageAll(context.Context) error              { return nil }
func (s *stubEngine) GitUnstage(context.Context, ...string) error    { return nil }
func (s *stubEngine) GitUnstageAll(context.Context) error            { return nil }
func (s *stubEngine) GitDiscard(context.Context, string, bool) error { return nil }
func (s *stubEngine) GitCommit(_ context.Context, msg string) (git.CommitResult, error) {
	s.gitCommittedMsg = msg
	return git.CommitResult{ShortSHA: "abc1234", Subject: msg}, nil
}
func (s *stubEngine) GitGenerateCommitMessage(context.Context) (string, error) {
	if s.gitCommitDraft != "" {
		return s.gitCommitDraft, nil
	}
	return "feat: drafted message", nil
}
func (s *stubEngine) GitFetch(context.Context, string) (string, error) { return "Fetched origin", nil }
func (s *stubEngine) GitPullFF(context.Context, string) (string, error) {
	return "Already up to date.", nil
}
func (s *stubEngine) GitPushPreview(context.Context, string, string) (*git.PushPlan, error) {
	return &git.PushPlan{
		Remote:      "origin",
		Branch:      "main",
		IsProtected: true,
		Commits:     []git.CommitEntry{{ShortSHA: "abc1234", Subject: "feat: test", RelTime: "1m ago"}},
	}, nil
}
func (s *stubEngine) GitPush(_ context.Context, remote, branch string) (string, error) {
	s.gitPushed = remote + "/" + branch
	return "Pushed " + branch, nil
}
func (s *stubEngine) GitWorktreeList(context.Context) ([]git.Worktree, error) {
	return s.gitWorktrees, nil
}
func (s *stubEngine) GitWorktreeAdd(_ context.Context, branch, _ string) (*git.Worktree, error) {
	s.gitCreatedWT = branch
	return &git.Worktree{Branch: branch, Path: "/tmp/wt/" + branch, Managed: true}, nil
}
func (s *stubEngine) GitWorktreeRemove(context.Context, string, bool) error { return nil }
func (s *stubEngine) GitCheckMerge(context.Context, string) (bool, []string, string, error) {
	return true, nil, " enemy.gd | 10 ++++++++++", nil
}
func (s *stubEngine) GitMergeBranch(_ context.Context, br string) (string, error) {
	s.gitMergedBranch = br
	return "Merged " + br, nil
}
func (s *stubEngine) GitBranches(context.Context) ([]git.Branch, error) {
	return s.gitBranches, nil
}
func (s *stubEngine) GitBranchCreate(_ context.Context, name, _ string, _ bool) error {
	s.gitCreatedBranch = name
	return nil
}
func (s *stubEngine) GitBranchSwitch(_ context.Context, name string) error {
	s.gitSwitchedBranch = name
	return nil
}
func (s *stubEngine) GitBranchDelete(_ context.Context, name string, force bool) error {
	s.gitDeletedBranch = name
	s.gitDeletedForce = force
	return nil
}
func (s *stubEngine) GitBranchDiff(_ context.Context, br string) (string, error) {
	if s.gitDiffOut != "" {
		return s.gitDiffOut, nil
	}
	return "diff --git a/a.go b/a.go\n+branch " + br + "\n", nil
}
func (s *stubEngine) GitBranchMergePreview(_ context.Context, br string) (*git.MergePreview, error) {
	return &git.MergePreview{
		BaseBranch:  "main",
		Incoming:    br,
		FastForward: true,
		Clean:       true,
		DiffStat:    " ai.go | 12 ++++++++++++",
		Commits:     []git.CommitEntry{{ShortSHA: "abc1234", Subject: "feat: " + br}},
	}, nil
}
func (s *stubEngine) SwitchWorkspace(_ context.Context, targetDir string) error {
	s.switchedWorkspace = targetDir
	return s.switchWorkspaceErr
}
func (s *stubEngine) SwitchWorkspaceRecover(_ context.Context, targetDir string, action core.SandboxRecoveryAction) error {
	s.switchedWorkspace = targetDir
	s.recoveryAction = action
	return s.switchWorkspaceRecErr
}
func (s *stubEngine) ResetAndSwitchWorkspace(_ context.Context, targetDir string) error {
	s.switchedWorkspace = targetDir
	return nil
}

func TestTUIRenderingEventsAndCommands(t *testing.T) {
	cfg, err := config.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &stubEngine{
		cfg:      cfg,
		events:   make(chan core.Event, 16),
		thinking: config.ThinkingAuto,
	}

	app := NewApp(eng)
	m, _ := app.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	app = m.(*App)

	events := []core.Event{
		core.SessionReadyEvent{
			SessionID:     "20260701-abc123",
			Workspace:     "/tmp/my-game",
			Mode:          sandbox.ModeDirect,
			Branch:        "main",
			DirtyTree:     true,
			ModelProfile:  "openrouter",
			ModelName:     "meta/muse-ember-1.1",
			Thinking:      config.ThinkingMedium,
			AgentName:     "default",
			SandboxStatus: "running",
			NetworkMode:   "deny_all",
		},
		core.TurnStartedEvent{TurnID: 1},
		core.ThinkingDeltaEvent{Text: "Checking files"},
		core.ToolCallStartedEvent{CallID: "c1", Name: "bash", Target: tools.TargetSandbox, ArgsPreview: `command="go test"`},
		core.ToolOutputChunkEvent{CallID: "c1", Stream: "stdout", Data: "PASS\n"},
	}

	for _, ev := range events {
		m, _ = app.Update(coreEventMsg{ev: ev, ok: true})
		app = m.(*App)
	}

	// Verify model ID + thinking effort appear prominently on screen.
	view := app.View()
	if !strings.Contains(view.Content, "DIRECT RW") {
		t.Errorf("expected DIRECT RW badge in view:\n%s", view.Content)
	}
	if !strings.Contains(view.Content, "meta/muse-ember-1.1") || !strings.Contains(view.Content, "effort:medium") {
		t.Errorf("expected model ID and effort badge in header:\n%s", view.Content)
	}
	// In compact mode, running tool stays collapsed (no jump when finishing!).
	if strings.Contains(view.Content, "PASS") {
		t.Errorf("expected running tool output to stay collapsed in compact mode to prevent vertical jump")
	}

	// Spinner tick should not mutate viewport lines.
	beforeLines := app.viewport.TotalLineCount()
	m, _ = app.Update(spinner.TickMsg{})
	app = m.(*App)
	if app.viewport.TotalLineCount() != beforeLines {
		t.Errorf("spinner tick altered viewport line count: %d -> %d", beforeLines, app.viewport.TotalLineCount())
	}

	// Finish tool & turn.
	for _, ev := range []core.Event{
		core.ToolCallFinishedEvent{CallID: "c1", Name: "bash", Target: tools.TargetSandbox, ExitCode: 0, Duration: 25 * time.Millisecond},
		core.TextDeltaEvent{Text: "All tests pass!"},
		core.UsageUpdatedEvent{PromptTokens: 400, CompletionTokens: 100, ContextUsed: 500},
		core.TurnFinishedEvent{TurnID: 1, StopReason: "stop"},
	} {
		m, _ = app.Update(coreEventMsg{ev: ev, ok: true})
		app = m.(*App)
	}

	if !strings.Contains(app.View().Content, "All tests pass!") {
		t.Errorf("expected assistant text in view")
	}

	// Toggle tool expansion via Ctrl+O.
	m, _ = app.Update(tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl})
	app = m.(*App)
	if !app.expandTools || !strings.Contains(app.View().Content, "PASS") {
		t.Errorf("expected Ctrl+O to expand tool output PASS")
	}

	// Test /thinking and /effort aliases.
	app.handleSlashCommand("/thinking high")
	if eng.thinking != config.ThinkingHigh {
		t.Errorf("/thinking high set %q, want high", eng.thinking)
	}
	app.handleSlashCommand("/effort low")
	if eng.thinking != config.ThinkingLow {
		t.Errorf("/effort low set %q, want low", eng.thinking)
	}
	m, _ = app.Update(coreEventMsg{ev: core.ThinkingChangedEvent{Level: config.ThinkingLow}, ok: true})
	app = m.(*App)
	if !strings.Contains(app.View().Content, "effort:low") {
		t.Errorf("expected updated effort:low badge in header")
	}

	// Test right-side /help drawer: must NOT add entries to chat history, Tab switches tabs, Esc closes.
	entriesBefore := len(app.entries)
	app.handleSlashCommand("/help")
	if !app.helpOpen {
		t.Fatalf("expected /help to open side drawer")
	}
	if len(app.entries) != entriesBefore {
		t.Errorf("/help should not append chat entries (got %d -> %d)", entriesBefore, len(app.entries))
	}
	if !strings.Contains(app.View().Content, "Commands") || !strings.Contains(app.View().Content, "/thinking [lvl] or /effort [lvl]") {
		t.Errorf("expected right-side Help drawer with combined /thinking or /effort entry:\n%s", app.View().Content)
	}
	if strings.Contains(app.View().Content, "Alias for /thinking") {
		t.Errorf("expected /thinking and /effort to be combined into a single help entry")
	}

	// Tab to Keys tab.
	m, _ = app.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	app = m.(*App)
	if app.helpTab != 1 || !strings.Contains(app.View().Content, "Shift+Enter") {
		t.Errorf("expected Tab to switch help drawer to Keys tab, tab=%d", app.helpTab)
	}

	// Tab to Status tab.
	m, _ = app.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	app = m.(*App)
	if app.helpTab != 2 || !strings.Contains(app.View().Content, "sess-1.jsonl") {
		t.Errorf("expected Tab to switch help drawer to Status tab, tab=%d", app.helpTab)
	}

	// Esc closes help drawer cleanly.
	m, _ = app.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	app = m.(*App)
	if app.helpOpen {
		t.Errorf("expected Esc to close help drawer")
	}

	// Typing /thinking pops up all thinking/effort levels above composer.
	app.composer.SetValue("/thinking")
	app.syncSuggestions()
	if len(app.suggestions) != len(config.ThinkingLevels) {
		t.Fatalf("expected %d thinking suggestions, got %d", len(config.ThinkingLevels), len(app.suggestions))
	}
	popView := app.View().Content
	for _, lvl := range config.ThinkingLevels {
		if !strings.Contains(popView, lvl) {
			t.Errorf("expected suggestion popup to show level %q:\n%s", lvl, popView)
		}
	}

	// Typing `/effort h` filters down to `high`, Down picks it, Enter applies `/effort high`.
	app.composer.SetValue("/effort h")
	app.syncSuggestions()
	if len(app.suggestions) != 1 || app.suggestions[0].label != config.ThinkingHigh {
		t.Fatalf("expected filtered suggestion [high], got %+v", app.suggestions)
	}
	m, _ = app.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	app = m.(*App)
	m, _ = app.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	app = m.(*App)
	if eng.thinking != config.ThinkingHigh {
		t.Errorf("expected Down+Enter on /effort popup to apply high, got %q", eng.thinking)
	}
	if len(app.suggestions) != 0 {
		t.Errorf("expected suggestions popup to clear after applying")
	}

	// Test /show-thinking and /show-tools side tiles + stacked height exactness + /help overlay restore.
	app.composer.SetValue("/show-thinking")
	app.syncSuggestions()
	if len(app.suggestions) != 2 || app.suggestions[0].label != "on" || app.suggestions[1].label != "off" {
		t.Fatalf("expected [on, off] suggestions for /show-thinking, got %+v", app.suggestions)
	}
	app.composer.Reset()
	app.syncSuggestions()

	app.handleSlashCommand("/show-thinking on")
	app.refreshViewport()
	if !app.showThinkingTile {
		t.Fatal("expected showThinkingTile=true")
	}
	// Thinking streams into the right-side tile and redundant inline placeholder is removed from main viewport.
	if !strings.Contains(app.View().Content, "Checking files") {
		t.Errorf("expected live thinking text inside Thinking tile")
	}
	if strings.Contains(app.viewport.GetContent(), "[thinking:") {
		t.Errorf("expected inline [thinking: ...] placeholder to be hidden while Thinking tile is open")
	}

	// Turn on Tools tile too -> both stack cleanly on the right rail with exact height match.
	// When Tools tile is ON, tool calls stay out of main panel; Ctrl+O toggles compact vs expanded INSIDE the Tools tile (keeping #ms!).
	app.expandTools = false
	app.handleSlashCommand("/show-tools on")
	app.refreshViewport()
	if !app.showToolsTile {
		t.Fatal("expected showToolsTile=true")
	}
	if strings.Contains(app.viewport.GetContent(), "tool[sandbox]: bash") {
		t.Errorf("expected tool calls hidden in main viewport while Tools side tile is on")
	}
	rail := app.renderRightRail(app.rightRailWidth(), app.viewport.Height())
	if gotH, wantH := lipgloss.Height(rail), app.viewport.Height(); gotH != wantH {
		t.Errorf("stacked right rail height = %d, want exact viewport height %d", gotH, wantH)
	}
	if !strings.Contains(rail, "Thinking") || !strings.Contains(rail, "Tools") || !strings.Contains(rail, "25ms") {
		t.Errorf("expected both Thinking and Tools tiles with 25ms duration:\n%s", rail)
	}
	if strings.Contains(rail, "PASS") {
		t.Errorf("expected Tools tile output to start compact (collapsed) until Ctrl+O is pressed:\n%s", rail)
	}

	// Pressing Ctrl+O expands tool output (PASS) INSIDE the Tools tile while keeping main panel clean!
	m, _ = app.Update(tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl})
	app = m.(*App)
	if strings.Contains(app.viewport.GetContent(), "tool[sandbox]: bash") {
		t.Errorf("expected main panel to remain free of tool calls while Tools side tile is open")
	}
	expandedRail := app.renderRightRail(app.rightRailWidth(), app.viewport.Height())
	if !strings.Contains(expandedRail, "25ms") || !strings.Contains(expandedRail, "PASS") {
		t.Errorf("expected Ctrl+O to expand tool output PASS (with 25ms) inside Tools tile:\n%s", expandedRail)
	}
	// Press Ctrl+O again to collapse back to compact rows inside the Tools tile.
	m, _ = app.Update(tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl})
	app = m.(*App)
	collapsedRail := app.renderRightRail(app.rightRailWidth(), app.viewport.Height())
	if strings.Contains(collapsedRail, "PASS") || !strings.Contains(collapsedRail, "25ms") {
		t.Errorf("expected second Ctrl+O to collapse Tools tile output while keeping 25ms:\n%s", collapsedRail)
	}

	// Opening /help overlays the right rail without destroying open tiles; Esc restores them.
	app.handleSlashCommand("/help")
	if !app.helpOpen {
		t.Fatal("expected helpOpen=true")
	}
	m, _ = app.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	app = m.(*App)
	if app.helpOpen || !app.showThinkingTile || !app.showToolsTile {
		t.Errorf("expected Esc from /help to keep Thinking & Tools tiles open: help=%v think=%v tools=%v",
			app.helpOpen, app.showThinkingTile, app.showToolsTile)
	}

	// Turning both off restores full width to main viewport.
	app.handleSlashCommand("/show-thinking off")
	app.handleSlashCommand("/show-tools off")
	if app.rightRailWidth() != 0 {
		t.Errorf("expected rightRailWidth=0 after closing all side tiles, got %d", app.rightRailWidth())
	}

	// Verify Thinking tile is generously wide on 140-col terminal and wraps at word boundaries (never splits "Minecraft").
	m, _ = app.Update(tea.WindowSizeMsg{Width: 140, Height: 30})
	app = m.(*App)
	app.handleSlashCommand("/show-thinking on")
	m, _ = app.Update(coreEventMsg{
		ev: core.ThinkingDeltaEvent{
			Text: "We are designing a voxel world renderer inspired by Minecraft with chunk meshing and ambient occlusion for smooth terrain.",
		},
		ok: true,
	})
	app = m.(*App)
	if rw := app.rightRailWidth(); rw < 58 {
		t.Errorf("expected wider right rail on 140-col terminal, got %d", rw)
	}
	renderedThinking := app.thinkingVP.GetContent()
	if !strings.Contains(renderedThinking, "Minecraft") {
		t.Errorf("expected word-boundary wrapping to preserve whole word 'Minecraft', got:\n%s", renderedThinking)
	}

	// Test interactive /model picker across multiple providers (OpenRouter + local oMLX).
	eng.catalog = &core.ModelCatalog{
		Providers: []core.ProviderProbeStatus{
			{ProfileName: "openrouter", Dialect: config.DialectOpenAICompat, Reachable: true, ModelCount: 2},
			{ProfileName: "local-omlx", Dialect: config.DialectOpenAICompat, Reachable: true, ModelCount: 2},
		},
		Entries: []core.ModelCatalogEntry{
			{ProfileName: "openrouter", Dialect: config.DialectOpenAICompat, ModelID: "meta/muse-ember-1.1", ContextWindow: 1000000, IsActive: true, IsDefault: true},
			{ProfileName: "openrouter", Dialect: config.DialectOpenAICompat, ModelID: "anthropic/claude-sonnet-4", ContextWindow: 200000},
			{ProfileName: "local-omlx", Dialect: config.DialectOpenAICompat, ModelID: "qwen3-coder-30b-mlx", ContextWindow: 65536},
			{ProfileName: "local-omlx", Dialect: config.DialectOpenAICompat, ModelID: "gemma-4-27b-mlx", ContextWindow: 65536},
		},
	}

	discCmd := app.handleSlashCommand("/model")
	if !app.modelPickerOpen || discCmd == nil {
		t.Fatalf("expected /model to open interactive Model Picker and return discovery cmd")
	}
	m, _ = app.Update(discCmd())
	app = m.(*App)

	pickerView := app.View().Content
	if !strings.Contains(pickerView, "openrouter") || !strings.Contains(pickerView, "local-omlx") || !strings.Contains(pickerView, "qwen3-coder-30b-mlx") {
		t.Errorf("expected both cloud and local models in /model picker:\n%s", pickerView)
	}

	// Filter to "omlx gemma", press Enter -> session-only swap (does NOT save default!).
	app.modelFilter.SetValue("omlx gemma")
	app.clampModelPickerCursor()
	m, _ = app.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	app = m.(*App)
	if app.modelPickerOpen {
		t.Errorf("expected Enter to close Model Picker")
	}
	if eng.selectedProfile != "local-omlx" || eng.selectedModel != "gemma-4-27b-mlx" {
		t.Errorf("expected session swap to local-omlx/gemma-4-27b-mlx, got %q/%q", eng.selectedProfile, eng.selectedModel)
	}
	if eng.savedDefaultModel != 0 {
		t.Errorf("Enter should NOT save default model (savedDefaultModel=%d)", eng.savedDefaultModel)
	}

	// Open /model again, filter to "claude", press Ctrl+D -> swaps AND saves as default!
	discCmd = app.handleSlashCommand("/model")
	m, _ = app.Update(discCmd())
	app = m.(*App)
	app.modelFilter.SetValue("claude")
	app.clampModelPickerCursor()
	m, _ = app.Update(tea.KeyPressMsg{Code: 'd', Mod: tea.ModCtrl})
	app = m.(*App)
	if eng.selectedProfile != "openrouter" || eng.selectedModel != "anthropic/claude-sonnet-4" || eng.savedDefaultModel != 1 {
		t.Errorf("expected Ctrl+D to swap & save default, got %q/%q saved=%d", eng.selectedProfile, eng.selectedModel, eng.savedDefaultModel)
	}

	// Test /default, /default model, /default effort commands.
	app.handleSlashCommand("/default effort")
	app.handleSlashCommand("/default model")
	app.handleSlashCommand("/default")
	if eng.savedDefaultThink != 1 || eng.savedDefaultModel != 2 || eng.savedDefaultBoth != 1 {
		t.Errorf("unexpected /default save counts: model=%d think=%d both=%d", eng.savedDefaultModel, eng.savedDefaultThink, eng.savedDefaultBoth)
	}

	// Test rich telemetry footer rendering (in/out tokens, cache %, cost $, context %, TTFT, TPS).
	m, _ = app.Update(coreEventMsg{
		ev: core.UsageUpdatedEvent{
			PromptTokens:      10000,
			CompletionTokens:  1500,
			CacheReadTokens:   6400,
			CostUSD:           0.014,
			TTFT:              1200 * time.Millisecond,
			GenTPS:            58.4,
			PromptTPS:         410.0,
			TotalInputTokens:  12400,
			TotalOutputTokens: 1800,
			TotalCacheRead:    7936,
			TotalCostUSD:      0.014,
			ContextUsed:       14200,
			ContextLimit:      1000000,
		},
		ok: true,
	})
	app = m.(*App)
	footer := app.renderFooter()
	for _, want := range []string{"↑12.4k", "↓1.8k", "R64%", "$0.014", "14.2k/1.0M", "1.2s", "58t/s"} {
		if !strings.Contains(footer, want) {
			t.Errorf("expected footer to contain %q, got:\n%s", want, footer)
		}
	}

	// Test scrolling inside the Thinking side tile (both via F2 keyboard focus and mouse wheel) + sticky pause!
	app.handleSlashCommand("/show-thinking on")
	var longThinking strings.Builder
	for i := 1; i <= 60; i++ {
		longThinking.WriteString("Reasoning step line number ")
		longThinking.WriteString(strings.Repeat("word ", 4))
		longThinking.WriteByte('\n')
	}
	m, _ = app.Update(coreEventMsg{ev: core.ThinkingDeltaEvent{Text: longThinking.String()}, ok: true})
	app = m.(*App)

	if !app.followThinking || !app.thinkingVP.AtBottom() {
		t.Fatalf("expected Thinking tile to auto-scroll to bottom initially")
	}
	bottomOffset := app.thinkingVP.YOffset()
	if bottomOffset <= 0 {
		t.Fatalf("expected Thinking tile to have scrollable overflow, YOffset=%d", bottomOffset)
	}

	// Press F2 to focus Thinking tile, then PgUp to scroll up.
	m, _ = app.Update(tea.KeyPressMsg{Code: tea.KeyF2})
	app = m.(*App)
	if app.focusedTile != "thinking" {
		t.Fatalf("expected F2 to focus thinking tile, got %q", app.focusedTile)
	}
	m, _ = app.Update(tea.KeyPressMsg{Code: tea.KeyPgUp})
	app = m.(*App)
	if app.thinkingVP.YOffset() >= bottomOffset || app.followThinking {
		t.Fatalf("expected PgUp to scroll Thinking tile up and pause auto-scroll: offset=%d bottom=%d follow=%v",
			app.thinkingVP.YOffset(), bottomOffset, app.followThinking)
	}
	pausedOffset := app.thinkingVP.YOffset()

	// New incoming thinking delta must NOT yank user back to bottom while scrolled up!
	m, _ = app.Update(coreEventMsg{ev: core.ThinkingDeltaEvent{Text: "More live thoughts arriving...\n"}, ok: true})
	app = m.(*App)
	if app.thinkingVP.YOffset() != pausedOffset {
		t.Errorf("incoming thinking delta yanked scrolled-up Thinking tile from %d to %d", pausedOffset, app.thinkingVP.YOffset())
	}

	// Mouse wheel down over right rail scrolls Thinking tile; End jumps back to bottom & resumes follow.
	m, _ = app.Update(tea.MouseWheelMsg{X: app.viewport.Width() + 4, Y: 5, Button: tea.MouseWheelDown})
	app = m.(*App)
	if app.thinkingVP.YOffset() <= pausedOffset {
		t.Errorf("expected mouse wheel down over Thinking tile to scroll down from %d, got %d", pausedOffset, app.thinkingVP.YOffset())
	}
	m, _ = app.Update(tea.KeyPressMsg{Code: tea.KeyEnd})
	app = m.(*App)
	if !app.followThinking || !app.thinkingVP.AtBottom() {
		t.Errorf("expected End key to jump to bottom and resume followThinking")
	}

	// Esc returns focus cleanly to composer.
	m, _ = app.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	app = m.(*App)
	if app.focusedTile != "" {
		t.Errorf("expected Esc to return focus to composer, got %q", app.focusedTile)
	}

	// Test /stats opens the Stats tab with session, project/sandbox, and global cost/token tallies.
	app.handleSlashCommand("/stats")
	if !app.helpOpen || app.helpTab != 3 {
		t.Fatalf("expected /stats to open drawer on Stats tab (3), open=%v tab=%d", app.helpOpen, app.helpTab)
	}
	statsView := app.View().Content
	for _, want := range []string{"This Session", "This Project", "All Projects (Global)", "$0.042", "$0.125", "ovalcode-my-game-direct-1234"} {
		if !strings.Contains(statsView, want) {
			t.Errorf("expected /stats drawer to contain %q:\n%s", want, statsView)
		}
	}

	// Test /settings panel: flat instant toggles for auto-resume, tiles, effort, lifecycle, default model.
	app.handleSlashCommand("/settings")
	if !app.settingsOpen {
		t.Fatal("expected /settings to open right-side Settings panel")
	}
	setView := app.View().Content
	if !strings.Contains(setView, "Auto-resume session") || !strings.Contains(setView, "Auto-compact") || !strings.Contains(setView, "Sandbox lifecycle") {
		t.Errorf("expected Settings rows in view:\n%s", setView)
	}

	// Row 0: Space toggles Auto-resume ON.
	m, _ = app.Update(tea.KeyPressMsg{Code: tea.KeySpace})
	app = m.(*App)
	if !cfg.Settings.Sessions.AutoResume {
		t.Errorf("expected Space on Row 0 to enable AutoResume")
	}

	// Row 1: Down + Right steps Auto-compact from off -> 50% -> 60% -> 70%.
	m, _ = app.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	app = m.(*App)
	for _, wantPct := range []int{50, 60, 70} {
		m, _ = app.Update(tea.KeyPressMsg{Code: tea.KeyRight})
		app = m.(*App)
		if cfg.Settings.Sessions.AutoCompactPercent != wantPct {
			t.Fatalf("expected Row 1 Right to set AutoCompactPercent=%d, got %d", wantPct, cfg.Settings.Sessions.AutoCompactPercent)
		}
	}

	// Row 2: Down + Space toggles Thinking side tile (persisted via SetUIPrefs).
	wasThink := app.showThinkingTile
	m, _ = app.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	app = m.(*App)
	m, _ = app.Update(tea.KeyPressMsg{Code: tea.KeySpace})
	app = m.(*App)
	if app.showThinkingTile == wasThink || cfg.Settings.UI.ShowThinking != app.showThinkingTile {
		t.Errorf("expected Row 2 toggle to flip & persist ShowThinking: tile=%v cfg=%v", app.showThinkingTile, cfg.Settings.UI.ShowThinking)
	}

	// Row 5: Move to Sandbox lifecycle and toggle persist -> ephemeral.
	app.settingsIdx = 5
	m, _ = app.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	app = m.(*App)
	if cfg.Settings.Sandbox.Lifecycle != config.LifecycleEphemeral {
		t.Errorf("expected Row 5 toggle to switch lifecycle to ephemeral, got %q", cfg.Settings.Sandbox.Lifecycle)
	}

	// Esc closes Settings cleanly.
	m, _ = app.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	app = m.(*App)
	if app.settingsOpen {
		t.Errorf("expected Esc to close Settings panel")
	}

	// Test `/compact 80%`, `/compact off`, and `/compact ` autocomplete popup.
	app.handleSlashCommand("/compact 80%")
	if cfg.Settings.Sessions.AutoCompactPercent != 80 {
		t.Errorf("expected /compact 80%% to set AutoCompactPercent=80, got %d", cfg.Settings.Sessions.AutoCompactPercent)
	}
	app.handleSlashCommand("/compact auto 72%")
	if cfg.Settings.Sessions.AutoCompactPercent != 72 {
		t.Errorf("expected /compact auto 72%% to set AutoCompactPercent=72, got %d", cfg.Settings.Sessions.AutoCompactPercent)
	}
	// Custom value 72% steps smoothly to 75% on Right and 70% on Left.
	if got := stepAutoCompactPreset(72, 1); got != 75 {
		t.Errorf("stepAutoCompactPreset(72, +1) = %d, want 75", got)
	}
	if got := stepAutoCompactPreset(72, -1); got != 70 {
		t.Errorf("stepAutoCompactPreset(72, -1) = %d, want 70", got)
	}
	app.handleSlashCommand("/compact off")
	if cfg.Settings.Sessions.AutoCompactPercent != 0 {
		t.Errorf("expected /compact off to disable auto-compact, got %d", cfg.Settings.Sessions.AutoCompactPercent)
	}
	app.composer.SetValue("/compact ")
	app.syncSuggestions()
	if len(app.suggestions) != len(config.AutoCompactPresets) {
		t.Errorf("expected %d /compact preset suggestions, got %d", len(config.AutoCompactPresets), len(app.suggestions))
	}
	app.composer.Reset()
	app.syncSuggestions()

	// NewApp should automatically load persisted UI tile preferences on startup!
	cfg.Settings.UI.ShowThinking = true
	cfg.Settings.UI.ShowTools = true
	bootApp := NewApp(eng)
	if !bootApp.showThinkingTile || !bootApp.showToolsTile {
		t.Errorf("expected NewApp to restore persisted UI tile defaults: think=%v tools=%v", bootApp.showThinkingTile, bootApp.showToolsTile)
	}

	// Test /sessions searchable picker: filter by message content and press Enter to switch live!
	eng.sessions = []session.Summary{
		{
			ID:         "sess-1",
			Path:       "/tmp/sess-1.jsonl",
			ModTime:    time.Now().Add(-5 * time.Minute),
			Model:      "openrouter/meta/muse-ember-1.1",
			Preview:    "Fix composer rendering",
			SearchText: "fix composer rendering ansi border",
			Totals:     session.Totals{Turns: 4, InputTokens: 5000, OutputTokens: 800, CostUSD: 0.005},
		},
		{
			ID:         "sess-2",
			Path:       "/tmp/sess-2.jsonl",
			ModTime:    time.Now().Add(-2 * time.Hour),
			Model:      "local-omlx/qwen3-coder",
			Preview:    "Build voxel chunk mesher",
			SearchText: "build voxel chunk mesher minecraft ambient occlusion",
			Totals:     session.Totals{Turns: 12, InputTokens: 42000, OutputTokens: 6100},
		},
	}

	app.handleSlashCommand("/sessions")
	if !app.sessionPickerOpen {
		t.Fatal("expected /sessions to open right-side Session Picker")
	}
	if !strings.Contains(app.View().Content, "Fix composer rendering") || !strings.Contains(app.View().Content, "Build voxel chunk mesher") {
		t.Errorf("expected both sessions in /sessions picker:\n%s", app.View().Content)
	}

	// Filter by full-text content "minecraft" (present in SearchText of sess-2, not preview!).
	app.sessionFilter.SetValue("minecraft")
	app.clampSessionPickerCursor()
	filtered := app.filteredSessions()
	if len(filtered) != 1 || filtered[0].ID != "sess-2" {
		t.Fatalf("expected full-text search 'minecraft' to match sess-2, got %+v", filtered)
	}

	// Press Enter -> switches live to sess-2 and closes picker!
	m, _ = app.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	app = m.(*App)
	if app.sessionPickerOpen || eng.switchedSession != "/tmp/sess-2.jsonl" {
		t.Fatalf("expected Enter to switch to /tmp/sess-2.jsonl and close picker, open=%v switched=%q",
			app.sessionPickerOpen, eng.switchedSession)
	}

	// Feeding SessionSwitchedEvent replaces chat entries & restores cumulative totals.
	m, _ = app.Update(coreEventMsg{
		ev: core.SessionSwitchedEvent{
			SessionID:   "sess-2",
			SessionPath: "/tmp/sess-2.jsonl",
			Messages: []core.HistoryItem{
				{Kind: "user", Text: "Build voxel chunk mesher"},
				{Kind: "assistant", Text: "Here is the greedy mesher."},
			},
			Totals:      session.Totals{Turns: 12, InputTokens: 42000, OutputTokens: 6100},
			ContextUsed: 9500,
		},
		ok: true,
	})
	app = m.(*App)
	if app.totalInput != 42000 || !strings.Contains(app.viewport.GetContent(), "greedy mesher") {
		t.Errorf("expected SessionSwitchedEvent to replay history and restore totals: totalInput=%d", app.totalInput)
	}

	// Test top-level `/` predictive command popup and `/sessio` Tab autocomplete.
	app.composer.SetValue("/")
	app.syncSuggestions()
	if len(app.suggestions) < 8 {
		t.Fatalf("expected bare '/' to show primary slash commands, got %d", len(app.suggestions))
	}

	app.composer.SetValue("/sessio")
	app.syncSuggestions()
	if len(app.suggestions) == 0 || app.suggestions[0].label != "/sessions" {
		t.Fatalf("expected '/sessio' to predict '/sessions' first, got %+v", app.suggestions)
	}
	m, _ = app.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	app = m.(*App)
	if app.composer.Value() != "/sessions" {
		t.Errorf("expected Tab on '/sessio' to complete '/sessions', got %q", app.composer.Value())
	}
}

func TestSettingsPromptEditorFlowAndCleanup(t *testing.T) {
	t.Setenv("VISUAL", "")
	t.Setenv("EDITOR", "code --wait")

	globalDir := t.TempDir()
	ws := t.TempDir()
	cfg, err := config.Load(globalDir, ws)
	if err != nil {
		t.Fatal(err)
	}
	eng := &stubEngine{cfg: cfg, events: make(chan core.Event, 4), thinking: config.ThinkingAuto}
	app := NewApp(eng)
	m, _ := app.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	app = m.(*App)

	// Open /settings and navigate to Row 9 (Repo system prompt).
	app.handleSlashCommand("/settings")
	app.settingsIdx = 9
	setView := app.View().Content
	if !strings.Contains(setView, "Global system prompt") || !strings.Contains(setView, "Repo system prompt") {
		t.Errorf("expected prompt editor rows in /settings:\n%s", setView)
	}

	// Pressing Right on Row 9 must NOT accidentally launch the editor.
	_, rightCmd := app.Update(tea.KeyPressMsg{Code: tea.KeyRight})
	if rightCmd != nil {
		t.Errorf("expected Right arrow on Repo system prompt row not to launch editor")
	}

	// Verify preparePromptEdit splits EDITOR flags and seeds repo SYSTEM_PROMPT.md.
	cmd, meta, err := preparePromptEdit(cfg, "repo")
	if err != nil {
		t.Fatalf("preparePromptEdit(repo) error: %v", err)
	}
	if filepath.Base(cmd.Path) != "code" && !strings.HasSuffix(cmd.Args[0], "code") {
		t.Errorf("expected code editor command, got %v", cmd.Args)
	}
	if len(cmd.Args) != 3 || cmd.Args[1] != "--wait" || cmd.Args[2] != cfg.RepoSystemPromptPath() {
		t.Errorf("unexpected editor args: %v", cmd.Args)
	}
	if !meta.createdNew {
		t.Errorf("expected createdNew=true for newly seeded repo prompt")
	}

	// If user exits editor without modifying the seeded repo file, it must clean up cleanly!
	app.handlePromptEdited(meta)
	if _, err := os.Stat(cfg.RepoSystemPromptPath()); !os.IsNotExist(err) {
		t.Errorf("expected untouched seeded repo SYSTEM_PROMPT.md to be removed on exit")
	}
	if cfg.HasRepoSystemPrompt() {
		t.Errorf("expected repo to keep inheriting global prompt when no edits were made")
	}

	// Now seed again, write custom repo prompt content, and verify ReloadPrompts picks it up!
	_, meta2, err := preparePromptEdit(cfg, "repo")
	if err != nil {
		t.Fatalf("second preparePromptEdit(repo) error: %v", err)
	}
	if err := os.WriteFile(meta2.path, []byte("CUSTOM REPO PROMPT\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	app.handlePromptEdited(meta2)
	if !cfg.HasRepoSystemPrompt() || cfg.RepoSystemPrompt != "CUSTOM REPO PROMPT" {
		t.Errorf("expected modified repo SYSTEM_PROMPT.md to persist and reload, got %q", cfg.RepoSystemPrompt)
	}
	if !strings.Contains(app.settingsMsg, "Prompt reloaded") {
		t.Errorf("expected reload confirmation in settingsMsg, got %q", app.settingsMsg)
	}
}

func TestToolsTileTurnDividers(t *testing.T) {
	cfg, err := config.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &stubEngine{cfg: cfg, events: make(chan core.Event, 4), thinking: config.ThinkingAuto}
	app := NewApp(eng)
	app.showToolsTile = true
	m, _ := app.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	app = m.(*App)

	// Turn 1: two tool calls -> should NOT have a divider between them.
	app.entries = []viewEntry{
		{kind: entryUser, text: "first turn"},
		{kind: entryTool, toolName: "read_file", args: "main.go", duration: 10 * time.Millisecond},
		{kind: entryTool, toolName: "grep", args: "TODO", duration: 15 * time.Millisecond},
		{kind: entryAssistant, text: "checked"},
	}
	app.refreshSideTiles()
	if strings.Contains(app.toolsVP.GetContent(), "────────────") {
		t.Fatalf("expected no turn divider within single turn:\n%s", app.toolsVP.GetContent())
	}

	// Turn 2 (no tools) + Turn 3 (one tool) -> should have exactly 1 divider separating Turn 1 and Turn 3.
	app.entries = append(app.entries,
		viewEntry{kind: entryUser, text: "second turn chat only"},
		viewEntry{kind: entryAssistant, text: "sure"},
		viewEntry{kind: entryUser, text: "third turn"},
		viewEntry{kind: entryTool, toolName: "bash", args: "go test ./...", duration: 40 * time.Millisecond},
	)
	app.refreshSideTiles()
	got := app.toolsVP.GetContent()
	if gotDividers := strings.Count(got, strings.Repeat("─", 24)); gotDividers != 1 {
		t.Fatalf("expected 1 turn divider between Turn 1 and Turn 3 tools, got %d:\n%s", gotDividers, got)
	}
}

func TestGitPanelHeaderTelemetryAndApprovalBanner(t *testing.T) {
	cfg, err := config.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &stubEngine{
		cfg:            cfg,
		events:         make(chan core.Event, 8),
		thinking:       config.ThinkingAuto,
		gitCommitDraft: "feat: wire enemy AI",
		gitStatus: &git.StatusReport{
			Repo: git.RepoInfo{
				IsGitRepo:   true,
				Branch:      "main",
				Upstream:    "origin/main",
				Ahead:       2,
				Behind:      1,
				Dirty:       true,
				StagedCount: 1,
			},
			Files: []git.FileChange{
				{Path: "enemy.gd", IndexStatus: 'M', WorktreeStatus: ' ', Staged: true},
			},
			Remotes: []string{"origin"},
			RecentCommits: []git.CommitEntry{
				{ShortSHA: "abc1234", Subject: "initial commit", RelTime: "2m ago"},
			},
		},
		gitWorktrees: []git.Worktree{
			{Path: "/tmp/my-game", Branch: "main", IsMain: true},
			{Path: "/home/oval/.oval/worktrees/my-game/enemy-ai", Branch: "enemy-ai", Managed: true},
		},
	}

	app := NewApp(eng)
	m, _ := app.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	app = m.(*App)

	// 1. Live GitStatusEvent updates header with ahead/behind counts.
	m, _ = app.Update(coreEventMsg{
		ev: core.GitStatusEvent{Info: eng.gitStatus.Repo},
		ok: true,
	})
	app = m.(*App)
	if !strings.Contains(app.View().Content, "git:main* ↑2 ↓1") {
		t.Fatalf("expected header to show git:main* ↑2 ↓1:\n%s", app.View().Content)
	}

	// 2. Interactive ApprovalRequestedEvent banner renders warning and routes [a] Allow for session.
	m, _ = app.Update(coreEventMsg{
		ev: core.ApprovalRequestedEvent{
			ID:       "req-1",
			Kind:     "tool_call",
			ToolName: "git_push",
			Target:   tools.TargetHost,
			Summary:  "Host git push: main -> origin/main (2 commit(s))",
			Warning:  `Pushing directly to protected branch "main"!`,
			Diff:     "abc1234  initial commit",
		},
		ok: true,
	})
	app = m.(*App)
	apprView := app.View().Content
	if !strings.Contains(apprView, "Approval Required") || !strings.Contains(apprView, "protected branch") {
		t.Fatalf("expected approval banner with protected branch warning:\n%s", apprView)
	}
	m, _ = app.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	app = m.(*App)
	if app.pendingApproval != nil || eng.approvalID != "req-1" || eng.approvalDecision != core.ApprovalAllowSession {
		t.Fatalf("expected [a] to resolve ApprovalAllowSession, pending=%v id=%q dec=%q",
			app.pendingApproval, eng.approvalID, eng.approvalDecision)
	}

	// 3. Open /git drawer, load status, open commit input, AI draft (Ctrl+G), and commit.
	cmd := app.handleSlashCommand("/git")
	if !app.gitOpen || cmd == nil {
		t.Fatal("expected /git to open right-side Git panel and trigger load cmd")
	}
	m, _ = app.Update(cmd())
	app = m.(*App)
	if !strings.Contains(app.View().Content, "enemy.gd") {
		t.Fatalf("expected Changes tab to list enemy.gd:\n%s", app.View().Content)
	}

	// Open commit input (`c`), draft via Ctrl+G, press Enter to commit.
	m, _ = app.Update(tea.KeyPressMsg{Code: 'c', Text: "c"})
	app = m.(*App)
	m, draftCmd := app.Update(tea.KeyPressMsg{Code: 'g', Mod: tea.ModCtrl})
	app = m.(*App)
	if draftCmd == nil {
		t.Fatal("expected Ctrl+G in commit mode to trigger AI draft cmd")
	}
	m, _ = app.Update(draftCmd())
	app = m.(*App)
	if app.gitInput.Value() != "feat: wire enemy AI" {
		t.Fatalf("expected drafted commit message in gitInput, got %q", app.gitInput.Value())
	}
	m, commitCmd := app.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	app = m.(*App)
	if commitCmd == nil {
		t.Fatal("expected Enter to trigger commit cmd")
	}
	m, _ = app.Update(commitCmd())
	app = m.(*App)
	if eng.gitCommittedMsg != "feat: wire enemy AI" {
		t.Fatalf("expected commit message 'feat: wire enemy AI', got %q", eng.gitCommittedMsg)
	}

	// Tab to Sync tab -> press `p` for push preview -> press `y` to confirm push.
	m, _ = app.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	app = m.(*App)
	if app.gitTab != 1 {
		t.Fatalf("expected Tab to switch to Sync tab (1), got %d", app.gitTab)
	}
	m, previewCmd := app.Update(tea.KeyPressMsg{Code: 'p', Text: "p"})
	app = m.(*App)
	m, _ = app.Update(previewCmd())
	app = m.(*App)
	if app.gitMode != "confirm_push" || !strings.Contains(app.View().Content, "protected branch") {
		t.Fatalf("expected push confirmation preview, mode=%q", app.gitMode)
	}
	m, pushCmd := app.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	app = m.(*App)
	m, _ = app.Update(pushCmd())
	app = m.(*App)
	if eng.gitPushed != "origin/main" {
		t.Fatalf("expected confirmed push to origin/main, got %q", eng.gitPushed)
	}

	// Tab to Branches tab (2), then Tab to Worktrees tab (3) -> lists managed worktree -> Down selects enemy-ai -> Enter switches into it!
	app.workspace = "/tmp/my-game"
	m, _ = app.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	app = m.(*App)
	if app.gitTab != 2 {
		t.Fatalf("expected Branches tab (2) after Tab from Sync, got %d", app.gitTab)
	}
	m, _ = app.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	app = m.(*App)
	if app.gitTab != 3 || !strings.Contains(app.View().Content, "enemy-ai") || !strings.Contains(app.View().Content, "active") {
		t.Fatalf("expected Worktrees tab (3) listing enemy-ai and active badge, tab=%d:\n%s", app.gitTab, app.View().Content)
	}
	// Move cursor to enemy-ai (index 1) and press Enter -> switches workspace & closes /git panel!
	m, _ = app.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	app = m.(*App)
	m, switchCmd := app.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	app = m.(*App)
	if switchCmd == nil {
		t.Fatal("expected Enter on non-active worktree to trigger SwitchWorkspace cmd")
	}
	m, _ = app.Update(switchCmd())
	app = m.(*App)
	if eng.switchedWorkspace != "/home/oval/.oval/worktrees/my-game/enemy-ai" || app.gitOpen {
		t.Fatalf("expected Enter to switch to enemy-ai and close /git, switched=%q gitOpen=%v", eng.switchedWorkspace, app.gitOpen)
	}

	// Feeding WorkspaceSwitchedEvent updates header to git:wt:enemy-ai!
	m, _ = app.Update(coreEventMsg{
		ev: core.WorkspaceSwitchedEvent{
			Workspace:     "/home/oval/.oval/worktrees/my-game/enemy-ai",
			Branch:        "enemy-ai",
			IsWorktree:    true,
			SandboxName:   "ovalcode-enemy-ai-direct-1234",
			SandboxStatus: "running",
			SessionID:     "sess-wt-1",
		},
		ok: true,
	})
	app = m.(*App)
	if !strings.Contains(app.View().Content, "git:wt:enemy-ai") {
		t.Fatalf("expected header to update to git:wt:enemy-ai after switch:\n%s", app.View().Content)
	}
}

func TestTUIGitBranchesTabAndPerCallApprovalBanner(t *testing.T) {
	cfg, err := config.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &stubEngine{
		cfg:    cfg,
		events: make(chan core.Event, 8),
		gitStatus: &git.StatusReport{
			Repo: git.RepoInfo{IsGitRepo: true, Branch: "main", HeadSHA: "1111111"},
		},
		gitBranches: []git.Branch{
			{Name: "main", HeadSHA: "1111111", Subject: "init", Current: true},
			{Name: "feat/ai", HeadSHA: "abc1234", Subject: "add patrol", Ahead: 2},
			{Name: "wt/shader", HeadSHA: "def5678", Subject: "shader pass", WorktreePath: "/tmp/wt/shader"},
		},
	}
	app := NewApp(eng)
	m, _ := app.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	app = m.(*App)

	// 1. Open `/git branches` -> tab 2 lists all 3 branches.
	cmd := app.openGitPanel(2)
	m, _ = app.Update(cmd())
	app = m.(*App)
	view := stripANSI(app.View().Content)
	if app.gitTab != 2 || !strings.Contains(view, "Branches") || !strings.Contains(view, "feat/ai") || !strings.Contains(view, "[wt]") {
		t.Fatalf("expected Branches tab showing feat/ai and [wt] badge:\n%s", view)
	}

	// 2. Move down to feat/ai -> press `d` for branch diff!
	m, _ = app.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	app = m.(*App)
	m, diffCmd := app.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
	app = m.(*App)
	if diffCmd == nil {
		t.Fatal("expected `d` on non-current branch to load branch diff")
	}
	m, _ = app.Update(diffCmd())
	app = m.(*App)
	if !app.gitDiffOpen || app.gitDiffTitle != "HEAD...feat/ai" {
		t.Fatalf("expected branch diff viewer open for HEAD...feat/ai, got open=%v title=%q", app.gitDiffOpen, app.gitDiffTitle)
	}
	// Close diff viewer with Esc.
	m, _ = app.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	app = m.(*App)

	// 3. Press `m` -> merge preview -> confirm `y` calls GitMergeBranch!
	m, prevCmd := app.Update(tea.KeyPressMsg{Code: 'm', Text: "m"})
	app = m.(*App)
	m, _ = app.Update(prevCmd())
	app = m.(*App)
	if app.gitMode != "confirm_branch_merge" || !strings.Contains(stripANSI(app.View().Content), "fast-forward") {
		t.Fatalf("expected fast-forward merge preview confirm, mode=%q:\n%s", app.gitMode, stripANSI(app.View().Content))
	}
	m, mergeCmd := app.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	app = m.(*App)
	m, _ = app.Update(mergeCmd())
	app = m.(*App)
	if eng.gitMergedBranch != "feat/ai" {
		t.Fatalf("expected GitMergeBranch(feat/ai), got %q", eng.gitMergedBranch)
	}

	// 4. Press `D` -> delete confirm -> `y` calls safe delete (force=false)!
	m, _ = app.Update(tea.KeyPressMsg{Code: 'D', Text: "D"})
	app = m.(*App)
	if app.gitMode != "confirm_branch_delete" {
		t.Fatalf("expected confirm_branch_delete, got %q", app.gitMode)
	}
	m, delCmd := app.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	app = m.(*App)
	m, _ = app.Update(delCmd())
	app = m.(*App)
	if eng.gitDeletedBranch != "feat/ai" || eng.gitDeletedForce {
		t.Fatalf("expected safe delete (force=false) of feat/ai, got name=%q force=%v", eng.gitDeletedBranch, eng.gitDeletedForce)
	}

	// 5. Move down to wt/shader (checked out in another worktree) -> Enter offers jump-to-worktree prompt!
	m, _ = app.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	app = m.(*App)
	m, _ = app.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	app = m.(*App)
	if app.gitMode != "confirm_branch_jump_wt" {
		t.Fatalf("expected confirm_branch_jump_wt for branch checked out in worktree, got %q", app.gitMode)
	}
	m, jumpCmd := app.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	app = m.(*App)
	m, _ = app.Update(jumpCmd())
	app = m.(*App)
	if eng.switchedWorkspace != "/tmp/wt/shader" {
		t.Fatalf("expected jump-to-worktree to switch workspace to /tmp/wt/shader, got %q", eng.switchedWorkspace)
	}

	// 6. PerCallOnly approval banner hides `[a] Allow for session` and ignores `a` keypress!
	m, _ = app.Update(coreEventMsg{
		ev: core.ApprovalRequestedEvent{
			ID:          "merge-1",
			ToolName:    "git_branch_merge",
			Target:      "host",
			Summary:     "Host git merge: feat/ai -> main (fast-forward, 2 commit(s))",
			PerCallOnly: true,
		},
		ok: true,
	})
	app = m.(*App)
	bannerView := stripANSI(app.View().Content)
	if strings.Contains(bannerView, "Allow for session") {
		t.Fatalf("PerCallOnly banner MUST NOT show Allow for session:\n%s", bannerView)
	}
	if !strings.Contains(bannerView, "per-call approval required") {
		t.Fatalf("expected per-call approval notice in banner:\n%s", bannerView)
	}
	// Pressing `a` MUST be ignored (approval stays pending!).
	m, _ = app.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	app = m.(*App)
	if app.pendingApproval == nil || eng.approvalID != "" {
		t.Fatalf("PerCallOnly banner MUST ignore `a` keypress, pending=%v approvalID=%q", app.pendingApproval, eng.approvalID)
	}
	// Pressing `y` approves once!
	m, _ = app.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	app = m.(*App)
	if eng.approvalID != "merge-1" || eng.approvalDecision != core.ApprovalApprove {
		t.Fatalf("expected `y` to approve merge-1 once, got id=%q dec=%v", eng.approvalID, eng.approvalDecision)
	}
}

func TestManualCompactionHasNoTotalDeadlineAndCancels(t *testing.T) {
	cfg, err := config.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &stubEngine{
		cfg:            cfg,
		events:         make(chan core.Event, 4),
		compactStarted: make(chan context.Context, 1),
		compactRelease: make(chan struct{}),
	}
	app := NewApp(eng)
	cmd := app.handleSlashCommand("/compact")
	if cmd == nil {
		t.Fatal("expected /compact to start an asynchronous command")
	}
	if !app.compactActive || app.compactCancel == nil {
		t.Fatal("expected compaction activity and cancellation state")
	}

	resultCh := make(chan tea.Msg, 1)
	go func() { resultCh <- cmd() }()

	var compactCtx context.Context
	select {
	case compactCtx = <-eng.compactStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("compaction did not start")
	}
	if deadline, ok := compactCtx.Deadline(); ok {
		t.Fatalf("manual compaction has a total deadline %s; local prefill must use provider timeouts", deadline)
	}

	model, _ := app.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	app = model.(*App)
	select {
	case <-compactCtx.Done():
		if compactCtx.Err() != context.Canceled {
			t.Fatalf("compaction context error = %v, want context.Canceled", compactCtx.Err())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Ctrl+C did not cancel manual compaction")
	}

	select {
	case msg := <-resultCh:
		result, ok := msg.(slashResultMsg)
		if !ok {
			t.Fatalf("compaction result has type %T, want slashResultMsg", msg)
		}
		if result.err == nil {
			t.Fatal("expected canceled compaction to return an error")
		}
		model, _ = app.Update(result)
		app = model.(*App)
	case <-time.After(2 * time.Second):
		t.Fatal("compaction command did not return after cancellation")
	}
	if app.compactActive || app.compactCancel != nil {
		t.Fatal("compaction state was not cleared after its result")
	}
}
