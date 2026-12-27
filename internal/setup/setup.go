package setup

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"charm.land/bubbles/v2/spinner"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/LukeKvamme/ovalcode/internal/config"
	"github.com/LukeKvamme/ovalcode/internal/llm"
	"github.com/LukeKvamme/ovalcode/internal/sandbox"
)

// Options configures the interactive `oval setup` wizard.
type Options struct {
	GlobalDir       string
	SandboxProvider sandbox.Provider
	SandboxOnly     bool
}

// Result is returned after the setup wizard exits.
type Result struct {
	Saved           bool
	SettingsPath    string
	ProfileName     string
	Profile         config.ModelProfile
	Sandbox         config.SandboxConfig
	HostEnv         sandbox.HostEnvStatus
	PreflightReport *sandbox.PreflightReport
	PreflightErr    error
	LLMCheckOK      bool
	LLMCheckMessage string
}

type providerPreset struct {
	title             string
	description       string
	profileName       string
	dialect           string
	baseURL           string
	apiKeyEnv         string
	defaultModel      string
	contextWindow     int
	maxTokens         int
	showAPIKey        bool
	showContextWindow bool
	autoProbe         bool
	fallbackModels    []llm.ModelInfo
}

var presets = []providerPreset{
	{
		title:             "Ollama (Local)",
		description:       "Native Ollama API with num_ctx, keep_alive, and local model discovery",
		profileName:       "local-ollama",
		dialect:           config.DialectOllama,
		baseURL:           "http://localhost:11434",
		defaultModel:      "qwen2.5-coder:14b",
		contextWindow:     32768,
		showAPIKey:        false,
		showContextWindow: true,
		autoProbe:         true,
	},
	{
		title:             "Local OpenAI-Compatible Server",
		description:       "llama.cpp (llama-server), vLLM, LM Studio, or Docker Model Runner",
		profileName:       "local-llamacpp",
		dialect:           config.DialectOpenAICompat,
		baseURL:           "http://localhost:8080/v1",
		defaultModel:      "local-model",
		contextWindow:     32768,
		showAPIKey:        false,
		showContextWindow: true,
		autoProbe:         true,
	},
	{
		title:             "OpenRouter",
		description:       "Multi-provider gateway (live model catalog, provider-managed context)",
		profileName:       "openrouter",
		dialect:           config.DialectOpenAICompat,
		baseURL:           "https://openrouter.ai/api/v1",
		apiKeyEnv:         "OPENROUTER_API_KEY",
		defaultModel:      "anthropic/claude-sonnet-4",
		showAPIKey:        true,
		showContextWindow: false,
		autoProbe:         true,
		fallbackModels: []llm.ModelInfo{
			{ID: "anthropic/claude-sonnet-4", ContextWindow: 200000},
			{ID: "google/gemini-2.5-pro", ContextWindow: 1000000},
			{ID: "openai/gpt-4.1", ContextWindow: 1000000},
			{ID: "deepseek/deepseek-r1", ContextWindow: 163840},
			{ID: "qwen/qwen-2.5-coder-32b-instruct", ContextWindow: 32768},
		},
	},
	{
		title:             "Anthropic (Claude API)",
		description:       "Native Anthropic Messages API with thinking & tool use",
		profileName:       "claude-sonnet",
		dialect:           config.DialectAnthropic,
		baseURL:           "https://api.anthropic.com",
		apiKeyEnv:         "ANTHROPIC_API_KEY",
		defaultModel:      "claude-sonnet-4-20250514",
		maxTokens:         16384,
		showAPIKey:        true,
		showContextWindow: false,
		fallbackModels: []llm.ModelInfo{
			{ID: "claude-sonnet-4-20250514", ContextWindow: 200000},
			{ID: "claude-opus-4-20250514", ContextWindow: 200000},
			{ID: "claude-3-7-sonnet-latest", ContextWindow: 200000},
			{ID: "claude-3-5-haiku-latest", ContextWindow: 200000},
		},
	},
	{
		title:             "OpenAI API",
		description:       "OpenAI Chat Completions API",
		profileName:       "openai",
		dialect:           config.DialectOpenAICompat,
		baseURL:           "https://api.openai.com/v1",
		apiKeyEnv:         "OPENAI_API_KEY",
		defaultModel:      "gpt-4.1",
		showAPIKey:        true,
		showContextWindow: false,
		fallbackModels: []llm.ModelInfo{
			{ID: "gpt-4.1", ContextWindow: 1047576},
			{ID: "gpt-4.1-mini", ContextWindow: 1047576},
			{ID: "o4-mini", ContextWindow: 200000},
			{ID: "o3", ContextWindow: 200000},
		},
	},
	{
		title:             "Custom OpenAI-Compatible Endpoint",
		description:       "LAN / Tailscale inference box, Groq, Together, or custom gateway",
		profileName:       "custom-llm",
		dialect:           config.DialectOpenAICompat,
		baseURL:           "http://localhost:8000/v1",
		defaultModel:      "default",
		contextWindow:     32768,
		showAPIKey:        true,
		showContextWindow: true,
	},
}

type wizardStep int

const (
	stepProvider wizardStep = iota
	stepModel
	stepSandbox
	stepKitFeatures
	stepReview
	stepProvisionConfirm
)

type provisionDoneMsg struct {
	err error
}

type modelFieldKind int

const (
	fieldProfileName modelFieldKind = iota
	fieldBaseURL
	fieldAPIKey
	fieldDefaultModel
	fieldContextWindow
)

type formField struct {
	kind  modelFieldKind
	label string
	input textinput.Model
}

type probeModelsMsg struct {
	models []llm.ModelInfo
	err    error
}

type systemCheckMsg struct {
	hostEnv   sandbox.HostEnvStatus
	report    *sandbox.PreflightReport
	sbxErr    error
	llmOK     bool
	llmStatus string
}

type wizardStyles struct {
	title        lipgloss.Style
	subtitle     lipgloss.Style
	stepPill     lipgloss.Style
	box          lipgloss.Style
	selected     lipgloss.Style
	unselect     lipgloss.Style
	label        lipgloss.Style
	labelAct     lipgloss.Style
	muted        lipgloss.Style
	ok           lipgloss.Style
	warn         lipgloss.Style
	err          lipgloss.Style
	keyHint      lipgloss.Style
	toggleOn     lipgloss.Style
	toggleOff    lipgloss.Style
	dropdownBox  lipgloss.Style
	dropdownItem lipgloss.Style
	dropdownSel  lipgloss.Style
}

