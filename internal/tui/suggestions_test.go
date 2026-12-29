package tui

import (
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/LukeKvamme/ovalcode/internal/config"
	"github.com/LukeKvamme/ovalcode/internal/core"
)

func newSuggestionTestApp(t *testing.T) *App {
	t.Helper()
	cfg, err := config.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Settings.Models = map[string]config.ModelProfile{
		"test-model":      {Model: "test/model", Dialect: config.DialectOpenAICompat},
		"default-profile": {Model: "default/model", Dialect: config.DialectOpenAICompat},
	}
	eng := &stubEngine{cfg: cfg, events: make(chan core.Event, 4)}
	app := NewApp(eng)
	app.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	return app
}

func suggestionInsertions(app *App) []string {
	var out []string
	for _, suggestion := range app.suggestions {
		out = append(out, suggestion.insertText)
	}
	return out
}

func requireSuggestions(t *testing.T, app *App, input string, want ...string) {
	t.Helper()
	app.composer.SetValue(input)
	app.syncSuggestions()
	got := suggestionInsertions(app)
	if len(got) != len(want) {
		t.Fatalf("%q suggestions = %v, want %v", input, got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%q suggestions = %v, want %v", input, got, want)
		}
	}
}

func requireSingleSuggestion(t *testing.T, app *App, input, want string) {
	t.Helper()
	requireSuggestions(t, app, input, want)
}

func TestTopLevelAliasesCompleteToCanonicalCommands(t *testing.T) {
	app := newSuggestionTestApp(t)
	tests := []struct {
		input string
		want  string
	}{
		{"/effort l", "/thinking low"},
		{"/thinking l", "/thinking low"},
		{"/effort med", "/thinking medium"},
		{"/effort minimal", "/thinking low"},
		{"/effort disabled", "/thinking off"},
		{"/effort xhigh", "/thinking max"},
		{"/reload", "/refresh"},
		{"/exit", "/quit"},
		{"/set", "/settings"},
		{"/resume", "/sessions"},
		{"/search", "/find "},
		{"/clear", "/new"},
	}
	for _, test := range tests {
		t.Run(test.input, func(t *testing.T) {
			requireSingleSuggestion(t, app, test.input, test.want)
		})
	}

	app.composer.SetValue("/")
	app.syncSuggestions()
	for _, suggestion := range app.suggestions {
		for _, name := range append([]string{suggestion.insertText}, suggestion.label) {
			switch name {
			case "/effort", "/resume", "/set", "/search", "/reload", "/exit", "/clear", "/show-thinking", "/show-tools":
				t.Errorf("bare / displayed alias %q as a separate command", name)
			}
		}
	}
}

func TestAmbiguousPrefixesShowCanonicalChoices(t *testing.T) {
	app := newSuggestionTestApp(t)
	requireSuggestions(t, app, "/show-thinking", "/thinking-box on", "/thinking-box off")
	requireSuggestions(t, app, "/show-tools", "/tool-box on", "/tool-box off")
	requireSuggestions(t, app, "/git s", "/git changes", "/git sync")
	requireSuggestions(t, app, "/effort m", "/thinking low", "/thinking medium", "/thinking max")
	requireSuggestions(t, app, "/compact 7", "/compact 70%", "/compact 75%")
}

