package tui

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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
	"github.com/LukeKvamme/ovalcode/internal/version"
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
	entryInfo       entryKind = "info"
	entryWarning    entryKind = "warning"
	entryError      entryKind = "error"
	entryCompaction entryKind = "compaction"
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
	duration  time.Duration
	truncated bool

	// Per-entry Markdown render cache metadata (mirrored in synchronous unit-test mode).
	cachedW        int
	cachedThemeGen int
	cachedStream   bool
	cachedText     string
	cachedRendered string
}

type suggestion struct {
	label       string
	description string
	insertText  string
	active      bool
}

var thinkingOptionDescs = map[string]string{
	config.ThinkingAuto:   "model default",
	config.ThinkingOff:    "disable reasoning / thinking",
	config.ThinkingLow:    "light reasoning",
	config.ThinkingMedium: "balanced reasoning",
	config.ThinkingHigh:   "deep reasoning",
	config.ThinkingMax:    "maximum reasoning effort",
}

var helpTabNames = []string{"Commands", "Keys", "Status", "Stats"}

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
	nowFn            func() time.Time // optional test hook for deterministic elapsed timer
	compactCancel    context.CancelFunc
	compactActive    bool
	expandTools      bool
	followBottom     bool
	followThinking   bool
	followTools      bool
	helpOpen         bool
	helpTab          int
	showThinkingTile bool
	showToolsTile    bool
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

	pendingApproval *core.ApprovalRequestedEvent

	suggestions      []suggestion
	suggestIdx       int
	suggestPicked    bool
	suggestDismissed bool
	lastPopupHeight    int
	lastComposerHeight int

	entries       []viewEntry
	inputHistory  []string
	historyCursor int

	pipeline           *streamPipeline
	pipelineEvents     <-chan core.Event
	pipelineSend       func(tea.Msg)
	stopPipeline       func()
	lastRenderVersion  uint64
	lastRenderResetGen uint64
	renderedToolCount  int
	renderedToolRun    bool
	renderedThinkLive  bool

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

	gdVP := viewport.New()
	gdVP.SoftWrap = false
	gdVP.MouseWheelEnabled = true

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
		modelFilter:      mf,
		sessionFilter:    sf,
		gitInput:         gi,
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
		// Only animate the spinner in the 1-line footer; never rebuild viewport content on ticks.
		var cmd tea.Cmd
		a.spin, cmd = a.spin.Update(m)
		return a, cmd

	case renderDoneMsg:
		a.applyRenderFrame(m)
		return a, nil

	case coreEventMsg:
		if !m.ok {
			return a, nil
		}
		a.handleCoreEvent(m.ev, m.preIngested)
		if m.preIngested {
			// Entry mutations & background render triggers were already handled by
			// streamPipeline.ingestLoop. Refresh Help/Stats only on relevant control events.
			if shouldRefreshHelpForEvent(m.ev) {
				a.refreshHelpContent()
			}
			return a, nil
		}
		a.refreshViewportForEvent(m.ev)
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
					a.inputHistory = append(a.inputHistory, chosen)
					a.historyCursor = len(a.inputHistory)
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
			a.refreshViewport()
			return a, nil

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
			a.inputHistory = append(a.inputHistory, text)
			a.historyCursor = len(a.inputHistory)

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
			if a.composer.Line() == 0 && len(a.inputHistory) > 0 && a.historyCursor > 0 {
				a.historyCursor--
				a.composer.SetValue(a.inputHistory[a.historyCursor])
				a.composer.MoveToEnd()
				a.syncComposerHeight()
				return a, nil
			}

		case "down":
			if a.composer.Line() == a.composer.LineCount()-1 && len(a.inputHistory) > 0 && a.historyCursor < len(a.inputHistory) {
				a.historyCursor++
				if a.historyCursor == len(a.inputHistory) {
					a.composer.Reset()
				} else {
					a.composer.SetValue(a.inputHistory[a.historyCursor])
					a.composer.MoveToEnd()
				}
				a.syncComposerHeight()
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
		body := a.viewport.View()
		if railW := a.rightRailWidth(); railW >= 26 {
			rail := a.renderRightRail(railW, a.viewport.Height())
			body = lipgloss.JoinHorizontal(lipgloss.Top, body, rail)
		}
		composerStyle := a.theme.composerFocus
		if a.focusedTile != "" || a.modelPickerOpen || a.settingsOpen || a.sessionPickerOpen || a.gitOpen || a.pendingApproval != nil {
			composerStyle = a.theme.composerBox
		}
		composer := composerStyle.Width(a.width).Render(a.composer.View())
		footer := a.renderFooter()
		parts := []string{header, body}
		if a.pendingApproval != nil {
			parts = append(parts, a.renderApprovalBanner())
		} else if len(a.suggestions) > 0 {
			parts = append(parts, a.renderSuggestionsPopup())
		}
		parts = append(parts, composer, footer)
		content = lipgloss.JoinVertical(lipgloss.Left, parts...)
	}

	v := tea.NewView(content)
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	v.WindowTitle = "ovalcode"
	return v
}