func defaultWizardStyles() wizardStyles {
	return wizardStyles{
		title:        lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#7aa2f7")),
		subtitle:     lipgloss.NewStyle().Foreground(lipgloss.Color("#a9b1d6")),
		stepPill:     lipgloss.NewStyle().Bold(true).Background(lipgloss.Color("#24283b")).Foreground(lipgloss.Color("#bb9af7")).Padding(0, 1),
		box:          lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("#414868")).Padding(1, 2),
		selected:     lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#7dcfff")),
		unselect:     lipgloss.NewStyle().Foreground(lipgloss.Color("#c0caf5")),
		label:        lipgloss.NewStyle().Foreground(lipgloss.Color("#787c99")).Width(19),
		labelAct:     lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#7aa2f7")).Width(19),
		muted:        lipgloss.NewStyle().Foreground(lipgloss.Color("#787c99")),
		ok:           lipgloss.NewStyle().Foreground(lipgloss.Color("#9ece6a")).Bold(true),
		warn:         lipgloss.NewStyle().Foreground(lipgloss.Color("#e0af68")).Bold(true),
		err:          lipgloss.NewStyle().Foreground(lipgloss.Color("#f7768e")).Bold(true),
		keyHint:      lipgloss.NewStyle().Foreground(lipgloss.Color("#565f89")),
		toggleOn:     lipgloss.NewStyle().Bold(true).Background(lipgloss.Color("#1f3a2e")).Foreground(lipgloss.Color("#9ece6a")).Padding(0, 1),
		toggleOff:    lipgloss.NewStyle().Foreground(lipgloss.Color("#787c99")).Padding(0, 1),
		dropdownBox:  lipgloss.NewStyle().BorderLeft(true).BorderStyle(lipgloss.NormalBorder()).BorderForeground(lipgloss.Color("#414868")).PaddingLeft(1).MarginLeft(20),
		dropdownItem: lipgloss.NewStyle().Foreground(lipgloss.Color("#a9b1d6")),
		dropdownSel:  lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#7dcfff")),
	}
}

// Model is the Bubble Tea v2 model for `oval setup`.
type Model struct {
	opts     Options
	existing config.Settings
	styles   wizardStyles
	spin     spinner.Model
	width    int

	step        wizardStep
	providerIdx int

	// Model step dynamic fields + live filterable dropdown
	fields         []formField
	formFocus      int
	probing        bool
	probeMsg       string
	probeOK        bool
	catalog        []llm.ModelInfo
	dropdownIdx    int
	dropdownActive bool

	// Sandbox step state
	sbxFocus     int // 0=lifecycle, 1=network, 2=allowHosts, 3=kit
	lifecycleIdx int // 0=persist, 1=ephemeral
	networkIdx   int // 0=deny_all, 1=allow_all
	allowHostsIn textinput.Model
	kitIn        textinput.Model

	// Toolchain / kit features step state
	kitFeatures []sandbox.FeatureSpec
	kitSelected map[string]bool
	kitFeatIdx  int

	// Review & provisioning step state
	checking      bool
	checkDone     bool
	hostEnv       sandbox.HostEnvStatus
	preflight     *sandbox.PreflightReport
	preflightEr   error
	llmCheckOK    bool
	llmCheckMsg   string
	provisionPlan []ProvisionStep
	provisionMsg  string

	formErr string
	result  Result
}

// NewModel creates a setup wizard Model initialized from existing ~/.oval/settings.json.
func NewModel(opts Options) (*Model, error) {
	globalDir := opts.GlobalDir
	if globalDir == "" {
		var err error
		globalDir, err = config.GlobalDir()
		if err != nil {
			return nil, err
		}
		opts.GlobalDir = globalDir
	}

	existing, err := config.LoadGlobalSettings(globalDir)
	if err != nil {
		existing = config.StarterSettings()
	}

	sp := spinner.New(spinner.WithSpinner(spinner.Dot))
	sp.Style = lipgloss.NewStyle().Foreground(lipgloss.Color("#7aa2f7"))

	allowIn := textinput.New()
	allowIn.Placeholder = "e.g. proxy.golang.org, registry.npmjs.org (optional)"
	allowIn.SetWidth(46)
	allowIn.SetValue(strings.Join(existing.Sandbox.Network.AllowHosts, ", "))

	kitIn := textinput.New()
	kitIn.Placeholder = config.DefaultKit
	kitIn.SetWidth(36)
	kitVal := existing.Sandbox.Kit
	if kitVal == "" {
		kitVal = config.DefaultKit
	}
	kitIn.SetValue(kitVal)

	lifecycleIdx := 0
	if existing.Sandbox.Lifecycle == config.LifecycleEphemeral {
		lifecycleIdx = 1
	}
	networkIdx := 0
	if existing.Sandbox.Network.DefaultPolicy == config.NetworkPolicyAllowAll {
		networkIdx = 1
	}

	providerIdx := 0
	for i, p := range presets {
		if p.profileName == existing.DefaultModel {
			providerIdx = i
			break
		}
	}

	initialStep := stepProvider
	if opts.SandboxOnly {
		initialStep = stepReview
	}

	kitFeatures := sandbox.BuiltinFeatures()
	kitSelected := make(map[string]bool, len(kitFeatures))
	for _, f := range existing.Sandbox.Features {
		kitSelected[strings.ToLower(strings.TrimSpace(f))] = true
	}

	m := &Model{
		opts:         opts,
		existing:     existing,
		styles:       defaultWizardStyles(),
		spin:         sp,
		width:        86,
		step:         initialStep,
		providerIdx:  providerIdx,
		lifecycleIdx: lifecycleIdx,
		networkIdx:   networkIdx,
		allowHostsIn: allowIn,
		kitIn:        kitIn,
		kitFeatures:  kitFeatures,
		kitSelected:  kitSelected,
		checking:     opts.SandboxOnly,
	}
	m.initModelFields(presets[providerIdx])
	return m, nil
}

// Run launches the interactive `oval setup` TUI wizard and returns the outcome.
func Run(opts Options) (*Result, error) {
	m, err := NewModel(opts)
	if err != nil {
		return nil, err
	}
	prog := tea.NewProgram(m)
	finalModel, err := prog.Run()
	if err != nil {
		return nil, err
	}
	fm := finalModel.(*Model)
	res := fm.result
	return &res, nil
}

func (m *Model) Init() tea.Cmd {
	if m.opts.SandboxOnly {
		return tea.Batch(m.spin.Tick, m.runSystemCheckCmd())
	}
	return m.spin.Tick
}

