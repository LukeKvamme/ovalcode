package setup

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/LukeKvamme/ovalcode/internal/config"
	"github.com/LukeKvamme/ovalcode/internal/sandbox"
)

func TestSetupWizardOllamaFlowAndSave(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("OPENROUTER_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/tags" {
			_, _ = w.Write([]byte(`{"models":[{"name":"qwen2.5-coder:32b"}]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	globalDir := t.TempDir()
	mockSbx := sandbox.NewMockProvider()

	m, err := NewModel(Options{
		GlobalDir:       globalDir,
		SandboxProvider: mockSbx,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Step 0 -> Step 1 (Ollama preset index 0).
	next, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(*Model)
	if m.step != stepModel {
		t.Fatalf("expected stepModel, got %v", m.step)
	}
	if m.fieldIndex(fieldAPIKey) >= 0 {
		t.Fatalf("Ollama local preset should not show API Key field")
	}
	if m.fieldIndex(fieldContextWindow) < 0 {
		t.Fatalf("Ollama local preset should show Context Window field")
	}

	// Point Base URL at mock Ollama server and run probe.
	m.fields[m.fieldIndex(fieldBaseURL)].input.SetValue(srv.URL)
	probeCmd := m.probeCurrentEndpointCmd()
	next, _ = m.Update(probeCmd())
	m = next.(*Model)
	if !m.probeOK || m.fieldValue(fieldDefaultModel) != "qwen2.5-coder:32b" {
		t.Fatalf("expected probe to discover qwen2.5-coder:32b, got ok=%v model=%q msg=%q",
			m.probeOK, m.fieldValue(fieldDefaultModel), m.probeMsg)
	}

	// Step 1 -> Step 2 (Sandbox) -> Step 3 (Toolchains: toggle go) -> Step 4 (Review) -> Save.
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(*Model)
	m.allowHostsIn.SetValue("proxy.golang.org, registry.npmjs.org")

	// Enter -> stepKitFeatures, Space toggles first feature ("go"), Enter -> stepReview.
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(*Model)
	if m.step != stepKitFeatures {
		t.Fatalf("expected stepKitFeatures, got %v", m.step)
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeySpace})
	m = next.(*Model)

	next, checkCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(*Model)
	if checkCmd != nil {
		next, _ = m.Update(checkCmd())
		m = next.(*Model)
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(*Model)
	if !m.result.Saved {
		t.Fatalf("expected Saved=true, err=%q", m.formErr)
	}

	loaded, err := config.Load(globalDir, t.TempDir())
	if err != nil {
		t.Fatalf("config.Load after setup failed: %v", err)
	}
	prof, ok := loaded.Model("local-ollama")
	if !ok || prof.Model != "qwen2.5-coder:32b" || prof.BaseURL != srv.URL {
		t.Errorf("unexpected saved profile: %+v (ok=%v)", prof, ok)
	}
	if len(loaded.Settings.Sandbox.Features) != 1 || loaded.Settings.Sandbox.Features[0] != "go" {
		t.Errorf("saved Sandbox.Features = %v, want [go]", loaded.Settings.Sandbox.Features)
	}
}

func TestSetupWizardOpenRouterEnvDetectedAndLiteralOverride(t *testing.T) {
	// Case 1: OPENROUTER_API_KEY is already set in env -> clearly marked in setup and saved as env var name.
	t.Setenv("OPENROUTER_API_KEY", "sk-or-env-already-set")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/models" {
			_, _ = w.Write([]byte(`{"data":[{"id":"anthropic/claude-sonnet-4","context_length":200000},{"id":"meta/muse-ember-1.1","context_length":1000000}]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	globalDir := t.TempDir()
	mockSbx := sandbox.NewMockProvider()

	m, err := NewModel(Options{
		GlobalDir:       globalDir,
		SandboxProvider: mockSbx,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Select OpenRouter preset (index 2) and enter Step 1.
	m.providerIdx = 2
	next, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(*Model)
	if m.fieldIndex(fieldContextWindow) >= 0 {
		t.Fatalf("OpenRouter preset should NOT show Context Window field")
	}

	// Verify UI clearly indicates OPENROUTER_API_KEY was found in environment!
	viewStr := m.View().Content
	if !strings.Contains(viewStr, "Found OPENROUTER_API_KEY in environment") {
		t.Errorf("expected setup view to clearly show OPENROUTER_API_KEY was found in env:\n%s", viewStr)
	}
	if m.fieldValue(fieldAPIKey) != "OPENROUTER_API_KEY" {
		t.Errorf("expected API key field pre-filled with OPENROUTER_API_KEY, got %q", m.fieldValue(fieldAPIKey))
	}

	// Save without overriding -> settings.json stores "api_key": "OPENROUTER_API_KEY".
	m.fields[m.fieldIndex(fieldBaseURL)].input.SetValue(srv.URL + "/api/v1")
	next, _ = m.Update(m.probeCurrentEndpointCmd()())
	m = next.(*Model)

	// Filter dropdown for "muse" and pick meta/muse-ember-1.1.
	modelIdx := m.fieldIndex(fieldDefaultModel)
	m.focusModelField(modelIdx)
	m.fields[modelIdx].input.SetValue("muse")
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	m = next.(*Model)
	if !m.dropdownActive {
		t.Fatal("expected Down key on Default Model to activate dropdown")
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(*Model)
	if m.fieldValue(fieldDefaultModel) != "meta/muse-ember-1.1" {
		t.Fatalf("expected dropdown selection meta/muse-ember-1.1, got %q", m.fieldValue(fieldDefaultModel))
	}

	// Save with env var reference first (stepModel -> stepSandbox -> stepKitFeatures -> stepReview -> Save).
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(*Model)
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(*Model)
	next, checkCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(*Model)
	if checkCmd != nil {
		next, _ = m.Update(checkCmd())
		m = next.(*Model)
	}
	if !m.llmCheckOK {
		t.Fatalf("expected llmCheckOK=true when env var is set, msg=%q", m.llmCheckMsg)
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(*Model)

	loaded, err := config.Load(globalDir, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	prof, _ := loaded.Model("openrouter")
	if prof.APIKey != "OPENROUTER_API_KEY" || prof.ResolveAPIKey() != "sk-or-env-already-set" {
		t.Fatalf("expected settings.json api_key=OPENROUTER_API_KEY resolving env, got api_key=%q resolved=%q",
			prof.APIKey, prof.ResolveAPIKey())
	}

	// Case 2: User explicitly pastes an override key -> stored directly in settings.json and used at runtime.
	m2, err := NewModel(Options{GlobalDir: globalDir, SandboxProvider: mockSbx})
	if err != nil {
		t.Fatal(err)
	}
	m2.providerIdx = 2
	next, _ = m2.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m2 = next.(*Model)
	m2.fields[m2.fieldIndex(fieldAPIKey)].input.SetValue("sk-or-v1-manual-override")
	next, _ = m2.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m2 = next.(*Model)
	next, _ = m2.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m2 = next.(*Model)
	next, checkCmd = m2.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m2 = next.(*Model)
	if checkCmd != nil {
		next, _ = m2.Update(checkCmd())
		m2 = next.(*Model)
	}
	next, _ = m2.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m2 = next.(*Model)
	if !m2.result.Saved {
		t.Fatalf("expected override save to succeed")
	}

	raw, err := os.ReadFile(filepath.Join(globalDir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"api_key": "sk-or-v1-manual-override"`) {
		t.Fatalf("expected literal override key saved in settings.json, got:\n%s", string(raw))
	}

	loaded2, err := config.Load(globalDir, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	prof2, _ := loaded2.Model("openrouter")
	if prof2.ResolveAPIKey() != "sk-or-v1-manual-override" {
		t.Fatalf("expected literal override key at runtime, got %q", prof2.ResolveAPIKey())
	}
}

func TestBuildProvisionPlanAndConfirmFlow(t *testing.T) {
	// 1. Fresh Linux/WSL2 host: missing sbx, missing kvm group, preflight failed -> 3 steps.
	plan := BuildProvisionPlan(sandbox.HostEnvStatus{
		GOOS:               "linux",
		SBXInstalled:       false,
		KVMRequired:        true,
		KVMDeviceExists:    true,
		KVMAvailable:       false,
		KVMGroupConfigured: false,
	}, os.ErrNotExist, config.NetworkPolicyDenyAll)
	if len(plan) != 3 {
		t.Fatalf("expected 3 provision steps, got %d: %+v", len(plan), plan)
	}
	if plan[0].ID != "install_sbx" || plan[1].ID != "grant_kvm" || plan[2].ID != "configure_sbx" {
		t.Errorf("unexpected step order: %+v", plan)
	}
	if !strings.Contains(strings.Join(plan[2].Commands, "\n"), "sbx policy init deny-all") {
		t.Errorf("expected sbx policy init deny-all in configure_sbx commands: %v", plan[2].Commands)
	}

	// 2. sbx installed and kvm already in /etc/group, only daemon/policy missing -> 1 step.
	plan2 := BuildProvisionPlan(sandbox.HostEnvStatus{
		GOOS:               "linux",
		SBXInstalled:       true,
		PolicyInitialized:  false,
		KVMRequired:        true,
		KVMDeviceExists:    true,
		KVMAvailable:       false,
		KVMGroupConfigured: true,
	}, os.ErrNotExist, config.NetworkPolicyAllowAll)
	if len(plan2) != 1 || plan2[0].ID != "configure_sbx" {
		t.Fatalf("expected only configure_sbx step, got %+v", plan2)
	}
	if !strings.Contains(strings.Join(plan2[0].Commands, "\n"), "sbx policy init allow-all") {
		t.Errorf("expected sbx policy init allow-all, got %v", plan2[0].Commands)
	}

	// 3. Everything ready (including policy & daemon kvm) -> empty plan.
	plan3 := BuildProvisionPlan(sandbox.HostEnvStatus{
		GOOS:              "linux",
		SBXInstalled:      true,
		PolicyInitialized: true,
		KVMRequired:       true,
		KVMDeviceExists:   true,
		KVMAvailable:      true,
		DaemonRunning:     true,
		DaemonHasKVM:      true,
	}, nil, config.NetworkPolicyDenyAll)
	if len(plan3) != 0 {
		t.Fatalf("expected 0 steps when ready, got %+v", plan3)
	}

	// 4. Verify SandboxOnly jump + 'i' confirm preview + Esc back.
	mockSbx := sandbox.NewMockProvider()
	mockSbx.PreflightErr = os.ErrNotExist
	m, err := NewModel(Options{
		GlobalDir:       t.TempDir(),
		SandboxProvider: mockSbx,
		SandboxOnly:     true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if m.step != stepReview {
		t.Fatalf("expected SandboxOnly to start on stepReview, got %v", m.step)
	}
	next, _ := m.Update(systemCheckMsg{
		hostEnv: sandbox.HostEnvStatus{GOOS: "linux", KVMRequired: true, KVMDeviceExists: true},
		sbxErr:  os.ErrNotExist,
	})
	m = next.(*Model)
	if len(m.provisionPlan) != 3 {
		t.Fatalf("expected 3 steps in model provisionPlan, got %d", len(m.provisionPlan))
	}

	next, _ = m.Update(tea.KeyPressMsg{Code: 'i', Text: "i"})
	m = next.(*Model)
	if m.step != stepProvisionConfirm {
		t.Fatalf("expected stepProvisionConfirm on 'i', got %v", m.step)
	}
	if !strings.Contains(m.View().Content, "sudo usermod -aG kvm") {
		t.Errorf("expected command preview to show exact kvm command:\n%s", m.View().Content)
	}

	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = next.(*Model)
	if m.step != stepReview {
		t.Fatalf("expected Esc to return to stepReview, got %v", m.step)
	}
}