func (a *App) rightRailWidth() int {
	if (!a.helpOpen && !a.modelPickerOpen && !a.settingsOpen && !a.sessionPickerOpen && !a.gitOpen && !a.showThinkingTile && !a.showToolsTile) || a.width < 68 {
		return 0
	}
	// Give the right rail generous width (~44%, up to 72 cols) so Thinking prose & tool logs read cleanly.
	w := min(72, max(40, a.width*44/100))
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

const maxSuggestionRows = 7

type slashCmdMeta struct {
	name       string
	desc       string
	insertText string // optional trailing space when arg is expected
	primary    bool
}

var slashCommands = []slashCmdMeta{
	{name: "/model", desc: "open multi-provider model picker or switch model", insertText: "/model", primary: true},
	{name: "/effort", desc: "set thinking/effort level (auto, off, low, med, high, max)", insertText: "/effort ", primary: true},
	{name: "/thinking", desc: "alias for /effort", insertText: "/thinking ", primary: false},
	{name: "/sessions", desc: "search & switch past sessions (alias: /resume)", insertText: "/sessions", primary: true},
	{name: "/resume", desc: "alias for /sessions", insertText: "/resume", primary: false},
	{name: "/settings", desc: "toggle tiles, auto-resume, defaults & sandbox network", insertText: "/settings", primary: true},
	{name: "/stats", desc: "cumulative session, project, sandbox & global cost/tokens", insertText: "/stats", primary: true},
	{name: "/git", desc: "stage, diff, commit, sync, branches, worktrees & history graph", insertText: "/git", primary: true},
	{name: "/sandbox", desc: "inspect sandbox status or toggle offline/online network", insertText: "/sandbox ", primary: true},
	{name: "/copy", desc: "copy last agent turn output (/copy, /copy code, /copy all)", insertText: "/copy", primary: true},
	{name: "/compact", desc: "compact now, or set auto-compact limit (e.g. /compact 70%)", insertText: "/compact", primary: true},
	{name: "/new", desc: "start a fresh session", insertText: "/new", primary: true},
	{name: "/help", desc: "toggle right-side help guide", insertText: "/help", primary: true},
	{name: "/refresh", desc: "restart the oval process and resume this session (alias: /reload)", insertText: "/refresh", primary: true},
	{name: "/quit", desc: "exit ovalcode cleanly", insertText: "/quit", primary: true},
	{name: "/show-thinking", desc: "toggle right-side live Thinking tile", insertText: "/show-thinking ", primary: false},
	{name: "/show-tools", desc: "toggle right-side live Tools tile", insertText: "/show-tools ", primary: false},
	{name: "/default", desc: "save active model and/or effort as default", insertText: "/default ", primary: false},
	{name: "/agent", desc: "list or switch .oval/agents.json persona", insertText: "/agent ", primary: false},
	{name: "/clear", desc: "alias for /new", insertText: "/clear", primary: false},
	{name: "/session", desc: "print current JSONL session ID & file path", insertText: "/session", primary: false},
}

func (a *App) popupHeight() int {
	if len(a.suggestions) == 0 {
		return 0
	}
	// Border top+bottom (2) + header hint line (1) + up to maxSuggestionRows option rows.
	return 3 + min(len(a.suggestions), maxSuggestionRows)
}

func (a *App) layout() {
	if a.width <= 0 || a.height <= 0 {
		return
	}
	headerH := 1
	popupH := a.approvalBannerHeight()
	if popupH == 0 {
		popupH = a.popupHeight()
	}
	composerInnerH := a.desiredComposerInnerHeight()
	composerH := composerInnerH + 2 // inner rows + top/bottom border
	footerH := 1
	vpHeight := max(4, a.height-headerH-popupH-composerH-footerH)

	railW := a.rightRailWidth()
	mainW := max(20, a.width-railW)

	a.viewport.SetWidth(mainW)
	a.viewport.SetHeight(vpHeight)

	if railW > 0 {
		innerW := max(12, railW-4)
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
			topH := vpHeight / 2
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
}

func (a *App) desiredComposerInnerHeight() int {
	const minRows = 3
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

func (a *App) syncSuggestions() {
	a.suggestions = a.computeSuggestions()
	if a.suggestIdx >= len(a.suggestions) {
		a.suggestIdx = 0
	}
	if a.popupHeight() != a.lastPopupHeight {
		a.relayout()
		a.refreshViewport()
	}
}

func (a *App) computeSuggestions() []suggestion {
	if a.suggestDismissed {
		return nil
	}
	val := a.composer.Value()
	if !strings.HasPrefix(val, "/") || strings.Contains(val, "\n") {
		return nil
	}

	lower := strings.ToLower(val)

	// /thinking or /effort -> show thinking/effort levels immediately!
	for _, prefix := range []string{"/thinking", "/effort"} {
		if lower == prefix || strings.HasPrefix(lower, prefix+" ") {
			argPrefix := strings.TrimSpace(strings.TrimPrefix(lower, prefix))
			var out []suggestion
			for _, lvl := range config.ThinkingLevels {
				if argPrefix == "" || strings.HasPrefix(lvl, argPrefix) {
					out = append(out, suggestion{
						label:       lvl,
						description: thinkingOptionDescs[lvl],
						insertText:  prefix + " " + lvl,
						active:      lvl == a.thinkingLevel,
					})
				}
			}
			return out
		}
	}

	// /show-thinking and /show-tools -> show on / off toggles
	for _, item := range []struct {
		prefix  string
		active  bool
		onDesc  string
		offDesc string
	}{
		{"/show-thinking", a.showThinkingTile, "stream live reasoning in right-side tile", "hide right-side thinking tile"},
		{"/show-tools", a.showToolsTile, "stream live tool output in right-side tile", "hide right-side tools tile"},
	} {
		if lower == item.prefix || strings.HasPrefix(lower, item.prefix+" ") {
			argPrefix := strings.TrimSpace(strings.TrimPrefix(lower, item.prefix))
			opts := []struct {
				val  string
				desc string
				on   bool
			}{
				{"on", item.onDesc, item.active},
				{"off", item.offDesc, !item.active},
			}
			var out []suggestion
			for _, o := range opts {
				if argPrefix == "" || strings.HasPrefix(o.val, argPrefix) {
					out = append(out, suggestion{
						label:       o.val,
						description: o.desc,
						insertText:  item.prefix + " " + o.val,
						active:      o.on,
					})
				}
			}
			return out
		}
	}

	// /default -> show what can be saved as default
	if lower == "/default" || strings.HasPrefix(lower, "/default ") {
		argPrefix := strings.TrimSpace(strings.TrimPrefix(lower, "/default"))
		subs := []struct{ name, desc string }{
			{"all", "save both active model & effort as default"},
			{"model", "save active model as default in settings.json"},
			{"effort", "save active thinking/effort as default"},
			{"thinking", "alias for effort"},
		}
		var out []suggestion
		for _, s := range subs {
			if argPrefix == "" || strings.HasPrefix(s.name, argPrefix) {
				out = append(out, suggestion{
					label:       s.name,
					description: s.desc,
					insertText:  "/default " + s.name,
				})
			}
		}
		return out
	}

	// /compact <arg> -> show auto-compact threshold presets (bare "/compact" runs compaction immediately)
	if strings.HasPrefix(lower, "/compact ") {
		argPrefix := strings.TrimSpace(strings.TrimPrefix(lower, "/compact"))
		argPrefix = strings.TrimSpace(strings.TrimPrefix(argPrefix, "auto"))
		curPct := 0
		if cfg := a.eng.Config(); cfg != nil {
			curPct = cfg.Settings.Sessions.AutoCompactPercent
		}
		var out []suggestion
		for _, pct := range config.AutoCompactPresets {
			lbl := config.FormatAutoCompactPercent(pct)
			desc := fmt.Sprintf("auto-compact at safe boundaries when context reaches ≥%d%%", pct)
			if pct == 0 {
				desc = "disable automatic compaction"
			}
			if argPrefix == "" || strings.HasPrefix(lbl, argPrefix) || strings.HasPrefix(strings.TrimSuffix(lbl, "%"), argPrefix) {
				out = append(out, suggestion{
					label:       lbl,
					description: desc,
					insertText:  "/compact " + lbl,
					active:      pct == curPct,
				})
			}
		}
		return out
	}

	// /git <subcommand> -> show Git panel tabs
	if strings.HasPrefix(lower, "/git ") {
		argPrefix := strings.TrimSpace(strings.TrimPrefix(lower, "/git"))
		subs := []struct{ name, desc string }{
			{"changes", "stage, unstage, diff, discard & commit local changes"},
			{"sync", "fetch, pull --ff-only, push & recent commit log"},
			{"branches", "list, create, switch, diff, merge & delete local branches"},
			{"worktrees", "create, merge-check & manage ~/.oval/worktrees"},
			{"history", "read-only commit graph, refs & worktree labels"},
		}
		var out []suggestion
		for _, s := range subs {
			if argPrefix == "" || strings.HasPrefix(s.name, argPrefix) {
				out = append(out, suggestion{
					label:       s.name,
					description: s.desc,
					insertText:  "/git " + s.name,
				})
			}
		}
		return out
	}

	// /refresh and /reload restart the process and resume the current session.
	for _, prefix := range []string{"/refresh", "/reload"} {
		if lower == prefix || strings.HasPrefix(lower, prefix+" ") {
			argPrefix := strings.TrimSpace(strings.TrimPrefix(lower, prefix))
			var out []suggestion
			for _, name := range []string{"/refresh", "/reload"} {
				if argPrefix == "" || strings.Contains(name, argPrefix) {
					out = append(out, suggestion{label: name, description: "restart ovalcode and resume this session", insertText: name})
				}
			}
			return out
		}
	}

	// /sandbox -> show subcommands.
	if lower == "/sandbox" || strings.HasPrefix(lower, "/sandbox ") {
		argPrefix := strings.TrimSpace(strings.TrimPrefix(lower, "/sandbox"))
		subs := []struct{ name, desc string }{
			{"status", "inspect active OS-native sandbox backend & network policy"},
			{"net offline", "block outbound network (deny_all; recommended)"},
			{"net online", "allow outbound network (allow_all) for package downloads"},
		}
		var out []suggestion
		for _, s := range subs {
			if argPrefix == "" || strings.HasPrefix(s.name, argPrefix) {
				out = append(out, suggestion{
					label:       s.name,
					description: s.desc,
					insertText:  "/sandbox " + s.name,
				})
			}
		}
		return out
	}

	// /model -> show configured model profiles
	if lower == "/model" || strings.HasPrefix(lower, "/model ") {
		argPrefix := strings.TrimSpace(strings.TrimPrefix(lower, "/model"))
		if cfg := a.eng.Config(); cfg != nil {
			var out []suggestion
			for _, name := range cfg.ModelNames() {
				if argPrefix == "" || strings.Contains(strings.ToLower(name), argPrefix) {
					prof, _ := cfg.Model(name)
					out = append(out, suggestion{
						label:       name,
						description: prof.Model + " (" + prof.Dialect + ")",
						insertText:  "/model " + name,
						active:      name == a.modelProfile,
					})
				}
			}
			return out
		}
	}

	// /copy -> show copy scopes when user adds a trailing space (pressing Enter on bare /copy copies last turn immediately).
	if strings.HasPrefix(lower, "/copy ") {
		argPrefix := strings.TrimSpace(strings.TrimPrefix(lower, "/copy"))
		copyOpts := []struct{ label, desc, insert string }{
			{"turn", "copy all assistant output since your last prompt (default)", "/copy"},
			{"code", "copy the last fenced code block from the latest turn", "/copy code"},
			{"all", "copy the full session conversation transcript", "/copy all"},
		}
		var out []suggestion
		for _, o := range copyOpts {
			if argPrefix == "" || strings.HasPrefix(o.label, argPrefix) {
				out = append(out, suggestion{
					label:       o.label,
					description: o.desc,
					insertText:  o.insert,
				})
			}
		}
		return out
	}

	// /agent -> show configured agent personas
	if lower == "/agent" || strings.HasPrefix(lower, "/agent ") {
		argPrefix := strings.TrimSpace(strings.TrimPrefix(lower, "/agent"))
		if cfg := a.eng.Config(); cfg != nil {
			var out []suggestion
			for _, name := range cfg.AgentNames() {
				if argPrefix == "" || strings.Contains(strings.ToLower(name), argPrefix) {
					ag, _ := cfg.Agent(name)
					out = append(out, suggestion{
						label:       name,
						description: ag.Description,
						insertText:  "/agent " + name,
						active:      name == a.agentName,
					})
				}
			}
			return out
		}
	}

	// Top-level slash command prediction (e.g. "/", "/s", "/sessio", "/st", "/co").
	if !strings.Contains(lower, " ") {
		var prefixMatches, subMatches []suggestion
		for _, c := range slashCommands {
			if lower == "/" {
				if c.primary {
					prefixMatches = append(prefixMatches, suggestion{
						label:       c.name,
						description: c.desc,
						insertText:  c.insertText,
					})
				}
				continue
			}
			if lower == c.name {
				// Exact match for a zero-arg command: keep showing it subtly only if there are longer siblings (e.g. /set -> /settings).
				continue
			}
			if strings.HasPrefix(c.name, lower) {
				prefixMatches = append(prefixMatches, suggestion{
					label:       c.name,
					description: c.desc,
					insertText:  c.insertText,
				})
			} else if len(lower) >= 2 && strings.Contains(c.name, strings.TrimPrefix(lower, "/")) {
				subMatches = append(subMatches, suggestion{
					label:       c.name,
					description: c.desc,
					insertText:  c.insertText,
				})
			}
		}
		return append(prefixMatches, subMatches...)
	}

	return nil
}

func (a *App) renderSuggestionsPopup() string {
	w := max(10, a.width)
	innerW := max(6, w-4)
	var lines []string
	total := len(a.suggestions)
	hdr := "Options  (↑/↓ pick • Tab fill • Enter apply • Esc close)"
	if total > maxSuggestionRows {
		hdr = fmt.Sprintf("Options (%d matches — ↑/↓ scroll • Tab fill • Enter apply • Esc close)", total)
	}
	lines = append(lines, a.theme.metaMuted.Render(truncateDisplayWidth(hdr, innerW)))

	shown := min(total, maxSuggestionRows)
	start := 0
	if a.suggestPicked && a.suggestIdx >= shown {
		start = a.suggestIdx - shown + 1
	}
	if start+shown > total {
		start = max(0, total-shown)
	}

	for i := start; i < start+shown; i++ {
		s := a.suggestions[i]
		marker := "  "
		if s.active {
			marker = a.theme.suggestActive.Render("● ")
		}
		cursor := "  "
		rawLbl := fmt.Sprintf("%-15s", s.label)
		maxLblW := max(1, innerW-4)
		if lipgloss.Width(rawLbl) > maxLblW {
			rawLbl = truncateDisplayWidth(rawLbl, maxLblW)
		}
		lbl := a.theme.suggestItem.Render(rawLbl)
		if a.suggestPicked && i == a.suggestIdx {
			cursor = a.theme.suggestSel.Render("▸ ")
			lbl = a.theme.suggestSel.Render(rawLbl)
		}
		descW := innerW - 4 - lipgloss.Width(rawLbl) - 1
		if descW > 0 && s.description != "" {
			lines = append(lines, cursor+marker+lbl+" "+a.theme.metaMuted.Render(truncateDisplayWidth(s.description, descW)))
		} else {
			lines = append(lines, cursor+marker+lbl)
		}
	}
	return a.theme.suggestBox.Width(w).Render(strings.Join(lines, "\n"))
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
		a.refreshConfirm = false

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
		a.composer.Blur()
		a.relayout()
		if a.pipeline != nil {
			a.pipeline.updateConfig(a.currentRenderConfig(), paneAll)
		}

	case core.TurnFinishedEvent:
		a.turnActive = false
		a.turnStartedAt = time.Time{}
		a.turnHasOutput = false
		a.refreshConfirm = false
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

func shouldRefreshHelpForEvent(ev core.Event) bool {
	switch ev.(type) {
	case core.SessionReadyEvent, core.SandboxStatusEvent, core.UsageUpdatedEvent,
		core.ModelSwitchedEvent, core.ThinkingChangedEvent, core.AgentSwitchedEvent,
		core.SessionSwitchedEvent, core.WorkspaceSwitchedEvent, core.TurnFinishedEvent:
		return true
	default:
		return false
	}
}

func (a *App) handleRefreshCommand() tea.Cmd {
	if a.refreshPending {
		return nil
	}
	if a.pendingApproval != nil {
		a.appendLocalEntry(viewEntry{kind: entryWarning, text: "Resolve the pending tool approval before refreshing."})
		return nil
	}
	if a.turnActive && !a.refreshConfirm {
		a.eng.CancelTurn()
		a.refreshConfirm = true
		a.appendLocalEntry(viewEntry{
			kind: entryWarning,
			text: "Refresh requested during an active turn. Turn cancelled. Run /refresh again to confirm the restart, or /quit to exit normally.",
		})
		return nil
	}
	a.refreshConfirm = false
	if a.requestRestart == nil {
		a.appendLocalEntry(viewEntry{kind: entryError, text: "Refresh is unavailable in this frontend."})
		return nil
	}
	state := a.eng.RuntimeState()
	request := RestartRequest{
		WorkspaceDir: state.WorkspaceDir, GlobalDir: state.GlobalDir,
		ResumeSessionPath: state.ResumeSessionPath, ModelProfile: state.ModelProfile,
		ModelID: state.ModelID, AgentName: state.AgentName, ThinkingLevel: state.ThinkingLevel,
		NetworkMode: state.NetworkMode, SandboxBackend: state.SandboxBackend,
	}
	a.refreshPending = true
	cmd := a.requestRestart(request)
	if cmd == nil {
		a.refreshPending = false
		a.appendLocalEntry(viewEntry{kind: entryError, text: "Refresh could not be started."})
	}
	return cmd
}

func (a *App) handleSlashCommand(raw string) tea.Cmd {
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return nil
	}
	cmd := strings.ToLower(fields[0])
	arg := strings.TrimSpace(strings.TrimPrefix(raw, fields[0]))

	switch cmd {
	case "/quit", "/exit":
		return tea.Quit

	case "/refresh", "/reload":
		return a.handleRefreshCommand()

	case "/help":
		if a.helpOpen && a.helpTab == 0 {
			a.helpOpen = false
		} else {
			a.helpOpen = true
			a.helpTab = 0
			a.closeModelPicker()
			a.closeSettings()
			a.closeSessionPicker()
			a.closeGitPanel()
		}
		a.relayout()
		if a.helpOpen {
			a.helpVP.GotoTop()
			a.refreshHelpContent()
		}
		return nil

	case "/git":
		sub := strings.ToLower(strings.TrimSpace(arg))
		switch sub {
		case "":
			if a.gitOpen {
				a.closeGitPanel()
				return nil
			}
			return a.openGitPanel(0)
		case "changes", "status", "diff":
			return a.openGitPanel(0)
		case "sync", "remote", "push", "pull", "fetch":
			return a.openGitPanel(1)
		case "branches", "branch", "br":
			return a.openGitPanel(2)
		case "worktrees", "worktree", "wt":
			return a.openGitPanel(3)
		case "history", "log", "tree", "graph":
			return a.openGitPanel(4)
		default:
			a.appendLocalEntry(viewEntry{kind: entryError, text: "Usage: /git [changes|sync|branches|worktrees|history]"})
			return nil
		}

	case "/copy":
		return a.handleCopyCommand(arg)

	case "/settings", "/set":
		if a.settingsOpen {
			a.closeSettings()
		} else {
			a.openSettings()
		}
		return nil

	case "/sessions", "/resume":
		if a.sessionPickerOpen && arg == "" {
			a.closeSessionPicker()
		} else {
			a.openSessionPicker(arg)
		}
		return nil

	case "/stats":
		if a.helpOpen && a.helpTab == 3 {
			a.helpOpen = false
		} else {
			a.helpOpen = true
			a.helpTab = 3
			a.closeModelPicker()
			a.closeSettings()
			a.closeSessionPicker()
			a.closeGitPanel()
		}
		a.relayout()
		if a.helpOpen {
			a.helpVP.GotoTop()
			a.refreshHelpContent()
		}
		return nil

	case "/show-thinking":
		next, err := parseToggleArg(arg, a.showThinkingTile)
		if err != nil {
			a.appendLocalEntry(viewEntry{kind: entryError, text: "Usage: /show-thinking [on|off]"})
			return nil
		}
		a.showThinkingTile = next
		if next {
			a.helpOpen = false
			a.closeModelPicker()
			a.followThinking = true
		} else if a.focusedTile == "thinking" {
			a.setTileFocus("")
		}
		a.relayout()
		return nil

	case "/show-tools":
		next, err := parseToggleArg(arg, a.showToolsTile)
		if err != nil {
			a.appendLocalEntry(viewEntry{kind: entryError, text: "Usage: /show-tools [on|off]"})
			return nil
		}
		a.showToolsTile = next
		if next {
			a.helpOpen = false
			a.closeModelPicker()
			a.followTools = true
		} else if a.focusedTile == "tools" {
			a.setTileFocus("")
		}
		a.relayout()
		return nil

	case "/thinking", "/effort":
		if arg == "" {
			a.appendLocalEntry(viewEntry{
				kind: entryInfo,
				text: fmt.Sprintf("Current thinking/effort: %s\nUsage: /thinking <level> or /effort <level>\nLevels: %s\n(Use /default effort to save as default)",
					a.thinkingLevel, strings.Join(config.ThinkingLevels, ", ")),
			})
			return nil
		}
		if err := a.eng.SetThinking(arg); err != nil {
			a.appendLocalEntry(viewEntry{kind: entryError, text: err.Error()})
		}
		return nil

	case "/default":
		sub := strings.ToLower(strings.TrimSpace(arg))
		switch sub {
		case "", "all":
			if _, err := a.eng.SaveDefaults(); err != nil {
				a.appendLocalEntry(viewEntry{kind: entryError, text: err.Error()})
			}
		case "model":
			if _, err := a.eng.SaveDefaultModel(); err != nil {
				a.appendLocalEntry(viewEntry{kind: entryError, text: err.Error()})
			}
		case "thinking", "effort":
			if _, err := a.eng.SaveDefaultThinking(); err != nil {
				a.appendLocalEntry(viewEntry{kind: entryError, text: err.Error()})
			}
		default:
			a.appendLocalEntry(viewEntry{kind: entryError, text: "Usage: /default [all|model|effort|thinking]"})
		}
		return nil

	case "/model":
		if arg == "" {
			return a.openModelPicker()
		}
		if strings.EqualFold(arg, "default") || strings.EqualFold(arg, "set-default") {
			if _, err := a.eng.SaveDefaultModel(); err != nil {
				a.appendLocalEntry(viewEntry{kind: entryError, text: err.Error()})
			}
			return nil
		}
		if err := a.eng.SwitchModel(arg); err != nil {
			a.appendLocalEntry(viewEntry{kind: entryError, text: err.Error()})
		}
		return nil

	case "/agent":
		if arg == "" {
			cfg := a.eng.Config()
			names := cfg.AgentNames()
			var lines []string
			lines = append(lines, fmt.Sprintf("Active agent: %s", a.agentName))
			for _, n := range names {
				ag, _ := cfg.Agent(n)
				line := "  - " + n
				if ag.Description != "" {
					line += ": " + ag.Description
				}
				lines = append(lines, line)
			}
			a.appendLocalEntry(viewEntry{kind: entryInfo, text: strings.Join(lines, "\n")})
			return nil
		}
		if err := a.eng.SwitchAgent(arg); err != nil {
			a.appendLocalEntry(viewEntry{kind: entryError, text: err.Error()})
		}
		return nil

	case "/sandbox":
		return a.handleSandboxSlashCommand(cmd, arg)

	case "/compact":
		if arg == "" {
			if a.turnActive || a.compactActive {
				a.appendLocalEntry(viewEntry{kind: entryError, text: "A turn or compaction is already in progress."})
				return nil
			}
			ctx, cancel := context.WithCancel(context.Background())
			a.compactCancel = cancel
			a.compactActive = true
			a.appendLocalEntry(viewEntry{kind: entryInfo, text: "Compacting conversation history... (Ctrl+C to cancel)"})
			return func() tea.Msg {
				defer cancel()
				if err := a.eng.CompactHistory(ctx); err != nil {
					return slashResultMsg{err: err, compaction: true}
				}
				return slashResultMsg{compaction: true}
			}
		}
		sub := strings.ToLower(strings.TrimSpace(arg))
		if sub == "auto" || sub == "status" {
			cur := 0
			if cfg := a.eng.Config(); cfg != nil {
				cur = cfg.Settings.Sessions.AutoCompactPercent
			}
			a.appendLocalEntry(viewEntry{
				kind: entryInfo,
				text: fmt.Sprintf("Auto-compact threshold: %s (set with /compact 70%%, /compact off, or /settings)", config.FormatAutoCompactPercent(cur)),
			})
			return nil
		}
		rawThreshold := strings.TrimSpace(strings.TrimPrefix(sub, "auto"))
		pct, err := config.ParseAutoCompactPercent(rawThreshold)
		if err != nil {
			a.appendLocalEntry(viewEntry{kind: entryError, text: err.Error()})
			return nil
		}
		if err := a.eng.SetAutoCompactPercent(pct); err != nil {
			a.appendLocalEntry(viewEntry{kind: entryError, text: err.Error()})
			return nil
		}
		if pct == 0 {
			a.appendLocalEntry(viewEntry{kind: entryInfo, text: "Auto-compact disabled (saved to ~/.oval/settings.json)."})
		} else {
			a.appendLocalEntry(viewEntry{kind: entryInfo, text: fmt.Sprintf("Auto-compact set to %d%% — conversation will auto-compact at a safe boundary when context reaches ≥%d%% (saved to ~/.oval/settings.json).", pct, pct)})
		}
		return nil

	case "/session":
		id, path, count := a.eng.SessionInfo()
		a.appendLocalEntry(viewEntry{
			kind: entryInfo,
			text: fmt.Sprintf("Session ID: %s\nTranscript: %s\nActive messages: %d", id, path, count),
		})
		return nil

	case "/new", "/clear":
		if err := a.eng.ClearHistory(); err != nil {
			a.appendLocalEntry(viewEntry{kind: entryError, text: err.Error()})
			return nil
		}
		a.clearLocalEntries()
		return nil

	default:
		a.appendLocalEntry(viewEntry{
			kind: entryError,
			text: fmt.Sprintf("Unknown command %q. Type /help for the side guide.", cmd),
		})
		return nil
	}
}

func (a *App) handleSandboxSlashCommand(_, arg string) tea.Cmd {
	parts := strings.Fields(strings.ToLower(strings.TrimSpace(arg)))
	sub := ""
	subArg := ""
	if len(parts) > 0 {
		sub = parts[0]
	}
	if len(parts) > 1 {
		subArg = parts[1]
	}
	switch sub {
	case "", "status":
		return func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			st, err := a.eng.SandboxStatus(ctx)
			if err != nil {
				return slashResultMsg{err: err}
			}
			extra := ""
			if st.Message != "" {
				extra = " — " + st.Message
			}
			return slashResultMsg{output: fmt.Sprintf("Sandbox: backend=%s, state=%s, network=%s (id=%s)%s",
				st.Backend, st.State, st.NetworkMode, st.DisplayName, extra)}
		}
	case "net", "network":
		var policy string
		switch subArg {
		case "offline", "off", "deny", "deny_all", "deny-all":
			policy = config.NetworkPolicyDenyAll
		case "online", "on", "allow", "allow_all", "allow-all":
			policy = config.NetworkPolicyAllowAll
		default:
			a.appendLocalEntry(viewEntry{
				kind: entryInfo,
				text: fmt.Sprintf("Current sandbox network policy: %s\nUsage: /sandbox net <offline|online>", a.networkMode),
			})
			return nil
		}
		if err := a.eng.SetSandboxNetwork(policy); err != nil {
			a.appendLocalEntry(viewEntry{kind: entryError, text: err.Error()})
			return nil
		}
		a.networkMode = policy
		a.appendLocalEntry(viewEntry{kind: entryInfo, text: fmt.Sprintf("Sandbox network policy set to %s (saved to ~/.oval/settings.json).", policy)})
		return nil
	default:
		a.appendLocalEntry(viewEntry{
			kind: entryError,
			text: "Usage: /sandbox [status | net offline | net online]",
		})
		return nil
	}
}

func (a *App) now() time.Time {
	if a.nowFn != nil {
		return a.nowFn()
	}
	return time.Now()
}

func formatElapsed(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	totalSec := int(d / time.Second)
	if totalSec < 60 {
		return fmt.Sprintf("%ds", totalSec)
	}
	mins := totalSec / 60
	secs := totalSec % 60
	if mins < 60 {
		return fmt.Sprintf("%dm%02ds", mins, secs)
	}
	hours := mins / 60
	mins %= 60
	return fmt.Sprintf("%dh%02dm", hours, mins)
}

func (a *App) renderHeader() string {
	innerW := max(1, a.width-2) // headerBar has Padding(0, 1)
	brand := a.theme.brand.Render("ovalcode")

	branchText := "no-git"
	if a.branch != "" {
		prefix := ""
		if a.isWorktree {
			prefix = "wt:"
		}
		branchText = prefix + a.branch
		if a.dirtyTree {
			branchText += "*"
		}
		if a.ahead > 0 {
			branchText += fmt.Sprintf(" ↑%d", a.ahead)
		}
		if a.behind > 0 {
			branchText += fmt.Sprintf(" ↓%d", a.behind)
		}
	}

	unsandboxed := a.sandboxBackend == sandbox.BackendNone || a.sandboxStatus == "unsandboxed"
	var sandboxFull, sandboxShort string
	switch {
	case unsandboxed:
		sandboxFull = a.theme.warnBanner.Render("⚠ UNSANDBOXED")
		sandboxShort = a.theme.warnBanner.Render("⚠ NO-SBX")
	case a.sandboxStatus == "running":
		backendLbl := string(a.sandboxBackend)
		if backendLbl == "" {
			backendLbl = "sandbox"
		}
		netTag := "offline"
		if a.networkMode == config.NetworkPolicyAllowAll {
			netTag = "online"
		}
		sandboxFull = a.theme.statusRunning.Render(fmt.Sprintf("● %s (%s)", backendLbl, netTag))
		sandboxShort = a.theme.statusRunning.Render("● " + backendLbl)
	default:
		sandboxFull = a.theme.statusStopped.Render("○ " + a.sandboxStatus)
		sandboxShort = sandboxFull
	}

	modelDisplay := a.modelName
	if modelDisplay == "" {
		modelDisplay = a.modelProfile
	}
	effortVal := a.thinkingLevel
	if effortVal == "" {
		effortVal = config.ThinkingAuto
	}
	effortPart := a.theme.effortPill.Render("effort:" + effortVal)
	sep := a.theme.metaMuted.Render(" │ ")

	joinHeader := func(parts ...string) string {
		return strings.Join(parts, sep)
	}
	modelEffort := func(maxModel int) string {
		if maxModel <= 0 {
			return effortPart
		}
		return a.theme.modelPill.Render(truncateDisplayWidth(modelDisplay, maxModel)) + " " + effortPart
	}
	gitPart := func(maxBranch int) string {
		return a.theme.metaMuted.Render("git:" + truncateDisplayWidth(branchText, maxBranch))
	}

	candidates := []string{
		joinHeader(brand, gitPart(24), sandboxFull, modelEffort(32)),
		joinHeader(brand, gitPart(14), sandboxFull, modelEffort(22)),
		joinHeader(brand, gitPart(10), sandboxShort, modelEffort(18)),
		joinHeader(brand, sandboxShort, modelEffort(24)),
		joinHeader(brand, sandboxShort, modelEffort(14)),
	}
	if !unsandboxed {
		candidates = append(candidates,
			joinHeader(brand, modelEffort(24)),
			joinHeader(brand, modelEffort(14)),
		)
	}

	line := ""
	for _, cand := range candidates {
		if lipgloss.Width(cand) <= innerW {
			line = cand
			break
		}
	}
	if line == "" {
		// Ultra-narrow fallback: preserve effort pill and fit as much model name as possible.
		fixedW := lipgloss.Width(effortPart)
		if unsandboxed {
			fixedW += lipgloss.Width(sep) + lipgloss.Width(sandboxShort)
			if avail := innerW - fixedW - 1; avail >= 4 {
				line = joinHeader(sandboxShort, modelEffort(avail))
			} else {
				line = joinHeader(sandboxShort, effortPart)
			}
		} else if avail := innerW - fixedW - 1; avail >= 4 {
			line = modelEffort(avail)
		} else {
			line = effortPart
		}
	}
	return a.theme.headerBar.Width(a.width).MaxWidth(a.width).MaxHeight(1).Render(line)
}

func (a *App) renderFooter() string {
	innerW := max(1, a.width-2) // footerBar has Padding(0, 1)
	sep := " │ "

	// 1. Cumulative session tokens + optional cache hit % + API cost ($)
	prefix := ""
	if a.usageEst {
		prefix = "~"
	}
	tokCore := fmt.Sprintf("↑%s%s ↓%s", prefix, formatK(a.totalInput), formatK(a.totalOutput))
	tokWithCache := tokCore
	if a.totalCacheRead > 0 && a.totalInput > 0 {
		cachePct := (a.totalCacheRead * 100) / a.totalInput
		tokWithCache += fmt.Sprintf(" R%d%%", cachePct)
	}
	if a.totalCostUSD > 0 {
		cost := " " + formatCostUSD(a.totalCostUSD)
		tokCore += cost
		tokWithCache += cost
	}

	// 2. Context window usage (% / limit) with pressure color coding for tight local ctx windows.
	ctxSeg := ""
	if a.contextLimit > 0 {
		pct := (a.contextUsed * 100) / a.contextLimit
		ctxPlain := fmt.Sprintf("%s/%s (%d%%)", formatK(a.contextUsed), formatCtxBadge(a.contextLimit), pct)
		autoCompactPct := 0
		if a.eng != nil && a.eng.Config() != nil {
			autoCompactPct = a.eng.Config().Settings.Sessions.AutoCompactPercent
		}
		switch {
		case pct >= 85 || (autoCompactPct > 0 && pct >= autoCompactPct):
			ctxSeg = a.theme.errBanner.Render(ctxPlain)
		case pct >= 70 || (autoCompactPct > 0 && pct >= autoCompactPct-10):
			ctxSeg = a.theme.warnBanner.Render(ctxPlain)
		default:
			ctxSeg = ctxPlain
		}
	} else if a.contextUsed > 0 {
		ctxSeg = fmt.Sprintf("ctx:%s", formatK(a.contextUsed))
	}

	// 3. Speed telemetry (TTFT & generation tok/s)
	var speedParts []string
	if a.lastTTFT > 0 {
		speedParts = append(speedParts, formatDurationShort(a.lastTTFT))
	}
	if a.lastGenTPS > 0 {
		speedParts = append(speedParts, fmt.Sprintf("%.0ft/s", a.lastGenTPS))
	}
	speedSeg := strings.Join(speedParts, " ")

	// 4. Activity state (distinguish local Prefilling vs Generating + live elapsed timer).
	state := "Idle"
	if a.turnActive {
		phase := "Prefilling…"
		if a.turnHasOutput {
			phase = "Generating…"
		}
		if !a.turnStartedAt.IsZero() {
			phase += " " + formatElapsed(a.now().Sub(a.turnStartedAt))
		}
		state = a.spin.View() + " " + phase
	} else if a.compactActive {
		state = a.spin.View() + " Compacting"
	}

	scrollSeg := ""
	chatDetached := !a.followBottom && a.viewport.TotalLineCount() > a.viewport.VisibleLineCount()
	if chatDetached {
		pct := int(a.viewport.ScrollPercent() * 100)
		label := fmt.Sprintf("↓ %d%%", pct)
		if a.turnActive {
			label = fmt.Sprintf("↓ live %d%%", pct)
		}
		scrollSeg = a.theme.warnBanner.Render(label)
	}

	// 5. Contextual key hint (or high-priority temporary copy/status toast)
	toastSeg := ""
	hintSeg := ""
	if a.toastMsg != "" {
		toastStyle := a.theme.statusRunning.Bold(true)
		if strings.HasPrefix(a.toastMsg, "✖") {
			toastStyle = a.theme.statusStopped.Bold(true)
		} else if !strings.HasPrefix(a.toastMsg, "✓") {
			toastStyle = a.theme.warnBanner
		}
		toastSeg = toastStyle.Render(a.toastMsg)
	} else {
		hint := "Ctrl+O tools • /copy • /settings • /help"
		switch {
		case a.sessionPickerOpen:
			hint = "Type search • Enter resume • Ctrl+R refresh • Esc close"
		case a.settingsOpen:
			hint = "↑/↓ move • Space/Enter toggle • Esc close"
		case a.modelPickerOpen:
			hint = "Enter swap • Ctrl+D default • Esc close"
		case a.helpOpen:
			hint = "Tab tab • Esc close help"
		case a.focusedTile != "":
			hint = fmt.Sprintf("[%s scroll] ↑/↓ PgUp/PgDn • Esc back", a.focusedTile)
		case chatDetached && a.turnActive:
			hint = "Alt+End bottom • Ctrl+C stop • /help"
		case chatDetached:
			hint = "Alt+End bottom • Ctrl+O tools • /help"
		case a.turnActive:
			hint = "Ctrl+C stop • Ctrl+O tools • /help"
		case a.showThinkingTile || a.showToolsTile:
			hint = "Drag to copy • /copy • F2/Alt+↑↓ tile • /help"
		}
		hintSeg = hint
	}

	build := func(tok, ctx, speed, s, scroll, tail string) string {
		var segs []string
		for _, part := range []string{tok, ctx, speed, s, scroll, tail} {
			if part != "" {
				segs = append(segs, part)
			}
		}
		return strings.Join(segs, sep)
	}

	var candidates []string
	if toastSeg != "" {
		// Toast outranks optional telemetry so copy confirmations/errors stay visible.
		candidates = []string{
			build(tokWithCache, ctxSeg, speedSeg, state, scrollSeg, toastSeg),
			build(tokCore, ctxSeg, speedSeg, state, scrollSeg, toastSeg),
			build(tokCore, ctxSeg, "", state, scrollSeg, toastSeg),
			build("", ctxSeg, "", state, scrollSeg, toastSeg),
			build("", "", "", state, scrollSeg, toastSeg),
			build("", "", "", state, "", toastSeg),
			toastSeg,
		}
	} else {
		// Shed idle hint first, then cache %, then speed, then tokens — keeping ctx, state & scroll cue longest.
		candidates = []string{
			build(tokWithCache, ctxSeg, speedSeg, state, scrollSeg, hintSeg),
			build(tokCore, ctxSeg, speedSeg, state, scrollSeg, hintSeg),
			build(tokWithCache, ctxSeg, speedSeg, state, scrollSeg, ""),
			build(tokCore, ctxSeg, speedSeg, state, scrollSeg, ""),
			build(tokCore, ctxSeg, "", state, scrollSeg, ""),
			build("", ctxSeg, "", state, scrollSeg, ""),
			build("", "", "", state, scrollSeg, ""),
			state,
		}
	}

	line := candidates[len(candidates)-1]
	for _, cand := range candidates {
		if lipgloss.Width(cand) <= innerW {
			line = cand
			break
		}
	}
	return a.theme.footerBar.Width(a.width).MaxWidth(a.width).MaxHeight(1).Render(line)
}

func (a *App) renderHelpDrawer(width, height int) string {
	var tabs []string
	for i, name := range helpTabNames {
		if i == a.helpTab {
			tabs = append(tabs, a.theme.helpTabActive.Render(name))
		} else {
			tabs = append(tabs, a.theme.helpTabIdle.Render(name))
		}
	}

	content := lipgloss.JoinVertical(
		lipgloss.Left,
		a.theme.helpTitle.Render("Help")+"  "+a.theme.metaMuted.Render(version.Short()+" • Tab/←/→ switch • Esc close"),
		strings.Join(tabs, " "),
		"",
		a.helpVP.View(),
	)

	return a.theme.helpBox.Width(width).Height(height).MaxHeight(height).Render(content)
}

func (a *App) refreshHelpContent() {
	if !a.helpOpen {
		return
	}
	innerW := max(1, a.helpVP.Width())
	row := func(k, desc string) string {
		return a.theme.helpKey.Width(innerW).Render(k) + "\n" +
			a.theme.helpDesc.PaddingLeft(2).Width(innerW).Render(desc)
	}

	var body string
	switch a.helpTab {
	case 0: // Commands (tight primary surface; preferences & defaults live in /settings)
		body = strings.Join([]string{
			row("/model [name]", "Open multi-provider model picker or switch model (session-only)"),
			row("/thinking [lvl] or /effort [lvl]", "Set thinking/effort level (auto, off, low, medium, high, max)"),
			row("/sessions [query]  (or /resume)", "Search & switch between past sessions for this project"),
			row("/settings", "Toggle Thinking/Tools tiles, auto-resume, defaults & sandbox network"),
			row("/git [changes|sync|branches|worktrees|history]", "Stage, diff, commit, sync, branches, worktrees & history graph"),
			row("/sandbox [status|net offline|net online]", "Inspect OS-native sandbox or toggle offline/online network"),
			row("/copy [code|all]", "Copy all assistant output since your last prompt (or last code block / transcript)"),
			row("/stats", "Cumulative Session / Project / Sandbox / Global cost & tokens"),
			row("/compact [N%|off]", "Compact now, or set auto-compact threshold checked at turn/tool boundaries (e.g. /compact 70%)"),
			row("/new  (or /clear)", "Start a fresh session"),
			row("/help", "Toggle this side guide"),
			row("/refresh (or /reload)", "Restart ovalcode and resume this session"),
			row("/quit", "Exit ovalcode cleanly"),
		}, "\n")
	case 1: // Keys
		body = strings.Join([]string{
			row("Enter", "Send message or run /command"),
			row("Shift+Enter  (or Ctrl+J)", "Insert newline"),
			row("Ctrl+O", "Expand / collapse inline tool & thinking logs"),
			row("Mouse Wheel", "Scroll Chat, Thinking, Tools, or Help pane under cursor"),
			row("Click + Drag", "Highlight text within Chat, Thinking, Tools, or Help to auto-copy on release"),
			row("F2  (or click tile)", "Cycle keyboard scroll focus (Chat ↔ Thinking ↔ Tools)"),
			row("Alt+↑/↓ / Alt+PgUp/PgDn", "Scroll Thinking/Tools tile without leaving composer"),
			row("PgUp / PgDn / Alt+End", "Scroll focused pane; Alt+End (or End on empty composer) jumps to bottom"),
			row("Up / Down", "Input history, option picker, or focused tile scroll"),
			row("Tab / ←/→", "Switch Help/Git tabs; fill option"),
			row("Esc", "Close Help/Picker, exit tile scroll, or close popup"),
			row("Ctrl+C", "Cancel turn/compaction; twice when idle exits ovalcode"),
		}, "\n")
	case 2: // Status
		sessID, sessPath, msgCount := a.eng.SessionInfo()
		modelDisp := a.modelName
		if modelDisp == "" {
			modelDisp = a.modelProfile
		}
		kv := func(k, v string) string {
			return lipgloss.NewStyle().Width(innerW).Render(
				a.theme.helpKey.Render(fmt.Sprintf("%-10s", k+":")) + " " + a.theme.helpDesc.Render(v),
			)
		}
		tokensLine := fmt.Sprintf("in %s  out %s", formatK(a.totalInput), formatK(a.totalOutput))
		if a.totalCacheRead > 0 && a.totalInput > 0 {
			tokensLine += fmt.Sprintf("  cache %d%% (%s)", (a.totalCacheRead*100)/a.totalInput, formatK(a.totalCacheRead))
		}
		autoCompactPct := 0
		if cfg := a.eng.Config(); cfg != nil {
			autoCompactPct = cfg.Settings.Sessions.AutoCompactPercent
		}
		ctxLine := formatK(a.contextUsed)
		if a.contextLimit > 0 {
			ctxLine = fmt.Sprintf("%s / %s (%d%%)", formatK(a.contextUsed), formatCtxBadge(a.contextLimit), (a.contextUsed*100)/a.contextLimit)
		}
		if autoCompactPct > 0 {
			ctxLine += fmt.Sprintf("  •  auto-compact @ %d%%", autoCompactPct)
		}
		var perfParts []string
		if a.lastTTFT > 0 {
			perfParts = append(perfParts, "TTFT "+formatDurationShort(a.lastTTFT))
		}
		if a.lastGenTPS > 0 {
			perfParts = append(perfParts, fmt.Sprintf("gen %.1f t/s", a.lastGenTPS))
		}
		if a.lastPromptTPS > 0 {
			perfParts = append(perfParts, fmt.Sprintf("pp %.1f t/s", a.lastPromptTPS))
		}
		perfLine := "—"
		if len(perfParts) > 0 {
			perfLine = strings.Join(perfParts, "  •  ")
		}
		promptLine := "built-in"
		if cfg := a.eng.Config(); cfg != nil {
			promptLine = cfg.PromptSummary(a.agentName)
		}
		rows := []string{
			kv("Model", modelDisp),
			kv("Profile", a.modelProfile),
			kv("Effort", a.thinkingLevel),
			kv("Agent", a.agentName),
			kv("Prompt", promptLine),
			kv("Tokens", tokensLine),
			kv("Context", ctxLine),
			kv("Speed", perfLine),
		}
		if a.totalCostUSD > 0 {
			rows = append(rows, kv("Cost", formatCostUSD(a.totalCostUSD)))
		}
		rows = append(rows,
			kv("Workspace", a.workspace),
			kv("Sandbox", fmt.Sprintf("%s (%s, net=%s)", a.sandboxBackend, a.sandboxStatus, a.networkMode)),
			kv("Tiles", fmt.Sprintf("thinking:%s  tools:%s", onOff(a.showThinkingTile), onOff(a.showToolsTile))),
			kv("Session", fmt.Sprintf("%s (%d msgs)", sessID, msgCount)),
			kv("File", sessPath),
		)
		body = strings.Join(rows, "\n")

	case 3: // Stats (Session, Project/Sandbox, Global, Top Models)
		body = a.renderStatsTab(innerW)
	}

	a.setPaneContent("help", fitPaneLines(body, a.helpVP.Width()))
}

func (a *App) renderStatsTab(innerW int) string {
	section := func(title string) string {
		return a.theme.helpTitle.Render(title)
	}
	fmtTotals := func(t session.Totals) string {
		line := fmt.Sprintf("↑%s  ↓%s", formatK(t.InputTokens), formatK(t.OutputTokens))
		if pct := t.CacheHitPercent(); pct > 0 {
			line += fmt.Sprintf("  R%d%%", pct)
		}
		if t.CostUSD > 0 {
			line += "  " + formatCostUSD(t.CostUSD)
		}
		if t.Sessions > 0 || t.Turns > 0 {
			line += fmt.Sprintf("  (%ds / %dt)", t.Sessions, t.Turns)
		}
		return line
	}

	var parts []string

	// 1. Current Session
	sessTotals := session.Totals{
		Sessions:         1,
		InputTokens:      a.totalInput,
		OutputTokens:     a.totalOutput,
		CacheReadTokens:  a.totalCacheRead,
		CacheWriteTokens: a.totalCacheWrite,
		CostUSD:          a.totalCostUSD,
	}
	parts = append(parts, section("This Session"), "  "+a.theme.helpDesc.Render(fmtTotals(sessTotals)))

	// 2. This Project / Sandbox
	if wsRep, err := a.eng.WorkspaceStats(); err == nil && wsRep != nil {
		parts = append(parts, "", section("This Project ("+filepath.Base(a.workspace)+")"))
		parts = append(parts, "  "+a.theme.helpDesc.Render(fmtTotals(wsRep.Totals)))
		if len(wsRep.Sandboxes) > 0 {
			for _, sb := range wsRep.Sandboxes {
				parts = append(parts, "  "+a.theme.metaMuted.Render("sandbox: "+truncatePlain(sb.Key, max(12, innerW-12))))
				parts = append(parts, "    "+a.theme.helpDesc.Render(fmtTotals(sb.Totals)))
			}
		}
	}

	// 3. All-Time Global + Top Projects + Top Models
	if glRep, err := a.eng.GlobalStats(); err == nil && glRep != nil {
		parts = append(parts, "", section("All Projects (Global)"))
		parts = append(parts, "  "+a.theme.helpDesc.Render(fmtTotals(glRep.Totals)))

		if len(glRep.Projects) > 0 {
			parts = append(parts, "", section("By Project"))
			for i, p := range glRep.Projects {
				if i >= 6 {
					parts = append(parts, "  "+a.theme.metaMuted.Render(fmt.Sprintf("… +%d more (run `oval stats --all`)", len(glRep.Projects)-6)))
					break
				}
				name := filepath.Base(p.Key)
				parts = append(parts, "  "+a.theme.helpKey.Render(truncatePlain(name, max(12, innerW-4))))
				parts = append(parts, "    "+a.theme.helpDesc.Render(fmtTotals(p.Totals)))
			}
		}

		if len(glRep.Models) > 0 {
			parts = append(parts, "", section("By Model"))
			for i, m := range glRep.Models {
				if i >= 6 {
					break
				}
				parts = append(parts, "  "+a.theme.helpKey.Render(truncatePlain(m.Key, max(12, innerW-4))))
				parts = append(parts, "    "+a.theme.helpDesc.Render(fmtTotals(m.Totals)))
			}
		}
	}

	parts = append(parts, "", a.theme.metaMuted.Width(innerW).Render("CLI: `oval stats` (project) or `oval stats --all` (global)"))
	return lipgloss.NewStyle().Width(innerW).Render(strings.Join(parts, "\n"))
}

func (a *App) renderRightRail(width, height int) string {
	if a.gitOpen {
		return a.renderGitPanel(width, height)
	}
	if a.sessionPickerOpen {
		return a.renderSessionPicker(width, height)
	}
	if a.settingsOpen {
		return a.renderSettingsPanel(width, height)
	}
	if a.modelPickerOpen {
		return a.renderModelPicker(width, height)
	}
	if a.helpOpen {
		return a.renderHelpDrawer(width, height)
	}
	if a.showThinkingTile && a.showToolsTile {
		topH := height / 2
		botH := height - topH
		return lipgloss.JoinVertical(
			lipgloss.Left,
			a.renderThinkingTile(width, topH),
			a.renderToolsTile(width, botH),
		)
	}
	if a.showThinkingTile {
		return a.renderThinkingTile(width, height)
	}
	if a.showToolsTile {
		return a.renderToolsTile(width, height)
	}
	return ""
}

func (a *App) renderThinkingTile(width, height int) string {
	status := a.theme.metaMuted.Render("effort:" + a.thinkingLevel)
	streamingThink := a.renderedThinkLive
	if a.pipeline == nil || !a.pipeline.isAsync() {
		streamingThink = a.turnActive && len(a.entries) > 0 && a.entries[len(a.entries)-1].kind == entryThinking
	}
	if !a.followThinking && a.thinkingVP.TotalLineCount() > a.thinkingVP.VisibleLineCount() {
		pct := int(a.thinkingVP.ScrollPercent() * 100)
		status = a.theme.warnBanner.Render(fmt.Sprintf("%d%% ↑", pct))
	} else if streamingThink {
		status = a.theme.statusRunning.Render("streaming…")
	}
	focusTag := ""
	boxStyle := a.theme.tileBox
	if a.focusedTile == "thinking" {
		boxStyle = a.theme.tileBoxFocus
		focusTag = "  " + a.theme.helpTitle.Render("[SCROLL]")
	}
	hdr := a.theme.tileTitleThink.Render("Thinking") + "  " + status + focusTag
	content := lipgloss.JoinVertical(lipgloss.Left, hdr, a.thinkingVP.View())
	return boxStyle.Width(width).Height(height).MaxHeight(height).Render(content)
}

func (a *App) renderToolsTile(width, height int) string {
	count := a.renderedToolCount
	running := a.renderedToolRun
	if a.pipeline == nil || !a.pipeline.isAsync() {
		count = 0
		running = false
		for _, ent := range a.entries {
			if ent.kind == entryTool {
				count++
				if ent.running {
					running = true
				}
			}
		}
	}
	status := a.theme.metaMuted.Render(fmt.Sprintf("%d calls", count))
	if !a.followTools && a.toolsVP.TotalLineCount() > a.toolsVP.VisibleLineCount() {
		pct := int(a.toolsVP.ScrollPercent() * 100)
		status = a.theme.warnBanner.Render(fmt.Sprintf("%d%% ↑", pct))
	} else if running {
		status = a.theme.toolHeader.Render("⋯ running")
	}
	focusTag := ""
	boxStyle := a.theme.tileBox
	if a.focusedTile == "tools" {
		boxStyle = a.theme.tileBoxFocus
		focusTag = "  " + a.theme.helpTitle.Render("[SCROLL]")
	}
	hdr := a.theme.tileTitleTools.Render("Tools") + "  " + status + focusTag
	content := lipgloss.JoinVertical(lipgloss.Left, hdr, a.toolsVP.View())
	return boxStyle.Width(width).Height(height).MaxHeight(height).Render(content)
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
	a.renderedThinkLive = m.streamingThink
	if a.turnActive && m.turnHasOutput {
		a.turnHasOutput = true
	}

	if m.hasChat && m.chatW == a.viewport.Width() && !a.selectionHoldsPane("chat") {
		a.setPaneContent("chat", m.chatOut)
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

func formatK(n int) string {
	if n >= 1000 {
		return fmt.Sprintf("%.1fk", float64(n)/1000.0)
	}
	return fmt.Sprintf("%d", n)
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

func (a *App) openModelPicker() tea.Cmd {
	a.helpOpen = false
	a.settingsOpen = false
	a.closeSessionPicker()
	a.closeGitPanel()
	a.modelPickerOpen = true
	a.modelLoading = true
	a.modelPickerIdx = 0
	a.modelScrollTop = 0
	a.modelFilter.Reset()
	a.composer.Blur()
	a.modelFilter.Focus()

	// Populate immediately from configured profiles so the picker is responsive before probes finish.
	if cfg := a.eng.Config(); cfg != nil {
		cat := &core.ModelCatalog{}
		for _, name := range cfg.ModelNames() {
			p, _ := cfg.Model(name)
			cat.Entries = append(cat.Entries, core.ModelCatalogEntry{
				ProfileName:   name,
				Dialect:       p.Dialect,
				ModelID:       p.Model,
				ContextWindow: p.EffectiveContextWindow(),
				IsConfigured:  true,
				IsActive:      name == a.modelProfile && p.Model == a.modelName,
				IsDefault:     name == cfg.Settings.DefaultModel,
			})
		}
		a.modelCatalog = cat
	}

	a.relayout()
	return a.discoverModelsCmd()
}

func (a *App) closeModelPicker() {
	if !a.modelPickerOpen {
		return
	}
	a.modelPickerOpen = false
	a.modelLoading = false
	a.modelFilter.Blur()
	a.composer.Focus()
	a.relayout()
}

func (a *App) discoverModelsCmd() tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		cat, err := a.eng.DiscoverAllModels(ctx)
		return modelCatalogMsg{catalog: cat, err: err}
	}
}

func (a *App) filteredCatalogEntries() []core.ModelCatalogEntry {
	if a.modelCatalog == nil {
		return nil
	}
	query := strings.ToLower(strings.TrimSpace(a.modelFilter.Value()))
	if query == "" {
		return a.modelCatalog.Entries
	}
	tokens := strings.Fields(query)
	var out []core.ModelCatalogEntry
	for _, entry := range a.modelCatalog.Entries {
		haystack := strings.ToLower(entry.ProfileName + " " + entry.ModelID + " " + entry.Dialect)
		matched := true
		for _, tok := range tokens {
			if !strings.Contains(haystack, tok) {
				matched = false
				break
			}
		}
		if matched {
			out = append(out, entry)
		}
	}
	return out
}

func (a *App) modelPickerVisibleRows(height int) int {
	// Border (2) + title (1) + providers line (1) + filter (1) + blank (1) + footer hint (1) = 7 overhead rows.
	return max(3, height-7)
}

func (a *App) clampModelPickerCursor() {
	entries := a.filteredCatalogEntries()
	if len(entries) == 0 {
		a.modelPickerIdx = 0
		a.modelScrollTop = 0
		return
	}
	if a.modelPickerIdx >= len(entries) {
		a.modelPickerIdx = len(entries) - 1
	}
	if a.modelPickerIdx < 0 {
		a.modelPickerIdx = 0
	}
	vis := a.modelPickerVisibleRows(a.viewport.Height())
	if a.modelPickerIdx < a.modelScrollTop {
		a.modelScrollTop = a.modelPickerIdx
	}
	if a.modelPickerIdx >= a.modelScrollTop+vis {
		a.modelScrollTop = a.modelPickerIdx - vis + 1
	}
	if a.modelScrollTop < 0 {
		a.modelScrollTop = 0
	}
}

func (a *App) updateModelPickerKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	entries := a.filteredCatalogEntries()
	vis := a.modelPickerVisibleRows(a.viewport.Height())

	switch msg.String() {
	case "esc":
		a.closeModelPicker()
		a.refreshViewport()
		return a, nil

	case "ctrl+c":
		a.closeModelPicker()
		a.refreshViewport()
		return a, nil

	case "ctrl+r":
		a.modelLoading = true
		return a, a.discoverModelsCmd()

	case "down", "ctrl+n":
		if len(entries) > 0 && a.modelPickerIdx < len(entries)-1 {
			a.modelPickerIdx++
			a.clampModelPickerCursor()
		}
		return a, nil

	case "up", "ctrl+p":
		if len(entries) > 0 && a.modelPickerIdx > 0 {
			a.modelPickerIdx--
			a.clampModelPickerCursor()
		}
		return a, nil

	case "pgdown":
		if len(entries) > 0 {
			a.modelPickerIdx = min(len(entries)-1, a.modelPickerIdx+vis)
			a.clampModelPickerCursor()
		}
		return a, nil

	case "pgup":
		if len(entries) > 0 {
			a.modelPickerIdx = max(0, a.modelPickerIdx-vis)
			a.clampModelPickerCursor()
		}
		return a, nil

	case "enter":
		if len(entries) == 0 {
			return a, nil
		}
		chosen := entries[a.modelPickerIdx]
		a.closeModelPicker()
		if err := a.eng.SelectModel(chosen.ProfileName, chosen.ModelID); err != nil {
			a.appendLocalEntry(viewEntry{kind: entryError, text: err.Error()})
		}
		a.refreshViewport()
		return a, nil

	case "ctrl+d":
		if len(entries) == 0 {
			return a, nil
		}
		chosen := entries[a.modelPickerIdx]
		a.closeModelPicker()
		if err := a.eng.SelectModel(chosen.ProfileName, chosen.ModelID); err != nil {
			a.appendLocalEntry(viewEntry{kind: entryError, text: err.Error()})
			a.refreshViewport()
			return a, nil
		}
		if _, err := a.eng.SaveDefaultModel(); err != nil {
			a.appendLocalEntry(viewEntry{kind: entryError, text: err.Error()})
		}
		a.refreshViewport()
		return a, nil
	}

	prev := a.modelFilter.Value()
	var cmd tea.Cmd
	a.modelFilter, cmd = a.modelFilter.Update(msg)
	if a.modelFilter.Value() != prev {
		a.modelPickerIdx = 0
		a.modelScrollTop = 0
		a.clampModelPickerCursor()
	}
	return a, cmd
}

func (a *App) renderModelPicker(width, height int) string {
	innerW := max(20, width-4)
	titleStatus := a.theme.metaMuted.Render(fmt.Sprintf("%d models", len(a.filteredCatalogEntries())))
	if a.modelLoading {
		titleStatus = a.theme.statusRunning.Render("discovering…")
	}
	title := a.theme.helpTitle.Render("Models") + "  " + titleStatus

	// Provider health summary line (e.g. "openrouter:340 • local-omlx:4 • local-ollama:offline")
	var provParts []string
	if a.modelCatalog != nil {
		for _, p := range a.modelCatalog.Providers {
			if p.Reachable {
				provParts = append(provParts, a.theme.statusRunning.Render(fmt.Sprintf("%s:%d", p.ProfileName, p.ModelCount)))
			} else if p.Err != "" {
				provParts = append(provParts, a.theme.metaMuted.Render(fmt.Sprintf("%s:%s", p.ProfileName, p.Err)))
			} else {
				provParts = append(provParts, a.theme.metaMuted.Render(p.ProfileName))
			}
		}
	}
	provLine := a.theme.metaMuted.Render("Configured profiles")
	if len(provParts) > 0 {
		provLine = lipgloss.NewStyle().MaxWidth(innerW).MaxHeight(1).Render(strings.Join(provParts, a.theme.metaMuted.Render(" • ")))
	}

	filterLine := a.theme.metaMuted.Render("Filter: ") + a.modelFilter.View()

	entries := a.filteredCatalogEntries()
	vis := a.modelPickerVisibleRows(height)
	a.clampModelPickerCursor()

	var rows []string
	if len(entries) == 0 {
		rows = append(rows, a.theme.metaMuted.Render("No matching models. Try clearing the filter or press Ctrl+R."))
	} else {
		end := min(len(entries), a.modelScrollTop+vis)
		for i := a.modelScrollTop; i < end; i++ {
			ent := entries[i]
			cursor := "  "
			if i == a.modelPickerIdx {
				cursor = a.theme.suggestSel.Render("▸ ")
			}

			marker := "  "
			switch {
			case ent.IsActive && ent.IsDefault:
				marker = a.theme.suggestActive.Render("★ ")
			case ent.IsActive:
				marker = a.theme.suggestActive.Render("● ")
			case ent.IsDefault:
				marker = a.theme.helpKey.Render("★ ")
			}

			tag := "[" + ent.ProfileName + "] "
			ctxBadge := ""
			if ent.ContextWindow > 0 {
				ctxBadge = " " + formatCtxBadge(ent.ContextWindow)
			}
			prefixW := lipgloss.Width(cursor) + lipgloss.Width(marker)
			availModelW := max(12, innerW-prefixW-lipgloss.Width(tag)-lipgloss.Width(ctxBadge))
			modelStr := truncatePlain(ent.ModelID, availModelW)

			if i == a.modelPickerIdx {
				rowStr := cursor + marker + a.theme.suggestSel.Render(tag+modelStr) + a.theme.metaMuted.Render(ctxBadge)
				rows = append(rows, lipgloss.NewStyle().MaxWidth(innerW).MaxHeight(1).Render(rowStr))
			} else {
				rowStr := cursor + marker + a.theme.metaMuted.Render(tag) + a.theme.suggestItem.Render(modelStr) + a.theme.metaMuted.Render(ctxBadge)
				rows = append(rows, lipgloss.NewStyle().MaxWidth(innerW).MaxHeight(1).Render(rowStr))
			}
		}
	}

	footerHint := a.theme.metaMuted.MaxWidth(innerW).MaxHeight(1).Render("Enter swap (session) • Ctrl+D set default • Ctrl+R refresh • Esc close")

	// Pad empty rows so footer hint sits cleanly at the bottom of the drawer.
	for len(rows) < vis {
		rows = append(rows, "")
	}

	content := lipgloss.JoinVertical(
		lipgloss.Left,
		title,
		provLine,
		filterLine,
		"",
		strings.Join(rows, "\n"),
		footerHint,
	)

	return a.theme.modelPickerBox.Width(width).Height(height).MaxHeight(height).Render(content)
}

func formatCtxBadge(n int) string {
	if n >= 1_000_000 {
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000.0)
	}
	if n >= 1000 {
		return fmt.Sprintf("%dk", n/1000)
	}
	return fmt.Sprintf("%d", n)
}

func formatDurationShort(d time.Duration) string {
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	return fmt.Sprintf("%.1fs", d.Seconds())
}

func formatCostUSD(cost float64) string {
	if cost < 0.01 {
		return fmt.Sprintf("$%.4f", cost)
	}
	if cost < 1.0 {
		return fmt.Sprintf("$%.3f", cost)
	}
	return fmt.Sprintf("$%.2f", cost)
}

func (a *App) hitTestRightRail(x, y int) string {
	railW := a.rightRailWidth()
	if railW <= 0 || x < a.viewport.Width() {
		return ""
	}
	// Header occupies row 0; middle workspace spans rows [1 .. 1+viewport.Height()-1].
	relY := y - 1
	if relY < 0 || relY >= a.viewport.Height() {
		return ""
	}
	if a.gitOpen {
		return "git"
	}
	if a.sessionPickerOpen {
		return "sessions"
	}
	if a.settingsOpen {
		return "settings"
	}
	if a.modelPickerOpen {
		return "models"
	}
	if a.helpOpen {
		return "help"
	}
	if a.showThinkingTile && a.showToolsTile {
		if relY < a.viewport.Height()/2 {
			return "thinking"
		}
		return "tools"
	}
	if a.showThinkingTile {
		return "thinking"
	}
	if a.showToolsTile {
		return "tools"
	}
	return ""
}

func (a *App) handleMouseWheel(m tea.MouseWheelMsg) (tea.Model, tea.Cmd) {
	pos := m.Mouse()
	target := a.hitTestRightRail(pos.X, pos.Y)
	var cmd tea.Cmd
	switch target {
	case "thinking":
		a.thinkingVP, cmd = a.thinkingVP.Update(m)
		a.followThinking = a.thinkingVP.AtBottom()
		return a, cmd
	case "tools":
		a.toolsVP, cmd = a.toolsVP.Update(m)
		a.followTools = a.toolsVP.AtBottom()
		return a, cmd
	case "help":
		a.helpVP, cmd = a.helpVP.Update(m)
		return a, cmd
	case "git":
		if a.gitDiffOpen {
			a.gitDiffVP, cmd = a.gitDiffVP.Update(m)
			return a, cmd
		}
		return a, nil
	case "settings":
		total := settingsTotalRows()
		if total > 0 {
			switch pos.Button {
			case tea.MouseWheelUp:
				a.settingsIdx = max(0, a.settingsIdx-1)
			case tea.MouseWheelDown:
				a.settingsIdx = min(total-1, a.settingsIdx+1)
			}
		}
		return a, nil
	case "sessions":
		items := a.filteredSessions()
		if len(items) > 0 {
			switch pos.Button {
			case tea.MouseWheelUp:
				a.sessionPickerIdx = max(0, a.sessionPickerIdx-1)
			case tea.MouseWheelDown:
				a.sessionPickerIdx = min(len(items)-1, a.sessionPickerIdx+1)
			}
			a.clampSessionPickerCursor()
		}
		return a, nil
	case "models":
		entries := a.filteredCatalogEntries()
		if len(entries) > 0 {
			switch pos.Button {
			case tea.MouseWheelUp:
				a.modelPickerIdx = max(0, a.modelPickerIdx-3)
			case tea.MouseWheelDown:
				a.modelPickerIdx = min(len(entries)-1, a.modelPickerIdx+3)
			}
			a.clampModelPickerCursor()
		}
		return a, nil
	default:
		a.viewport, cmd = a.viewport.Update(m)
		a.followBottom = a.viewport.AtBottom()
		return a, cmd
	}
}

func (a *App) handleMouseClick(m tea.MouseClickMsg) {
	if a.modelPickerOpen || a.settingsOpen || a.sessionPickerOpen || a.gitOpen || a.pendingApproval != nil {
		return
	}
	pos := m.Mouse()
	target := a.hitTestRightRail(pos.X, pos.Y)
	switch target {
	case "thinking", "tools":
		a.setTileFocus(target)
	default:
		if a.focusedTile != "" {
			a.setTileFocus("")
		}
	}
}

func (a *App) setTileFocus(target string) {
	a.focusedTile = target
	if target == "" {
		a.composer.Focus()
	} else {
		a.composer.Blur()
	}
}

func (a *App) cycleTileFocus() {
	if a.helpOpen || a.modelPickerOpen || a.rightRailWidth() == 0 {
		return
	}
	var order []string
	order = append(order, "")
	if a.showThinkingTile {
		order = append(order, "thinking")
	}
	if a.showToolsTile {
		order = append(order, "tools")
	}
	if len(order) <= 1 {
		return
	}
	idx := 0
	for i, name := range order {
		if name == a.focusedTile {
			idx = i
			break
		}
	}
	a.setTileFocus(order[(idx+1)%len(order)])
}

func (a *App) handleFocusedTileKey(key string) bool {
	switch key {
	case "esc":
		a.setTileFocus("")
		return true
	case "up", "k":
		a.scrollSideTile(a.focusedTile, "up")
		return true
	case "down", "j":
		a.scrollSideTile(a.focusedTile, "down")
		return true
	case "pgup", "ctrl+u":
		a.scrollSideTile(a.focusedTile, "pgup")
		return true
	case "pgdown", "ctrl+d":
		a.scrollSideTile(a.focusedTile, "pgdown")
		return true
	case "home", "g":
		a.scrollSideTile(a.focusedTile, "home")
		return true
	case "end", "G":
		a.scrollSideTile(a.focusedTile, "end")
		return true
	}
	return false
}

func (a *App) scrollSideTile(target, action string) {
	var vp *viewport.Model
	var follow *bool
	switch target {
	case "thinking":
		vp = &a.thinkingVP
		follow = &a.followThinking
	case "tools":
		vp = &a.toolsVP
		follow = &a.followTools
	default:
		return
	}

	switch action {
	case "up":
		vp.ScrollUp(3)
	case "down":
		vp.ScrollDown(3)
	case "pgup":
		vp.PageUp()
	case "pgdown":
		vp.PageDown()
	case "home":
		vp.GotoTop()
	case "end":
		vp.GotoBottom()
	}
	*follow = vp.AtBottom()
}

const settingsBaseRowCount = 11

func settingsTotalRows() int {
	return settingsBaseRowCount
}

func (a *App) openSettings() {
	a.helpOpen = false
	a.closeModelPicker()
	a.closeSessionPicker()
	a.closeGitPanel()
	a.setTileFocus("")
	a.composer.Blur()
	a.settingsOpen = true
	a.settingsMsg = ""
	a.relayout()
}

func (a *App) closeSettings() {
	if !a.settingsOpen {
		return
	}
	a.settingsOpen = false
	a.settingsMsg = ""
	a.composer.Focus()
	a.relayout()
}

func (a *App) updateSettingsKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc", "q", "ctrl+c":
		a.closeSettings()
		a.refreshViewport()
		return a, nil
	case "up", "k":
		total := settingsTotalRows()
		a.settingsIdx = (a.settingsIdx - 1 + total) % total
		return a, nil
	case "down", "j":
		total := settingsTotalRows()
		a.settingsIdx = (a.settingsIdx + 1) % total
		return a, nil
	case "left", "h":
		cmd := a.applySettingRow(a.settingsIdx, -1, false)
		a.refreshViewport()
		return a, cmd
	case "right", "l":
		cmd := a.applySettingRow(a.settingsIdx, 1, false)
		a.refreshViewport()
		return a, cmd
	case "space", "enter":
		cmd := a.applySettingRow(a.settingsIdx, 1, true)
		a.refreshViewport()
		return a, cmd
	}
	return a, nil
}