func (m *Model) initModelFields(preset providerPreset) {
	profName := preset.profileName
	baseURL := preset.baseURL
	apiKeyVal := preset.apiKeyEnv
	modelID := preset.defaultModel
	ctxWin := preset.contextWindow

	if prev, ok := m.existing.Models[profName]; ok && prev.Dialect == preset.dialect {
		if prev.BaseURL != "" {
			baseURL = prev.BaseURL
		}
		if prev.APIKey != "" {
			apiKeyVal = prev.APIKey
		} else if prev.APIKeyEnv != "" {
			apiKeyVal = prev.APIKeyEnv
		}
		if prev.Model != "" {
			modelID = prev.Model
		}
		if prev.ContextWindow > 0 {
			ctxWin = prev.ContextWindow
		}
	}

	// If preset has a standard env var and it's already exported in the host environment,
	// default to referencing that env var unless the user already saved a literal override.
	if preset.apiKeyEnv != "" && strings.TrimSpace(os.Getenv(preset.apiKeyEnv)) != "" {
		if apiKeyVal == "" || config.LooksLikeEnvVar(apiKeyVal) {
			apiKeyVal = preset.apiKeyEnv
		}
	}

	newTI := func(val, placeholder string) textinput.Model {
		ti := textinput.New()
		ti.SetWidth(46)
		ti.Placeholder = placeholder
		ti.SetValue(val)
		return ti
	}

	var fields []formField
	fields = append(fields,
		formField{kind: fieldProfileName, label: "Profile Name", input: newTI(profName, "profile-name")},
		formField{kind: fieldBaseURL, label: "Base URL", input: newTI(baseURL, "https://... or http://localhost:11434")},
	)

	if preset.showAPIKey {
		placeholder := "Paste API key or env var (e.g. " + preset.apiKeyEnv + ")"
		if preset.apiKeyEnv == "" {
			placeholder = "Paste API key or env var (optional)"
		}
		fields = append(fields, formField{
			kind:  fieldAPIKey,
			label: "API Key / Env Var",
			input: newTI(apiKeyVal, placeholder),
		})
	}

	modelTI := newTI(modelID, "Type to filter or enter any model ID")
	modelTI.ShowSuggestions = true
	fields = append(fields, formField{
		kind:  fieldDefaultModel,
		label: "Default Model",
		input: modelTI,
	})

	if preset.showContextWindow {
		ctxStr := ""
		if ctxWin > 0 {
			ctxStr = strconv.Itoa(ctxWin)
		}
		fields = append(fields, formField{
			kind:  fieldContextWindow,
			label: "Context Window",
			input: newTI(ctxStr, "32768"),
		})
	}

	m.fields = fields
	m.formFocus = 0
	m.focusModelField(0)
	m.probing = false
	m.probeMsg = ""
	m.probeOK = false
	m.catalog = append([]llm.ModelInfo(nil), preset.fallbackModels...)
	m.applyCatalogSuggestions()
	m.dropdownIdx = 0
	m.dropdownActive = false
	m.formErr = ""
}

func (m *Model) fieldValue(kind modelFieldKind) string {
	for _, f := range m.fields {
		if f.kind == kind {
			return strings.TrimSpace(f.input.Value())
		}
	}
	return ""
}

func (m *Model) fieldIndex(kind modelFieldKind) int {
	for i, f := range m.fields {
		if f.kind == kind {
			return i
		}
	}
	return -1
}

func (m *Model) applyCatalogSuggestions() {
	idx := m.fieldIndex(fieldDefaultModel)
	if idx < 0 || len(m.catalog) == 0 {
		return
	}
	ids := make([]string, 0, len(m.catalog))
	for _, info := range m.catalog {
		ids = append(ids, info.ID)
	}
	m.fields[idx].input.SetSuggestions(ids)
}

func (m *Model) filteredModels() []llm.ModelInfo {
	if len(m.catalog) == 0 {
		return nil
	}
	query := strings.ToLower(strings.TrimSpace(m.fieldValue(fieldDefaultModel)))
	if query == "" {
		return m.catalog
	}
	tokens := strings.Fields(query)
	var matches []llm.ModelInfo
	for _, item := range m.catalog {
		lower := strings.ToLower(item.ID)
		matched := true
		for _, tok := range tokens {
			if !strings.Contains(lower, tok) {
				matched = false
				break
			}
		}
		if matched {
			matches = append(matches, item)
		}
	}
	return matches
}

func (m *Model) focusModelField(idx int) {
	m.formFocus = idx
	m.dropdownActive = false
	m.dropdownIdx = 0
	for i := range m.fields {
		if i == idx {
			m.fields[i].input.Focus()
		} else {
			m.fields[i].input.Blur()
		}
	}
}

func (m *Model) focusSandboxField(idx int) {
	m.sbxFocus = idx
	if idx == 2 {
		m.allowHostsIn.Focus()
	} else {
		m.allowHostsIn.Blur()
	}
	if idx == 3 {
		m.kitIn.Focus()
	} else {
		m.kitIn.Blur()
	}
}

func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		return m, nil

	case spinner.TickMsg:
		var cmd tea.Cmd
		m.spin, cmd = m.spin.Update(msg)
		return m, cmd

	case probeModelsMsg:
		m.probing = false
		if msg.err != nil {
			m.probeOK = false
			m.probeMsg = fmt.Sprintf("Could not fetch model list: %v (you can still type any model ID)", msg.err)
			return m, nil
		}
		m.probeOK = true
		if len(msg.models) > 0 {
			m.catalog = msg.models
			m.applyCatalogSuggestions()
			preset := presets[m.providerIdx]
			if modelIdx := m.fieldIndex(fieldDefaultModel); modelIdx >= 0 {
				cur := strings.TrimSpace(m.fields[modelIdx].input.Value())
				// For local servers, auto-select the first installed model if still on placeholder.
				if !preset.showAPIKey && (cur == "" || cur == preset.defaultModel) {
					m.fields[modelIdx].input.SetValue(msg.models[0].ID)
				}
			}
			m.probeMsg = fmt.Sprintf("Loaded %d model(s) — focus Default Model & type to filter or use ↑/↓", len(msg.models))
		} else {
			m.probeMsg = "Connected! Endpoint responded (0 models listed)."
		}
		return m, nil

	case systemCheckMsg:
		m.checking = false
		m.checkDone = true
		m.hostEnv = msg.hostEnv
		m.preflight = msg.report
		m.preflightEr = msg.sbxErr
		m.llmCheckOK = msg.llmOK
		m.llmCheckMsg = msg.llmStatus
		sbx := m.buildSandboxConfig()
		m.provisionPlan = BuildProvisionPlan(msg.hostEnv, msg.sbxErr, sbx.Network.DefaultPolicy)
		return m, nil

	case provisionDoneMsg:
		m.step = stepReview
		m.checking = true
		m.checkDone = false
		if msg.err != nil {
			m.provisionMsg = fmt.Sprintf("Provisioning exited with error: %v", msg.err)
		} else {
			m.provisionMsg = "Finished running SBX/KVM setup commands — re-checking status..."
		}
		return m, m.runSystemCheckCmd()

	case tea.KeyPressMsg:
		if msg.String() == "ctrl+c" {
			return m, tea.Quit
		}
		switch m.step {
		case stepProvider:
			return m.updateProviderStep(msg)
		case stepModel:
			return m.updateModelStep(msg)
		case stepSandbox:
			return m.updateSandboxStep(msg)
		case stepKitFeatures:
			return m.updateKitFeaturesStep(msg)
		case stepReview:
			return m.updateReviewStep(msg)
		case stepProvisionConfirm:
			return m.updateProvisionConfirmStep(msg)
		}
	}

	// Forward non-key messages (cursor blink, paste, etc.) to focused input.
	if m.step == stepModel && m.formFocus >= 0 && m.formFocus < len(m.fields) {
		var cmd tea.Cmd
		m.fields[m.formFocus].input, cmd = m.fields[m.formFocus].input.Update(msg)
		return m, cmd
	}
	if m.step == stepSandbox {
		var cmd tea.Cmd
		if m.sbxFocus == 2 {
			m.allowHostsIn, cmd = m.allowHostsIn.Update(msg)
		} else if m.sbxFocus == 3 {
			m.kitIn, cmd = m.kitIn.Update(msg)
		}
		return m, cmd
	}
	return m, nil
}

