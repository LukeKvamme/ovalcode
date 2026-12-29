package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"charm.land/bubbles/v2/spinner"
	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/textinput"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/LukeKvamme/ovalcode/internal/config"
	"github.com/LukeKvamme/ovalcode/internal/core"
	"github.com/LukeKvamme/ovalcode/internal/git"
	"github.com/LukeKvamme/ovalcode/internal/llm"
	"github.com/LukeKvamme/ovalcode/internal/sandbox"
	"github.com/LukeKvamme/ovalcode/internal/session"
)

// EngineClient is the narrow frontend contract implemented by *core.Engine.
type EngineClient interface {
	Events() <-chan core.Event
	Config() *config.Resolved
	SendMessage(text string) error
	CancelTurn()
	RespondApproval(id string, decision core.ApprovalDecision)
	SwitchModel(name string) error
	SelectModel(profileName, modelID string) error
	DiscoverAllModels(ctx context.Context) (*core.ModelCatalog, error)
	SaveDefaultModel() (string, error)
	SaveDefaultThinking() (string, error)
	SaveDefaults() (string, error)
	SetAutoResume(enabled bool) error
	SetAutoCompactPercent(pct int) error
	SetUIPrefs(showThinking, showTools bool) error
	SetUITheme(themeName string) error
	SetSandboxNetwork(policy string) error
	ReloadPrompts() (string, error)
	SetThinking(level string) error
	Thinking() string
	SwitchAgent(name string) error
	ListModels(ctx context.Context) ([]string, []llm.ModelInfo, error)
	CompactHistory(ctx context.Context) error
	SandboxStatus(ctx context.Context) (core.SandboxStatusEvent, error)
	ClearHistory() error
	SessionInfo() (id, path string, messageCount int)
	RuntimeState() core.RuntimeState
	ListSessions() ([]session.Summary, error)
	SwitchSession(path string) error
	WorkspaceStats() (*session.StatsReport, error)
	GlobalStats() (*session.StatsReport, error)

	// Host-side Git operations
	GitStatus(ctx context.Context) (*git.StatusReport, error)
	GitInit(ctx context.Context) error
	GitDiff(ctx context.Context, staged bool, path string) (string, error)
	GitStage(ctx context.Context, paths ...string) error
	GitStageAll(ctx context.Context) error
	GitUnstage(ctx context.Context, paths ...string) error
	GitUnstageAll(ctx context.Context) error
	GitDiscard(ctx context.Context, path string, untracked bool) error
	GitCommit(ctx context.Context, message string) (git.CommitResult, error)
	GitGenerateCommitMessage(ctx context.Context) (string, error)
	GitFetch(ctx context.Context, remote string) (string, error)
	GitPullFF(ctx context.Context, remote string) (string, error)
	GitPushPreview(ctx context.Context, remote, branch string) (*git.PushPlan, error)
	GitPush(ctx context.Context, remote, branch string) (string, error)
	GitWorktreeList(ctx context.Context) ([]git.Worktree, error)
	GitWorktreeAdd(ctx context.Context, branch, baseRef string) (*git.Worktree, error)
	GitWorktreeRemove(ctx context.Context, wtPath string, force bool) error
	GitCheckMerge(ctx context.Context, branch string) (clean bool, conflicts []string, diffStat string, err error)
	GitMergeBranch(ctx context.Context, branch string) (string, error)
	GitBranches(ctx context.Context) ([]git.Branch, error)
	GitHistory(ctx context.Context) ([]git.HistoryEntry, error)
	GitBranchCreate(ctx context.Context, name, baseRef string, switchNow bool) error
	GitBranchSwitch(ctx context.Context, name string) error
	GitBranchDelete(ctx context.Context, name string, force bool) error
	GitBranchDiff(ctx context.Context, branch string) (string, error)
	GitBranchMergePreview(ctx context.Context, branch string) (*git.MergePreview, error)
	SwitchWorkspace(ctx context.Context, targetDir string) error
}

type coreEventMsg struct {
	ev          core.Event
	ok          bool
	preIngested bool // true when streamPipeline.ingestLoop already applied entry mutations
}

type slashResultMsg struct {
	output     string
	err        error
	compaction bool
}

type modelCatalogMsg struct {
	catalog *core.ModelCatalog
	err     error
}

type promptEditedMsg struct {
	scope         string // "global" or "repo"
	path          string
	createdNew    bool
	seededContent string
	err           error
}

type entryKind string

const (
	entryUser       entryKind = "user"
	entryThinking   entryKind = "thinking"
	entryAssistant  entryKind = "assistant"
	entryTool       entryKind = "tool"
	entryInfo        entryKind = "info"
	entryWarning     entryKind = "warning"
	entryError       entryKind = "error"
	entryCompaction  entryKind = "compaction"
	entryTurnSummary entryKind = "turn_summary"
)

type viewEntry struct {
	id        uint64
	kind      entryKind
	text      string
	callID    string
	toolName  string
	target    string
	args      string
	running   bool
	isError   bool
	exitCode  int
	startedAt time.Time
	duration  time.Duration
	truncated bool

	// Per-entry Markdown render cache metadata (mirrored in synchronous unit-test mode).
	cachedW        int
	cachedThemeGen int
	cachedStream   bool
	cachedText     string
	cachedRendered string
}

// RestartRequest describes the user-approved process restart requested by /refresh or /reload.
// cmd/oval owns process replacement and engine shutdown.
type RestartRequest struct {
	WorkspaceDir      string
	GlobalDir         string
	ResumeSessionPath string
	ModelProfile      string
	ModelID           string
	AgentName         string
	ThinkingLevel     string
	NetworkMode       string
	SandboxBackend    sandbox.Backend
}