func (a *App) applySettingRow(row, dir int, activate bool) tea.Cmd {
	cfg := a.eng.Config()
	switch row {
	case 0: // Auto-resume last session
		next := true
		if cfg != nil {
			next = !cfg.Settings.Sessions.AutoResume
		}
		if err := a.eng.SetAutoResume(next); err != nil {
			a.settingsMsg = "✖ " + err.Error()
			return nil
		}
		a.settingsMsg = fmt.Sprintf("✓ Auto-resume %s (saved to ~/.oval/settings.json)", onOff(next))

	case 1: // Auto-compact threshold (off or preset %)
		cur := 0
		if cfg != nil {
			cur = cfg.Settings.Sessions.AutoCompactPercent
		}
		next := stepAutoCompactPreset(cur, dir)
		if err := a.eng.SetAutoCompactPercent(next); err != nil {
			a.settingsMsg = "✖ " + err.Error()
			return nil
		}
		if next == 0 {
			a.settingsMsg = "✓ Auto-compact turned off (saved to ~/.oval/settings.json)"
		} else {
			a.settingsMsg = fmt.Sprintf("✓ Auto-compact set to %d%% at safe boundaries (saved)", next)
		}

	case 2: // Thinking side tile
		a.showThinkingTile = !a.showThinkingTile
		a.followThinking = true
		if err := a.eng.SetUIPrefs(a.showThinkingTile, a.showToolsTile); err != nil {
			a.settingsMsg = "✖ " + err.Error()
			return nil
		}
		a.settingsMsg = fmt.Sprintf("✓ Thinking side tile %s (saved)", onOff(a.showThinkingTile))

	case 3: // Tools side tile
		a.showToolsTile = !a.showToolsTile
		a.followTools = true
		if err := a.eng.SetUIPrefs(a.showThinkingTile, a.showToolsTile); err != nil {
			a.settingsMsg = "✖ " + err.Error()
			return nil
		}
		a.settingsMsg = fmt.Sprintf("✓ Tools side tile %s (saved)", onOff(a.showToolsTile))

	case 4: // Default thinking / effort level
		levels := config.ThinkingLevels
		curIdx := 0
		for i, lvl := range levels {
			if lvl == a.thinkingLevel {
				curIdx = i
				break
			}
		}
		nextLvl := levels[(curIdx+dir+len(levels))%len(levels)]
		if err := a.eng.SetThinking(nextLvl); err != nil {
			a.settingsMsg = "✖ " + err.Error()
			return nil
		}
		a.thinkingLevel = nextLvl
		if _, err := a.eng.SaveDefaultThinking(); err != nil {
			a.settingsMsg = "✖ " + err.Error()
			return nil
		}
		a.settingsMsg = fmt.Sprintf("✓ Default effort set to %s (saved)", nextLvl)

	case 5: // Sandbox network policy (deny_all offline vs allow_all online)
		next := config.NetworkPolicyAllowAll
		if cfg != nil && cfg.Settings.Sandbox.Network.DefaultPolicy == config.NetworkPolicyAllowAll {
			next = config.NetworkPolicyDenyAll
		}
		if err := a.eng.SetSandboxNetwork(next); err != nil {
			a.settingsMsg = "✖ " + err.Error()
			return nil
		}
		a.networkMode = next
		a.settingsMsg = fmt.Sprintf("✓ Sandbox network set to %s (applied & saved)", next)

	case 6: // Save active model as default
		if _, err := a.eng.SaveDefaultModel(); err != nil {
			a.settingsMsg = "✖ " + err.Error()
			return nil
		}
		a.settingsMsg = fmt.Sprintf("✓ Default model saved (%s / %s)", a.modelProfile, a.modelName)

	case 7: // Agent persona
		if cfg == nil {
			return nil
		}
		names := cfg.AgentNames()
		if len(names) <= 1 {
			a.settingsMsg = "Only 1 agent defined in .oval/agents.json"
			return nil
		}
		curIdx := 0
		for i, n := range names {
			if n == a.agentName {
				curIdx = i
				break
			}
		}
		nextAgent := names[(curIdx+dir+len(names))%len(names)]
		if err := a.eng.SwitchAgent(nextAgent); err != nil {
			a.settingsMsg = "✖ " + err.Error()
			return nil
		}
		a.agentName = nextAgent
		a.settingsMsg = fmt.Sprintf("✓ Switched active agent to %s", nextAgent)

	case 8: // Edit global ~/.oval/SYSTEM_PROMPT.md
		if !activate {
			return nil
		}
		return a.launchPromptEditor("global")

	case 9: // Edit repo <workspace>/.oval/SYSTEM_PROMPT.md
		if !activate {
			return nil
		}
		return a.launchPromptEditor("repo")

	case 10: // UI Theme (built-in presets + ~/.oval/themes/*.json)
		globalDir := ""
		if cfg != nil {
			globalDir = cfg.GlobalDir
		}
		themes := AvailableThemes(globalDir)
		if len(themes) == 0 {
			return nil
		}
		curIdx := 0
		for i, tm := range themes {
			if tm.Name == a.themeName {
				curIdx = i
				break
			}
		}
		next := themes[(curIdx+dir+len(themes))%len(themes)]
		a.applyTheme(next.Name)
		if err := a.eng.SetUITheme(next.Name); err != nil {
			a.settingsMsg = "✖ " + err.Error()
			return nil
		}
		a.settingsMsg = fmt.Sprintf("✓ Theme set to %s (saved)", next.Name)
	}
	return nil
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
}

