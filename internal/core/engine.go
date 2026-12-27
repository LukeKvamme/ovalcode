package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/LukeKvamme/ovalcode/internal/config"
	"github.com/LukeKvamme/ovalcode/internal/git"
	"github.com/LukeKvamme/ovalcode/internal/llm"
	"github.com/LukeKvamme/ovalcode/internal/sandbox"
	"github.com/LukeKvamme/ovalcode/internal/session"
	"github.com/LukeKvamme/ovalcode/internal/tools"
)

const (
	compactionMaxTokens      = 4096
	compactionContextReserve = 1024
)

var (
	ErrTurnInProgress = errors.New("a turn is already in progress")
	ErrNotStarted     = errors.New("engine has not been started")
)

// LLMFactory creates an llm.Provider from a configured model profile.
type LLMFactory func(profileName string, profile config.ModelProfile) (llm.Provider, error)

// Options configures a core.Engine instance.
type Options struct {
	Config            *config.Resolved
	SandboxProvider   sandbox.Provider
	LLMFactory        LLMFactory
	ResumeSessionPath string
	ModelOverride     string
	AgentOverride     string
	ModeOverride      sandbox.Mode
	EphemeralSandbox  bool
	ResetSandbox      bool
	MaxStepsPerTurn   int // optional override; 0 uses tools.max_steps_per_turn (0 = unlimited)
}

// Engine owns agent orchestration, sandbox lifecycle, session persistence, and tool dispatch.
// It has zero TUI or terminal dependencies.
type Engine struct {
	opts       Options
	cfg        *config.Resolved
	sbxProv    sandbox.Provider
	llmFactory LLMFactory
	registry   *tools.Registry

	events          chan Event
	eventMu         sync.Mutex
	eventQueue      []*queuedEvent
	eventClosed     bool
	eventWake       chan struct{}
	eventWakeGen    uint64
	eventStop       chan struct{}
	eventDone       chan struct{}
	eventPumpOn     bool
	eventPumpActive bool
	closeEvt        sync.Once

	mu              sync.Mutex
	started         bool
	shuttingDown    bool
	sbx             sandbox.Instance
	sbxErr          error
	sbxMode         sandbox.Mode
	ephemeral       bool
	store           *session.Store
	provider        llm.Provider
	activeModel     string
	activeThinking  string
	activeAgent     string
	gitInfo         *git.RepoInfo
	messages        []llm.Message
	contextUsed     int
	contextLimit    int // discovered or configured context window for the active model
	totalInput      int
	totalOutput     int
	totalCacheRead  int
	totalCacheWr    int
	totalCostUSD    float64
	modelCtxCache   map[string]int // "profile:model" -> discovered context window
	turnSeq         int
	turnActive      bool
	cancelTurn      context.CancelFunc
	turnDone        chan struct{}
	approvals       map[string]chan ApprovalDecision
	sessionApproved map[string]bool
	approvedExit    *ExitPlan
	processCheck    func(context.Context, repoScope) (bool, error)
}

// NewEngine constructs an Engine from Options. Call Start(ctx) before sending messages.
func NewEngine(opts Options) (*Engine, error) {
	if opts.Config == nil {
		return nil, errors.New("core: Options.Config is required")
	}
	if opts.SandboxProvider == nil {
		return nil, errors.New("core: Options.SandboxProvider is required")
	}
	factory := opts.LLMFactory
	if factory == nil {
		factory = llm.NewProvider
	}
	if opts.MaxStepsPerTurn < 0 {
		return nil, errors.New("core: Options.MaxStepsPerTurn must be zero (unlimited) or positive")
	}
	if opts.MaxStepsPerTurn == 0 {
		opts.MaxStepsPerTurn = opts.Config.Settings.Tools.MaxStepsPerTurn
	}

	reg := tools.NewRegistry(opts.Config.Settings.Tools.HostAllowlist)
	if err := tools.RegisterBuiltins(reg); err != nil {
		return nil, fmt.Errorf("register built-in sandbox tools: %w", err)
	}
	if err := tools.RegisterBuiltinGitTools(reg); err != nil {
		return nil, fmt.Errorf("register built-in host git tools: %w", err)
	}
	if err := tools.RegisterBuiltinDocsTool(reg); err != nil {
		return nil, fmt.Errorf("register built-in self-documentation tool: %w", err)
	}
	if err := tools.RegisterBuiltinWarmTool(reg); err != nil {
		return nil, fmt.Errorf("register built-in sandbox_warm tool: %w", err)
	}

	mode := sandbox.Mode(opts.Config.Settings.Sandbox.Mode)
	if opts.ModeOverride != "" {
		mode = opts.ModeOverride
	}
	if mode == "" {
		mode = sandbox.ModeDirect
	}

	ephemeral := opts.EphemeralSandbox || opts.Config.Settings.Sandbox.Lifecycle == config.LifecycleEphemeral

	modelProfileName := opts.Config.Settings.DefaultModel
	if opts.ModelOverride != "" {
		modelProfileName = opts.ModelOverride
	}
	agentName := opts.Config.Settings.DefaultAgent
	if opts.AgentOverride != "" {
		agentName = opts.AgentOverride
	}
	if agentCfg, ok := opts.Config.Agent(agentName); ok && opts.ModelOverride == "" && agentCfg.Model != "" {
		if _, exists := opts.Config.Model(agentCfg.Model); exists {
			modelProfileName = agentCfg.Model
		}
	}

	profile, ok := opts.Config.Model(modelProfileName)
	if !ok {
		return nil, fmt.Errorf("model profile %q not found in settings.json", modelProfileName)
	}
	if _, ok := opts.Config.Agent(agentName); !ok {
		return nil, fmt.Errorf("agent %q not found in agents.json", agentName)
	}

	provider, err := factory(modelProfileName, profile)
	if err != nil {
		return nil, err
	}

	thinkingLevel, err := config.NormalizeThinkingLevel(profile.Thinking)
	if err != nil {
		thinkingLevel = config.ThinkingAuto
	}

	return &Engine{
		opts:            opts,
		cfg:             opts.Config,
		sbxProv:         opts.SandboxProvider,
		llmFactory:      factory,
		registry:        reg,
		events:          make(chan Event, 256),
		eventWake:       make(chan struct{}, 1),
		eventStop:       make(chan struct{}),
		eventDone:       make(chan struct{}),
		sbxMode:         mode,
		ephemeral:       ephemeral,
		provider:        provider,
		activeModel:     modelProfileName,
		activeThinking:  thinkingLevel,
		activeAgent:     agentName,
		contextLimit:    profile.EffectiveContextWindow(),
		modelCtxCache:   make(map[string]int),
		approvals:       make(map[string]chan ApprovalDecision),
		sessionApproved: make(map[string]bool),
	}, nil
}

// Events returns the read-only outbound event stream for frontends.
func (e *Engine) Events() <-chan Event { return e.events }

// Config returns the resolved configuration.
func (e *Engine) Config() *config.Resolved { return e.cfg }

// Start runs preflight checks, provisions/reattaches the workspace sandbox, opens the JSONL
// session store, and emits SessionReadyEvent.
func (e *Engine) Start(ctx context.Context) error {
	e.mu.Lock()
	if e.started {
		e.mu.Unlock()
		return nil
	}
	e.mu.Unlock()

	for _, w := range e.cfg.Warnings {
		e.emit(WarningEvent{Code: "config_trust", Message: w})
	}

	gitInfo, _ := git.Inspect(ctx, e.cfg.WorkspaceDir)
	if gitInfo == nil {
		gitInfo = &git.RepoInfo{}
	}

	var (
		inst      sandbox.Instance
		sbxErr    error
		sbxID     string
		sbxName   string
		sbxStatus = "unavailable"
		netMode   = "unavailable"
	)

	if _, err := e.sbxProv.Preflight(ctx); err != nil {
		sbxErr = fmt.Errorf("sandbox preflight failed: %w", err)
	} else {
		spec, specErr := e.sandboxSpec(e.opts.ResetSandbox)
		if specErr != nil {
			sbxErr = fmt.Errorf("prepare sandbox spec: %w", specErr)
		} else {
			var startErr error
			if e.opts.ResetSandbox {
				inst, startErr = e.sbxProv.Reset(ctx, spec)
			} else {
				inst, startErr = e.sbxProv.Ensure(ctx, spec)
			}
			if startErr != nil {
				sbxErr = fmt.Errorf("start workspace sandbox: %w", startErr)
			}
		}
	}

	if inst != nil {
		sbxID = inst.ID()
		sbxName = inst.DisplayName()
		sbxStatus = inst.Status()
		netSum, netErr := inst.NetworkPolicy(ctx)
		netMode = sandbox.ResolveNetworkMode(netSum, netErr, e.cfg.Settings.Sandbox.Network.DefaultPolicy)
	}

	var (
		store         *session.Store
		resumedItems  []HistoryItem
		replayedMsgs  []llm.Message
		resumedTotals session.Totals
		err           error
	)
	if e.opts.ResumeSessionPath != "" {
		var records []session.Record
		store, records, err = session.Open(e.opts.ResumeSessionPath)
		if err != nil {
			_ = e.cleanupSandboxOnError(ctx, inst)
			return fmt.Errorf("resume session: %w", err)
		}
		replayedMsgs, resumedItems = replayRecords(records)
		resumedTotals = session.ReplayTotals(records)
	} else {
		store, err = session.New(e.cfg.GlobalDir, e.cfg.WorkspaceDir, session.Meta{
			Workspace:   e.cfg.WorkspaceDir,
			Mode:        string(e.sbxMode),
			Model:       e.activeModel,
			Agent:       e.activeAgent,
			SandboxName: sbxName,
		})
		if err != nil {
			_ = e.cleanupSandboxOnError(ctx, inst)
			return fmt.Errorf("create session store: %w", err)
		}
	}

	_ = store.Append(session.Record{
		Type:        session.TypeSandboxEvent,
		SandboxName: sbxName,
		State:       sbxStatus,
		Detail:      fmt.Sprintf("mode=%s network=%s", e.sbxMode, netMode),
	})

	e.mu.Lock()
	e.sbx = inst
	e.sbxErr = sbxErr
	e.store = store
	e.gitInfo = gitInfo
	e.messages = replayedMsgs
	e.contextUsed = estimateHistoryTokens(replayedMsgs)
	e.totalInput = resumedTotals.InputTokens
	e.totalOutput = resumedTotals.OutputTokens
	e.totalCacheRead = resumedTotals.CacheReadTokens
	e.totalCacheWr = resumedTotals.CacheWriteTokens
	e.totalCostUSD = resumedTotals.CostUSD
	e.started = true
	prof := e.provider.Profile()
	activeModel := e.activeModel
	activeThinking := e.activeThinking
	activeAgent := e.activeAgent
	ctxLimit := e.contextLimit
	e.mu.Unlock()

	e.emit(SessionReadyEvent{
		SessionID:       store.ID(),
		SessionPath:     store.Path(),
		Workspace:       e.cfg.WorkspaceDir,
		Mode:            e.sbxMode,
		Branch:          gitInfo.Branch,
		Upstream:        gitInfo.Upstream,
		Ahead:           gitInfo.Ahead,
		Behind:          gitInfo.Behind,
		IsWorktree:      gitInfo.IsWorktree,
		DirtyTree:       gitInfo.Dirty,
		DirtyCount:      gitInfo.ChangedCount,
		ModelProfile:    activeModel,
		ModelName:       prof.Model,
		Dialect:         prof.Dialect,
		Thinking:        activeThinking,
		AgentName:       activeAgent,
		SandboxID:       sbxID,
		SandboxName:     sbxName,
		SandboxStatus:   sbxStatus,
		NetworkMode:     netMode,
		ContextLimit:    ctxLimit,
		ResumedMessages: resumedItems,
	})

	if sbxErr != nil {
		e.emit(WarningEvent{
			Code: "sandbox_unavailable",
			Message: fmt.Sprintf(
				"Sandbox unavailable — opened in chat-only mode (file & shell tools disabled):\n  %v\nRun `/sandbox reset` to recreate the VM, or `oval doctor` / `oval setup --sandbox` to fix SBX.",
				sbxErr,
			),
		})
	} else if e.opts.ResetSandbox {
		e.emitWarmHint(e.cfg.WorkspaceDir)
	}

	if resumedTotals.InputTokens > 0 || resumedTotals.OutputTokens > 0 || resumedTotals.CostUSD > 0 {
		e.emit(UsageUpdatedEvent{
			TotalInputTokens:  resumedTotals.InputTokens,
			TotalOutputTokens: resumedTotals.OutputTokens,
			TotalCacheRead:    resumedTotals.CacheReadTokens,
			TotalCacheWrite:   resumedTotals.CacheWriteTokens,
			TotalCostUSD:      resumedTotals.CostUSD,
			ContextUsed:       estimateHistoryTokens(replayedMsgs),
			ContextLimit:      ctxLimit,
		})
	}

	// If context window is provider-managed (e.g. OpenRouter), lazily fetch model metadata in background
	// so % / Context renders accurately without requiring context_window in settings.json.
	if ctxLimit == 0 && shouldProbeProfile(prof) {
		go e.resolveActiveContextWindow(activeModel, prof)
	}

	if e.sbxMode == sandbox.ModeDirect && gitInfo.IsGitRepo && gitInfo.Dirty {
		e.emit(WarningEvent{
			Code:    "dirty_direct_workspace",
			Message: fmt.Sprintf("Direct Mode (RW): host repo has %d uncommitted change(s) on branch %q. Agent edits modify host files immediately.", gitInfo.ChangedCount, gitInfo.Branch),
		})
	}

	return nil
}