// App is the Bubble Tea v2 model for oval.
type App struct {
	eng       EngineClient
	theme     theme
	themeName string
	themeGen  int

	width  int
	height int
	ready  bool

	viewport   viewport.Model
	thinkingVP viewport.Model
	toolsVP    viewport.Model
	helpVP     viewport.Model
	composer   textarea.Model
	spin       spinner.Model

	// Live telemetry mirrored from core events.
	workspace       string
	branch          string
	upstream        string
	ahead           int
	behind          int
	isWorktree      bool
	dirtyTree       bool
	modelProfile    string
	modelName       string
	thinkingLevel   string
	agentName       string
	sandboxBackend  sandbox.Backend
	sandboxStatus   string
	networkMode     string
	contextUsed     int
	contextLimit    int
	totalInput      int
	totalOutput     int
	totalCacheRead  int
	totalCacheWrite int
	totalCostUSD    float64
	lastTTFT        time.Duration
	lastGenTPS      float64
	lastPromptTPS   float64
	usageEst        bool

	turnActive       bool
	turnStartedAt    time.Time
	turnHasOutput    bool
	turnToolCount    int
	turnSnapInput    int
	turnSnapOutput   int
	turnSnapCacheRd  int
	turnSnapCostUSD  float64
	turnSnapModel    string
	turnSnapEffort   string
	turnAnyEst       bool
	nowFn            func() time.Time // optional test hook for deterministic elapsed timer
	toolTickActive   bool
	compactCancel    context.CancelFunc
	compactActive    bool
	expandTools      bool
	expandOverrides  map[uint64]bool
	collapsedCode    map[string]bool
	chatHits         []hitRegion
	toolsHits        []hitRegion
	followBottom     bool
	followThinking   bool
	followTools      bool
	helpOpen         bool
	helpTab          int
	showThinkingTile bool
	showToolsTile    bool
	reducedMotion    bool
	compactDensity   bool
	railPct          int // right-rail width percentage (0 -> default 44, clamped 25..65)
	thinkingSplitPct int // Thinking tile height share when both tiles visible (0 -> 50, clamped 25..75)
	focusedTile      string // "", "thinking", "tools"
	lastCtrlC        time.Time

	modelPickerOpen bool
	modelLoading    bool
	modelCatalog    *core.ModelCatalog
	modelFilter     textinput.Model
	modelPickerIdx  int
	modelScrollTop  int

	settingsOpen      bool
	settingsIdx       int
	settingsScrollTop int
	settingsMsg       string

	sessionPickerOpen bool
	sessionList       []session.Summary
	sessionFilter     textinput.Model
	sessionPickerIdx  int
	sessionScrollTop  int

	gitOpen           bool
	gitTab            int // 0=Changes, 1=Sync, 2=Branches, 3=Worktrees, 4=History
	gitLoading        bool
	gitStatus         *git.StatusReport
	gitBranches       []git.Branch
	gitWorktrees      []git.Worktree
	gitHistory        []git.HistoryEntry
	gitHistoryIdx     int
	gitHistoryScroll  int
	gitFileIdx        int
	gitFileScroll     int
	gitBranchIdx      int
	gitBranchScroll   int
	gitWTIdx          int
	gitWTScroll       int
	gitMsg            string
	gitDiffOpen       bool
	gitDiffTitle      string
	gitDiffRaw        string
	gitDiffWidth      int
	gitDiffVP         viewport.Model
	gitMode           string
	gitInput          textinput.Model
	gitPushPlan       *git.PushPlan
	gitMergeBranch    string
	gitMergeSummary   string
	gitMergeClean     bool
	gitMergePreview   *git.MergePreview
	gitDiscardFile    *git.FileChange
	gitRemoveWT       *git.Worktree
	gitBranchDel      *git.Branch
	gitBranchJumpName string
	gitBranchJumpWT   string

	pendingApproval    *core.ApprovalRequestedEvent
	approvalReviewOpen bool
	approvalVP         viewport.Model
	approvalDiffW      int

	searchOpen      bool
	searchMode      string // "", "transcript", "history"
	searchInput     textinput.Model
	searchMatches   []searchMatch
	searchMatchIdx  int
	historyMatches  []historySearchMatch
	historyMatchIdx int

	suggestions        []suggestion
	suggestIdx         int
	suggestPicked      bool
	suggestDismissed   bool
	lastPopupHeight    int
	lastComposerHeight int

	entries       []viewEntry
	inputHistory  []string
	historyCursor int
	historyNav    composerHistoryState

	pipeline            *streamPipeline
	pipelineEvents      <-chan core.Event
	pipelineSend        func(tea.Msg)
	stopPipeline        func()
	lastRenderVersion   uint64
	lastRenderResetGen  uint64
	renderedToolCount   int
	renderedToolRun     bool
	renderedToolElapsed time.Duration
	renderedThinkLive   bool

	paneRaw     map[string]string
	sel         textSelection
	toastMsg    string
	toastSeq    int
	clipboardFn func(string) error // optional test hook to intercept clipboard writes

	requestRestart func(RestartRequest) tea.Cmd
	refreshConfirm bool
	refreshPending bool
}

// NewApp creates a new Bubble Tea model bound to eng.
func NewApp(eng EngineClient) *App {
	ta := textarea.New()
	ta.Placeholder = "Ask oval anything, or type /help..."
	ta.ShowLineNumbers = false
	ta.CharLimit = 0
	ta.SetHeight(3)
	ta.SetWidth(76)
	ta.SetPromptFunc(2, func(info textarea.PromptInfo) string {
		if info.LineNumber == 0 {
			return "› "
		}
		return "  "
	})
	var initShowThinking, initShowTools bool
	initThemeName := config.DefaultThemeName
	globalDir := ""
	if eng != nil && eng.Config() != nil {
		initShowThinking = eng.Config().Settings.UI.ShowThinking
		initShowTools = eng.Config().Settings.UI.ShowTools
		if strings.TrimSpace(eng.Config().Settings.UI.Theme) != "" {
			initThemeName = strings.TrimSpace(eng.Config().Settings.UI.Theme)
		}
		globalDir = eng.Config().GlobalDir
	}
	th, loadedSpec := LoadTheme(globalDir, initThemeName)

	ta.SetStyles(composerStylesForTheme(th))
	ta.Focus()

	// SoftWrap is strictly disabled on all viewports because paneRenderer and Lip Gloss
	// pre-wrap every line to exact viewport width, preserving 1:1 screen rows <-> doc lines.
	vp := viewport.New()
	vp.SoftWrap = false
	vp.MouseWheelEnabled = true

	thinkVP := viewport.New()
	thinkVP.SoftWrap = false
	thinkVP.MouseWheelEnabled = true

	toolVP := viewport.New()
	toolVP.SoftWrap = false
	toolVP.MouseWheelEnabled = true

	helpVP := viewport.New()
	helpVP.SoftWrap = false
	helpVP.MouseWheelEnabled = true

	mf := textinput.New()
	mf.Placeholder = "Filter provider or model..."
	mf.SetWidth(36)

	sf := textinput.New()
	sf.Placeholder = "Search messages, ID, or model..."
	sf.SetWidth(36)

	gi := textinput.New()
	gi.Placeholder = "Commit message..."
	gi.SetWidth(36)

	sr := textinput.New()
	sr.Placeholder = "Find in chat..."
	sr.SetWidth(32)

	gdVP := viewport.New()
	gdVP.SoftWrap = false
	gdVP.MouseWheelEnabled = true

	apVP := viewport.New()
	apVP.SoftWrap = false
	apVP.MouseWheelEnabled = true

	sp := spinner.New(spinner.WithSpinner(spinner.Dot))
	sp.Style = th.spinnerStyle

	app := &App{
		eng:              eng,
		theme:            th,
		themeName:        loadedSpec.Name,
		themeGen:         1,
		viewport:         vp,
		thinkingVP:       thinkVP,
		toolsVP:          toolVP,
		helpVP:           helpVP,
		gitDiffVP:        gdVP,
		approvalVP:       apVP,
		modelFilter:      mf,
		sessionFilter:    sf,
		gitInput:         gi,
		searchInput:      sr,
		composer:         ta,
		spin:             sp,
		thinkingLevel:    config.ThinkingAuto,
		sandboxStatus:    "starting",
		networkMode:      "deny_all",
		expandTools:      false,
		showThinkingTile: initShowThinking,
		showToolsTile:    initShowTools,
		followBottom:     true,
		followThinking:   true,
		followTools:      true,
		paneRaw:          make(map[string]string, 4),
	}
	app.pipeline = newStreamPipeline(app.currentRenderConfig())
	return app
}

// Run starts the Bubble Tea program alongside the lossless ingestion goroutine and
// single-flight background render worker, and blocks until the user exits.
func Run(eng EngineClient) error {
	return RunWithRestart(eng, nil)
}