func (m *Model) updateProviderStep(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "q", "esc":
		return m, tea.Quit
	case "up", "k":
		if m.providerIdx > 0 {
			m.providerIdx--
		}
	case "down", "j":
		if m.providerIdx < len(presets)-1 {
			m.providerIdx++
		}
	case "enter":
		preset := presets[m.providerIdx]
		m.initModelFields(preset)
		m.step = stepModel
		if preset.autoProbe {
			m.probing = true
			m.probeMsg = "Fetching available models..."
			return m, m.probeCurrentEndpointCmd()
		}
	}
	return m, nil
}

func (m *Model) updateModelStep(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	onModelField := m.formFocus >= 0 && m.formFocus < len(m.fields) && m.fields[m.formFocus].kind == fieldDefaultModel
	matches := []llm.ModelInfo(nil)
	if onModelField {
		matches = m.filteredModels()
	}

	switch msg.String() {
	case "esc":
		if m.dropdownActive {
			m.dropdownActive = false
			return m, nil
		}
		m.step = stepProvider
		m.formErr = ""
		return m, nil

	case "tab":
		m.focusModelField((m.formFocus + 1) % len(m.fields))
		return m, nil

	case "shift+tab":
		m.focusModelField((m.formFocus - 1 + len(m.fields)) % len(m.fields))
		return m, nil

	case "down", "ctrl+n":
		if onModelField && len(matches) > 0 {
			if !m.dropdownActive {
				m.dropdownActive = true
				m.dropdownIdx = 0
			} else if m.dropdownIdx < min(len(matches), 6)-1 {
				m.dropdownIdx++
			}
			return m, nil
		}
		m.focusModelField((m.formFocus + 1) % len(m.fields))
		return m, nil

	case "up", "ctrl+p":
		if onModelField && m.dropdownActive && len(matches) > 0 {
			if m.dropdownIdx > 0 {
				m.dropdownIdx--
			} else {
				m.dropdownActive = false
			}
			return m, nil
		}
		m.focusModelField((m.formFocus - 1 + len(m.fields)) % len(m.fields))
		return m, nil

	case "ctrl+t":
		m.probing = true
		m.probeMsg = "Fetching models from endpoint..."
		m.formErr = ""
		return m, m.probeCurrentEndpointCmd()

	case "enter":
		if onModelField && m.dropdownActive && m.dropdownIdx >= 0 && m.dropdownIdx < len(matches) {
			chosen := matches[m.dropdownIdx]
			m.fields[m.formFocus].input.SetValue(chosen.ID)
			m.fields[m.formFocus].input.CursorEnd()
			m.dropdownActive = false
			m.dropdownIdx = 0
			return m, nil
		}
		if _, _, err := m.buildModelProfile(); err != nil {
			m.formErr = err.Error()
			return m, nil
		}
		m.formErr = ""
		m.step = stepSandbox
		m.focusSandboxField(0)
		return m, nil
	}

	var cmd tea.Cmd
	prevVal := m.fields[m.formFocus].input.Value()
	m.fields[m.formFocus].input, cmd = m.fields[m.formFocus].input.Update(msg)
	if onModelField && m.fields[m.formFocus].input.Value() != prevVal {
		m.dropdownIdx = 0
		m.dropdownActive = false
	}
	return m, cmd
}

func (m *Model) updateSandboxStep(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.step = stepModel
		m.focusModelField(m.formFocus)
		return m, nil
	case "tab", "down":
		next := (m.sbxFocus + 1) % 4
		if next == 2 && m.networkIdx == 1 {
			next = 3
		}
		m.focusSandboxField(next)
		return m, nil
	case "shift+tab", "up":
		prev := (m.sbxFocus - 1 + 4) % 4
		if prev == 2 && m.networkIdx == 1 {
			prev = 1
		}
		m.focusSandboxField(prev)
		return m, nil
	case "left", "right", "space":
		if m.sbxFocus == 0 {
			m.lifecycleIdx = 1 - m.lifecycleIdx
			return m, nil
		}
		if m.sbxFocus == 1 {
			m.networkIdx = 1 - m.networkIdx
			return m, nil
		}
	case "enter":
		m.step = stepKitFeatures
		m.formErr = ""
		return m, nil
	}

	var cmd tea.Cmd
	if m.sbxFocus == 2 {
		m.allowHostsIn, cmd = m.allowHostsIn.Update(msg)
	} else if m.sbxFocus == 3 {
		m.kitIn, cmd = m.kitIn.Update(msg)
	}
	return m, cmd
}

func (m *Model) updateKitFeaturesStep(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.step = stepSandbox
		m.focusSandboxField(0)
		return m, nil
	case "up", "k":
		if len(m.kitFeatures) > 0 {
			m.kitFeatIdx = (m.kitFeatIdx - 1 + len(m.kitFeatures)) % len(m.kitFeatures)
		}
		return m, nil
	case "down", "j":
		if len(m.kitFeatures) > 0 {
			m.kitFeatIdx = (m.kitFeatIdx + 1) % len(m.kitFeatures)
		}
		return m, nil
	case "space":
		if m.kitFeatIdx >= 0 && m.kitFeatIdx < len(m.kitFeatures) {
			name := m.kitFeatures[m.kitFeatIdx].Name
			m.kitSelected[name] = !m.kitSelected[name]
		}
		return m, nil
	case "enter":
		m.step = stepReview
		m.checking = true
		m.checkDone = false
		m.formErr = ""
		return m, m.runSystemCheckCmd()
	}
	return m, nil
}