func (a *App) launchPromptEditor(scope string) tea.Cmd {
	cfg := a.eng.Config()
	if cfg == nil {
		a.settingsMsg = "✖ Configuration not loaded"
		return nil
	}
	cmd, meta, err := preparePromptEdit(cfg, scope)
	if err != nil {
		a.settingsMsg = "✖ " + err.Error()
		return nil
	}
	return tea.ExecProcess(cmd, func(execErr error) tea.Msg {
		meta.err = execErr
		return meta
	})
}

func (a *App) handlePromptEdited(m promptEditedMsg) {
	if m.err != nil {
		if m.scope == "repo" && m.createdNew {
			cleanupUnchangedPromptFile(m.path, m.seededContent)
		}
		a.settingsMsg = "✖ Editor exited with error: " + m.err.Error()
		return
	}
	if m.scope == "repo" && m.createdNew {
		if cleanupUnchangedPromptFile(m.path, m.seededContent) {
			_, _ = a.eng.ReloadPrompts()
			a.settingsMsg = "No changes — repo continues inheriting global SYSTEM_PROMPT.md"
			return
		}
	}
	summary, err := a.eng.ReloadPrompts()
	if err != nil {
		a.settingsMsg = "✖ Failed to reload prompt: " + err.Error()
		return
	}
	a.settingsMsg = "✓ Prompt reloaded: " + summary
}

