package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/LukeKvamme/ovalcode/internal/core"
)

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