func (m *Model) updateReviewStep(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		if m.opts.SandboxOnly {
			return m, tea.Quit
		}
		m.step = stepKitFeatures
		return m, nil
	case "q":
		return m, tea.Quit
	case "r":
		m.checking = true
		m.checkDone = false
		m.provisionMsg = ""
		return m, m.runSystemCheckCmd()
	case "i":
		if m.checkDone && len(m.provisionPlan) > 0 {
			m.step = stepProvisionConfirm
			m.formErr = ""
			return m, nil
		}
	case "enter":
		if err := m.saveSettings(); err != nil {
			m.formErr = err.Error()
			return m, nil
		}
		return m, tea.Quit
	}
	return m, nil
}

func (m *Model) updateProvisionConfirmStep(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc", "n", "q":
		m.step = stepReview
		return m, nil
	case "enter", "y":
		if len(m.provisionPlan) == 0 {
			m.step = stepReview
			return m, nil
		}
		cmd := BuildExecCommand(m.provisionPlan)
		return m, tea.ExecProcess(cmd, func(err error) tea.Msg {
			return provisionDoneMsg{err: err}
		})
	}
	return m, nil
}

// buildModelProfile builds the ModelProfile stored in ~/.oval/settings.json.
// api_key holds either an environment variable name (e.g. "OPENROUTER_API_KEY") or a pasted literal key.
func (m *Model) buildModelProfile() (profileName string, prof config.ModelProfile, err error) {
	preset := presets[m.providerIdx]
	profileName = m.fieldValue(fieldProfileName)
	baseURL := m.fieldValue(fieldBaseURL)
	apiKeyInput := m.fieldValue(fieldAPIKey)
	modelID := m.fieldValue(fieldDefaultModel)
	ctxRaw := m.fieldValue(fieldContextWindow)

	if profileName == "" {
		return "", config.ModelProfile{}, fmt.Errorf("profile name is required")
	}
	if baseURL == "" {
		return "", config.ModelProfile{}, fmt.Errorf("base URL is required")
	}
	if modelID == "" {
		return "", config.ModelProfile{}, fmt.Errorf("default model is required")
	}

	var ctxWindow int
	if preset.showContextWindow {
		ctxWindow = preset.contextWindow
		if ctxRaw != "" {
			parsed, perr := strconv.Atoi(ctxRaw)
			if perr != nil || parsed <= 0 {
				return "", config.ModelProfile{}, fmt.Errorf("context window must be a positive integer")
			}
			ctxWindow = parsed
		}
	}

	var apiKey string
	if preset.showAPIKey {
		if apiKeyInput != "" {
			apiKey = apiKeyInput
		} else {
			apiKey = preset.apiKeyEnv
		}
	}

	prof = config.ModelProfile{
		Dialect:       preset.dialect,
		BaseURL:       baseURL,
		APIKey:        apiKey,
		Model:         modelID,
		MaxTokens:     preset.maxTokens,
		ContextWindow: ctxWindow,
	}
	if preset.dialect == config.DialectOllama {
		if ctxWindow <= 0 {
			ctxWindow = config.DefaultContextWindow
		}
		prof.ContextWindow = ctxWindow
		prof.Ollama = &config.OllamaOptions{
			NumCtx:    ctxWindow,
			KeepAlive: "15m",
		}
	}

	return profileName, prof, nil
}

func (m *Model) buildSandboxConfig() config.SandboxConfig {
	sbx := m.existing.Sandbox
	sbx.Mode = config.SandboxModeDirect
	if m.lifecycleIdx == 1 {
		sbx.Lifecycle = config.LifecycleEphemeral
	} else {
		sbx.Lifecycle = config.LifecyclePersist
	}
	if m.networkIdx == 1 {
		sbx.Network.DefaultPolicy = config.NetworkPolicyAllowAll
		sbx.Network.AllowHosts = nil
	} else {
		sbx.Network.DefaultPolicy = config.NetworkPolicyDenyAll
		var hosts []string
		for _, part := range strings.Split(m.allowHostsIn.Value(), ",") {
			if h := strings.TrimSpace(part); h != "" {
				hosts = append(hosts, h)
			}
		}
		sbx.Network.AllowHosts = hosts
	}
	kit := strings.TrimSpace(m.kitIn.Value())
	if kit == "" {
		kit = config.DefaultKit
	}
	sbx.Kit = kit
	var selected []string
	for _, f := range m.kitFeatures {
		if m.kitSelected[f.Name] {
			selected = append(selected, f.Name)
		}
	}
	sbx.Features = selected
	return sbx
}

func (m *Model) saveSettings() error {
	sbx := m.buildSandboxConfig()

	settings := m.existing
	if settings.Models == nil {
		settings.Models = make(map[string]config.ModelProfile)
	}

	var (
		profileName string
		prof        config.ModelProfile
	)

	if m.opts.SandboxOnly && settings.DefaultModel != "" {
		profileName = settings.DefaultModel
		prof = settings.Models[profileName]
	} else {
		var err error
		profileName, prof, err = m.buildModelProfile()
		if err != nil {
			return err
		}
		settings.Models[profileName] = prof
		settings.DefaultModel = profileName
	}

	if settings.DefaultAgent == "" {
		settings.DefaultAgent = config.DefaultAgentName
	}
	if settings.ApprovalPolicy == "" {
		settings.ApprovalPolicy = config.ApprovalAuto
	}
	settings.Sandbox = sbx

	path, err := config.SaveGlobalSettings(m.opts.GlobalDir, settings)
	if err != nil {
		return err
	}

	m.result = Result{
		Saved:           true,
		SettingsPath:    path,
		ProfileName:     profileName,
		Profile:         prof,
		Sandbox:         sbx,
		HostEnv:         m.hostEnv,
		PreflightReport: m.preflight,
		PreflightErr:    m.preflightEr,
		LLMCheckOK:      m.llmCheckOK,
		LLMCheckMessage: m.llmCheckMsg,
	}
	return nil
}