// RunWithRestart runs the TUI with an optional process-restart callback. A nil callback
// leaves /refresh and /reload as explicit errors rather than silently starting a new engine.
func RunWithRestart(eng EngineClient, requestRestart func(RestartRequest) tea.Cmd) error {
	app := NewApp(eng)
	app.requestRestart = requestRestart
	prog := tea.NewProgram(app)
	// Init runs after Bubble Tea initializes its event loop. Starting the workers here
	// avoids prog.Send blocking on the unbuffered message channel before Run begins.
	app.pipelineEvents = eng.Events()
	app.pipelineSend = prog.Send
	defer app.stopRenderPipeline()
	_, err := prog.Run()
	return err
}

func (a *App) Init() tea.Cmd {
	if a.pipeline != nil && a.pipelineEvents != nil && a.pipelineSend != nil {
		a.stopPipeline = a.pipeline.start(context.Background(), a.pipelineEvents, a.pipelineSend)
		return a.spin.Tick
	}
	// Unit tests construct App directly and drive coreEventMsg themselves.
	return tea.Batch(
		waitForCoreEvent(a.eng.Events()),
		a.spin.Tick,
	)
}

func (a *App) stopRenderPipeline() {
	if a.stopPipeline != nil {
		a.stopPipeline()
		a.stopPipeline = nil
	}
}

