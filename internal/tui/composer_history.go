package tui

import (
	"charm.land/bubbles/v2/textarea"
)

// composerHistoryState preserves an in-progress draft (including caret position)
// and any temporary edits made to recalled entries while navigating prompt history.
type composerHistoryState struct {
	active    bool
	draft     string
	draftLine int
	draftCol  int
	edits     map[int]string
}

func (s *composerHistoryState) reset() {
	s.active = false
	s.draft = ""
	s.draftLine = 0
	s.draftCol = 0
	s.edits = nil
}

func (a *App) recordHistorySubmit(text string) {
	a.inputHistory = append(a.inputHistory, text)
	a.historyCursor = len(a.inputHistory)
	a.historyNav.reset()
}

func (a *App) resetHistoryNav() {
	a.historyCursor = len(a.inputHistory)
	a.historyNav.reset()
}

func (a *App) navigateHistoryUp() bool {
	if a.composer.Line() != 0 || len(a.inputHistory) == 0 || a.historyCursor <= 0 {
		return false
	}
	if !a.historyNav.active {
		a.historyNav.active = true
		a.historyNav.draft = a.composer.Value()
		a.historyNav.draftLine = a.composer.Line()
		a.historyNav.draftCol = a.composer.Column()
		a.historyNav.edits = make(map[int]string)
	} else {
		a.saveHistoryRecallEdit()
	}

	a.historyCursor--
	text := a.inputHistory[a.historyCursor]
	if edited, ok := a.historyNav.edits[a.historyCursor]; ok {
		text = edited
	}
	a.composer.SetValue(text)
	a.composer.MoveToEnd()
	a.syncComposerHeight()
	return true
}

func (a *App) navigateHistoryDown() bool {
	if a.composer.Line() != a.composer.LineCount()-1 || len(a.inputHistory) == 0 || a.historyCursor >= len(a.inputHistory) {
		return false
	}
	if a.historyNav.active {
		a.saveHistoryRecallEdit()
	}

	a.historyCursor++
	if a.historyCursor == len(a.inputHistory) {
		if a.historyNav.active {
			draft := a.historyNav.draft
			line := a.historyNav.draftLine
			col := a.historyNav.draftCol
			a.historyNav.reset()
			a.composer.SetValue(draft)
			a.syncComposerHeight()
			moveComposerCaret(&a.composer, line, col)
		} else {
			a.composer.Reset()
			a.syncComposerHeight()
		}
		return true
	}

	text := a.inputHistory[a.historyCursor]
	if a.historyNav.active {
		if edited, ok := a.historyNav.edits[a.historyCursor]; ok {
			text = edited
		}
	}
	a.composer.SetValue(text)
	a.composer.MoveToEnd()
	a.syncComposerHeight()
	return true
}

func (a *App) saveHistoryRecallEdit() {
	if !a.historyNav.active || a.historyCursor < 0 || a.historyCursor >= len(a.inputHistory) {
		return
	}
	if a.historyNav.edits == nil {
		a.historyNav.edits = make(map[int]string)
	}
	cur := a.composer.Value()
	if cur != a.inputHistory[a.historyCursor] {
		a.historyNav.edits[a.historyCursor] = cur
	} else {
		delete(a.historyNav.edits, a.historyCursor)
	}
}

func moveComposerCaret(ta *textarea.Model, targetLine, targetCol int) {
	if ta.LineCount() == 0 {
		return
	}
	if targetLine < 0 {
		targetLine = 0
	}
	if last := ta.LineCount() - 1; targetLine > last {
		targetLine = last
	}
	// Guard loop count so wrapped lines can never spin indefinitely.
	maxSteps := max(16, ta.LineCount()*8)
	for range maxSteps {
		cur := ta.Line()
		if cur == targetLine {
			break
		}
		if cur < targetLine {
			ta.CursorDown()
		} else {
			ta.CursorUp()
		}
		if ta.Line() == cur {
			// If CursorDown/Up stepped within a wrapped visual row, keep trying up to maxSteps.
			continue
		}
	}
	if targetCol < 0 {
		targetCol = 0
	}
	ta.SetCursorColumn(targetCol)
}