func (m *Model) probeCurrentEndpointCmd() tea.Cmd {
	name, prof, err := m.buildModelProfile()
	if err != nil {
		return func() tea.Msg { return probeModelsMsg{err: err} }
	}
	return func() tea.Msg {
		prov, err := llm.NewProvider(name, prof)
		if err != nil {
			return probeModelsMsg{err: err}
		}
		disc, ok := prov.(llm.ModelDiscoverer)
		if !ok {
			if prof.ResolveAPIKey() != "" {
				return probeModelsMsg{models: presets[m.providerIdx].fallbackModels}
			}
			return probeModelsMsg{err: fmt.Errorf("%s does not expose a public model list endpoint", prof.Dialect)}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		models, err := disc.ListModels(ctx)
		return probeModelsMsg{models: models, err: err}
	}
}

func (m *Model) runSystemCheckCmd() tea.Cmd {
	name, prof, _ := m.buildModelProfile()
	if m.opts.SandboxOnly && m.existing.DefaultModel != "" {
		name = m.existing.DefaultModel
		prof = m.existing.Models[name]
	}
	sbxProv := m.opts.SandboxProvider
	socketPath := m.existing.Sandbox.SocketPath

	return func() tea.Msg {
		msg := systemCheckMsg{
			hostEnv: sandbox.InspectHostEnv(),
		}

		// 1. Check LLM credentials / reachability.
		if src := prof.APIKeySource(); src != "" {
			msg.llmOK = true
			msg.llmStatus = fmt.Sprintf("API key ready (%s)", src)
		} else if envName := prof.ConfiguredEnvVar(); envName != "" {
			msg.llmOK = false
			msg.llmStatus = fmt.Sprintf("%s not set in env — paste a key in step 2 or export %s before running oval", envName, envName)
		} else {
			prov, err := llm.NewProvider(name, prof)
			if err == nil {
				if disc, ok := prov.(llm.ModelDiscoverer); ok {
					ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
					models, derr := disc.ListModels(ctx)
					cancel()
					if derr == nil {
						msg.llmOK = true
						msg.llmStatus = fmt.Sprintf("Endpoint %s reachable (%d model(s))", prof.BaseURL, len(models))
					} else {
						msg.llmOK = false
						msg.llmStatus = fmt.Sprintf("Endpoint %s not reachable right now (start local server before chatting)", prof.BaseURL)
					}
				}
			}
		}

		// 2. Check Docker Sandboxes daemon preflight.
		if sbxProv == nil {
			if p, err := sandbox.NewSDKProvider(socketPath); err == nil {
				sbxProv = p
			} else {
				msg.sbxErr = err
				return msg
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		rep, err := sbxProv.Preflight(ctx)
		msg.report = rep
		msg.sbxErr = err
		return msg
	}
}

func (m *Model) View() tea.View {
	boxW := min(82, max(58, m.width-4))
	stepLabels := []string{"1. Provider", "2. Model", "3. Sandbox", "4. Toolchains", "5. Setup & Save"}
	activeStepIdx := int(m.step)
	if m.step == stepProvisionConfirm {
		activeStepIdx = int(stepReview)
	}
	var stepsBar []string
	for i, lbl := range stepLabels {
		if i == activeStepIdx {
			stepsBar = append(stepsBar, m.styles.stepPill.Render(lbl))
		} else {
			stepsBar = append(stepsBar, m.styles.muted.Render(" "+lbl+" "))
		}
	}

	header := lipgloss.JoinVertical(lipgloss.Left,
		m.styles.title.Render("ovalcode setup")+"  "+m.styles.muted.Render("Personal AI Agent Harness"),
		strings.Join(stepsBar, m.styles.muted.Render(" › ")),
	)

	var body string
	switch m.step {
	case stepProvider:
		body = m.viewProviderStep()
	case stepModel:
		body = m.viewModelStep()
	case stepSandbox:
		body = m.viewSandboxStep()
	case stepKitFeatures:
		body = m.viewKitFeaturesStep()
	case stepReview:
		body = m.viewReviewStep()
	case stepProvisionConfirm:
		body = m.viewProvisionConfirmStep()
	}

	if m.formErr != "" {
		body += "\n\n" + m.styles.err.Render("✖ "+m.formErr)
	}

	content := lipgloss.JoinVertical(
		lipgloss.Left,
		"",
		header,
		"",
		m.styles.box.Width(boxW).Render(body),
		"",
	)

	v := tea.NewView(content)
	v.AltScreen = true
	v.WindowTitle = "ovalcode setup"
	return v
}

func (m *Model) viewProviderStep() string {
	var b strings.Builder
	b.WriteString(m.styles.subtitle.Render("Choose your default LLM provider (all keys & inference stay strictly on the host):"))
	b.WriteString("\n\n")
	for i, p := range presets {
		cursor := "  "
		title := m.styles.unselect.Render(p.title)
		if i == m.providerIdx {
			cursor = m.styles.selected.Render("▸ ")
			title = m.styles.selected.Render(p.title)
		}
		fmt.Fprintf(&b, "%s%s\n", cursor, title)
		fmt.Fprintf(&b, "    %s\n", m.styles.muted.Render(p.description))
	}
	b.WriteString("\n")
	b.WriteString(m.styles.keyHint.Render("↑/↓ select  •  Enter continue  •  Esc/Ctrl+C cancel"))
	return b.String()
}

func (m *Model) viewModelStep() string {
	preset := presets[m.providerIdx]
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\n", m.styles.subtitle.Render("Configure "+preset.title+" ("+preset.dialect+"):"))

	for i, f := range m.fields {
		lStyle := m.styles.label
		if i == m.formFocus {
			lStyle = m.styles.labelAct
		}

		extra := ""
		apiKeyHint := ""
		if f.kind == fieldAPIKey {
			val := strings.TrimSpace(f.input.Value())
			switch {
			case val == "" && preset.apiKeyEnv != "" && strings.TrimSpace(os.Getenv(preset.apiKeyEnv)) != "":
				extra = " " + m.styles.ok.Render("✓ found in env")
				apiKeyHint = m.styles.ok.Render(fmt.Sprintf("✓ Found %s in environment — no need to override, or paste a key to save in settings.json", preset.apiKeyEnv))
			case val == "":
				if preset.apiKeyEnv != "" {
					apiKeyHint = m.styles.warn.Render(fmt.Sprintf("! %s not found in environment — paste your API key here, or set it in your shell", preset.apiKeyEnv))
				}
			case config.LooksLikeEnvVar(val):
				if strings.TrimSpace(os.Getenv(val)) != "" {
					extra = " " + m.styles.ok.Render("✓ found in env")
					apiKeyHint = m.styles.ok.Render(fmt.Sprintf("✓ Found %s in environment — leave as-is, or paste a key directly to override in settings.json", val))
				} else {
					extra = " " + m.styles.warn.Render("! not in env")
					apiKeyHint = m.styles.warn.Render(fmt.Sprintf("! %s is not set in your environment — paste a key directly here, or export %s in your shell", val, val))
				}
			default:
				extra = " " + m.styles.ok.Render("✓ key -> settings.json")
				if preset.apiKeyEnv != "" && strings.TrimSpace(os.Getenv(preset.apiKeyEnv)) != "" {
					apiKeyHint = m.styles.ok.Render(fmt.Sprintf("✓ Override key will be saved in ~/.oval/settings.json (%s also found in env)", preset.apiKeyEnv))
				} else {
					apiKeyHint = m.styles.ok.Render("✓ API key will be saved directly in ~/.oval/settings.json (mode 0600)")
				}
			}
		}

		fmt.Fprintf(&b, "%s %s%s\n", lStyle.Render(f.label+":"), f.input.View(), extra)
		if apiKeyHint != "" {
			fmt.Fprintf(&b, "%s %s\n", strings.Repeat(" ", 19), apiKeyHint)
		}

		// Render live filterable model dropdown directly under Default Model when focused.
		if f.kind == fieldDefaultModel && i == m.formFocus && len(m.catalog) > 0 {
			matches := m.filteredModels()
			if len(matches) > 0 {
				var lines []string
				shown := min(len(matches), 6)
				for j := 0; j < shown; j++ {
					item := matches[j]
					ctxBadge := ""
					if item.ContextWindow > 0 {
						ctxBadge = "  " + m.styles.muted.Render(formatContextShort(item.ContextWindow))
					}
					if m.dropdownActive && j == m.dropdownIdx {
						lines = append(lines, m.styles.dropdownSel.Render("▸ "+item.ID)+ctxBadge)
					} else {
						lines = append(lines, m.styles.dropdownItem.Render("  "+item.ID)+ctxBadge)
					}
				}
				if len(matches) > shown {
					lines = append(lines, m.styles.muted.Render(fmt.Sprintf("  … %d more matches (type to filter)", len(matches)-shown)))
				}
				b.WriteString(m.styles.dropdownBox.Render(strings.Join(lines, "\n")) + "\n")
			}
		}
	}

	b.WriteString("\n")
	if m.probing {
		b.WriteString(m.spin.View() + " " + m.styles.muted.Render(m.probeMsg))
	} else if m.probeMsg != "" {
		if m.probeOK {
			b.WriteString(m.styles.ok.Render("✓ ") + m.styles.subtitle.Render(m.probeMsg))
		} else {
			b.WriteString(m.styles.warn.Render("! ") + m.styles.muted.Render(m.probeMsg))
		}
	} else {
		b.WriteString(m.styles.muted.Render("Tip: press Ctrl+T to refresh models from endpoint, or type any model ID."))
	}

	b.WriteString("\n\n")
	if m.formFocus >= 0 && m.formFocus < len(m.fields) && m.fields[m.formFocus].kind == fieldDefaultModel && len(m.catalog) > 0 {
		b.WriteString(m.styles.keyHint.Render("Type to filter  •  ↑/↓ pick model  •  Enter accept/next  •  Tab next field  •  Esc back"))
	} else {
		b.WriteString(m.styles.keyHint.Render("Tab/↑/↓ field  •  Ctrl+T fetch models  •  Enter next  •  Esc back"))
	}
	return b.String()
}

func (m *Model) viewSandboxStep() string {
	var b strings.Builder
	b.WriteString(m.styles.subtitle.Render("Configure Docker Sandbox (SBX) workspace defaults:"))
	b.WriteString("\n\n")

	fmt.Fprintf(&b, "%s %s\n",
		m.styles.label.Render("Workspace Mode:"),
		m.styles.ok.Render("Direct Mode (RW — Phase 1 MVP)")+" "+m.styles.muted.Render("(Clone Mode in Phase 2)"),
	)

	l0 := m.styles.label
	if m.sbxFocus == 0 {
		l0 = m.styles.labelAct
	}
	persistBtn := m.styles.toggleOff.Render("Persist per workspace")
	ephBtn := m.styles.toggleOff.Render("Ephemeral per session")
	if m.lifecycleIdx == 0 {
		persistBtn = m.styles.toggleOn.Render("Persist per workspace")
	} else {
		ephBtn = m.styles.toggleOn.Render("Ephemeral per session")
	}
	fmt.Fprintf(&b, "%s %s %s\n", l0.Render("Sandbox Lifecycle:"), persistBtn, ephBtn)

	l1 := m.styles.label
	if m.sbxFocus == 1 {
		l1 = m.styles.labelAct
	}
	denyBtn := m.styles.toggleOff.Render("Deny all (Recommended)")
	allowBtn := m.styles.toggleOff.Render("Allow all")
	if m.networkIdx == 0 {
		denyBtn = m.styles.toggleOn.Render("Deny all (Recommended)")
	} else {
		allowBtn = m.styles.toggleOn.Render("Allow all")
	}
	fmt.Fprintf(&b, "%s %s %s\n", l1.Render("Network Egress:"), denyBtn, allowBtn)

	if m.networkIdx == 0 {
		l2 := m.styles.label
		if m.sbxFocus == 2 {
			l2 = m.styles.labelAct
		}
		fmt.Fprintf(&b, "%s %s\n", l2.Render("Allow Hosts:"), m.allowHostsIn.View())
	}

	l3 := m.styles.label
	if m.sbxFocus == 3 {
		l3 = m.styles.labelAct
	}
	fmt.Fprintf(&b, "%s %s\n", l3.Render("Sandbox Kit:"), m.kitIn.View())

	b.WriteString("\n")
	b.WriteString(m.styles.muted.Render("Tools execute inside the microVM by default (host_allowlist: [])."))
	b.WriteString("\n\n")
	b.WriteString(m.styles.keyHint.Render("Tab/↑/↓ field  •  ←/→/Space toggle  •  Enter toolchains  •  Esc back"))
	return b.String()
}

func (m *Model) viewKitFeaturesStep() string {
	var b strings.Builder
	b.WriteString(m.styles.subtitle.Render("Select optional sandbox toolchains & CLI tools (installed into microVMs on reset):"))
	b.WriteString("\n\n")
	for i, f := range m.kitFeatures {
		cursor := "  "
		if i == m.kitFeatIdx {
			cursor = m.styles.selected.Render("▸ ")
		}
		check := m.styles.muted.Render("[ ]")
		if m.kitSelected[f.Name] {
			check = m.styles.ok.Render("[x]")
		}
		name := m.styles.unselect.Render(f.DisplayName)
		if i == m.kitFeatIdx {
			name = m.styles.selected.Render(f.DisplayName)
		}
		fmt.Fprintf(&b, "%s%s %s %s\n", cursor, check, name, m.styles.muted.Render("("+f.Name+")"))
		fmt.Fprintf(&b, "      %s\n", m.styles.muted.Render(f.Description))
	}
	b.WriteString("\n")
	b.WriteString(m.styles.muted.Render("Base sbx/shell already includes git, rg, make, curl, and python3. Existing VMs require `ov --reset-sandbox` or `/sandbox reset`."))
	b.WriteString("\n\n")
	b.WriteString(m.styles.keyHint.Render("↑/↓ move  •  Space toggle  •  Enter review  •  Esc back"))
	return b.String()
}

func (m *Model) viewReviewStep() string {
	profileName, prof, _ := m.buildModelProfile()
	if m.opts.SandboxOnly && m.existing.DefaultModel != "" {
		profileName = m.existing.DefaultModel
		prof = m.existing.Models[profileName]
	}
	sbx := m.buildSandboxConfig()

	var b strings.Builder
	b.WriteString(m.styles.subtitle.Render("Review configuration & environment checks:"))
	b.WriteString("\n\n")

	fmt.Fprintf(&b, "%s %s\n", m.styles.label.Render("Config File:"), m.opts.GlobalDir+"/settings.json")
	fmt.Fprintf(&b, "%s %s (%s / %s)\n", m.styles.label.Render("Default Model:"), profileName, prof.Dialect, prof.Model)
	fmt.Fprintf(&b, "%s %s\n", m.styles.label.Render("Endpoint:"), prof.BaseURL)
	if src := prof.APIKeySource(); src != "" {
		fmt.Fprintf(&b, "%s %s\n", m.styles.label.Render("API Key:"), m.styles.ok.Render(src))
	} else if envName := prof.ConfiguredEnvVar(); envName != "" {
		fmt.Fprintf(&b, "%s %s\n", m.styles.label.Render("API Key:"), m.styles.warn.Render("env "+envName+" (not set yet)"))
	}
	if prof.ContextWindow > 0 {
		fmt.Fprintf(&b, "%s %d tokens\n", m.styles.label.Render("Context Window:"), prof.ContextWindow)
	}
	fmt.Fprintf(&b, "%s mode=%s, lifecycle=%s, network=%s, kit=%s\n",
		m.styles.label.Render("Sandbox:"), sbx.Mode, sbx.Lifecycle, sbx.Network.DefaultPolicy, sbx.Kit)
	featSummary := "none (base sbx/shell only)"
	if len(sbx.Features) > 0 {
		featSummary = strings.Join(sbx.Features, ", ")
	}
	fmt.Fprintf(&b, "%s %s\n", m.styles.label.Render("Toolchains:"), featSummary)

	b.WriteString("\n")
	if m.checking {
		b.WriteString(m.spin.View() + " " + m.styles.muted.Render("Running LLM, KVM, and Docker Sandboxes checks..."))
	} else if m.checkDone {
		if m.llmCheckOK {
			fmt.Fprintf(&b, "%s %s\n", m.styles.ok.Render("✓ LLM:"), m.llmCheckMsg)
		} else {
			fmt.Fprintf(&b, "%s %s\n", m.styles.warn.Render("! LLM:"), m.llmCheckMsg)
		}

		if m.hostEnv.KVMRequired {
			switch {
			case m.hostEnv.KVMAvailable:
				fmt.Fprintf(&b, "%s /dev/kvm accessible\n", m.styles.ok.Render("✓ KVM:"))
			case m.hostEnv.KVMGroupConfigured && m.hostEnv.DaemonRunning && m.hostEnv.DaemonHasKVM:
				fmt.Fprintf(&b, "%s sandboxd has kvm group (open a new shell for direct /dev/kvm)\n", m.styles.ok.Render("✓ KVM:"))
			case m.hostEnv.KVMGroupConfigured:
				fmt.Fprintf(&b, "%s in kvm group — restart daemon from a new shell or press [i]\n", m.styles.warn.Render("! KVM:"))
			case !m.hostEnv.KVMDeviceExists:
				fmt.Fprintf(&b, "%s /dev/kvm not found (enable nested virtualization in WSL2/BIOS)\n", m.styles.err.Render("✖ KVM:"))
			default:
				fmt.Fprintf(&b, "%s /dev/kvm not accessible yet (missing kvm group membership)\n", m.styles.warn.Render("! KVM:"))
			}
		}

		if m.hostEnv.SBXInstalled {
			fmt.Fprintf(&b, "%s installed (%s)\n", m.styles.ok.Render("✓ sbx CLI:"), m.hostEnv.SBXPath)
		} else {
			fmt.Fprintf(&b, "%s not installed yet\n", m.styles.warn.Render("! sbx CLI:"))
		}

		if m.hostEnv.SBXInstalled {
			if m.hostEnv.PolicyInitialized {
				fmt.Fprintf(&b, "%s local policy initialized\n", m.styles.ok.Render("✓ SBX policy:"))
			} else {
				fmt.Fprintf(&b, "%s local policy not initialized (run `sbx policy init deny-all`)\n", m.styles.warn.Render("! SBX policy:"))
			}
		}

		if m.preflightEr == nil {
			fmt.Fprintf(&b, "%s ready (host_path=%v, policies=%v)\n",
				m.styles.ok.Render("✓ SBX daemon:"), m.preflight.SupportsHostPath, m.preflight.SupportsPolicies)
		} else {
			fmt.Fprintf(&b, "%s not ready yet (%v)\n", m.styles.warn.Render("! SBX daemon:"), m.preflightEr)
		}

		if m.provisionMsg != "" {
			fmt.Fprintf(&b, "\n%s\n", m.styles.muted.Render(m.provisionMsg))
		}

		if len(m.provisionPlan) > 0 {
			fmt.Fprintf(&b, "\n%s\n",
				m.styles.selected.Render(fmt.Sprintf("▸ Press [i] to install & configure SBX / KVM now (%d step(s))", len(m.provisionPlan))))
		}
	}

	b.WriteString("\n")
	if m.checkDone && len(m.provisionPlan) > 0 {
		b.WriteString(m.styles.keyHint.Render("i install/configure SBX & KVM  •  Enter save & finish  •  r re-check  •  Esc back  •  q cancel"))
	} else {
		b.WriteString(m.styles.keyHint.Render("Enter save & finish  •  r re-check  •  Esc back  •  q/Ctrl+C cancel"))
	}
	return b.String()
}

func (m *Model) viewProvisionConfirmStep() string {
	var b strings.Builder
	b.WriteString(m.styles.subtitle.Render("The following host commands will run interactively in your terminal:"))
	b.WriteString("\n\n")

	for i, step := range m.provisionPlan {
		sudoTag := ""
		if step.NeedsSudo {
			sudoTag = " " + m.styles.warn.Render("(requires sudo)")
		}
		fmt.Fprintf(&b, "%s %s%s\n", m.styles.selected.Render(fmt.Sprintf("%d.", i+1)), m.styles.unselect.Render(step.Title), sudoTag)
		fmt.Fprintf(&b, "   %s\n", m.styles.muted.Render(step.Description))
		for _, c := range step.Commands {
			fmt.Fprintf(&b, "   %s\n", m.styles.dropdownItem.Render("$ "+c))
		}
		b.WriteString("\n")
	}

	b.WriteString(m.styles.muted.Render("You will return to ovalcode setup automatically when finished to verify status."))
	b.WriteString("\n\n")
	b.WriteString(m.styles.keyHint.Render("Enter / y run these steps now  •  Esc / n cancel and go back"))
	return b.String()
}

func formatContextShort(n int) string {
	if n >= 1_000_000 {
		return fmt.Sprintf("%.1fM ctx", float64(n)/1_000_000.0)
	}
	if n >= 1000 {
		return fmt.Sprintf("%dk ctx", n/1000)
	}
	return fmt.Sprintf("%d ctx", n)
}