func (a *App) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd

	switch m := msg.(type) {
	case tea.WindowSizeMsg:
		a.width = m.Width
		a.height = m.Height
		a.ready = true
		a.relayout()
		a.refreshViewport()
		return a, nil

	case spinner.TickMsg:
		if a.reducedMotion {
			return a, nil
		}
		// Only animate the spinner in the 1-line footer; never rebuild viewport content on ticks.
		var cmd tea.Cmd
		a.spin, cmd = a.spin.Update(m)
		return a, cmd

	case toolTickMsg:
		if !a.renderedToolRun && !a.hasRunningTool() {
			a.toolTickActive = false
			return a, nil
		}
		if a.pipeline != nil {
			if a.pipeline.isAsync() {
				a.pipeline.markRunningToolDirty()
			} else {
				a.pipeline.syncFromLegacyEntries(a.entries)
				if frame, ok := a.pipeline.renderSync(a.runningToolDirtyMask()); ok {
					a.applyRenderFrame(frame)
				}
			}
		}
		return a, toolTickCmd()

	case renderDoneMsg:
		a.applyRenderFrame(m)
		return a, nil

	case coreEventMsg:
		if !m.ok {
			return a, nil
		}
		a.handleCoreEvent(m.ev, m.preIngested)
		var tickCmd tea.Cmd
		if _, isToolStart := m.ev.(core.ToolCallStartedEvent); isToolStart && !a.toolTickActive {
			a.toolTickActive = true
			tickCmd = toolTickCmd()
		}
		if m.preIngested {
			// Entry mutations & background render triggers were already handled by
			// streamPipeline.ingestLoop. Refresh Help/Stats only on relevant control events.
			if shouldRefreshHelpForEvent(m.ev) {
				a.refreshHelpContent()
			}
			return a, tickCmd
		}
		a.refreshViewportForEvent(m.ev)
		if tickCmd != nil {
			return a, tea.Batch(waitForCoreEvent(a.eng.Events()), tickCmd)
		}
		return a, waitForCoreEvent(a.eng.Events())

	case slashResultMsg:
		if m.compaction {
			a.compactActive = false
			a.compactCancel = nil
		}
		if m.err != nil {
			a.appendLocalEntry(viewEntry{kind: entryError, text: m.err.Error()})
		} else if m.output != "" {
			a.appendLocalEntry(viewEntry{kind: entryInfo, text: m.output})
		}
		a.refreshViewport()
		return a, nil

	case modelCatalogMsg:
		a.modelLoading = false
		if m.err != nil {
			a.appendLocalEntry(viewEntry{kind: entryError, text: "Model discovery error: " + m.err.Error()})
			a.refreshViewport()
			return a, nil
		}
		if m.catalog != nil {
			a.modelCatalog = m.catalog
			a.clampModelPickerCursor()
		}
		return a, nil

	case promptEditedMsg:
		a.handlePromptEdited(m)
		a.refreshViewport()
		return a, nil

	case gitStatusLoadedMsg:
		a.handleGitLoaded(m)
		return a, nil

	case gitActionResultMsg:
		a.gitLoading = false
		if m.err != nil {
			a.gitMsg = "✖ " + m.err.Error()
			return a, nil
		}
		if m.closePanel {
			a.closeGitPanel()
			a.refreshViewport()
			return a, nil
		}
		a.gitMsg = m.msg
		return a, a.reloadGitCmd()

	case gitDiffLoadedMsg:
		a.gitLoading = false
		if m.err != nil {
			a.gitMsg = "✖ " + m.err.Error()
			return a, nil
		}
		a.gitDiffTitle = m.title
		a.gitDiffRaw = m.diff
		a.gitDiffWidth = max(16, a.gitDiffVP.Width())
		a.gitDiffOpen = true
		a.gitDiffVP.GotoTop()
		a.gitDiffVP.SetContent(colorizeUnifiedDiff(m.diff, a.gitDiffWidth, a.theme))
		return a, nil

	case gitPushPreviewMsg:
		a.gitLoading = false
		if m.err != nil {
			a.gitMsg = "✖ " + m.err.Error()
			return a, nil
		}
		a.gitPushPlan = m.plan
		a.gitMode = "confirm_push"
		a.gitMsg = ""
		return a, nil

	case gitMergeCheckMsg:
		a.gitLoading = false
		if m.err != nil {
			a.gitMsg = "✖ " + m.err.Error()
			return a, nil
		}
		a.gitMergeBranch = m.branch
		a.gitMergeClean = m.clean
		a.gitMergePreview = nil
		if m.clean {
			a.gitMergeSummary = m.diffStat
		} else {
			a.gitMergeSummary = strings.Join(m.conflicts, "\n")
		}
		a.gitMode = "confirm_wt_merge"
		a.gitMsg = ""
		return a, nil

	case gitBranchMergePreviewMsg:
		a.gitLoading = false
		if m.err != nil {
			a.gitMsg = "✖ " + m.err.Error()
			return a, nil
		}
		a.gitMergePreview = m.preview
		a.gitMergeBranch = m.preview.Incoming
		a.gitMergeClean = m.preview.Clean
		a.gitMode = "confirm_branch_merge"
		a.gitMsg = ""
		return a, nil

	case gitBranchJumpWTPromptMsg:
		a.gitLoading = false
		a.gitBranchJumpName = m.branch
		a.gitBranchJumpWT = m.worktreePath
		a.gitMode = "confirm_branch_jump_wt"
		a.gitMsg = ""
		return a, nil

	case gitCommitDraftMsg:
		a.gitLoading = false
		if m.err != nil {
			a.gitMsg = "✖ " + m.err.Error()
			return a, nil
		}
		a.gitInput.SetValue(m.message)
		a.gitInput.CursorEnd()
		a.gitMsg = "✓ AI drafted commit message (edit or press Enter)"
		return a, nil

	case copyToastClearMsg:
		if m.seq == a.toastSeq {
			a.toastMsg = ""
		}
		return a, nil

	case clipboardResultMsg:
		// Native host fallback runs in parallel with OSC 52; ignore non-fatal fallback errors.
		return a, nil

	case tea.MouseWheelMsg:
		return a.handleMouseWheel(m)

	case tea.MouseClickMsg:
		a.handleMouseClick(m)
		a.handleSelectionClick(m)
		return a, nil

	case tea.MouseMotionMsg:
		a.handleSelectionMotion(m)
		return a, nil

	case tea.MouseReleaseMsg:
		return a, a.handleSelectionRelease(m)

	case tea.KeyPressMsg:
		key := m.String()

		// Highest priority: interactive tool/action approval prompt.
		if a.pendingApproval != nil {
			return a.updateApprovalKey(m)
		}

		// When the right-side Git panel is open, route keys directly to it.
		if a.gitOpen {
			return a.updateGitPanelKey(m)
		}

		// When the right-side interactive Model Picker is open, route keys directly to it.
		if a.modelPickerOpen {
			return a.updateModelPickerKey(m)
		}

		// When the right-side Settings panel is open, route keys directly to it.
		if a.settingsOpen {
			return a.updateSettingsKey(m)
		}

		// When the right-side Session Picker is open, route keys directly to it.
		if a.sessionPickerOpen {
			return a.updateSessionPickerKey(m)
		}

		// When the inline transcript/history search bar is open, route keys directly to it.
		if a.searchOpen {
			return a.updateSearchKey(m)
		}

		// F2 cycles keyboard scroll focus between Composer -> Thinking -> Tools -> Composer.
		if key == "f2" {
			a.cycleTileFocus()
			return a, nil
		}

		// Alt+Up / Alt+Down / Alt+PgUp / Alt+PgDn scroll the active side tile without leaving the composer.
		if a.rightRailWidth() > 0 && !a.helpOpen && (a.showThinkingTile || a.showToolsTile) {
			switch key {
			case "alt+up", "alt+down", "alt+pgup", "alt+pgdown":
				target := a.focusedTile
				if target == "" {
					if a.showThinkingTile {
						target = "thinking"
					} else {
						target = "tools"
					}
				}
				a.scrollSideTile(target, strings.TrimPrefix(key, "alt+"))
				return a, nil
			}
		}

		// When a side tile (Thinking or Tools) has keyboard focus, route navigation keys directly to it.
		if a.focusedTile != "" {
			if a.handleFocusedTileKey(key) {
				return a, nil
			}
		}

		// When the inline slash-command picker is open, handle Esc, Tab, Up/Down, and Enter cleanly.
		if len(a.suggestions) > 0 {
			switch key {
			case "esc":
				a.suggestDismissed = true
				a.syncSuggestions()
				return a, nil
			case "down", "ctrl+n":
				if !a.suggestPicked {
					a.suggestPicked = true
					a.suggestIdx = 0
				} else {
					a.suggestIdx = (a.suggestIdx + 1) % len(a.suggestions)
				}
				return a, nil
			case "up", "ctrl+p":
				if !a.suggestPicked {
					a.suggestPicked = true
					a.suggestIdx = len(a.suggestions) - 1
				} else {
					a.suggestIdx = (a.suggestIdx - 1 + len(a.suggestions)) % len(a.suggestions)
				}
				return a, nil
			case "tab":
				idx := a.suggestIdx
				if idx < 0 || idx >= len(a.suggestions) {
					idx = 0
				}
				a.composer.SetValue(a.suggestions[idx].insertText)
				a.composer.MoveToEnd()
				a.suggestPicked = false
				a.suggestDismissed = false
				a.syncSuggestions()
				a.syncComposerHeight()
				return a, nil
			case "enter":
				if a.suggestPicked && a.suggestIdx >= 0 && a.suggestIdx < len(a.suggestions) {
					chosen := strings.TrimSpace(a.suggestions[a.suggestIdx].insertText)
					a.composer.Reset()
					a.syncComposerHeight()
					a.recordHistorySubmit(chosen)
					a.suggestPicked = false
					a.suggestDismissed = false
					a.syncSuggestions()
					cmd := a.handleSlashCommand(chosen)
					a.refreshViewport()
					return a, cmd
				}
			}
		}

		// When the right-side help drawer is open, Tab/Shift+Tab/←/→ switch tabs and Esc closes it.
		if a.helpOpen {
			switch key {
			case "esc":
				a.helpOpen = false
				a.relayout()
				a.refreshViewport()
				return a, nil
			case "tab", "right":
				if key == "tab" || strings.TrimSpace(a.composer.Value()) == "" {
					a.helpTab = (a.helpTab + 1) % len(helpTabNames)
					a.helpVP.GotoTop()
					a.refreshHelpContent()
					return a, nil
				}
			case "shift+tab", "left":
				if key == "shift+tab" || strings.TrimSpace(a.composer.Value()) == "" {
					a.helpTab = (a.helpTab - 1 + len(helpTabNames)) % len(helpTabNames)
					a.helpVP.GotoTop()
					a.refreshHelpContent()
					return a, nil
				}
			case "down":
				if strings.TrimSpace(a.composer.Value()) == "" && len(a.inputHistory) == 0 {
					a.helpVP.ScrollDown(1)
					return a, nil
				}
			case "up":
				if strings.TrimSpace(a.composer.Value()) == "" && len(a.inputHistory) == 0 {
					a.helpVP.ScrollUp(1)
					return a, nil
				}
			}
		}

		switch key {
		case "ctrl+c":
			if a.turnActive {
				a.eng.CancelTurn()
				a.appendLocalEntry(viewEntry{kind: entryInfo, text: "Cancelling active turn..."})
				a.refreshViewport()
				return a, nil
			}
			if a.compactActive && a.compactCancel != nil {
				a.compactCancel()
				a.appendLocalEntry(viewEntry{kind: entryInfo, text: "Cancelling compaction..."})
				a.refreshViewport()
				return a, nil
			}
			if strings.TrimSpace(a.composer.Value()) != "" {
				a.composer.Reset()
				a.resetHistoryNav()
				a.syncComposerHeight()
				return a, nil
			}
			now := time.Now()
			if now.Sub(a.lastCtrlC) < 2*time.Second {
				return a, tea.Quit
			}
			a.lastCtrlC = now
			a.appendLocalEntry(viewEntry{kind: entryInfo, text: "Press Ctrl+C again (or /quit) to exit."})
			a.refreshViewport()
			return a, nil

		case "ctrl+o":
			a.expandTools = !a.expandTools
			clear(a.expandOverrides)
			a.refreshViewport()
			return a, nil

		case "alt+t":
			a.toggleLatestEntryOfKind(entryTool)
			return a, nil

		case "alt+r":
			a.toggleLatestEntryOfKind(entryThinking)
			return a, nil

		case "ctrl+f":
			a.openTranscriptSearch("")
			return a, nil

		case "ctrl+r":
			a.openHistorySearch()
			return a, nil

		case "alt+[":
			a.jumpUserTurn(-1)
			return a, nil

		case "alt+]":
			a.jumpUserTurn(1)
			return a, nil

		case "alt+,":
			return a, a.adjustRailPct(-5)

		case "alt+.":
			return a, a.adjustRailPct(5)

		case "alt+-":
			return a, a.adjustThinkingSplitPct(-5)

		case "alt+=":
			return a, a.adjustThinkingSplitPct(5)

		case "pgup":
			a.viewport.PageUp()
			a.followBottom = a.viewport.AtBottom()
			return a, nil

		case "pgdown":
			a.viewport.PageDown()
			a.followBottom = a.viewport.AtBottom()
			return a, nil

		case "alt+end":
			a.viewport.GotoBottom()
			a.followBottom = true
			return a, nil

		case "end":
			if a.composer.Value() == "" {
				a.viewport.GotoBottom()
				a.followBottom = true
				return a, nil
			}

		case "shift+enter", "alt+enter", "ctrl+j":
			a.composer.InsertRune('\n')
			a.syncComposerHeight()
			return a, nil

		case "enter":
			text := strings.TrimSpace(a.composer.Value())
			if text == "" {
				return a, nil
			}
			a.composer.Reset()
			a.syncComposerHeight()
			a.suggestPicked = false
			a.suggestDismissed = false
			a.syncSuggestions()
			a.recordHistorySubmit(text)

			if strings.HasPrefix(text, "/") {
				cmd := a.handleSlashCommand(text)
				a.refreshViewport()
				return a, cmd
			}

			a.followBottom = true
			a.appendLocalEntry(viewEntry{kind: entryUser, text: text})
			if err := a.eng.SendMessage(text); err != nil {
				a.appendLocalEntry(viewEntry{kind: entryError, text: err.Error()})
			}
			a.refreshViewport()
			return a, nil

		case "up":
			if a.navigateHistoryUp() {
				return a, nil
			}

		case "down":
			if a.navigateHistoryDown() {
				return a, nil
			}
		}
	}

	if a.gitOpen && isGitTextInputMode(a.gitMode) {
		var giCmd tea.Cmd
		a.gitInput, giCmd = a.gitInput.Update(msg)
		return a, giCmd
	}
	if a.modelPickerOpen {
		var mfCmd tea.Cmd
		a.modelFilter, mfCmd = a.modelFilter.Update(msg)
		return a, mfCmd
	}
	if a.sessionPickerOpen {
		var sfCmd tea.Cmd
		a.sessionFilter, sfCmd = a.sessionFilter.Update(msg)
		return a, sfCmd
	}

	var taCmd tea.Cmd
	prevInput := a.composer.Value()
	a.composer, taCmd = a.composer.Update(msg)
	if a.composer.Value() != prevInput {
		a.suggestDismissed = false
		a.suggestPicked = false
		a.syncSuggestions()
		a.syncComposerHeight()
	}
	if taCmd != nil {
		cmds = append(cmds, taCmd)
	}
	return a, tea.Batch(cmds...)
}

