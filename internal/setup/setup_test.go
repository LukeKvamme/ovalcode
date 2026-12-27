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
	mockSandbox := sandbox.NewMockProvider()

	m, err := NewModel(Options{
		GlobalDir:       globalDir,
		SandboxProvider: mockSandbox,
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

	// Step 1 -> Step 2 (Sandbox: add RO path) -> Step 3 (Review) -> Save.
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(*Model)
	m.roPathsIn.SetValue("/opt/godot, ~/my-sdk")

	next, checkCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(*Model)
	if m.step != stepReview {
		t.Fatalf("expected stepReview, got %v", m.step)
	}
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
	if len(loaded.Settings.Sandbox.ROPaths) != 2 || loaded.Settings.Sandbox.ROPaths[0] != "/opt/godot" {
		t.Errorf("saved Sandbox.ROPaths = %v, want [/opt/godot ~/my-sdk]", loaded.Settings.Sandbox.ROPaths)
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
	mockSandbox := sandbox.NewMockProvider()

	m, err := NewModel(Options{
		GlobalDir:       globalDir,
		SandboxProvider: mockSandbox,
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

	// Save with env var reference first (stepModel -> stepSandbox -> stepReview -> Save).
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
	m2, err := NewModel(Options{GlobalDir: globalDir, SandboxProvider: mockSandbox})
	if err != nil {
		t.Fatal(err)
	}
	m2.providerIdx = 2
	next, _ = m2.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m2 = next.(*Model)
	m2.fields[m2.fieldIndex(fieldAPIKey)].input.SetValue("sk-or-v1-manual-override")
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
	// 1. Linux/WSL2 host missing bwrap -> 1 step (install_bwrap).
	plan := BuildProvisionPlan(sandbox.HostEnvStatus{
		GOOS:           "linux",
		BwrapInstalled: false,
	}, config.SandboxBackendAuto)
	if len(plan) != 1 || plan[0].ID != "install_bwrap" {
		t.Fatalf("expected 1 install_bwrap step, got %+v", plan)
	}

	// 2. Linux host with bwrap installed -> 0 steps.
	plan2 := BuildProvisionPlan(sandbox.HostEnvStatus{
		GOOS:           "linux",
		BwrapInstalled: true,
		BwrapUsable:    true,
	}, config.SandboxBackendAuto)
	if len(plan2) != 0 {
		t.Fatalf("expected 0 steps when bwrap installed, got %+v", plan2)
	}

	// 3. macOS (Seatbelt built-in) or unsandboxed backend=none -> 0 steps.
	if p := BuildProvisionPlan(sandbox.HostEnvStatus{GOOS: "darwin", SeatbeltAvailable: true}, config.SandboxBackendAuto); len(p) != 0 {
		t.Fatalf("expected 0 steps on macOS, got %+v", p)
	}
	if p := BuildProvisionPlan(sandbox.HostEnvStatus{GOOS: "linux", BwrapInstalled: false}, config.SandboxBackendNone); len(p) != 0 {
		t.Fatalf("expected 0 steps for backend=none, got %+v", p)
	}

	// 4. Verify SandboxOnly jump + 'i' confirm preview + Esc back.
	mockSandbox := sandbox.NewMockProvider()
	mockSandbox.PreflightErr = os.ErrNotExist
	m, err := NewModel(Options{
		GlobalDir:       t.TempDir(),
		SandboxProvider: mockSandbox,
		SandboxOnly:     true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if m.step != stepReview {
		t.Fatalf("expected SandboxOnly to start on stepReview, got %v", m.step)
	}
	next, _ := m.Update(systemCheckMsg{
		hostEnv:    sandbox.HostEnvStatus{GOOS: "linux", BwrapInstalled: false},
		sandboxErr: os.ErrNotExist,
	})
	m = next.(*Model)
	if len(m.provisionPlan) != 1 {
		t.Fatalf("expected 1 step in model provisionPlan, got %d", len(m.provisionPlan))
	}

	next, _ = m.Update(tea.KeyPressMsg{Code: 'i', Text: "i"})
	m = next.(*Model)
	if m.step != stepProvisionConfirm {
		t.Fatalf("expected stepProvisionConfirm on 'i', got %v", m.step)
	}
	if !strings.Contains(m.View().Content, "bubblewrap") {
		t.Errorf("expected command preview to show bubblewrap install command:\n%s", m.View().Content)
	}

	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = next.(*Model)
	if m.step != stepReview {
		t.Fatalf("expected Esc to return to stepReview, got %v", m.step)
	}
}
