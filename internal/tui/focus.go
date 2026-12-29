package tui

import (
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
)

func (a *App) hitTestRightRail(x, y int) string {
	// Header occupies row 0; middle workspace spans rows [1 .. 1+viewport.Height()-1].
	relY := y - 1
	if relY < 0 || relY >= a.viewport.Height() {
		return ""
	}
	if a.narrowDrawerActive() {
		switch {
		case a.gitOpen:
			return "git"
		case a.sessionPickerOpen:
			return "sessions"
		case a.settingsOpen:
			return "settings"
		case a.modelPickerOpen:
			return "models"
		case a.helpOpen:
			return "help"
		}
	}
	railW := a.rightRailWidth()
	if railW <= 0 || x < a.viewport.Width() {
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
		if relY < a.thinkingTileHeight(a.viewport.Height()) {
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
	if a.pendingApproval != nil && a.approvalReviewOpen {
		var cmd tea.Cmd
		a.approvalVP, cmd = a.approvalVP.Update(m)
		return a, cmd
	}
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
	if a.handleComposerClick(m) {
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