func (a *App) View() tea.View {
	var content string
	if !a.ready {
		content = "Initializing oval..."
	} else {
		header := a.renderHeader()
		footer := a.renderFooter()
		if a.pendingApproval != nil && a.approvalReviewOpen {
			reviewH := max(6, a.height-2)
			content = lipgloss.JoinVertical(lipgloss.Left, header, a.renderApprovalReview(a.width, reviewH), footer)
		} else {
			body := a.viewport.View()
			if a.narrowDrawerActive() {
				body = a.renderRightRail(a.width, a.viewport.Height())
			} else if railW := a.rightRailWidth(); railW >= 26 {
				rail := a.renderRightRail(railW, a.viewport.Height())
				body = lipgloss.JoinHorizontal(lipgloss.Top, body, rail)
			}
			composerStyle := a.theme.composerFocus
			if a.focusedTile != "" || a.modelPickerOpen || a.settingsOpen || a.sessionPickerOpen || a.gitOpen || a.pendingApproval != nil {
				composerStyle = a.theme.composerBox
			}
			composer := composerStyle.Width(a.width).Render(a.composer.View())
			parts := []string{header, body}
			if a.pendingApproval != nil {
				parts = append(parts, a.renderApprovalBanner())
			} else if a.searchOpen {
				parts = append(parts, a.renderSearchBar())
			} else if len(a.suggestions) > 0 {
				parts = append(parts, a.renderSuggestionsPopup())
			}
			parts = append(parts, composer, footer)
			content = lipgloss.JoinVertical(lipgloss.Left, parts...)
		}
	}

	v := tea.NewView(content)
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	v.WindowTitle = "ovalcode"
	return v
}

func (a *App) hasModalDrawer() bool {
	return a.helpOpen || a.modelPickerOpen || a.settingsOpen || a.sessionPickerOpen || a.gitOpen
}

func (a *App) narrowDrawerActive() bool {
	return a.width > 0 && a.width < 68 && a.hasModalDrawer()
}

func (a *App) effectiveRailPct() int {
	if a.railPct <= 0 {
		return 44
	}
	return clampInt(a.railPct, 25, 65)
}

func (a *App) effectiveThinkingSplitPct() int {
	if a.thinkingSplitPct <= 0 {
		return 50
	}
	return clampInt(a.thinkingSplitPct, 25, 75)
}

func (a *App) thinkingTileHeight(totalH int) int {
	if totalH <= 2 {
		return max(1, totalH/2)
	}
	h := totalH * a.effectiveThinkingSplitPct() / 100
	return clampInt(h, 3, max(3, totalH-3))
}

func (a *App) adjustRailPct(delta int) tea.Cmd {
	next := clampInt(a.effectiveRailPct()+delta, 25, 65)
	if next == a.effectiveRailPct() {
		return nil
	}
	a.railPct = next
	a.relayout()
	return a.showToast(fmt.Sprintf("Rail width: %d%%", next))
}

func (a *App) adjustThinkingSplitPct(delta int) tea.Cmd {
	next := clampInt(a.effectiveThinkingSplitPct()+delta, 25, 75)
	if next == a.effectiveThinkingSplitPct() {
		return nil
	}
	a.thinkingSplitPct = next
	a.relayout()
	return a.showToast(fmt.Sprintf("Thinking split: %d%%", next))
}

func (a *App) rightRailWidth() int {
	if (!a.hasModalDrawer() && !a.showThinkingTile && !a.showToolsTile) || a.width < 68 {
		return 0
	}
	// Default ~44% (adjustable via Alt+, / Alt+.), capped cleanly so both panes remain legible.
	pct := a.effectiveRailPct()
	maxRail := max(72, a.width*pct/100)
	w := min(maxRail, max(32, a.width*pct/100))
	if a.railPct <= 0 {
		w = min(72, max(40, a.width*pct/100))
	}
	minMain := 36
	if a.width < 84 {
		minMain = 30
	}
	if a.width-w < minMain {
		w = a.width - minMain
	}
	if w < 26 {
		return 0
	}
	return w
}
func (a *App) layout() {
	if a.width <= 0 || a.height <= 0 {
		return
	}
	headerH := 1
	popupH := a.approvalBannerHeight()
	if popupH == 0 {
		popupH = a.searchBarHeight()
	}
	if popupH == 0 {
		popupH = a.popupHeight()
	}
	composerInnerH := a.desiredComposerInnerHeight()
	composerH := composerInnerH + 2 // inner rows + top/bottom border
	footerH := 1
	vpHeight := max(4, a.height-headerH-popupH-composerH-footerH)

	railW := a.rightRailWidth()
	mainW := max(20, a.width-railW)
	panelW := railW
	if a.narrowDrawerActive() {
		panelW = a.width
	}

	a.viewport.SetWidth(mainW)
	a.viewport.SetHeight(vpHeight)

	if panelW > 0 {
		innerW := max(12, panelW-4)
		a.helpVP.SetWidth(innerW)
		a.helpVP.SetHeight(max(1, vpHeight-5))
		a.gitDiffVP.SetWidth(innerW)
		a.gitDiffVP.SetHeight(max(3, vpHeight-10))
		if a.gitDiffOpen && a.gitDiffRaw != "" {
			diffW := max(16, innerW)
			if diffW != a.gitDiffWidth {
				a.gitDiffWidth = diffW
				yOff := a.gitDiffVP.YOffset()
				a.gitDiffVP.SetContent(colorizeUnifiedDiff(a.gitDiffRaw, diffW, a.theme))
				a.gitDiffVP.SetYOffset(yOff)
			}
		}
		a.modelFilter.SetWidth(max(12, innerW-10))
		a.sessionFilter.SetWidth(max(12, innerW-10))
		a.gitInput.SetWidth(max(12, innerW-4))
		if a.showThinkingTile && a.showToolsTile {
			topH := a.thinkingTileHeight(vpHeight)
			botH := vpHeight - topH
			a.thinkingVP.SetWidth(innerW)
			a.thinkingVP.SetHeight(max(1, topH-3))
			a.toolsVP.SetWidth(innerW)
			a.toolsVP.SetHeight(max(1, botH-3))
		} else {
			a.thinkingVP.SetWidth(innerW)
			a.thinkingVP.SetHeight(max(1, vpHeight-3))
			a.toolsVP.SetWidth(innerW)
			a.toolsVP.SetHeight(max(1, vpHeight-3))
		}
	}

	a.composer.SetWidth(max(10, a.width-4))
	a.composer.SetHeight(composerInnerH)
	a.lastComposerHeight = composerInnerH
	a.lastPopupHeight = popupH
	if a.pendingApproval != nil && a.approvalReviewOpen {
		a.layoutApprovalReview()
	}
}