func TestNestedCommandAliasesCompleteToCanonicalValues(t *testing.T) {
	app := newSuggestionTestApp(t)
	tests := []struct {
		input string
		want  string
	}{
		{"/git status", "/git changes"},
		{"/git diff", "/git changes"},
		{"/git remote", "/git sync"},
		{"/git push", "/git sync"},
		{"/git pull", "/git sync"},
		{"/git fetch", "/git sync"},
		{"/git branch", "/git branches"},
		{"/git br", "/git branches"},
		{"/git worktree", "/git worktrees"},
		{"/git wt", "/git worktrees"},
		{"/git log", "/git history"},
		{"/git tree", "/git history"},
		{"/git graph", "/git history"},
		{"/default effort", "/default thinking"},
		{"/default th", "/default thinking"},
		{"/model set-default", "/model default"},
		{"/copy last", "/copy"},
		{"/copy block", "/copy code"},
		{"/copy session", "/copy all"},
		{"/copy transcript", "/copy all"},
		{"/compact status", "/compact status"},
		{"/compact auto", "/compact status"},
		{"/compact none", "/compact off"},
		{"/compact disabled", "/compact off"},
		{"/sandbox status", "/sandbox status"},
		{"/sandbox net off", "/sandbox net offline"},
		{"/sandbox net deny", "/sandbox net offline"},
		{"/sandbox net deny_all", "/sandbox net offline"},
		{"/sandbox net deny-all", "/sandbox net offline"},
		{"/sandbox net on", "/sandbox net online"},
		{"/sandbox net allow", "/sandbox net online"},
		{"/sandbox net allow_all", "/sandbox net online"},
		{"/sandbox net allow-all", "/sandbox net online"},
		{"/thinking-box yes", "/thinking-box on"},
		{"/thinking-box hide", "/thinking-box off"},
		{"/tool-box true", "/tool-box on"},
		{"/tool-box no", "/tool-box off"},
	}
	for _, test := range tests {
		t.Run(test.input, func(t *testing.T) {
			requireSingleSuggestion(t, app, test.input, test.want)
		})
	}
}

func TestModelDefaultActionAndProfilesAreBothSuggested(t *testing.T) {
	app := newSuggestionTestApp(t)
	requireSuggestions(t, app, "/model default", "/model default", "/model default-profile")
}

func TestRootCommandArgumentsRemainComplete(t *testing.T) {
	app := newSuggestionTestApp(t)
	requireSuggestions(t, app, "/sandbox ", "/sandbox status", "/sandbox net offline", "/sandbox net online")
	requireSuggestions(t, app, "/sandbox net", "/sandbox net offline", "/sandbox net online")
	requireSuggestions(t, app, "/sandbox network", "/sandbox net offline", "/sandbox net online")
	requireSuggestions(t, app, "/model", "/model default-profile", "/model test-model")
	requireSuggestions(t, app, "/model ", "/model default-profile", "/model test-model")
	requireSuggestions(t, app, "/agent", "/agent default")
	requireSuggestions(t, app, "/agent ", "/agent default")
	requireSuggestions(t, app, "/copy ", "/copy", "/copy code", "/copy all")
}

func TestSandboxNetworkAliasSuggestsBothPolicies(t *testing.T) {
	app := newSuggestionTestApp(t)
	app.composer.SetValue("/sandbox network ")
	app.syncSuggestions()
	got := suggestionInsertions(app)
	want := []string{"/sandbox net offline", "/sandbox net online"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("sandbox network suggestions = %v, want %v", got, want)
	}
	// Partial/non-canonical first args must not suggest policies that dispatch rejects.
	app.composer.SetValue("/sandbox ne offline")
	app.syncSuggestions()
	if len(app.suggestions) != 0 {
		t.Fatalf("expected no policy suggestions for partial '/sandbox ne offline', got %v", suggestionInsertions(app))
	}
}

func TestCanonicalOptionResolutionMatchesSuggestions(t *testing.T) {
	for _, option := range gitOptions {
		for _, alias := range option.aliases {
			if got := canonicalOption(alias, gitOptions); got != option.name {
				t.Errorf("canonicalOption(%q) = %q, want %q", alias, got, option.name)
			}
		}
	}
	for _, option := range copyOptions {
		for _, alias := range option.aliases {
			if alias != "" && canonicalOption(alias, copyOptions) != option.name {
				t.Errorf("copy alias %q did not resolve to %q", alias, option.name)
			}
		}
	}
}

func TestBoxCommandAliasesRemainDispatchable(t *testing.T) {
	app := newSuggestionTestApp(t)
	app.handleSlashCommand("/show-thinking on")
	if !app.showThinkingTile {
		t.Fatal("legacy /show-thinking alias did not enable Thinking box")
	}
	app.handleSlashCommand("/show-tools on")
	if !app.showToolsTile {
		t.Fatal("legacy /show-tools alias did not enable Tools box")
	}
	app.handleSlashCommand("/thinking-box off")
	app.handleSlashCommand("/tool-box off")
	if app.showThinkingTile || app.showToolsTile {
		t.Fatal("canonical box commands did not disable their tiles")
	}
}