func preparePromptEdit(cfg *config.Resolved, scope string) (*exec.Cmd, promptEditedMsg, error) {
	var (
		path          string
		createdNew    bool
		seededContent string
	)

	switch scope {
	case "global":
		path = cfg.GlobalSystemPromptPath()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, promptEditedMsg{}, fmt.Errorf("create %s: %w", filepath.Dir(path), err)
		}
		if _, err := os.Stat(path); os.IsNotExist(err) {
			seed := config.DefaultSystemPrompt
			if strings.TrimSpace(cfg.GlobalSystemPrompt) != "" {
				seed = strings.TrimSpace(cfg.GlobalSystemPrompt)
			}
			seededContent = seed + "\n"
			if err := os.WriteFile(path, []byte(seededContent), 0o644); err != nil {
				return nil, promptEditedMsg{}, fmt.Errorf("create %s: %w", path, err)
			}
			createdNew = true
		}

	case "repo":
		path = cfg.RepoSystemPromptPath()
		if _, err := os.Stat(path); os.IsNotExist(err) {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				return nil, promptEditedMsg{}, fmt.Errorf("create %s: %w", filepath.Dir(path), err)
			}
			seed := config.DefaultSystemPrompt
			if strings.TrimSpace(cfg.GlobalSystemPrompt) != "" {
				seed = strings.TrimSpace(cfg.GlobalSystemPrompt)
			}
			seededContent = seed + "\n"
			if err := os.WriteFile(path, []byte(seededContent), 0o644); err != nil {
				return nil, promptEditedMsg{}, fmt.Errorf("create %s: %w", path, err)
			}
			createdNew = true
		}

	default:
		return nil, promptEditedMsg{}, fmt.Errorf("unknown prompt scope %q", scope)
	}

	cmd, err := resolveEditorCommand(path)
	if err != nil {
		if scope == "repo" && createdNew {
			cleanupUnchangedPromptFile(path, seededContent)
		}
		return nil, promptEditedMsg{}, err
	}
	return cmd, promptEditedMsg{
		scope:         scope,
		path:          path,
		createdNew:    createdNew,
		seededContent: seededContent,
	}, nil
}