func (a *App) desiredComposerInnerHeight() int {
	minRows := 3
	if a.compactDensity {
		minRows = 1
	}
	maxRows := 8
	if a.height > 0 {
		maxRows = min(8, max(minRows, a.height/4))
	}
	val := a.composer.Value()
	if val == "" {
		return minRows
	}
	textW := max(10, a.width-6) // border(2) + padding(2) + prompt(2)
	rows := 0
	for _, line := range strings.Split(val, "\n") {
		lw := lipgloss.Width(line)
		if lw == 0 {
			rows++
			continue
		}
		rows += (lw + textW - 1) / textW
	}
	return clampInt(rows, minRows, maxRows)
}

func (a *App) syncComposerHeight() {
	if !a.ready {
		return
	}
	if a.desiredComposerInnerHeight() != a.lastComposerHeight {
		a.relayout()
		if a.followBottom {
			a.viewport.GotoBottom()
		}
	}
}

// relayout applies a UI layout change and immediately invalidates affected render panes.
// Opening or closing a right-rail panel changes chatW; without this notification the
// background renderer would continue producing frames at the old width.
func (a *App) relayout() {
	a.layout()
	if a.pipeline != nil {
		a.pipeline.updateConfig(a.currentRenderConfig(), 0)
	}
}
func (a *App) handleCoreEvent(ev core.Event, preIngested bool) {
	// Update non-entry UI state / telemetry on the Bubble Tea thread.
	switch e := ev.(type) {
	case core.SessionReadyEvent:
		a.workspace = e.Workspace
		a.branch = e.Branch
		a.upstream = e.Upstream
		a.ahead = e.Ahead
		a.behind = e.Behind
		a.isWorktree = e.IsWorktree
		a.dirtyTree = e.DirtyTree
		a.modelProfile = e.ModelProfile
		a.modelName = e.ModelName
		if e.Thinking != "" {
			a.thinkingLevel = e.Thinking
		}
		a.agentName = e.AgentName
		a.sandboxBackend = e.SandboxBackend
		a.sandboxStatus = e.SandboxStatus
		a.networkMode = e.NetworkMode
		a.contextLimit = e.ContextLimit

	case core.SandboxStatusEvent:
		if e.Backend != "" {
			a.sandboxBackend = e.Backend
		}
		if e.State != "" {
			a.sandboxStatus = e.State
		}
		if e.NetworkMode != "" {
			a.networkMode = e.NetworkMode
		}

	case core.TurnStartedEvent:
		a.turnActive = true
		a.turnStartedAt = a.now()
		a.turnHasOutput = false
		a.turnToolCount = 0
		a.turnSnapInput = a.totalInput
		a.turnSnapOutput = a.totalOutput
		a.turnSnapCacheRd = a.totalCacheRead
		a.turnSnapCostUSD = a.totalCostUSD
		a.turnSnapModel = a.modelName
		if a.turnSnapModel == "" {
			a.turnSnapModel = a.modelProfile
		}
		a.turnSnapEffort = a.thinkingLevel
		a.turnAnyEst = false
		a.refreshConfirm = false

	case core.ToolCallStartedEvent:
		if a.turnActive {
			a.turnToolCount++
		}

	case core.ThinkingDeltaEvent:
		if !preIngested && a.turnActive && e.Text != "" {
			a.turnHasOutput = true
		}

	case core.TextDeltaEvent:
		if !preIngested && a.turnActive && e.Text != "" {
			a.turnHasOutput = true
		}

	case core.UsageUpdatedEvent:
		a.contextUsed = e.ContextUsed
		if e.ContextLimit > 0 {
			a.contextLimit = e.ContextLimit
		}
		if e.TotalInputTokens > 0 || e.TotalOutputTokens > 0 || (e.ContextUsed == 0 && e.PromptTokens == 0) {
			a.totalInput = e.TotalInputTokens
			a.totalOutput = e.TotalOutputTokens
			a.totalCacheRead = e.TotalCacheRead
			a.totalCacheWrite = e.TotalCacheWrite
			a.totalCostUSD = e.TotalCostUSD
		}
		if e.TTFT > 0 {
			a.lastTTFT = e.TTFT
		}
		if e.GenTPS > 0 {
			a.lastGenTPS = e.GenTPS
		}
		if e.PromptTPS > 0 {
			a.lastPromptTPS = e.PromptTPS
		}
		a.usageEst = e.Estimated
		if a.turnActive && e.Estimated {
			a.turnAnyEst = true
		}

	case core.ModelSwitchedEvent:
		a.modelProfile = e.ProfileName
		a.modelName = e.ModelName
		if e.Thinking != "" {
			a.thinkingLevel = e.Thinking
		}
		a.contextLimit = e.ContextLimit

	case core.ThinkingChangedEvent:
		a.thinkingLevel = e.Level

	case core.AgentSwitchedEvent:
		a.agentName = e.AgentName

	case core.SessionSwitchedEvent:
		a.refreshConfirm = false
		a.turnActive = false
		a.turnStartedAt = time.Time{}
		a.turnHasOutput = false
		a.turnToolCount = 0
		a.turnAnyEst = false
		a.totalInput = e.Totals.InputTokens
		a.totalOutput = e.Totals.OutputTokens
		a.totalCacheRead = e.Totals.CacheReadTokens
		a.totalCacheWrite = e.Totals.CacheWriteTokens
		a.totalCostUSD = e.Totals.CostUSD
		a.contextUsed = e.ContextUsed
		if e.ContextLimit > 0 {
			a.contextLimit = e.ContextLimit
		}
		a.lastTTFT = 0
		a.lastGenTPS = 0
		a.lastPromptTPS = 0
		a.followBottom = true
		a.followThinking = true
		a.followTools = true

	case core.GitStatusEvent:
		a.applyGitRepoInfo(e.Info)

	case core.WorkspaceSwitchedEvent:
		a.refreshConfirm = false
		a.turnActive = false
		a.turnStartedAt = time.Time{}
		a.turnHasOutput = false
		a.turnToolCount = 0
		a.turnAnyEst = false
		a.workspace = e.Workspace
		a.branch = e.Branch
		a.upstream = e.Upstream
		a.ahead = e.Ahead
		a.behind = e.Behind
		a.isWorktree = e.IsWorktree
		a.dirtyTree = e.DirtyTree
		a.sandboxBackend = e.SandboxBackend
		a.sandboxStatus = e.SandboxStatus
		a.networkMode = e.NetworkMode
		a.totalInput = e.Totals.InputTokens
		a.totalOutput = e.Totals.OutputTokens
		a.totalCacheRead = e.Totals.CacheReadTokens
		a.totalCacheWrite = e.Totals.CacheWriteTokens
		a.totalCostUSD = e.Totals.CostUSD
		a.contextUsed = e.ContextUsed
		if e.ContextLimit > 0 {
			a.contextLimit = e.ContextLimit
		}
		a.lastTTFT = 0
		a.lastGenTPS = 0
		a.lastPromptTPS = 0
		a.followBottom = true
		a.followThinking = true
		a.followTools = true

	case core.ApprovalRequestedEvent:
		cp := e
		a.pendingApproval = &cp
		a.approvalReviewOpen = false
		a.approvalDiffW = 0
		a.approvalVP.SetContent("")
		a.composer.Blur()
		a.relayout()
		if a.pipeline != nil {
			a.pipeline.updateConfig(a.currentRenderConfig(), paneAll)
		}

	case core.TurnFinishedEvent:
		summary := a.buildTurnSummaryText()
		a.turnActive = false
		a.turnStartedAt = time.Time{}
		a.turnHasOutput = false
		a.turnToolCount = 0
		a.turnAnyEst = false
		a.refreshConfirm = false
		if summary != "" {
			// Append after ingesting TurnFinishedEvent below so the summary lands at the bottom of the turn.
			defer a.appendLocalEntry(viewEntry{kind: entryTurnSummary, text: summary})
		}
	}

	// Apply entry mutations into the lossless pipeline when not already pre-ingested by
	// streamPipeline.ingestLoop (e.g. direct Update(coreEventMsg{...}) calls in unit tests).
	if !preIngested && a.pipeline != nil {
		if !a.pipeline.isAsync() {
			a.pipeline.syncFromLegacyEntries(a.entries)
		}
		a.pipeline.ingestCoreEvent(ev)
		if !a.pipeline.isAsync() {
			a.entries = a.pipeline.snapshotViewEntries()
		}
	}
}
func (a *App) currentRenderConfig() renderConfig {
	railOpen := a.rightRailWidth() > 0
	tilesVisible := railOpen && !a.helpOpen && !a.modelPickerOpen && !a.settingsOpen && !a.sessionPickerOpen && !a.gitOpen
	return renderConfig{
		ready:              a.ready,
		chatW:              a.viewport.Width(),
		thinkW:             a.thinkingVP.Width(),
		toolsW:             a.toolsVP.Width(),
		railOpen:           railOpen,
		showThinkingTile:   a.showThinkingTile && tilesVisible,
		showToolsTile:      a.showToolsTile && tilesVisible,
		expandTools:        a.expandTools,
		expandOverrides:    cloneBoolMapUint64(a.expandOverrides),
		collapsedCode:      cloneBoolMapString(a.collapsedCode),
		compactDensity:     a.compactDensity,
		turnActive:         a.turnActive,
		thinkingLevel:      a.thinkingLevel,
		theme:              a.theme,
		themeGen:           a.themeGen,
		hideInlineThinking: a.showThinkingTile && tilesVisible,
		hideInlineTools:    a.showToolsTile && tilesVisible,
	}
}