// SendMessage submits a user prompt and starts an asynchronous agent turn.
func (e *Engine) SendMessage(text string) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}

	e.mu.Lock()
	if !e.started || e.shuttingDown {
		e.mu.Unlock()
		return ErrNotStarted
	}
	if e.turnActive {
		e.mu.Unlock()
		return ErrTurnInProgress
	}
	e.turnSeq++
	turnID := e.turnSeq
	turnCtx, cancel := context.WithCancel(context.Background())
	turnDone := make(chan struct{})
	e.turnActive = true
	e.cancelTurn = cancel
	e.turnDone = turnDone
	e.mu.Unlock()

	go e.runTurn(turnCtx, turnID, text, turnDone)
	return nil
}

// CancelTurn cancels an in-flight LLM stream or sandbox tool execution.
func (e *Engine) CancelTurn() {
	e.mu.Lock()
	cancel := e.cancelTurn
	e.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// RespondApproval resolves a pending ApprovalRequestedEvent.
func (e *Engine) RespondApproval(id string, decision ApprovalDecision) {
	e.mu.Lock()
	ch, ok := e.approvals[id]
	if ok {
		delete(e.approvals, id)
	}
	e.mu.Unlock()
	if ok {
		select {
		case ch <- decision:
		default:
		}
	}
}

// SwitchModel switches the active session model (without changing ~/.oval/settings.json default).
// Accepts a profile name ("openrouter"), "profile:model-id", or a bare model ID on the active provider.
func (e *Engine) SwitchModel(nameOrModelID string) error {
	nameOrModelID = strings.TrimSpace(nameOrModelID)
	if nameOrModelID == "" {
		return errors.New("model name must not be empty")
	}

	// Exact profile match
	if prof, ok := e.cfg.Model(nameOrModelID); ok {
		return e.SelectModel(nameOrModelID, prof.Model)
	}

	// Explicit "profile:model-id" form when prefix matches a configured profile
	if profName, modelID, found := strings.Cut(nameOrModelID, ":"); found {
		if _, ok := e.cfg.Model(profName); ok && strings.TrimSpace(modelID) != "" {
			return e.SelectModel(profName, strings.TrimSpace(modelID))
		}
	}

	// Bare model ID on the currently active profile (great for OpenRouter, Ollama, oMLX, llama.cpp).
	e.mu.Lock()
	activeProfName := e.activeModel
	currentProf := e.provider.Profile()
	e.mu.Unlock()

	if currentProf.Dialect == config.DialectOllama || currentProf.Dialect == config.DialectOpenAICompat || currentProf.Dialect == config.DialectAnthropic {
		return e.SelectModel(activeProfName, nameOrModelID)
	}
	return fmt.Errorf("unknown model profile %q (configured: %s)", nameOrModelID, strings.Join(e.cfg.ModelNames(), ", "))
}

// SelectModel activates a specific (profileName, modelID) for the current session without
// altering saved defaults in ~/.oval/settings.json.
func (e *Engine) SelectModel(profileName, modelID string) error {
	profileName = strings.TrimSpace(profileName)
	modelID = strings.TrimSpace(modelID)
	if profileName == "" {
		return errors.New("profile name must not be empty")
	}

	e.mu.Lock()
	if e.turnActive {
		e.mu.Unlock()
		return ErrTurnInProgress
	}
	e.mu.Unlock()

	profile, ok := e.cfg.Model(profileName)
	if !ok {
		return fmt.Errorf("unknown model profile %q (configured: %s)", profileName, strings.Join(e.cfg.ModelNames(), ", "))
	}
	if modelID != "" {
		profile.Model = modelID
	}

	prov, err := e.llmFactory(profileName, profile)
	if err != nil {
		return err
	}

	e.mu.Lock()
	e.provider = prov
	e.activeModel = profileName
	if profile.Thinking != "" {
		if norm, nerr := config.NormalizeThinkingLevel(profile.Thinking); nerr == nil {
			e.activeThinking = norm
		}
	}
	ctxLimit := profile.EffectiveContextWindow()
	if ctxLimit == 0 {
		if cached, ok := e.modelCtxCache[profileName+":"+profile.Model]; ok && cached > 0 {
			ctxLimit = cached
		}
	}
	e.contextLimit = ctxLimit
	thinking := e.activeThinking
	e.mu.Unlock()

	e.emit(ModelSwitchedEvent{
		ProfileName:  profileName,
		ModelName:    profile.Model,
		Dialect:      profile.Dialect,
		Thinking:     thinking,
		ContextLimit: ctxLimit,
	})
	if ctxLimit == 0 && shouldProbeProfile(profile) {
		go e.resolveActiveContextWindow(profileName, profile)
	}
	return nil
}

func (e *Engine) resolveActiveContextWindow(profileName string, prof config.ModelProfile) {
	prov, err := e.llmFactory(profileName, prof)
	if err != nil {
		return
	}
	disc, ok := prov.(llm.ModelDiscoverer)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	models, err := disc.ListModels(ctx)
	if err != nil {
		return
	}
	e.mu.Lock()
	matchedLimit := 0
	for _, m := range models {
		if m.ContextWindow > 0 {
			e.modelCtxCache[profileName+":"+m.ID] = m.ContextWindow
			if m.ID == prof.Model {
				matchedLimit = m.ContextWindow
			}
		}
	}
	stillSame := e.activeModel == profileName && e.provider != nil && e.provider.Profile().Model == prof.Model
	if stillSame && matchedLimit > 0 && e.contextLimit == 0 {
		e.contextLimit = matchedLimit
		ev := UsageUpdatedEvent{
			TotalInputTokens:  e.totalInput,
			TotalOutputTokens: e.totalOutput,
			TotalCacheRead:    e.totalCacheRead,
			TotalCacheWrite:   e.totalCacheWr,
			TotalCostUSD:      e.totalCostUSD,
			ContextUsed:       e.contextUsed,
			ContextLimit:      matchedLimit,
		}
		e.mu.Unlock()
		e.emit(ev)
		return
	}
	e.mu.Unlock()
}

// SaveDefaultModel persists the currently active model (profile + model ID) as the new
// default in ~/.oval/settings.json.
func (e *Engine) SaveDefaultModel() (string, error) {
	return e.saveDefaults(true, false)
}

// SaveDefaultThinking persists the currently active thinking/effort level onto the active
// profile in ~/.oval/settings.json.
func (e *Engine) SaveDefaultThinking() (string, error) {
	return e.saveDefaults(false, true)
}

// SaveDefaults persists both the currently active model and thinking/effort level as
// defaults in ~/.oval/settings.json.
func (e *Engine) SaveDefaults() (string, error) {
	return e.saveDefaults(true, true)
}

// SetAutoResume toggles and persists whether `oval` automatically resumes the most recent
// workspace session on startup (`oval --new` always overrides to start fresh).
func (e *Engine) SetAutoResume(enabled bool) error {
	settings, err := config.LoadGlobalSettings(e.cfg.GlobalDir)
	if err != nil {
		return err
	}
	settings.Sessions.AutoResume = enabled
	if _, err := config.SaveGlobalSettings(e.cfg.GlobalDir, settings); err != nil {
		return err
	}
	e.mu.Lock()
	e.cfg.Settings.Sessions.AutoResume = enabled
	e.mu.Unlock()
	return nil
}

// SetAutoCompactPercent persists sessions.auto_compact_percent (0 = off, or 10..95)
// to ~/.oval/settings.json and applies it immediately.
func (e *Engine) SetAutoCompactPercent(pct int) error {
	if pct != 0 && (pct < config.MinAutoCompactPercent || pct > config.MaxAutoCompactPercent) {
		return fmt.Errorf("auto-compact threshold %d%% out of range (use off or %d%%..%d%%)", pct, config.MinAutoCompactPercent, config.MaxAutoCompactPercent)
	}
	settings, err := config.LoadGlobalSettings(e.cfg.GlobalDir)
	if err != nil {
		return err
	}
	settings.Sessions.AutoCompactPercent = pct
	if _, err := config.SaveGlobalSettings(e.cfg.GlobalDir, settings); err != nil {
		return err
	}
	e.mu.Lock()
	e.cfg.Settings.Sessions.AutoCompactPercent = pct
	e.mu.Unlock()
	return nil
}

// SetUIPrefs persists the user's preferred default Thinking and Tools side-tile visibility.
func (e *Engine) SetUIPrefs(showThinking, showTools bool) error {
	settings, err := config.LoadGlobalSettings(e.cfg.GlobalDir)
	if err != nil {
		return err
	}
	settings.UI.ShowThinking = showThinking
	settings.UI.ShowTools = showTools
	if _, err := config.SaveGlobalSettings(e.cfg.GlobalDir, settings); err != nil {
		return err
	}
	e.mu.Lock()
	e.cfg.Settings.UI.ShowThinking = showThinking
	e.cfg.Settings.UI.ShowTools = showTools
	e.mu.Unlock()
	return nil
}

// SetSandboxFeatures validates and persists the trusted global opt-in kit feature list
// in ~/.oval/settings.json. It never automatically deletes or recreates the running sandbox;
// users explicitly recreate via `/sandbox reset` or `oval --reset-sandbox`.
func (e *Engine) SetSandboxFeatures(features []string) error {
	seen := make(map[string]struct{}, len(features))
	normalized := make([]string, 0, len(features))
	for _, raw := range features {
		name := strings.ToLower(strings.TrimSpace(raw))
		if name == "" {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		if _, ok := sandbox.LookupFeature(name); !ok {
			return fmt.Errorf("unknown sandbox feature %q", name)
		}
		seen[name] = struct{}{}
		normalized = append(normalized, name)
	}
	settings, err := config.LoadGlobalSettings(e.cfg.GlobalDir)
	if err != nil {
		return err
	}
	settings.Sandbox.Features = normalized
	if _, err := config.SaveGlobalSettings(e.cfg.GlobalDir, settings); err != nil {
		return err
	}
	e.mu.Lock()
	e.cfg.Settings.Sandbox.Features = normalized
	e.mu.Unlock()
	return nil
}

// SetUITheme persists the user's preferred TUI theme name in global ~/.oval/settings.json.
func (e *Engine) SetUITheme(themeName string) error {
	name := strings.TrimSpace(themeName)
	if name == "" {
		name = config.DefaultThemeName
	}
	settings, err := config.LoadGlobalSettings(e.cfg.GlobalDir)
	if err != nil {
		return err
	}
	settings.UI.Theme = name
	if _, err := config.SaveGlobalSettings(e.cfg.GlobalDir, settings); err != nil {
		return err
	}
	e.mu.Lock()
	e.cfg.Settings.UI.Theme = name
	e.mu.Unlock()
	return nil
}

// SetSandboxLifecycle persists sandbox.lifecycle ("persist" or "ephemeral") and applies it
// immediately to the current session's shutdown behavior.
func (e *Engine) SetSandboxLifecycle(lifecycle string) error {
	switch lifecycle {
	case config.LifecyclePersist, config.LifecycleEphemeral:
	default:
		return fmt.Errorf("invalid sandbox lifecycle %q (expected persist or ephemeral)", lifecycle)
	}
	settings, err := config.LoadGlobalSettings(e.cfg.GlobalDir)
	if err != nil {
		return err
	}
	settings.Sandbox.Lifecycle = lifecycle
	if _, err := config.SaveGlobalSettings(e.cfg.GlobalDir, settings); err != nil {
		return err
	}
	e.mu.Lock()
	e.cfg.Settings.Sandbox.Lifecycle = lifecycle
	e.ephemeral = lifecycle == config.LifecycleEphemeral
	e.mu.Unlock()
	return nil
}

func (e *Engine) saveDefaults(saveModel, saveThinking bool) (string, error) {
	e.mu.Lock()
	profileName := e.activeModel
	activeProf := e.provider.Profile()
	thinking := e.activeThinking
	e.mu.Unlock()

	settings, err := config.LoadGlobalSettings(e.cfg.GlobalDir)
	if err != nil {
		return "", err
	}
	if settings.Models == nil {
		settings.Models = make(map[string]config.ModelProfile)
	}

	stored, exists := settings.Models[profileName]
	if !exists {
		stored = activeProf
	}
	if saveModel {
		stored.Model = activeProf.Model
		settings.DefaultModel = profileName
	}
	if saveThinking {
		stored.Thinking = thinking
	}
	settings.Models[profileName] = stored

	path, err := config.SaveGlobalSettings(e.cfg.GlobalDir, settings)
	if err != nil {
		return "", err
	}

	// Keep in-memory resolved config synchronized with saved defaults.
	e.mu.Lock()
	if saveModel {
		e.cfg.Settings.DefaultModel = profileName
	}
	if cur, ok := e.cfg.Settings.Models[profileName]; ok {
		if saveModel {
			cur.Model = activeProf.Model
		}
		if saveThinking {
			cur.Thinking = thinking
		}
		e.cfg.Settings.Models[profileName] = cur
	}
	e.mu.Unlock()

	var msg string
	switch {
	case saveModel && saveThinking:
		msg = fmt.Sprintf("Saved default model (%s / %s) and effort (%s) to %s", profileName, activeProf.Model, thinking, path)
	case saveModel:
		msg = fmt.Sprintf("Saved default model (%s / %s) to %s", profileName, activeProf.Model, path)
	default:
		msg = fmt.Sprintf("Saved default effort (%s) on profile %s to %s", thinking, profileName, path)
	}
	e.emit(InfoEvent{Message: msg})
	return path, nil
}

// DiscoverAllModels queries all configured model profiles (cloud APIs + local inference servers)
// concurrently and returns a unified selectable catalog.
func (e *Engine) DiscoverAllModels(ctx context.Context) (*ModelCatalog, error) {
	e.mu.Lock()
	activeProfile := e.activeModel
	activeModelID := e.provider.Profile().Model
	defaultProfile := e.cfg.Settings.DefaultModel
	names := e.cfg.ModelNames()
	profiles := make(map[string]config.ModelProfile, len(names))
	for _, n := range names {
		if p, ok := e.cfg.Model(n); ok {
			profiles[n] = p
		}
	}
	e.mu.Unlock()

	type probeOut struct {
		status  ProviderProbeStatus
		entries []ModelCatalogEntry
	}

	results := make([]probeOut, len(names))
	var wg sync.WaitGroup

	for i, name := range names {
		prof := profiles[name]
		wg.Add(1)
		go func(idx int, profName string, p config.ModelProfile) {
			defer wg.Done()

			st := ProviderProbeStatus{
				ProfileName: profName,
				Dialect:     p.Dialect,
				BaseURL:     p.BaseURL,
			}

			seen := map[string]int{}
			var list []ModelCatalogEntry

			addEntry := func(modelID string, ctxWin int, isCfg bool) {
				modelID = strings.TrimSpace(modelID)
				if modelID == "" {
					return
				}
				if pos, dup := seen[modelID]; dup {
					if list[pos].ContextWindow == 0 && ctxWin > 0 {
						list[pos].ContextWindow = ctxWin
					}
					if isCfg {
						list[pos].IsConfigured = true
					}
					return
				}
				seen[modelID] = len(list)
				list = append(list, ModelCatalogEntry{
					ProfileName:   profName,
					Dialect:       p.Dialect,
					ModelID:       modelID,
					ContextWindow: ctxWin,
					IsConfigured:  isCfg,
					IsActive:      profName == activeProfile && modelID == activeModelID,
					IsDefault:     profName == defaultProfile && isCfg,
				})
			}

			// Always include the profile's configured model so it is selectable even offline.
			addEntry(p.Model, p.EffectiveContextWindow(), true)
			// Also include active session model if it differs from profile's configured default.
			if profName == activeProfile && activeModelID != "" && activeModelID != p.Model {
				addEntry(activeModelID, p.EffectiveContextWindow(), false)
			}

			// Probe live endpoint when supported and credentials/public access permit.
			if shouldProbeProfile(p) {
				prov, err := e.llmFactory(profName, p)
				if err == nil {
					if disc, ok := prov.(llm.ModelDiscoverer); ok {
						pCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
						models, derr := disc.ListModels(pCtx)
						cancel()
						if derr == nil {
							st.Reachable = true
							st.ModelCount = len(models)
							for _, m := range models {
								addEntry(m.ID, m.ContextWindow, false)
							}
						} else {
							st.Err = compactProbeErr(derr)
						}
					} else if p.ResolveAPIKey() != "" {
						st.Reachable = true
						st.ModelCount = 1
					}
				}
			} else if p.ConfiguredEnvVar() != "" && p.ResolveAPIKey() == "" {
				st.Err = "no key"
			}

			results[idx] = probeOut{status: st, entries: list}
		}(i, name, prof)
	}
	wg.Wait()

	cat := &ModelCatalog{
		Providers: make([]ProviderProbeStatus, 0, len(results)),
	}
	for _, r := range results {
		cat.Providers = append(cat.Providers, r.status)
		cat.Entries = append(cat.Entries, r.entries...)
	}

	e.mu.Lock()
	for _, ent := range cat.Entries {
		if ent.ContextWindow > 0 {
			e.modelCtxCache[ent.ProfileName+":"+ent.ModelID] = ent.ContextWindow
		}
	}
	e.mu.Unlock()

	// Sort: active first, then saved default, then configured profile models, then alphabetical by profile & model ID.
	slices.SortStableFunc(cat.Entries, func(a, b ModelCatalogEntry) int {
		rank := func(x ModelCatalogEntry) int {
			switch {
			case x.IsActive:
				return 0
			case x.IsDefault:
				return 1
			case x.IsConfigured:
				return 2
			default:
				return 3
			}
		}
		if ra, rb := rank(a), rank(b); ra != rb {
			return ra - rb
		}
		if a.ProfileName != b.ProfileName {
			return strings.Compare(a.ProfileName, b.ProfileName)
		}
		return strings.Compare(a.ModelID, b.ModelID)
	})

	return cat, nil
}

func shouldProbeProfile(p config.ModelProfile) bool {
	if p.Dialect == config.DialectOllama {
		return true
	}
	if p.Dialect != config.DialectOpenAICompat {
		return false
	}
	// Public OpenRouter model catalog works even without an API key, as do local HTTP servers (oMLX, llama.cpp, vLLM, LM Studio).
	lower := strings.ToLower(p.BaseURL)
	if strings.Contains(lower, "openrouter.ai") || strings.HasPrefix(lower, "http://") {
		return true
	}
	return p.ResolveAPIKey() != ""
}

func compactProbeErr(err error) string {
	s := err.Error()
	switch {
	case strings.Contains(s, "connection refused"):
		return "offline"
	case strings.Contains(s, "DeadlineExceeded"), strings.Contains(s, "timeout"):
		return "timeout"
	case strings.Contains(s, "HTTP 401"), strings.Contains(s, "HTTP 403"):
		return "auth error"
	default:
		if len(s) > 36 {
			return s[:33] + "..."
		}
		return s
	}
}

// SetThinking updates the active model thinking/effort level (auto, off, low, medium, high, max).
func (e *Engine) SetThinking(level string) error {
	norm, err := config.NormalizeThinkingLevel(level)
	if err != nil {
		return err
	}
	e.mu.Lock()
	if e.turnActive {
		e.mu.Unlock()
		return ErrTurnInProgress
	}
	e.activeThinking = norm
	e.mu.Unlock()

	e.emit(ThinkingChangedEvent{Level: norm})
	return nil
}

// Thinking returns the active thinking/effort level.
func (e *Engine) Thinking() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.activeThinking
}

// SwitchAgent changes the active agent persona from .oval/agents.json.
func (e *Engine) SwitchAgent(agentName string) error {
	agentName = strings.TrimSpace(agentName)
	agentCfg, ok := e.cfg.Agent(agentName)
	if !ok {
		return fmt.Errorf("unknown agent %q (available: %s)", agentName, strings.Join(e.cfg.AgentNames(), ", "))
	}

	e.mu.Lock()
	if e.turnActive {
		e.mu.Unlock()
		return ErrTurnInProgress
	}
	e.activeAgent = agentName
	e.mu.Unlock()

	e.emit(AgentSwitchedEvent{
		AgentName:   agentName,
		Description: agentCfg.Description,
	})

	if agentCfg.Model != "" {
		if _, exists := e.cfg.Model(agentCfg.Model); exists {
			_ = e.SwitchModel(agentCfg.Model)
		}
	}
	return nil
}

// ListModels returns configured model profiles and (if supported by the active provider)
// dynamically discovered models (such as Ollama /api/tags).
func (e *Engine) ListModels(ctx context.Context) (configured []string, discovered []llm.ModelInfo, err error) {
	configured = e.cfg.ModelNames()
	e.mu.Lock()
	prov := e.provider
	e.mu.Unlock()

	if disc, ok := prov.(llm.ModelDiscoverer); ok {
		dCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		discovered, err = disc.ListModels(dCtx)
	}
	return configured, discovered, err
}

// CompactHistory summarizes older conversation turns via the active LLM and writes a compaction
// checkpoint to the JSONL session store.
func (e *Engine) CompactHistory(ctx context.Context) error {
	e.mu.Lock()
	if !e.started {
		e.mu.Unlock()
		return ErrNotStarted
	}
	if e.turnActive {
		e.mu.Unlock()
		return ErrTurnInProgress
	}
	e.mu.Unlock()

	return e.compactHistory(ctx, false, 0, 0)
}

func (e *Engine) compactHistory(ctx context.Context, auto bool, triggerPct, thresholdPct int) error {
	e.mu.Lock()
	toSummarize, tail := chooseCompactionSplit(e.messages)
	if len(toSummarize) == 0 {
		e.mu.Unlock()
		if !auto {
			e.emit(InfoEvent{Message: "Conversation is already compact (fewer than 2 messages)."})
		}
		return nil
	}
	prov := e.provider
	store := e.store
	contextLimit := e.contextLimit
	if contextLimit == 0 {
		contextLimit = prov.Profile().EffectiveContextWindow()
	}
	contextUsed := e.contextUsed
	e.mu.Unlock()

	transcript := buildCompactionTranscript(toSummarize)
	maxTokens := compactionOutputBudget(contextLimit, contextUsed, compactionMaxTokens)
	summaryText, compUsage, stopReason, err := requestCompactionSummary(ctx, prov, transcript, maxTokens)
	if err != nil {
		return err
	}
	var totalCompUsage llm.Usage
	addCompactionUsage(&totalCompUsage, compUsage)
	if summaryText == "" {
		// Retry once with a larger budget when the context window permits it. This
		// covers both reported truncation and providers that return no stop reason.
		retryTokens := compactionOutputBudget(contextLimit, contextUsed, maxTokens*2)
		if retryTokens > maxTokens {
			var retryUsage *llm.Usage
			summaryText, retryUsage, stopReason, err = requestCompactionSummary(ctx, prov, transcript, retryTokens)
			addCompactionUsage(&totalCompUsage, retryUsage)
			if err != nil {
				return err
			}
		}
	}
	if totalCompUsage.PromptTokens > 0 || totalCompUsage.CompletionTokens > 0 || totalCompUsage.CostUSD > 0 {
		compUsage = &totalCompUsage
	}
	if summaryText == "" {
		if stopReason != "" {
			return fmt.Errorf("compaction produced an empty summary (stop_reason=%s)", stopReason)
		}
		return errors.New("compaction produced an empty summary")
	}

	compacted := append([]llm.Message{{
		Role:    llm.RoleUser,
		Content: "[Earlier conversation summary]\n" + summaryText,
	}}, tail...)

	if store != nil {
		_ = store.Append(session.Record{
			Type:             session.TypeCompaction,
			DroppedUntilLine: store.LineCount(),
			Summary:          summaryText,
		})
	}

	e.mu.Lock()
	e.messages = compacted
	e.contextUsed = estimateHistoryTokens(compacted)
	if compUsage != nil {
		e.totalInput += compUsage.PromptTokens
		e.totalOutput += compUsage.CompletionTokens
		e.totalCacheRead += compUsage.CacheReadTokens
		e.totalCacheWr += compUsage.CacheWriteTokens
		e.totalCostUSD += compUsage.CostUSD
	}
	used := e.contextUsed
	limit := e.contextLimit
	totIn, totOut, totCR, totCW, totCost := e.totalInput, e.totalOutput, e.totalCacheRead, e.totalCacheWr, e.totalCostUSD
	e.mu.Unlock()

	e.emit(CompactionEvent{
		DroppedCount:     len(toSummarize),
		Summary:          summaryText,
		Auto:             auto,
		TriggerPercent:   triggerPct,
		ThresholdPercent: thresholdPct,
	})
	e.emit(UsageUpdatedEvent{
		TotalInputTokens:  totIn,
		TotalOutputTokens: totOut,
		TotalCacheRead:    totCR,
		TotalCacheWrite:   totCW,
		TotalCostUSD:      totCost,
		ContextUsed:       used,
		ContextLimit:      limit,
		Estimated:         true,
	})
	return nil
}

func buildCompactionTranscript(msgs []llm.Message) string {
	var transcript strings.Builder
	for _, m := range msgs {
		fmt.Fprintf(&transcript, "[%s] %s\n", m.Role, m.Content)
		for _, tc := range m.ToolCalls {
			fmt.Fprintf(&transcript, "[tool_call] %s %s\n", tc.Name, strings.TrimSpace(string(tc.Arguments)))
		}
	}
	return transcript.String()
}

func requestCompactionSummary(ctx context.Context, prov llm.Provider, transcript string, maxTokens int) (summary string, usage *llm.Usage, stopReason string, err error) {
	evCh, err := prov.Stream(ctx, llm.ChatRequest{
		Model: prov.Profile().Model,
		SystemPrompt: "Summarize the following software engineering session concisely. Preserve key decisions, edited file paths, test results, and open tasks. " +
			"Return only the summary as visible text. Do not use tools or reasoning.",
		Messages:  []llm.Message{{Role: llm.RoleUser, Content: transcript}},
		MaxTokens: maxTokens,
		Thinking:  config.ThinkingOff,
	})
	if err != nil {
		return "", nil, "", fmt.Errorf("compaction request failed: %w", err)
	}

	var text strings.Builder
	for ev := range evCh {
		switch ev.Type {
		case llm.EventTextDelta:
			text.WriteString(ev.Text)
		case llm.EventUsage:
			usage = ev.Usage
		case llm.EventDone:
			stopReason = ev.StopReason
		case llm.EventError:
			return "", usage, stopReason, fmt.Errorf("compaction stream error: %w", ev.Err)
		}
	}
	return strings.TrimSpace(text.String()), usage, stopReason, nil
}

func addCompactionUsage(total *llm.Usage, usage *llm.Usage) {
	if usage == nil {
		return
	}
	total.PromptTokens += usage.PromptTokens
	total.CompletionTokens += usage.CompletionTokens
	total.CacheReadTokens += usage.CacheReadTokens
	total.CacheWriteTokens += usage.CacheWriteTokens
	total.CostUSD += usage.CostUSD
}

func compactionOutputBudget(contextLimit, contextUsed, requested int) int {
	if requested <= 0 {
		return 0
	}
	if contextLimit <= 0 {
		return requested
	}
	remaining := contextLimit - contextUsed - compactionContextReserve
	if remaining < 1 {
		remaining = 1
	}
	return min(requested, remaining)
}

// chooseCompactionSplit partitions messages into (toSummarize, tail) without ever leaving an
// orphaned RoleTool message at the start of tail (which Anthropic/OpenAI reject with HTTP 400),
// and ensures heavy tool-call turns actually reclaim context space.
func chooseCompactionSplit(msgs []llm.Message) (toSummarize, tail []llm.Message) {
	if len(msgs) < 2 {
		return nil, nil
	}

	// Prefer keeping the most recent user+assistant exchange intact only when it is a plain
	// (no tool-call) exchange and represents a minority of the conversation tokens.
	lastUser := -1
	for i := len(msgs) - 1; i > 0; i-- {
		if msgs[i].Role == llm.RoleUser {
			lastUser = i
			break
		}
	}

	splitIdx := len(msgs)
	canKeepLastUserTurn := false
	if lastUser > 0 && len(msgs)-lastUser == 2 &&
		msgs[lastUser+1].Role == llm.RoleAssistant && len(msgs[lastUser+1].ToolCalls) == 0 {
		totalToks := estimateHistoryTokens(msgs)
		tailToks := estimateHistoryTokens(msgs[lastUser:])
		if totalToks == 0 || tailToks*2 <= totalToks {
			canKeepLastUserTurn = true
		}
	}

	switch {
	case canKeepLastUserTurn:
		splitIdx = lastUser
	case len(msgs) >= 3 && msgs[len(msgs)-1].Role == llm.RoleAssistant && len(msgs[len(msgs)-1].ToolCalls) == 0:
		// Preserve the final assistant response right after the [Earlier conversation summary] user message.
		splitIdx = len(msgs) - 1
	}

	toSummarize = make([]llm.Message, splitIdx)
	copy(toSummarize, msgs[:splitIdx])
	if splitIdx < len(msgs) {
		tail = make([]llm.Message, len(msgs)-splitIdx)
		copy(tail, msgs[splitIdx:])
	}
	return toSummarize, tail
}

func (e *Engine) maybeAutoCompact(ctx context.Context, used, limit int) bool {
	if ctx.Err() != nil || limit <= 0 {
		return false
	}
	e.mu.Lock()
	threshold := e.cfg.Settings.Sessions.AutoCompactPercent
	e.mu.Unlock()
	if threshold <= 0 {
		return false
	}
	ctxPct := (used * 100) / limit
	if ctxPct < threshold {
		return false
	}
	e.emit(InfoEvent{
		Message: fmt.Sprintf("Context reached %d%% (%d / %d tokens, auto-compact limit %d%%) — auto-compacting conversation...", ctxPct, used, limit, threshold),
	})
	if err := e.compactHistory(ctx, true, ctxPct, threshold); err != nil {
		if !errors.Is(ctx.Err(), context.Canceled) {
			e.emit(WarningEvent{
				Code:    "auto_compact_failed",
				Message: fmt.Sprintf("Auto-compaction failed: %v", err),
			})
		}
		return false
	}
	return true
}

// ResetSandbox deletes and recreates the workspace microVM.
func (e *Engine) ResetSandbox(ctx context.Context) error {
	e.mu.Lock()
	if e.turnActive {
		e.mu.Unlock()
		return ErrTurnInProgress
	}
	previous := e.sbx
	e.mu.Unlock()

	e.emit(SandboxStatusEvent{State: "resetting", Message: "Recreating workspace sandbox..."})
	spec, err := e.sandboxSpec(true)
	if err != nil {
		return fmt.Errorf("prepare sandbox spec for reset: %w", err)
	}
	inst, err := e.sbxProv.Reset(ctx, spec)
	if err != nil {
		resetErr := fmt.Errorf("reset sandbox: %w", err)
		e.markResetFailed(ctx, previous, resetErr)
		return resetErr
	}
	netSum, netErr := inst.NetworkPolicy(ctx)
	netMode := sandbox.ResolveNetworkMode(netSum, netErr, e.cfg.Settings.Sandbox.Network.DefaultPolicy)

	e.mu.Lock()
	e.sbx = inst
	e.sbxErr = nil
	store := e.store
	e.mu.Unlock()

	if store != nil {
		_ = store.Append(session.Record{
			Type:        session.TypeSandboxEvent,
			SandboxName: inst.DisplayName(),
			State:       inst.Status(),
			Detail:      "reset",
		})
	}

	e.emit(SandboxStatusEvent{
		State:       inst.Status(),
		SandboxID:   inst.ID(),
		DisplayName: inst.DisplayName(),
		NetworkMode: netMode,
		Message:     "Sandbox recreated cleanly.",
	})
	e.emitWarmHint(e.cfg.WorkspaceDir)
	return nil
}

// markResetFailed prevents a deleted VM's cached SDK handle from remaining
// active after a failed reset. If inventory cannot be read, fail closed by
// marking the handle unavailable rather than risking operations on a stale ID.
func (e *Engine) markResetFailed(ctx context.Context, previous sandbox.Instance, resetErr error) {
	present := false
	if previous != nil {
		listCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		descriptors, err := e.sbxProv.List(listCtx)
		cancel()
		if err == nil {
			previousID := previous.ID()
			previousName := previous.DisplayName()
			for _, descriptor := range descriptors {
				if previousID != "" && descriptor.ID != "" {
					if descriptor.ID == previousID {
						present = true
						break
					}
					continue
				}
				if descriptor.DisplayName == previousName {
					present = true
					break
				}
			}
		}
	}

	e.mu.Lock()
	if !present {
		e.sbx = nil
		e.sbxErr = resetErr
	}
	e.mu.Unlock()
	if !present {
		e.emit(SandboxStatusEvent{State: "unavailable", Message: resetErr.Error()})
	}
}

// emitWarmHint emits a passive 1-line hint after fresh sandbox recreation when
// supported dependency manifests exist in workspaceDir (never opens network access).
func (e *Engine) emitWarmHint(workspaceDir string) {
	plans, err := sandbox.DetectWarmPlans(workspaceDir, "auto")
	if err != nil || len(plans) == 0 {
		return
	}
	manifests := make([]string, 0, len(plans))
	for _, p := range plans {
		manifests = append(manifests, p.Manifest)
	}
	e.emit(InfoEvent{
		Message: fmt.Sprintf("Detected %s — run `/sandbox warm` to cache dependencies for offline builds.", strings.Join(manifests, ", ")),
	})
}

// WarmSandbox temporarily allows curated official package registries for the
// detected workspace manifests, downloads dependencies into the persistent VM,
// and unconditionally revokes the temporary rules back to deny-all.
func (e *Engine) WarmSandbox(ctx context.Context, ecosystem string) (*sandbox.WarmResult, error) {
	e.mu.Lock()
	if !e.started {
		e.mu.Unlock()
		return nil, ErrNotStarted
	}
	if e.turnActive {
		e.mu.Unlock()
		return nil, ErrTurnInProgress
	}
	inst := e.sbx
	wsDir := e.cfg.WorkspaceDir
	store := e.store
	e.mu.Unlock()

	if inst == nil {
		return nil, errors.New("sandbox is unavailable; run `/sandbox reset` first")
	}
	res, err := sandbox.WarmDependencies(ctx, inst, wsDir, ecosystem)
	if err != nil {
		return nil, err
	}
	if store != nil {
		_ = store.Append(session.Record{
			Type:        session.TypeSandboxEvent,
			SandboxName: inst.DisplayName(),
			State:       inst.Status(),
			Detail:      fmt.Sprintf("warm hosts=[%s] revoked=%v", strings.Join(res.TemporaryHosts, ","), res.Revoked),
		})
	}
	return res, nil
}

// RestartSandboxDaemon restarts the host's local sbx daemon and re-ensures the
// active workspace sandbox. It is intentionally a human-only Engine method,
// never an agent-callable tool. Daemon restart stops all local sandboxes.
func (e *Engine) RestartSandboxDaemon(ctx context.Context) error {
	e.mu.Lock()
	if !e.started {
		e.mu.Unlock()
		return ErrNotStarted
	}
	if e.turnActive {
		e.mu.Unlock()
		return ErrTurnInProgress
	}
	e.mu.Unlock()

	spec, err := e.sandboxSpec(false)
	if err != nil {
		return fmt.Errorf("prepare sandbox spec for daemon recovery: %w", err)
	}
	e.emit(SandboxStatusEvent{State: "restarting", Message: "Restarting sbx daemon (all local sandboxes will stop)..."})
	if err := e.sbxProv.RestartDaemon(ctx); err != nil {
		return fmt.Errorf("restart sbx daemon: %w", err)
	}
	if _, err := e.reensureActiveSandbox(ctx, spec); err != nil {
		return fmt.Errorf("sbx daemon restarted, but the active workspace sandbox could not be restored: %w", err)
	}
	return nil
}

// reensureActiveSandbox replaces the active instance after a host daemon
// restart and records the new identity in the existing JSONL session.
func (e *Engine) reensureActiveSandbox(ctx context.Context, spec sandbox.Spec) (sandbox.Instance, error) {
	inst, err := e.sbxProv.EnsureWithRetry(ctx, spec)
	if err != nil {
		return nil, err
	}
	netSum, netErr := inst.NetworkPolicy(ctx)

	e.mu.Lock()
	e.sbx = inst
	e.sbxErr = nil
	store := e.store
	configuredNet := e.cfg.Settings.Sandbox.Network.DefaultPolicy
	e.mu.Unlock()
	netMode := sandbox.ResolveNetworkMode(netSum, netErr, configuredNet)
	if store != nil {
		_ = store.Append(session.Record{
			Type:        session.TypeSandboxEvent,
			SandboxName: inst.DisplayName(),
			State:       inst.Status(),
			Detail:      "sbx daemon restart recovery",
		})
	}
	e.emit(SandboxStatusEvent{
		State:       inst.Status(),
		SandboxID:   inst.ID(),
		DisplayName: inst.DisplayName(),
		NetworkMode: netMode,
		Message:     "Workspace sandbox restored after sbx daemon restart.",
	})
	return inst, nil
}

// StopSandbox stops the running sandbox microVM without deleting it.
func (e *Engine) StopSandbox(ctx context.Context) error {
	e.mu.Lock()
	if e.turnActive {
		e.mu.Unlock()
		return ErrTurnInProgress
	}
	started := e.started
	inst := e.sbx
	e.mu.Unlock()
	if !started {
		return ErrNotStarted
	}
	if inst == nil {
		return errors.New("sandbox is not running (unavailable)")
	}
	if err := inst.Stop(ctx); err != nil {
		return err
	}
	e.emit(SandboxStatusEvent{
		State:       "stopped",
		SandboxID:   inst.ID(),
		DisplayName: inst.DisplayName(),
		Message:     "Sandbox stopped (files and tool caches preserved).",
	})
	return nil
}

// SandboxStatus returns live status details for the workspace sandbox.
func (e *Engine) SandboxStatus(ctx context.Context) (SandboxStatusEvent, error) {
	e.mu.Lock()
	started := e.started
	inst := e.sbx
	sbxErr := e.sbxErr
	configuredNet := e.cfg.Settings.Sandbox.Network.DefaultPolicy
	e.mu.Unlock()
	if !started {
		return SandboxStatusEvent{}, ErrNotStarted
	}
	if inst == nil {
		msg := "sandbox is unavailable (chat-only mode)"
		if sbxErr != nil {
			msg = sbxErr.Error()
		}
		return SandboxStatusEvent{
			State:       "unavailable",
			NetworkMode: "unavailable",
			Message:     msg,
		}, nil
	}
	netSum, netErr := inst.NetworkPolicy(ctx)
	return SandboxStatusEvent{
		State:       inst.Status(),
		SandboxID:   inst.ID(),
		DisplayName: inst.DisplayName(),
		NetworkMode: sandbox.ResolveNetworkMode(netSum, netErr, configuredNet),
	}, nil
}

// ClearHistory starts a fresh JSONL session while keeping the sandbox running.
func (e *Engine) ClearHistory() error {
	e.mu.Lock()
	if !e.started {
		e.mu.Unlock()
		return ErrNotStarted
	}
	if e.turnActive {
		e.mu.Unlock()
		return ErrTurnInProgress
	}
	oldStore := e.store
	inst := e.sbx
	model := e.activeModel
	agent := e.activeAgent
	e.mu.Unlock()

	sbxName := ""
	if inst != nil {
		sbxName = inst.DisplayName()
	}
	newStore, err := session.New(e.cfg.GlobalDir, e.cfg.WorkspaceDir, session.Meta{
		Workspace:   e.cfg.WorkspaceDir,
		Mode:        string(e.sbxMode),
		Model:       model,
		Agent:       agent,
		SandboxName: sbxName,
	})
	if err != nil {
		return err
	}
	if oldStore != nil {
		_ = oldStore.Close()
	}

	e.mu.Lock()
	e.store = newStore
	e.messages = nil
	e.contextUsed = 0
	e.totalInput = 0
	e.totalOutput = 0
	e.totalCacheRead = 0
	e.totalCacheWr = 0
	e.totalCostUSD = 0
	limit := e.contextLimit
	e.mu.Unlock()

	e.emit(UsageUpdatedEvent{ContextUsed: 0, ContextLimit: limit})
	e.emit(InfoEvent{Message: fmt.Sprintf("Started fresh session %s (%s)", newStore.ID(), newStore.Path())})
	return nil
}

// SessionInfo returns the current session ID, JSONL file path, and message count.
func (e *Engine) SessionInfo() (id, path string, messageCount int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.store != nil {
		id = e.store.ID()
		path = e.store.Path()
	}
	return id, path, len(e.messages)
}

// ListSessions returns saved JSONL sessions for the active workspace sorted newest-first.
func (e *Engine) ListSessions() ([]session.Summary, error) {
	return session.List(e.cfg.GlobalDir, e.cfg.WorkspaceDir)
}

// SwitchSession swaps the active JSONL session in place (keeping the running sandbox warm),
// replaying its messages and cumulative token/cost totals.
func (e *Engine) SwitchSession(path string) error {
	e.mu.Lock()
	if !e.started {
		e.mu.Unlock()
		return ErrNotStarted
	}
	if e.turnActive {
		e.mu.Unlock()
		return ErrTurnInProgress
	}
	oldStore := e.store
	if oldStore != nil && oldStore.Path() == path {
		e.mu.Unlock()
		e.emit(InfoEvent{Message: "Already on session " + oldStore.ID()})
		return nil
	}
	ctxLimit := e.contextLimit
	e.mu.Unlock()

	newStore, records, err := session.Open(path)
	if err != nil {
		return fmt.Errorf("open session: %w", err)
	}

	replayedMsgs, items := replayRecords(records)
	totals := session.ReplayTotals(records)
	ctxUsed := estimateHistoryTokens(replayedMsgs)

	if oldStore != nil {
		_ = oldStore.Close()
	}

	e.mu.Lock()
	e.store = newStore
	e.messages = replayedMsgs
	e.contextUsed = ctxUsed
	e.totalInput = totals.InputTokens
	e.totalOutput = totals.OutputTokens
	e.totalCacheRead = totals.CacheReadTokens
	e.totalCacheWr = totals.CacheWriteTokens
	e.totalCostUSD = totals.CostUSD
	e.mu.Unlock()

	e.emit(SessionSwitchedEvent{
		SessionID:    newStore.ID(),
		SessionPath:  newStore.Path(),
		Messages:     items,
		Totals:       totals,
		ContextUsed:  ctxUsed,
		ContextLimit: ctxLimit,
	})
	return nil
}

// WorkspaceStats returns cumulative token/cost stats across all sessions in this project workspace.
func (e *Engine) WorkspaceStats() (*session.StatsReport, error) {
	return session.ComputeWorkspaceStats(e.cfg.GlobalDir, e.cfg.WorkspaceDir)
}

// GlobalStats returns cumulative token/cost stats across all workspaces, sandboxes, and models.
func (e *Engine) GlobalStats() (*session.StatsReport, error) {
	return session.ComputeGlobalStats(e.cfg.GlobalDir)
}

// Shutdown cancels active work, cleans up approved repo sandboxes, closes the
// session store, and closes the event stream.
func (e *Engine) Shutdown(ctx context.Context) error {
	// Repo cleanup lives in exit.go; event ownership remains here so the
	// asynchronous UI pump is never closed underneath an active sender.
	err := e.shutdown(ctx)
	var errs []error
	if err != nil {
		errs = append(errs, err)
	}
	e.closeEvt.Do(func() {
		e.eventMu.Lock()
		e.eventClosed = true
		pumpOn := e.eventPumpOn
		done := e.eventDone
		e.eventMu.Unlock()

		// Wake an idle pump before waiting for it. The pump owns eventDone and closes it
		// exactly once; eventStop also unblocks a pump waiting on a full events channel.
		close(e.eventStop)
		e.eventMu.Lock()
		e.eventWakeGen++
		e.eventMu.Unlock()
		select {
		case e.eventWake <- struct{}{}:
		default:
		}
		if pumpOn {
			select {
			case <-done:
			case <-ctx.Done():
				// The pump still owns events and closes it after observing eventStop.
				// Do not close the channel underneath it or block past the caller's deadline.
				errs = append(errs, ctx.Err())
			}
		} else {
			close(e.events)
		}
	})
	return errors.Join(errs...)
}

func (e *Engine) runTurn(ctx context.Context, turnID int, userText string, done chan struct{}) {
	defer func() {
		e.mu.Lock()
		e.turnActive = false
		e.cancelTurn = nil
		e.turnDone = nil
		e.mu.Unlock()
		close(done)
	}()

	e.emit(TurnStartedEvent{TurnID: turnID})

	userMsg := llm.Message{Role: llm.RoleUser, Content: userText}
	e.mu.Lock()
	e.messages = append(e.messages, userMsg)
	store := e.store
	e.mu.Unlock()

	if store != nil {
		_ = store.Append(session.Record{
			Type:    session.TypeMessage,
			Role:    string(llm.RoleUser),
			Content: userText,
		})
	}

	for step := 0; e.opts.MaxStepsPerTurn == 0 || step < e.opts.MaxStepsPerTurn; step++ {
		if ctx.Err() != nil {
			e.emit(TurnFinishedEvent{TurnID: turnID, StopReason: "cancelled"})
			return
		}

		e.mu.Lock()
		prov := e.provider
		thinking := e.activeThinking
		msgs := make([]llm.Message, len(e.messages))
		copy(msgs, e.messages)
		sysPrompt := e.buildSystemPromptLocked()
		inst := e.sbx
		e.mu.Unlock()

		toolDefs := e.registry.DefinitionsFor(inst != nil)

		evCh, err := prov.Stream(ctx, llm.ChatRequest{
			Model:        prov.Profile().Model,
			SystemPrompt: sysPrompt,
			Messages:     msgs,
			Tools:        toolDefs,
			MaxTokens:    prov.Profile().MaxTokens, // 0 = omit on OpenAI-compat/OpenRouter/Ollama; Anthropic falls back to EffectiveMaxTokens()
			Thinking:     thinking,
		})
		if err != nil {
			if errors.Is(ctx.Err(), context.Canceled) {
				e.emit(TurnFinishedEvent{TurnID: turnID, StopReason: "cancelled"})
				return
			}
			e.recordError(err.Error())
			e.emit(ErrorEvent{Message: err.Error()})
			e.emit(TurnFinishedEvent{TurnID: turnID, StopReason: "error"})
			return
		}

		var (
			textBuf     strings.Builder
			thinkingBuf strings.Builder
			toolCalls   []llm.ToolCall
			usage       *llm.Usage
			stopReason  string
			streamErr   error
		)

		for ev := range evCh {
			switch ev.Type {
			case llm.EventThinkingDelta:
				thinkingBuf.WriteString(ev.Thinking)
				e.emit(ThinkingDeltaEvent{Text: ev.Thinking})
			case llm.EventTextDelta:
				textBuf.WriteString(ev.Text)
				e.emit(TextDeltaEvent{Text: ev.Text})
			case llm.EventToolCall:
				if ev.ToolCall != nil {
					toolCalls = append(toolCalls, *ev.ToolCall)
				}
			case llm.EventUsage:
				usage = ev.Usage
			case llm.EventDone:
				stopReason = ev.StopReason
			case llm.EventError:
				streamErr = ev.Err
			}
		}

		if streamErr != nil {
			if errors.Is(ctx.Err(), context.Canceled) {
				e.emit(TurnFinishedEvent{TurnID: turnID, StopReason: "cancelled"})
				return
			}
			e.recordError(streamErr.Error())
			e.emit(ErrorEvent{Message: streamErr.Error()})
			e.emit(TurnFinishedEvent{TurnID: turnID, StopReason: "error"})
			return
		}

		assistantMsg := llm.Message{
			Role:      llm.RoleAssistant,
			Content:   textBuf.String(),
			Thinking:  thinkingBuf.String(),
			ToolCalls: toolCalls,
		}

		e.mu.Lock()
		e.messages = append(e.messages, assistantMsg)
		limit := e.contextLimit
		if limit == 0 {
			limit = prov.Profile().EffectiveContextWindow()
		}
		var recUsage *session.UsageRecord
		if usage != nil && (usage.PromptTokens > 0 || usage.CompletionTokens > 0) {
			e.contextUsed = usage.PromptTokens + usage.CompletionTokens
			e.totalInput += usage.PromptTokens
			e.totalOutput += usage.CompletionTokens
			e.totalCacheRead += usage.CacheReadTokens
			e.totalCacheWr += usage.CacheWriteTokens
			e.totalCostUSD += usage.CostUSD
			recUsage = &session.UsageRecord{
				PromptTokens:     usage.PromptTokens,
				CompletionTokens: usage.CompletionTokens,
				CacheReadTokens:  usage.CacheReadTokens,
				CacheWriteTokens: usage.CacheWriteTokens,
				CostUSD:          usage.CostUSD,
				TTFTMs:           usage.TTFT.Milliseconds(),
				GenTPS:           usage.GenRate,
				PromptTPS:        usage.PromptEvalRate,
			}
		} else {
			estPrompt := estimateHistoryTokens(msgs) + llm.EstimateTokens(sysPrompt)
			estComp := llm.EstimateTokens(assistantMsg.Content) + llm.EstimateTokens(assistantMsg.Thinking)
			var ttft time.Duration
			var genTPS, promptTPS float64
			if usage != nil {
				ttft = usage.TTFT
				genTPS = usage.GenRate
				promptTPS = usage.PromptEvalRate
			}
			e.contextUsed = estPrompt + estComp
			e.totalInput += estPrompt
			e.totalOutput += estComp
			usage = &llm.Usage{
				PromptTokens:     estPrompt,
				CompletionTokens: estComp,
				TTFT:             ttft,
				GenRate:          genTPS,
				PromptEvalRate:   promptTPS,
				Estimated:        true,
			}
			recUsage = &session.UsageRecord{
				PromptTokens:     estPrompt,
				CompletionTokens: estComp,
				TTFTMs:           ttft.Milliseconds(),
				GenTPS:           genTPS,
				PromptTPS:        promptTPS,
				Estimated:        true,
			}
		}
		used := e.contextUsed
		totIn, totOut, totCR, totCW, totCost := e.totalInput, e.totalOutput, e.totalCacheRead, e.totalCacheWr, e.totalCostUSD
		e.mu.Unlock()

		if store != nil {
			var tcRecs []session.ToolCallRecord
			for _, tc := range toolCalls {
				tcRecs = append(tcRecs, session.ToolCallRecord{
					ID:        tc.ID,
					Name:      tc.Name,
					Arguments: tc.Arguments,
				})
			}
			e.mu.Lock()
			modelTag := e.activeModel + "/" + prov.Profile().Model
			e.mu.Unlock()
			_ = store.Append(session.Record{
				Type:      session.TypeMessage,
				Role:      string(llm.RoleAssistant),
				Model:     modelTag,
				Content:   assistantMsg.Content,
				Thinking:  assistantMsg.Thinking,
				ToolCalls: tcRecs,
				Usage:     recUsage,
			})
		}

		e.emit(UsageUpdatedEvent{
			PromptTokens:      usage.PromptTokens,
			CompletionTokens:  usage.CompletionTokens,
			CacheReadTokens:   usage.CacheReadTokens,
			CacheWriteTokens:  usage.CacheWriteTokens,
			CostUSD:           usage.CostUSD,
			TTFT:              usage.TTFT,
			PromptTPS:         usage.PromptEvalRate,
			GenTPS:            usage.GenRate,
			TotalInputTokens:  totIn,
			TotalOutputTokens: totOut,
			TotalCacheRead:    totCR,
			TotalCacheWrite:   totCW,
			TotalCostUSD:      totCost,
			ContextUsed:       used,
			ContextLimit:      limit,
			Estimated:         usage.Estimated,
		})
		e.mu.Lock()
		autoCompactPct := e.cfg.Settings.Sessions.AutoCompactPercent
		e.mu.Unlock()
		willAutoCompact := len(toolCalls) == 0 && autoCompactPct > 0 && limit > 0 && used*100/limit >= autoCompactPct

		if limit > 0 && used*100/limit >= 85 && !willAutoCompact {
			e.emit(WarningEvent{
				Code:    "context_high",
				Message: fmt.Sprintf("Context window is %d%% full (%d / %d tokens). Run /compact to summarize earlier turns.", used*100/limit, used, limit),
			})
		}

		if len(toolCalls) == 0 {
			e.emitStopReasonWarnings(stopReason, textBuf.Len(), thinkingBuf.Len(), usage)
			if willAutoCompact {
				e.maybeAutoCompact(ctx, used, limit)
			}
			e.refreshGitStatus(ctx)
			if stopReason == "" {
				stopReason = "stop"
			}
			e.emit(TurnFinishedEvent{TurnID: turnID, StopReason: stopReason})
			return
		}

		// Execute requested tools inside the sandbox (or allowlisted target).
		for _, tc := range toolCalls {
			if ctx.Err() != nil {
				e.emit(TurnFinishedEvent{TurnID: turnID, StopReason: "cancelled"})
				return
			}

			target := tools.TargetSandbox
			if registered, ok := e.registry.Get(tc.Name); ok && registered.Target() != "" {
				target = registered.Target()
			}

			e.emit(ToolCallStartedEvent{
				CallID:      tc.ID,
				Name:        tc.Name,
				Target:      target,
				ArgsPreview: formatArgsPreview(tc.Arguments),
			})

			// Approval policy hook (MVP defaults to "auto"; ready for tiered/strict policies).
			if !e.checkApproval(ctx, tc, target) {
				deniedRes := tools.Result{
					Content: "tool execution rejected by user",
					IsError: true,
				}
				e.emit(ToolCallFinishedEvent{
					CallID:  tc.ID,
					Name:    tc.Name,
					Target:  target,
					IsError: true,
					Summary: deniedRes.Content,
				})
				e.appendToolResult(tc, target, deniedRes, 0)
				continue
			}

			start := time.Now()
			callID := tc.ID
			res, actualTarget := e.registry.Execute(ctx, tools.ExecEnv{
				Sandbox:        inst,
				SandboxMode:    e.sbxMode,
				WorkspaceDir:   e.cfg.WorkspaceDir,
				GlobalDir:      e.cfg.GlobalDir,
				MaxOutputBytes: e.cfg.Settings.Tools.MaxOutputBytes,
				DefaultTimeout: time.Duration(e.cfg.Settings.Tools.DefaultCommandTimeoutSeconds) * time.Second,
				OnOutput: func(stream string, chunk []byte) {
					e.emit(ToolOutputChunkEvent{
						CallID: callID,
						Stream: stream,
						Data:   string(chunk),
					})
				},
			}, tc.Name, tc.Arguments)
			dur := time.Since(start)

			e.emit(ToolCallFinishedEvent{
				CallID:    tc.ID,
				Name:      tc.Name,
				Target:    actualTarget,
				ExitCode:  res.ExitCode,
				Duration:  dur,
				Truncated: res.Truncated,
				IsError:   res.IsError,
				Summary:   summarizeToolResult(res.Content),
			})

			e.appendToolResult(tc, actualTarget, res, dur)
			if strings.HasPrefix(tc.Name, "git_") && !res.IsError {
				if tc.Name == "git_branch_switch" || tc.Name == "git_branch_create" || tc.Name == "git_branch_merge" {
					e.reloadRepoPromptsSilent()
				}
				e.refreshGitStatus(ctx)
			}
		}

		// Tool output can cross the threshold after the provider's usage report.
		// Check after the complete tool batch and before requesting the next LLM step.
		e.mu.Lock()
		used = e.contextUsed
		limit = e.contextLimit
		if limit == 0 {
			limit = prov.Profile().EffectiveContextWindow()
		}
		totIn, totOut, totCR, totCW, totCost = e.totalInput, e.totalOutput, e.totalCacheRead, e.totalCacheWr, e.totalCostUSD
		e.mu.Unlock()
		e.emit(UsageUpdatedEvent{
			TotalInputTokens:  totIn,
			TotalOutputTokens: totOut,
			TotalCacheRead:    totCR,
			TotalCacheWrite:   totCW,
			TotalCostUSD:      totCost,
			ContextUsed:       used,
			ContextLimit:      limit,
			Estimated:         true,
		})
		e.maybeAutoCompact(ctx, used, limit)
	}

	e.refreshGitStatus(ctx)
	e.emit(WarningEvent{
		Code:    "max_steps",
		Message: fmt.Sprintf("Stopped after reaching max tool steps per turn (%d).", e.opts.MaxStepsPerTurn),
	})
	e.emit(TurnFinishedEvent{TurnID: turnID, StopReason: "max_steps"})
}

func (e *Engine) emitStopReasonWarnings(stopReason string, textLen, thinkingLen int, usage *llm.Usage) {
	outTok := 0
	if usage != nil {
		outTok = usage.CompletionTokens
	}
	switch strings.ToLower(strings.TrimSpace(stopReason)) {
	case "length", "max_tokens":
		if textLen == 0 && thinkingLen > 0 {
			e.emit(WarningEvent{
				Code:    "output_truncated",
				Message: fmt.Sprintf("Response stopped mid-thinking at the max output token limit (%d tokens, stop_reason=%s) before emitting visible output. Lower /effort or unset/increase max_tokens in ~/.oval/settings.json.", outTok, stopReason),
			})
		} else {
			e.emit(WarningEvent{
				Code:    "output_truncated",
				Message: fmt.Sprintf("Response was truncated at the max output token limit (%d tokens, stop_reason=%s).", outTok, stopReason),
			})
		}
	case "content_filter":
		e.emit(WarningEvent{
			Code:    "content_filter",
			Message: "Response was stopped by the provider's content filter (finish_reason=content_filter).",
		})
	default:
		if textLen == 0 {
			reason := stopReason
			if reason == "" {
				reason = "stop"
			}
			if thinkingLen > 0 {
				e.emit(WarningEvent{
					Code:    "empty_response",
					Message: fmt.Sprintf("Model finished reasoning without emitting visible output (stop_reason=%s, %d output tokens).", reason, outTok),
				})
			} else {
				e.emit(WarningEvent{
					Code:    "empty_response",
					Message: fmt.Sprintf("Model returned an empty response (stop_reason=%s).", reason),
				})
			}
		}
	}
}

func (e *Engine) checkApproval(ctx context.Context, tc llm.ToolCall, target tools.ExecutionTarget) bool {
	registered, hasReg := e.registry.Get(tc.Name)

	// Determine whether approval is required by the tool itself (e.g. host-mediated git write tools)
	// or by the configured global approval_policy.
	needsApproval := false
	alwaysPrompt := false
	if hasReg {
		if aa, ok := registered.(tools.ApprovalAwareTool); ok && aa.NeedsApproval() {
			needsApproval = true
		}
		if pc, ok := registered.(tools.PerCallApprovalTool); ok && pc.AlwaysPrompt() {
			needsApproval = true
			alwaysPrompt = true
		}
	}
	policy := e.cfg.Settings.ApprovalPolicy
	switch policy {
	case config.ApprovalStrict:
		needsApproval = true
	case config.ApprovalTiered:
		if !hasReg || !registered.ReadOnly() || target != tools.TargetSandbox {
			needsApproval = true
		}
	}
	if !needsApproval {
		return true
	}

	// Protected-branch pushes also require per-call confirmation regardless of session/agent allowlists.
	if tc.Name == "git_push" {
		var args struct {
			Remote string `json:"remote"`
			Branch string `json:"branch"`
		}
		_ = json.Unmarshal(tc.Arguments, &args)
		if plan, err := git.PushPreview(ctx, e.cfg.WorkspaceDir, args.Remote, args.Branch); err == nil && plan.IsProtected {
			alwaysPrompt = true
		}
	}

	// Honor explicit per-session allows and trusted global agent approved_tools ONLY when
	// per-call confirmation is not mandatory.
	if !alwaysPrompt {
		e.mu.Lock()
		if e.sessionApproved[tc.Name] {
			e.mu.Unlock()
			return true
		}
		activeAgent := e.activeAgent
		e.mu.Unlock()
		if agentCfg, ok := e.cfg.Agent(activeAgent); ok && agentCfg.IsToolApproved(tc.Name) {
			return true
		}
	}

	reqEv := e.buildApprovalEvent(ctx, tc, target)
	reqEv.PerCallOnly = alwaysPrompt

	ch := make(chan ApprovalDecision, 1)
	e.mu.Lock()
	e.approvals[tc.ID] = ch
	e.mu.Unlock()

	e.emit(reqEv)

	select {
	case dec := <-ch:
		if dec == ApprovalAllowSession {
			if !alwaysPrompt {
				e.mu.Lock()
				e.sessionApproved[tc.Name] = true
				e.mu.Unlock()
			}
			return true
		}
		return dec == ApprovalApprove
	case <-ctx.Done():
		e.mu.Lock()
		delete(e.approvals, tc.ID)
		e.mu.Unlock()
		return false
	}
}

func (e *Engine) buildApprovalEvent(ctx context.Context, tc llm.ToolCall, target tools.ExecutionTarget) ApprovalRequestedEvent {
	ev := ApprovalRequestedEvent{
		ID:       tc.ID,
		Kind:     "tool_call",
		ToolName: tc.Name,
		Target:   target,
		Summary:  fmt.Sprintf("Run %s (%s): %s", tc.Name, target, formatArgsPreview(tc.Arguments)),
	}
	switch tc.Name {
	case "sandbox_warm":
		var args struct {
			Ecosystem string `json:"ecosystem"`
		}
		_ = json.Unmarshal(tc.Arguments, &args)
		if plans, err := sandbox.DetectWarmPlans(e.cfg.WorkspaceDir, args.Ecosystem); err == nil {
			summary, details := sandbox.FormatWarmApprovalPreview(plans)
			ev.Summary = summary
			ev.Warning = "Temporarily opens outbound registry access (revoked immediately after download). Inspect packages below before approving."
			ev.Diff = details
		}
	case "git_push":
		var args struct {
			Remote string `json:"remote"`
			Branch string `json:"branch"`
		}
		_ = json.Unmarshal(tc.Arguments, &args)
		if plan, err := git.PushPreview(ctx, e.cfg.WorkspaceDir, args.Remote, args.Branch); err == nil {
			ev.Summary = fmt.Sprintf("Host git push: %s -> %s/%s (%d commit(s))", plan.Branch, plan.Remote, plan.Branch, len(plan.Commits))
			if plan.IsProtected {
				ev.Warning = fmt.Sprintf("Pushing directly to protected branch %q!", plan.Branch)
			}
			var lines []string
			for _, c := range plan.Commits {
				lines = append(lines, fmt.Sprintf("%s  %s (%s)", c.ShortSHA, c.Subject, c.RelTime))
			}
			if len(lines) > 0 {
				ev.Diff = strings.Join(lines, "\n")
			}
		}
	case "git_commit":
		var args struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(tc.Arguments, &args)
		if msg := strings.TrimSpace(args.Message); msg != "" {
			first, _, _ := strings.Cut(msg, "\n")
			ev.Summary = fmt.Sprintf("Host git commit: %q", first)
		}
		if rep, err := git.Status(ctx, e.cfg.WorkspaceDir); err == nil && rep.Repo.IsGitRepo {
			var staged []string
			for _, f := range rep.Files {
				if f.Staged {
					staged = append(staged, fmt.Sprintf("  %s %s", f.StatusBadge(), f.Path))
				}
			}
			if len(staged) > 0 {
				ev.Diff = "Staged files:\n" + strings.Join(staged, "\n")
			}
		}
	case "git_branch_create":
		var args struct {
			Name    string `json:"name"`
			BaseRef string `json:"base_ref"`
			Switch  bool   `json:"switch"`
		}
		_ = json.Unmarshal(tc.Arguments, &args)
		base := strings.TrimSpace(args.BaseRef)
		if base == "" {
			base = "HEAD"
		}
		action := "Create branch"
		if args.Switch {
			action = "Create and switch to branch"
		}
		ev.Summary = fmt.Sprintf("Host git: %s %q from %s", action, strings.TrimSpace(args.Name), base)
	case "git_branch_switch":
		var args struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(tc.Arguments, &args)
		targetBr := strings.TrimSpace(args.Name)
		curBr := "HEAD"
		if rep, err := git.Status(ctx, e.cfg.WorkspaceDir); err == nil && rep.Repo.IsGitRepo {
			if rep.Repo.Branch != "" {
				curBr = rep.Repo.Branch
			}
			if rep.Repo.StagedCount > 0 || rep.Repo.UnstagedCount > 0 {
				ev.Warning = fmt.Sprintf("Workspace has %d tracked modified file(s); switch will be refused until committed or discarded.", rep.Repo.StagedCount+rep.Repo.UnstagedCount)
			}
		}
		ev.Summary = fmt.Sprintf("Host git switch (in-place): %s -> %s", curBr, targetBr)
	case "git_branch_delete":
		var args struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(tc.Arguments, &args)
		ev.Summary = fmt.Sprintf("Host git delete local branch (safe -d): %q", strings.TrimSpace(args.Name))
	case "git_branch_merge":
		var args struct {
			Branch string `json:"branch"`
		}
		_ = json.Unmarshal(tc.Arguments, &args)
		inc := strings.TrimSpace(args.Branch)
		ev.Summary = fmt.Sprintf("Host git merge: %s -> current branch", inc)
		if rep, err := git.Status(ctx, e.cfg.WorkspaceDir); err == nil && rep.Repo.IsGitRepo {
			if rep.Repo.StagedCount > 0 || rep.Repo.UnstagedCount > 0 {
				ev.Warning = "Working tree has uncommitted tracked changes; merge will be refused."
			}
		}
		if prev, err := git.BranchMergePreview(ctx, e.cfg.WorkspaceDir, inc); err == nil {
			mode := "merge commit"
			if prev.UpToDate {
				mode = "already up to date"
			} else if prev.FastForward {
				mode = "fast-forward"
			}
			ev.Summary = fmt.Sprintf("Host git merge: %s -> %s (%s, %d commit(s))", prev.Incoming, prev.BaseBranch, mode, len(prev.Commits))
			if !prev.Clean {
				ev.Warning = fmt.Sprintf("Merge conflicts detected (%d): %s", len(prev.Conflicts), strings.Join(prev.Conflicts, "; "))
			}
			var lines []string
			for i, c := range prev.Commits {
				if i >= 4 {
					lines = append(lines, fmt.Sprintf("… (+%d more commits)", len(prev.Commits)-i))
					break
				}
				lines = append(lines, fmt.Sprintf("%s  %s (%s)", c.ShortSHA, c.Subject, c.RelTime))
			}
			if prev.DiffStat != "" {
				lines = append(lines, prev.DiffStat)
			}
			if len(lines) > 0 {
				ev.Diff = strings.Join(lines, "\n")
			}
		} else if err != nil {
			ev.Warning = err.Error()
		}
	}
	return ev
}

func (e *Engine) appendToolResult(tc llm.ToolCall, target tools.ExecutionTarget, res tools.Result, dur time.Duration) {
	toolMsg := llm.Message{
		Role:       llm.RoleTool,
		ToolCallID: tc.ID,
		ToolName:   tc.Name,
		Content:    res.Content,
		IsError:    res.IsError,
	}

	e.mu.Lock()
	e.messages = append(e.messages, toolMsg)
	// Provider usage predates this tool result. Add its estimated tokens so the
	// auto-compact threshold includes output produced during the current turn.
	e.contextUsed += llm.EstimateTokens(toolMsg.Content)
	store := e.store
	e.mu.Unlock()

	if store != nil {
		_ = store.Append(session.Record{
			Type:       session.TypeToolResult,
			CallID:     tc.ID,
			Name:       tc.Name,
			Target:     string(target),
			DurationMs: dur.Milliseconds(),
			ExitCode:   res.ExitCode,
			IsError:    res.IsError,
			Truncated:  res.Truncated,
			Content:    res.Content,
		})
	}
}

// ReloadPrompts re-reads ~/.oval/SYSTEM_PROMPT.md, <workspace>/.oval/SYSTEM_PROMPT.md,
// <workspace>/AGENTS.md, and legacy .oval/INSTRUCTIONS.md into the live engine immediately.
func (e *Engine) ReloadPrompts() (string, error) {
	globalPrompt, repoPrompt, agentsMD, projInstr, err := config.LoadPromptFiles(e.cfg.GlobalDir, e.cfg.WorkspaceDir)
	if err != nil {
		return "", err
	}
	e.mu.Lock()
	e.cfg.GlobalSystemPrompt = globalPrompt
	e.cfg.RepoSystemPrompt = repoPrompt
	e.cfg.AgentsMD = agentsMD
	e.cfg.ProjectInstructions = projInstr
	summary := e.cfg.PromptSummary(e.activeAgent)
	e.mu.Unlock()
	e.emit(InfoEvent{Message: "Reloaded system prompts: " + summary})
	return summary, nil
}

// reloadRepoPromptsSilent re-reads prompt files quietly after an in-place branch change
// so any branch-specific AGENTS.md or .oval/SYSTEM_PROMPT.md takes effect immediately.
func (e *Engine) reloadRepoPromptsSilent() {
	globalPrompt, repoPrompt, agentsMD, projInstr, err := config.LoadPromptFiles(e.cfg.GlobalDir, e.cfg.WorkspaceDir)
	if err != nil {
		return
	}
	e.mu.Lock()
	e.cfg.GlobalSystemPrompt = globalPrompt
	e.cfg.RepoSystemPrompt = repoPrompt
	e.cfg.AgentsMD = agentsMD
	e.cfg.ProjectInstructions = projInstr
	e.mu.Unlock()
}

func (e *Engine) buildSystemPromptLocked() string {
	var parts []string
	basePrompt, _ := e.cfg.EffectiveBaseSystemPrompt(e.activeAgent)
	parts = append(parts, basePrompt)

	if e.cfg.AgentsMD != "" {
		parts = append(parts, "## Repository Agent Guide ("+config.AgentsMDFileName+")\n"+e.cfg.AgentsMD)
	}

	if e.cfg.ProjectInstructions != "" {
		parts = append(parts, "## Project Instructions (.oval/INSTRUCTIONS.md)\n"+e.cfg.ProjectInstructions)
	}

	workDir := e.cfg.WorkspaceDir
	if e.sbx != nil {
		workDir = e.sbx.WorkDir()
	}
	envLines := []string{
		"## Runtime Environment",
		fmt.Sprintf("- Workspace root inside sandbox: %s", workDir),
		fmt.Sprintf("- Workspace mode: %s", e.sbxMode),
	}
	if e.sbx != nil {
		envLines = append(envLines,
			"- All file/shell tools execute inside the isolated microVM (deny-all network by default).",
			"- Offline dependency cache: If a build/test fails with 403/network blocked while downloading packages (e.g. go.mod, package.json, Cargo.toml, pyproject.toml), call `sandbox_warm` to ask the user for one-shot approval to temporarily warm the sandbox cache and restore deny-all.",
		)
	} else {
		reason := "not initialized"
		if e.sbxErr != nil {
			reason = e.sbxErr.Error()
		}
		envLines = append(envLines, fmt.Sprintf("- Sandbox status: UNAVAILABLE (%s). Workspace file and shell tools (bash, read_file, write_file, edit_file, list_files, grep) are disabled in chat-only mode. You can still answer questions and discuss code; the user can run `/sandbox reset` or `oval doctor` to restore sandbox tools.", reason))
	}
	envLines = append(envLines, "- ovalcode self-documentation: Use the read-only `oval_docs` tool (`list` / `read` / `search`) to look up ovalcode's own architecture, settings, Git/worktrees, kits, slash commands, or APIs when asked.")
	if e.gitInfo != nil && e.gitInfo.IsGitRepo {
		envLines = append(envLines, "- Host Git tools: Always prefer the constrained host git_* tools (`git_status`, `git_diff`, `git_stage`, `git_commit`, `git_fetch`, `git_pull`, `git_push`, `git_branches`, `git_branch_create`, `git_branch_switch`, `git_branch_delete`, `git_branch_merge`) instead of running raw `git` commands inside bash. Use `git_branch_switch` for in-place branch switches (preserving this workspace/session), avoid switching branches while uncommitted edits exist unless requested, and use `/git` Worktrees when work needs an isolated directory/session.")
		if e.gitInfo.IsWorktree {
			envLines = append(envLines, "- Linked Git worktree note: This workspace is a linked Git worktree whose parent `.git/` directory is outside the microVM, so raw `git` inside bash will not work; use the host git_* tools exclusively.")
		}
	}
	parts = append(parts, strings.Join(envLines, "\n"))
	return strings.Join(parts, "\n\n")
}

func (e *Engine) sandboxSpec(allowHybridCreate bool) (sandbox.Spec, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.sandboxSpecLocked(allowHybridCreate)
}

// sandboxSpecLocked builds the complete kit-aware spec while e.mu is held.
// Recovery callers use the same path so feature identity and host-owned state
// directories cannot be lost during workspace restoration.
func (e *Engine) sandboxSpecLocked(allowHybridCreate bool) (sandbox.Spec, error) {
	globalDir := strings.TrimSpace(e.cfg.GlobalDir)
	workspaceDir := e.cfg.WorkspaceDir
	mode := e.sbxMode
	sbxCfg := e.cfg.Settings.Sandbox

	var (
		stateDir string
		features []sandbox.FeatureSource
	)
	if globalDir != "" {
		stateDir = filepath.Join(globalDir, "sandboxes")
	}
	if len(sbxCfg.Features) > 0 {
		if globalDir == "" {
			return sandbox.Spec{}, errors.New("sandbox features require a host-owned global config directory")
		}
		var err error
		features, err = sandbox.MaterializeFeatures(filepath.Join(globalDir, "kits"), sbxCfg.Features)
		if err != nil {
			return sandbox.Spec{}, err
		}
	}
	return sandbox.Spec{
		WorkspaceDir: workspaceDir,
		Mode:         mode,
		Kit:          sbxCfg.Kit,
		Features:     features,
		CPUs:         sbxCfg.CPUs,
		MemoryMiB:    sbxCfg.MemoryMiB,
		Network: sandbox.NetworkSpec{
			DefaultPolicy: sbxCfg.Network.DefaultPolicy,
			AllowHosts:    sbxCfg.Network.AllowHosts,
		},
		StateDir:          stateDir,
		AllowHybridCreate: allowHybridCreate,
	}, nil
}

func (e *Engine) cleanupSandboxOnError(ctx context.Context, inst sandbox.Instance) error {
	if inst == nil {
		return nil
	}
	if e.ephemeral {
		return inst.Delete(ctx)
	}
	return inst.Stop(ctx)
}

func (e *Engine) recordError(msg string) {
	e.mu.Lock()
	store := e.store
	e.mu.Unlock()
	if store != nil {
		_ = store.Append(session.Record{Type: session.TypeError, Error: msg})
	}
}

func (e *Engine) emit(ev Event) {
	e.mu.Lock()
	shuttingDown := e.shuttingDown
	e.mu.Unlock()
	if shuttingDown {
		return
	}

	e.eventMu.Lock()
	if e.eventClosed {
		e.eventMu.Unlock()
		return
	}
	// Fast path: when no backlog exists and the pump isn't actively holding an in-flight
	// event (e.eventPumpActive), send directly into the buffered channel so synchronous
	// callers and tests observe the event immediately with zero latency.
	if len(e.eventQueue) == 0 && !e.eventPumpActive {
		select {
		case e.events <- ev:
			e.eventMu.Unlock()
			return
		default:
		}
	}
	// Slow-consumer path: buffer losslessly in order (coalescing adjacent text/thinking/tool
	// chunks via strings.Builder so bursts at 200+ tok/s never drop tokens, reorder events,
	// incur O(N²) string copying, or deadlock the LLM stream).
	if n := len(e.eventQueue); n > 0 && e.eventQueue[n-1].tryAppend(ev) {
		e.eventWakeGen++
		e.eventMu.Unlock()
		return
	}
	e.eventQueue = append(e.eventQueue, newQueuedEvent(ev))
	if !e.eventPumpOn {
		e.eventPumpOn = true
		go e.pumpEvents()
	}
	e.eventWakeGen++
	e.eventMu.Unlock()

	select {
	case e.eventWake <- struct{}{}:
	default:
	}
}

// queuedEvent holds either a single control Event or an O(1)-appendable coalesced delta buffer.
type queuedEvent struct {
	ev     Event
	kind   uint8 // 0=plain ev, 1=TextDeltaEvent, 2=ThinkingDeltaEvent, 3=ToolOutputChunkEvent
	callID string
	stream string
	buf    strings.Builder
}

const (
	queuedPlain uint8 = iota
	queuedTextDelta
	queuedThinkingDelta
	queuedToolChunk
)

func newQueuedEvent(ev Event) *queuedEvent {
	switch d := ev.(type) {
	case TextDeltaEvent:
		q := &queuedEvent{kind: queuedTextDelta}
		q.buf.WriteString(d.Text)
		return q
	case ThinkingDeltaEvent:
		q := &queuedEvent{kind: queuedThinkingDelta}
		q.buf.WriteString(d.Text)
		return q
	case ToolOutputChunkEvent:
		q := &queuedEvent{kind: queuedToolChunk, callID: d.CallID, stream: d.Stream}
		q.buf.WriteString(d.Data)
		return q
	default:
		return &queuedEvent{ev: ev, kind: queuedPlain}
	}
}

func (q *queuedEvent) tryAppend(next Event) bool {
	switch q.kind {
	case queuedTextDelta:
		if d, ok := next.(TextDeltaEvent); ok {
			q.buf.WriteString(d.Text)
			return true
		}
	case queuedThinkingDelta:
		if d, ok := next.(ThinkingDeltaEvent); ok {
			q.buf.WriteString(d.Text)
			return true
		}
	case queuedToolChunk:
		if d, ok := next.(ToolOutputChunkEvent); ok && q.callID == d.CallID && q.stream == d.Stream {
			q.buf.WriteString(d.Data)
			return true
		}
	}
	return false
}

func (q *queuedEvent) materialize() Event {
	switch q.kind {
	case queuedTextDelta:
		return TextDeltaEvent{Text: q.buf.String()}
	case queuedThinkingDelta:
		return ThinkingDeltaEvent{Text: q.buf.String()}
	case queuedToolChunk:
		return ToolOutputChunkEvent{CallID: q.callID, Stream: q.stream, Data: q.buf.String()}
	default:
		return q.ev
	}
}

// pumpEvents is the single lifetime-owned backlog pump. It starts on the first overflow
// and remains alive until Shutdown. Keeping one owner for eventDone avoids replacement-pump
// races and makes shutdown deterministic even when the frontend stops reading Events().
func (e *Engine) pumpEvents() {
	// The pump is the sole closer whenever it exists, including when Shutdown's context
	// expires before the join completes. This prevents send-on-closed-channel during teardown.
	defer close(e.events)
	defer close(e.eventDone)
	defer func() {
		e.eventMu.Lock()
		e.eventPumpOn = false
		e.eventPumpActive = false
		e.eventMu.Unlock()
	}()

	for {
		e.eventMu.Lock()
		if e.eventClosed {
			e.eventMu.Unlock()
			return
		}
		if len(e.eventQueue) == 0 {
			e.eventPumpActive = false
			wakeGen := e.eventWakeGen
			e.eventMu.Unlock()

			// Re-check under the lock before sleeping. A producer may append between the
			// empty-queue check and this wait; its generation change must not be missed.
			e.eventMu.Lock()
			changed := wakeGen != e.eventWakeGen || len(e.eventQueue) > 0 || e.eventClosed
			e.eventMu.Unlock()
			if changed {
				continue
			}
			select {
			case <-e.eventWake:
				continue
			case <-e.eventStop:
				return
			}
		}
		item := e.eventQueue[0]
		e.eventQueue[0] = nil // release reference for GC
		e.eventQueue = e.eventQueue[1:]
		if len(e.eventQueue) == 0 {
			e.eventQueue = nil
		}
		// Keep this true across the channel send. Otherwise emit could observe an empty
		// queue and slip a newer event ahead of the item currently being delivered.
		e.eventPumpActive = true
		e.eventMu.Unlock()

		select {
		case e.events <- item.materialize():
		case <-e.eventStop:
			return
		}
	}
}

func replayRecords(records []session.Record) ([]llm.Message, []HistoryItem) {
	var msgs []llm.Message
	var items []HistoryItem
	// Display-item index at which each LLM message begins. An assistant message can
	// produce separate thinking and text items, so this cannot be derived from len(items).
	var msgItemStarts []int
	appendMessage := func(msg llm.Message, display ...HistoryItem) {
		msgItemStarts = append(msgItemStarts, len(items))
		msgs = append(msgs, msg)
		items = append(items, display...)
	}

	for _, r := range records {
		switch r.Type {
		case session.TypeMessage:
			switch r.Role {
			case string(llm.RoleUser):
				appendMessage(
					llm.Message{Role: llm.RoleUser, Content: r.Content},
					HistoryItem{Kind: "user", Text: r.Content},
				)
			case string(llm.RoleAssistant):
				var tcs []llm.ToolCall
				for _, tc := range r.ToolCalls {
					tcs = append(tcs, llm.ToolCall{ID: tc.ID, Name: tc.Name, Arguments: tc.Arguments})
				}
				var display []HistoryItem
				if r.Thinking != "" {
					display = append(display, HistoryItem{Kind: "thinking", Text: r.Thinking})
				}
				if r.Content != "" {
					display = append(display, HistoryItem{Kind: "assistant", Text: r.Content})
				}
				appendMessage(llm.Message{
					Role: llm.RoleAssistant, Content: r.Content, Thinking: r.Thinking, ToolCalls: tcs,
				}, display...)
			}
		case session.TypeToolResult:
			appendMessage(llm.Message{
				Role: llm.RoleTool, ToolCallID: r.CallID, ToolName: r.Name, Content: r.Content, IsError: r.IsError,
			}, HistoryItem{
				Kind: "tool", ToolName: r.Name, Target: r.Target, Text: r.Content, IsError: r.IsError,
				Duration: time.Duration(r.DurationMs) * time.Millisecond, Truncated: r.Truncated,
			})
		case session.TypeCompaction:
			// Rebuild the same split used by the live engine. Compaction summarizes a
			// prefix of LLM messages, which is not necessarily every preceding JSONL record.
			toSummarize, tail := chooseCompactionSplit(msgs)
			dropped := len(toSummarize)
			itemStart := len(items)
			if dropped < len(msgItemStarts) {
				itemStart = msgItemStarts[dropped]
			}
			newStarts := make([]int, 1+len(tail))
			for i := range tail {
				newStarts[i+1] = 1 + msgItemStarts[dropped+i] - itemStart
			}
			msgs = append([]llm.Message{{
				Role: llm.RoleUser, Content: "[Earlier conversation summary]\n" + r.Summary,
			}}, tail...)
			items = append([]HistoryItem{{Kind: "compaction", Text: r.Summary}}, items[itemStart:]...)
			msgItemStarts = newStarts
		}
	}

	return msgs, items
}

func estimateHistoryTokens(msgs []llm.Message) int {
	total := 0
	for _, m := range msgs {
		total += llm.EstimateTokens(m.Content) + llm.EstimateTokens(m.Thinking)
		for _, tc := range m.ToolCalls {
			total += llm.EstimateTokens(tc.Name) + llm.EstimateTokens(string(tc.Arguments))
		}
	}
	return total
}

func formatArgsPreview(raw json.RawMessage) string {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "{}" {
		return ""
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err == nil {
		// Show compact key=value pairs for common fields.
		parts := make([]string, 0, len(m))
		for _, key := range []string{"command", "path", "pattern", "workdir"} {
			if v, ok := m[key]; ok {
				parts = append(parts, fmt.Sprintf("%s=%q", key, fmt.Sprint(v)))
			}
		}
		if len(parts) > 0 {
			joined := strings.Join(parts, " ")
			if len(joined) > 90 {
				return joined[:87] + "..."
			}
			return joined
		}
	}
	if len(s) > 90 {
		return s[:87] + "..."
	}
	return s
}

func summarizeToolResult(content string) string {
	firstLine, _, _ := strings.Cut(strings.TrimSpace(content), "\n")
	if len(firstLine) > 100 {
		return firstLine[:97] + "..."
	}
	return firstLine
}