func resolveEditorCommand(targetPath string) (*exec.Cmd, error) {
	for _, envKey := range []string{"VISUAL", "EDITOR"} {
		if raw := strings.TrimSpace(os.Getenv(envKey)); raw != "" {
			parts := strings.Fields(raw)
			if len(parts) > 0 {
				args := append(parts[1:], targetPath)
				return exec.Command(parts[0], args...), nil
			}
		}
	}
	candidates := []string{"nano", "vim", "vi"}
	if runtime.GOOS == "windows" {
		candidates = []string{"notepad", "code"}
	}
	for _, bin := range candidates {
		if p, err := exec.LookPath(bin); err == nil {
			return exec.Command(p, targetPath), nil
		}
	}
	return nil, fmt.Errorf("no editor found — set $EDITOR (e.g. export EDITOR=nano)")
}

// cleanupUnchangedPromptFile deletes a newly seeded repo SYSTEM_PROMPT.md (and removes .oval/
// only if it became empty) when the user closed the editor without making edits.
func cleanupUnchangedPromptFile(path, seededContent string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	if strings.TrimSpace(string(data)) == "" || string(data) == seededContent {
		_ = os.Remove(path)
		_ = os.Remove(filepath.Dir(path)) // succeeds only if .oval/ is empty
		return true
	}
	return false
}