func (a *App) appendLocalEntry(ent viewEntry) {
	if a.pipeline != nil {
		if !a.pipeline.isAsync() {
			a.pipeline.syncFromLegacyEntries(a.entries)
		}
		id := a.pipeline.addEntry(ent)
		ent.id = id
		if !a.pipeline.isAsync() {
			a.entries = append(a.entries, ent)
		}
		return
	}
	a.entries = append(a.entries, ent)
}

func (a *App) clearLocalEntries() {
	if a.pipeline != nil {
		a.pipeline.clearEntries()
	}
	a.entries = nil
	clear(a.expandOverrides)
	clear(a.collapsedCode)
	a.chatHits = nil
	a.toolsHits = nil
}

func (a *App) currentEntriesSnapshot() []viewEntry {
	if a.pipeline != nil && a.pipeline.isAsync() {
		return a.pipeline.snapshotViewEntries()
	}
	return a.entries
}

func (a *App) applyRenderFrame(m renderDoneMsg) {
	if !a.ready {
		return
	}
	tilesVisible := a.rightRailWidth() > 0 && !a.helpOpen && !a.modelPickerOpen && !a.settingsOpen && !a.sessionPickerOpen && !a.gitOpen
	if a.pipeline != nil && m.resetGen != a.pipeline.resetGeneration() {
		return
	}
	// Versions are monotonic across the process, while resetGen identifies the entry list.
	// Track the accepted pair so a frame from an older session can never overwrite a newer
	// session, and a valid first frame after reset is not rejected by the previous version.
	if m.resetGen < a.lastRenderResetGen ||
		(m.resetGen == a.lastRenderResetGen && m.version < a.lastRenderVersion) ||
		m.themeGen != a.themeGen {
		return
	}
	a.lastRenderResetGen = m.resetGen
	a.lastRenderVersion = m.version
	a.renderedToolCount = m.toolCount
	a.renderedToolRun = m.toolRunning
	a.renderedToolElapsed = m.toolElapsed
	a.renderedThinkLive = m.streamingThink
	if a.turnActive && m.turnHasOutput {
		a.turnHasOutput = true
	}

	if m.hasChat && m.chatW == a.viewport.Width() && !a.selectionHoldsPane("chat") {
		a.setPaneContent("chat", m.chatOut)
		a.chatHits = m.chatHits
		if a.searchOpen && a.searchMode == "transcript" {
			a.recomputeTranscriptMatches(false)
			a.refreshSelectionPane("chat")
		}
		if a.followBottom {
			a.viewport.GotoBottom()
		}
	}
	if m.hasThinking && a.showThinkingTile && tilesVisible && m.thinkW == a.thinkingVP.Width() && !a.selectionHoldsPane("thinking") {
		a.setPaneContent("thinking", m.thinkOut)
		if a.followThinking {
			a.thinkingVP.GotoBottom()
		}
	}
	if m.hasTools && a.showToolsTile && tilesVisible && m.toolsW == a.toolsVP.Width() && !a.selectionHoldsPane("tools") {
		a.setPaneContent("tools", m.toolsOut)
		a.toolsHits = m.toolsHits
		if a.followTools {
			a.toolsVP.GotoBottom()
		}
	}
}

func (a *App) refreshViewport() {
	if !a.ready {
		return
	}
	if a.pipeline == nil {
		a.pipeline = newStreamPipeline(a.currentRenderConfig())
	}
	cfg := a.currentRenderConfig()
	if a.pipeline.isAsync() {
		// Thin Update() path: push updated widths/theme/toggles to background worker;
		// zero Markdown parsing happens on the Bubble Tea thread.
		a.pipeline.updateConfig(cfg, 0)
		a.refreshHelpContent()
		return
	}
	// Synchronous unit-test path (no background worker started).
	a.pipeline.syncFromLegacyEntries(a.entries)
	a.pipeline.updateConfig(cfg, paneAll)
	if frame, ok := a.pipeline.renderSync(paneAll); ok {
		a.applyRenderFrame(frame)
		a.mirrorSyncCacheMetadata()
	}
	a.refreshHelpContent()
}