func stepAutoCompactPreset(cur, dir int) int {
	presets := config.AutoCompactPresets
	if len(presets) == 0 {
		return 0
	}
	for i, p := range presets {
		if p == cur {
			return presets[(i+dir+len(presets))%len(presets)]
		}
	}
	if dir >= 0 {
		for _, p := range presets {
			if p > cur {
				return p
			}
		}
		return presets[0]
	}
	for i := len(presets) - 1; i >= 0; i-- {
		if presets[i] < cur {
			return presets[i]
		}
	}
	return presets[len(presets)-1]
}

func (a *App) renderSettingsPanel(width, height int) string {
	innerW := max(20, width-4)
	cfg := a.eng.Config()

	autoResume := false
	autoCompactPct := 0
	netPolicy := config.NetworkPolicyDenyAll
	isDefaultModel := false
	hasRepoPrompt := false
	hasAgentsMD := false
	if cfg != nil {
		autoResume = cfg.Settings.Sessions.AutoResume
		autoCompactPct = cfg.Settings.Sessions.AutoCompactPercent
		hasRepoPrompt = cfg.HasRepoSystemPrompt()
		hasAgentsMD = cfg.HasAgentsMD()
		if cfg.Settings.Sandbox.Network.DefaultPolicy != "" {
			netPolicy = cfg.Settings.Sandbox.Network.DefaultPolicy
		}
		if prof, ok := cfg.Model(cfg.Settings.DefaultModel); ok {
			isDefaultModel = cfg.Settings.DefaultModel == a.modelProfile && prof.Model == a.modelName
		}
	}

	badgeBool := func(v bool) string {
		if v {
			return a.theme.statusRunning.Render("[ ON  ]")
		}
		return a.theme.metaMuted.Render("[ OFF ]")
	}
	badgeVal := func(v string) string {
		return a.theme.effortPill.Render(v)
	}
	autoCompactVal := a.theme.metaMuted.Render("[ OFF ]")
	if autoCompactPct > 0 {
		autoCompactVal = badgeVal(config.FormatAutoCompactPercent(autoCompactPct))
	}
	repoPromptVal := a.theme.metaMuted.Render("inherit ↗")
	if hasRepoPrompt {
		repoPromptVal = a.theme.statusRunning.Render("[ override ]")
	}
	repoPromptDesc := "Edit .oval/SYSTEM_PROMPT.md in $EDITOR (overrides global)"
	if hasAgentsMD {
		repoPromptDesc = "Edit .oval/SYSTEM_PROMPT.md (AGENTS.md auto-detected)"
	}

	defaultModelVal := badgeVal("save active")
	if isDefaultModel {
		defaultModelVal = a.theme.statusRunning.Render("★ saved")
	}

	type settingRow struct {
		label string
		value string
		desc  string
	}
	rows := []settingRow{
		{
			label: "Auto-resume session",
			value: badgeBool(autoResume),
			desc:  "Resume latest workspace session on launch (`ov -n` starts fresh)",
		},
		{
			label: "Auto-compact",
			value: autoCompactVal,
			desc:  "Auto-compact at safe boundaries at >= % context (←/→ or /compact 70%)",
		},
		{
			label: "Thinking side tile",
			value: badgeBool(a.showThinkingTile),
			desc:  "Stream live model reasoning in right-side tile (persisted)",
		},
		{
			label: "Tools side tile",
			value: badgeBool(a.showToolsTile),
			desc:  "Stream live tool commands & output in right-side tile (persisted)",
		},
		{
			label: "Default effort",
			value: badgeVal(a.thinkingLevel),
			desc:  "Thinking/effort level saved on active profile (←/→ or Space)",
		},
		{
			label: "Sandbox network",
			value: badgeVal(netPolicy),
			desc:  "deny_all blocks outbound/LAN (offline); allow_all permits package installs",
		},
		{
			label: "Default model",
			value: defaultModelVal,
			desc:  fmt.Sprintf("Active: %s (Enter saves as default; /model picks)", truncatePlain(a.modelName, max(12, innerW-26))),
		},
		{
			label: "Agent persona",
			value: badgeVal(a.agentName),
			desc:  "Cycle personas from .oval/agents.json",
		},
		{
			label: "Global system prompt",
			value: badgeVal("edit ↗"),
			desc:  "Edit ~/.oval/SYSTEM_PROMPT.md in $EDITOR (live reload)",
		},
		{
			label: "Repo system prompt",
			value: repoPromptVal,
			desc:  repoPromptDesc,
		},
		{
			label: "Theme",
			value: badgeVal(a.themeName),
			desc:  "Live UI/Markdown/diagram theme (←/→ or ~/.oval/themes/*.json)",
		},
	}

	// Window visible rows so small terminals never clip selected rows or the status footer.
	availLines := max(4, height-6) // border(2) + title(2) + status(2)
	rowsPerPage := max(2, availLines/2)
	if a.settingsIdx < a.settingsScrollTop {
		a.settingsScrollTop = a.settingsIdx
	}
	if a.settingsIdx >= a.settingsScrollTop+rowsPerPage {
		a.settingsScrollTop = a.settingsIdx - rowsPerPage + 1
	}
	maxTop := max(0, len(rows)-rowsPerPage)
	if a.settingsScrollTop > maxTop {
		a.settingsScrollTop = maxTop
	}
	endIdx := min(len(rows), a.settingsScrollTop+rowsPerPage)

	var rendered []string
	for i := a.settingsScrollTop; i < endIdx; i++ {
		r := rows[i]
		cursor := "  "
		lbl := a.theme.suggestItem.Render(fmt.Sprintf("%-21s", r.label))
		if i == a.settingsIdx {
			cursor = a.theme.suggestSel.Render("▸ ")
			lbl = a.theme.suggestSel.Render(fmt.Sprintf("%-21s", r.label))
		}
		rendered = append(rendered, cursor+lbl+" "+r.value)
		rendered = append(rendered, a.theme.metaMuted.PaddingLeft(4).Width(innerW).Render(truncatePlain(r.desc, max(12, innerW-4))))
	}

	scrollHint := ""
	if len(rows) > rowsPerPage {
		scrollHint = fmt.Sprintf("  (%d/%d)", a.settingsIdx+1, len(rows))
	}

	statusLine := a.theme.metaMuted.MaxHeight(1).Render(truncateDisplayWidth("Changes save automatically to ~/.oval/settings.json", innerW))
	if a.settingsMsg != "" {
		msg := truncateDisplayWidth(strings.ReplaceAll(a.settingsMsg, "\n", " "), innerW)
		if strings.HasPrefix(a.settingsMsg, "✖") {
			statusLine = a.theme.errBanner.MaxHeight(1).Render(msg)
		} else {
			statusLine = a.theme.statusRunning.MaxHeight(1).Render(msg)
		}
	}

	content := lipgloss.JoinVertical(
		lipgloss.Left,
		a.theme.helpTitle.Render("Settings")+a.theme.metaMuted.Render(scrollHint+"  ↑/↓ • Enter/Space • Esc"),
		"",
		strings.Join(rendered, "\n"),
		"",
		statusLine,
	)

	return a.theme.settingsBox.Width(width).Height(height).MaxHeight(height).Render(content)
}

func (a *App) openSessionPicker(initialQuery string) {
	a.helpOpen = false
	a.closeModelPicker()
	a.closeSettings()
	a.closeGitPanel()
	a.setTileFocus("")
	a.composer.Blur()
	a.sessionPickerOpen = true
	a.sessionPickerIdx = 0
	a.sessionScrollTop = 0
	a.sessionFilter.SetValue(strings.TrimSpace(initialQuery))
	a.sessionFilter.CursorEnd()
	a.sessionFilter.Focus()
	a.reloadSessions()
	a.relayout()
}

func (a *App) closeSessionPicker() {
	if !a.sessionPickerOpen {
		return
	}
	a.sessionPickerOpen = false
	a.sessionFilter.Blur()
	a.composer.Focus()
	a.relayout()
}

func (a *App) reloadSessions() {
	items, err := a.eng.ListSessions()
	if err != nil {
		a.appendLocalEntry(viewEntry{kind: entryError, text: "List sessions error: " + err.Error()})
		a.sessionList = nil
		return
	}
	a.sessionList = items
	a.clampSessionPickerCursor()
}

func (a *App) filteredSessions() []session.Summary {
	query := a.sessionFilter.Value()
	if strings.TrimSpace(query) == "" {
		return a.sessionList
	}
	var out []session.Summary
	for _, s := range a.sessionList {
		if s.MatchesQuery(query) {
			out = append(out, s)
		}
	}
	return out
}

func (a *App) sessionPickerVisibleCards(height int) int {
	// Border (2) + title (1) + search (1) + blank (1) + footer (1) = 6 overhead rows; each card is 2 lines.
	return max(2, (height-6)/2)
}

func (a *App) clampSessionPickerCursor() {
	items := a.filteredSessions()
	if len(items) == 0 {
		a.sessionPickerIdx = 0
		a.sessionScrollTop = 0
		return
	}
	if a.sessionPickerIdx >= len(items) {
		a.sessionPickerIdx = len(items) - 1
	}
	if a.sessionPickerIdx < 0 {
		a.sessionPickerIdx = 0
	}
	vis := a.sessionPickerVisibleCards(a.viewport.Height())
	if a.sessionPickerIdx < a.sessionScrollTop {
		a.sessionScrollTop = a.sessionPickerIdx
	}
	if a.sessionPickerIdx >= a.sessionScrollTop+vis {
		a.sessionScrollTop = a.sessionPickerIdx - vis + 1
	}
	if a.sessionScrollTop < 0 {
		a.sessionScrollTop = 0
	}
}

func (a *App) updateSessionPickerKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	items := a.filteredSessions()
	vis := a.sessionPickerVisibleCards(a.viewport.Height())

	switch msg.String() {
	case "esc", "ctrl+c":
		a.closeSessionPicker()
		a.refreshViewport()
		return a, nil

	case "ctrl+r":
		a.reloadSessions()
		return a, nil

	case "down", "ctrl+n":
		if len(items) > 0 && a.sessionPickerIdx < len(items)-1 {
			a.sessionPickerIdx++
			a.clampSessionPickerCursor()
		}
		return a, nil

	case "up", "ctrl+p":
		if len(items) > 0 && a.sessionPickerIdx > 0 {
			a.sessionPickerIdx--
			a.clampSessionPickerCursor()
		}
		return a, nil

	case "pgdown":
		if len(items) > 0 {
			a.sessionPickerIdx = min(len(items)-1, a.sessionPickerIdx+vis)
			a.clampSessionPickerCursor()
		}
		return a, nil

	case "pgup":
		if len(items) > 0 {
			a.sessionPickerIdx = max(0, a.sessionPickerIdx-vis)
			a.clampSessionPickerCursor()
		}
		return a, nil

	case "enter":
		if len(items) == 0 {
			return a, nil
		}
		chosen := items[a.sessionPickerIdx]
		a.closeSessionPicker()
		if err := a.eng.SwitchSession(chosen.Path); err != nil {
			a.appendLocalEntry(viewEntry{kind: entryError, text: err.Error()})
		}
		a.refreshViewport()
		return a, nil
	}

	prev := a.sessionFilter.Value()
	var cmd tea.Cmd
	a.sessionFilter, cmd = a.sessionFilter.Update(msg)
	if a.sessionFilter.Value() != prev {
		a.sessionPickerIdx = 0
		a.sessionScrollTop = 0
		a.clampSessionPickerCursor()
	}
	return a, cmd
}

func (a *App) renderSessionPicker(width, height int) string {
	innerW := max(20, width-4)
	items := a.filteredSessions()
	activeID, activePath, _ := a.eng.SessionInfo()

	title := a.theme.helpTitle.Render("Sessions") + "  " +
		a.theme.metaMuted.Render(fmt.Sprintf("%d/%d in %s", len(items), len(a.sessionList), filepath.Base(a.workspace)))
	searchLine := a.theme.metaMuted.Render("Search: ") + a.sessionFilter.View()

	vis := a.sessionPickerVisibleCards(height)
	a.clampSessionPickerCursor()

	var rows []string
	if len(items) == 0 {
		rows = append(rows, a.theme.metaMuted.Render("No matching sessions. Clear search or start chatting!"))
	} else {
		end := min(len(items), a.sessionScrollTop+vis)
		for i := a.sessionScrollTop; i < end; i++ {
			s := items[i]
			isCurrent := s.ID == activeID || (activePath != "" && s.Path == activePath)

			cursor := "  "
			if i == a.sessionPickerIdx {
				cursor = a.theme.suggestSel.Render("▸ ")
			}
			marker := "  "
			if isCurrent {
				marker = a.theme.suggestActive.Render("● ")
			}

			preview := truncatePlain(s.Preview, max(12, innerW-5))
			if i == a.sessionPickerIdx {
				rows = append(rows, lipgloss.NewStyle().MaxWidth(innerW).MaxHeight(1).Render(cursor+marker+a.theme.suggestSel.Render(preview)))
			} else {
				rows = append(rows, lipgloss.NewStyle().MaxWidth(innerW).MaxHeight(1).Render(cursor+marker+a.theme.suggestItem.Render(preview)))
			}

			metaParts := []string{formatRelativeAge(s.ModTime)}
			if s.Totals.Turns > 0 {
				metaParts = append(metaParts, fmt.Sprintf("%dt", s.Totals.Turns))
			} else {
				metaParts = append(metaParts, fmt.Sprintf("%dm", s.MessageCount))
			}
			if s.Totals.InputTokens > 0 || s.Totals.OutputTokens > 0 {
				metaParts = append(metaParts, fmt.Sprintf("↑%s ↓%s", formatK(s.Totals.InputTokens), formatK(s.Totals.OutputTokens)))
			}
			if s.Totals.CostUSD > 0 {
				metaParts = append(metaParts, formatCostUSD(s.Totals.CostUSD))
			}
			if s.Model != "" {
				metaParts = append(metaParts, truncatePlain(s.Model, 22))
			}
			metaLine := "    " + strings.Join(metaParts, " • ")
			rows = append(rows, a.theme.metaMuted.MaxWidth(innerW).MaxHeight(1).Render(metaLine))
		}
	}

	targetLines := vis * 2
	for len(rows) < targetLines {
		rows = append(rows, "")
	}
	footerHint := a.theme.metaMuted.MaxWidth(innerW).MaxHeight(1).Render("Enter resume • Type to search • Ctrl+R refresh • Esc close")

	content := lipgloss.JoinVertical(
		lipgloss.Left,
		title,
		searchLine,
		"",
		strings.Join(rows, "\n"),
		footerHint,
	)
	return a.theme.helpBox.Width(width).Height(height).MaxHeight(height).Render(content)
}

func formatRelativeAge(t time.Time) string {
	if t.IsZero() {
		return "unknown"
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	case d < 7*24*time.Hour:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	default:
		return t.Format("Jan 2")
	}
}