func (a *App) refreshViewportForEvent(ev core.Event) {
	if !a.ready {
		return
	}
	if a.pipeline == nil {
		a.pipeline = newStreamPipeline(a.currentRenderConfig())
	}
	cfg := a.currentRenderConfig()
	if a.pipeline.isAsync() {
		a.pipeline.updateConfig(cfg, 0)
		if shouldRefreshHelpForEvent(ev) {
			a.refreshHelpContent()
		}
		return
	}
	a.pipeline.syncFromLegacyEntries(a.entries)
	a.pipeline.updateConfig(cfg, 0)
	if frame, ok := a.pipeline.renderSync(0); ok {
		a.applyRenderFrame(frame)
		a.mirrorSyncCacheMetadata()
	}
	if shouldRefreshHelpForEvent(ev) {
		a.refreshHelpContent()
	}
}

func (a *App) refreshSideTiles() {
	if !a.ready {
		return
	}
	if a.pipeline == nil {
		a.pipeline = newStreamPipeline(a.currentRenderConfig())
	}
	cfg := a.currentRenderConfig()
	mask := paneThinking | paneTools
	if a.pipeline.isAsync() {
		a.pipeline.updateConfig(cfg, mask)
		return
	}
	a.pipeline.syncFromLegacyEntries(a.entries)
	a.pipeline.updateConfig(cfg, mask)
	if frame, ok := a.pipeline.renderSync(mask); ok {
		a.applyRenderFrame(frame)
	}
}

// mirrorSyncCacheMetadata reflects finalized chat cache entries onto App.entries in
// synchronous test mode so existing cache assertions in markdown_test.go remain satisfied.
func (a *App) mirrorSyncCacheMetadata() {
	if a.pipeline == nil {
		return
	}
	w := max(20, a.viewport.Width()-1)
	for i := range a.entries {
		ent := &a.entries[i]
		if ent.kind != entryAssistant && ent.kind != entryCompaction {
			continue
		}
		if rendered, ok := a.pipeline.renderer.cachedChatBlock(ent.id, a.viewport.Width(), a.themeGen, a.expandTools); ok {
			ent.cachedW = w
			ent.cachedThemeGen = a.themeGen
			ent.cachedStream = false
			ent.cachedText = ent.text
			ent.cachedRendered = rendered
		}
	}
}

func waitForCoreEvent(ch <-chan core.Event) tea.Cmd {
	return func() tea.Msg {
		ev, ok := <-ch
		return coreEventMsg{ev: ev, ok: ok}
	}
}
func truncatePlain(s string, maxLen int) string {
	return truncateDisplayWidth(s, maxLen)
}

func isGitTextInputMode(mode string) bool {
	return mode == "commit" || mode == "wt_add" || mode == "branch_add" || mode == "branch_add_base"
}

func composerStylesForTheme(th theme) textarea.Styles {
	taStyles := textarea.DefaultDarkStyles()
	if th.isLight {
		taStyles = textarea.DefaultLightStyles()
	}
	taStyles.Focused.CursorLine = lipgloss.NewStyle()
	taStyles.Focused.EndOfBuffer = lipgloss.NewStyle()
	taStyles.Focused.Prompt = th.composerPrompt
	taStyles.Blurred.CursorLine = lipgloss.NewStyle()
	taStyles.Blurred.EndOfBuffer = lipgloss.NewStyle()
	taStyles.Blurred.Prompt = th.composerBlurPmt
	return taStyles
}

func parseToggleArg(arg string, current bool) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(arg)) {
	case "":
		return !current, nil
	case "on", "true", "1", "yes", "show":
		return true, nil
	case "off", "false", "0", "no", "hide":
		return false, nil
	default:
		return current, fmt.Errorf("invalid toggle value %q", arg)
	}
}

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

type toolTickMsg struct{}

func toolTickCmd() tea.Cmd {
	return tea.Tick(time.Second, func(time.Time) tea.Msg {
		return toolTickMsg{}
	})
}

func (a *App) hasRunningTool() bool {
	if a.pipeline != nil && a.pipeline.isAsync() {
		return a.renderedToolRun
	}
	for _, ent := range a.entries {
		if ent.kind == entryTool && ent.running {
			return true
		}
	}
	return false
}

func (a *App) runningToolDirtyMask() paneMask {
	cfg := a.currentRenderConfig()
	if cfg.showToolsTile && cfg.railOpen {
		return paneTools
	}
	return paneChat
}

func (a *App) buildTurnSummaryText() string {
	if !a.turnActive {
		return ""
	}
	dIn := max(0, a.totalInput-a.turnSnapInput)
	dOut := max(0, a.totalOutput-a.turnSnapOutput)
	dCR := max(0, a.totalCacheRead-a.turnSnapCacheRd)
	dCost := a.totalCostUSD - a.turnSnapCostUSD
	if dCost < 0 {
		dCost = 0
	}
	var dur time.Duration
	if !a.turnStartedAt.IsZero() {
		dur = max(0, a.now().Sub(a.turnStartedAt))
	}
	if dIn == 0 && dOut == 0 && a.turnToolCount == 0 && dur == 0 {
		return ""
	}

	var parts []string
	if dur > 0 {
		parts = append(parts, formatElapsed(dur))
	}
	if a.turnSnapModel != "" {
		parts = append(parts, truncateDisplayWidth(a.turnSnapModel, 28))
	}
	if a.turnSnapEffort != "" {
		parts = append(parts, "effort:"+a.turnSnapEffort)
	}
	if a.turnToolCount == 1 {
		parts = append(parts, "1 tool")
	} else if a.turnToolCount > 1 {
		parts = append(parts, fmt.Sprintf("%d tools", a.turnToolCount))
	}
	if dIn > 0 || dOut > 0 {
		prefix := ""
		if a.turnAnyEst {
			prefix = "~"
		}
		tok := fmt.Sprintf("↑%s%s ↓%s", prefix, formatK(dIn), formatK(dOut))
		if dCR > 0 && dIn > 0 {
			tok += fmt.Sprintf(" R%d%%", (dCR*100)/dIn)
		}
		parts = append(parts, tok)
	}
	if dCost > 0 {
		prefix := ""
		if a.turnAnyEst {
			prefix = "~"
		}
		parts = append(parts, prefix+formatCostUSD(dCost))
	}
	return "── " + strings.Join(parts, " · ")
}

// applyTheme reloads and hot-swaps the active theme across all TUI components immediately.
func (a *App) applyTheme(name string) {
	globalDir := ""
	if cfg := a.eng.Config(); cfg != nil {
		globalDir = cfg.GlobalDir
	}
	th, spec := LoadTheme(globalDir, name)
	a.theme = th
	a.themeName = spec.Name
	a.themeGen++

	a.composer.SetStyles(composerStylesForTheme(th))
	a.spin.Style = th.spinnerStyle
	if a.gitDiffOpen && a.gitDiffRaw != "" {
		a.gitDiffWidth = max(16, a.gitDiffVP.Width())
		yOff := a.gitDiffVP.YOffset()
		a.gitDiffVP.SetContent(colorizeUnifiedDiff(a.gitDiffRaw, a.gitDiffWidth, a.theme))
		a.gitDiffVP.SetYOffset(yOff)
	}
	if a.pendingApproval != nil && a.approvalReviewOpen {
		a.approvalDiffW = 0
		a.layoutApprovalReview()
	}
}
