package tui

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
)

type hitActionKind uint8

const (
	hitToggleEntry hitActionKind = iota + 1
	hitCopyCode
	hitCopyCodeLang
	hitToggleCode
)

// hitRegion maps a rendered display coordinate range inside a pane viewport to an action.
// All coordinates are 0-indexed relative to the pane's raw document content.
type hitRegion struct {
	pane     string
	line     int
	x0, x1   int // inclusive display-column range; x1 < 0 matches the entire line
	kind     hitActionKind
	entryID  uint64
	blockKey string
	lang     string
	code     string
}

func (r hitRegion) matches(line, col int) bool {
	if r.line != line {
		return false
	}
	if r.x1 < 0 {
		return true
	}
	return col >= r.x0 && col <= r.x1
}

// hitAt returns the narrowest matching hitRegion at (line, col).
func hitAt(regions []hitRegion, line, col int) (hitRegion, bool) {
	found := false
	var best hitRegion
	bestSpan := int(^uint(0) >> 1)
	for _, r := range regions {
		if !r.matches(line, col) {
			continue
		}
		span := int(^uint(0) >> 2)
		if r.x1 >= r.x0 && r.x1 >= 0 {
			span = r.x1 - r.x0
		}
		if !found || span < bestSpan {
			best = r
			bestSpan = span
			found = true
		}
	}
	return best, found
}

func cloneBoolMapUint64(src map[uint64]bool) map[uint64]bool {
	if len(src) == 0 {
		return nil
	}
	dst := make(map[uint64]bool, len(src))
	maps.Copy(dst, src)
	return dst
}

func cloneBoolMapString(src map[string]bool) map[string]bool {
	if len(src) == 0 {
		return nil
	}
	dst := make(map[string]bool, len(src))
	maps.Copy(dst, src)
	return dst
}

func codeBlockKey(entryID uint64, blockIdx int) string {
	return fmt.Sprintf("%d:%d", entryID, blockIdx)
}

func entryCollapsedCodeSig(entryID uint64, collapsed map[string]bool) string {
	if entryID == 0 || len(collapsed) == 0 {
		return ""
	}
	prefix := fmt.Sprintf("%d:", entryID)
	var keys []string
	for k, v := range collapsed {
		if v && strings.HasPrefix(k, prefix) {
			keys = append(keys, strings.TrimPrefix(k, prefix))
		}
	}
	if len(keys) == 0 {
		return ""
	}
	slices.Sort(keys)
	return strings.Join(keys, ",")
}

func isEntryExpanded(entryID uint64, cfg renderConfig) bool {
	if entryID != 0 && cfg.expandOverrides != nil {
		if v, ok := cfg.expandOverrides[entryID]; ok {
			return v
		}
	}
	return cfg.expandTools
}

func (a *App) hitsForPane(pane string) []hitRegion {
	switch pane {
	case "chat":
		return a.chatHits
	case "tools":
		return a.toolsHits
	default:
		return nil
	}
}

func (a *App) handleHitAction(r hitRegion) tea.Cmd {
	switch r.kind {
	case hitToggleEntry:
		if r.entryID == 0 {
			return nil
		}
		a.toggleEntryExpand(r.entryID)
		return nil

	case hitCopyCode:
		lbl := "code block"
		if r.lang != "" {
			lbl = r.lang + " block"
		}
		return a.copyText(r.code, lbl)

	case hitCopyCodeLang:
		fenced := fmt.Sprintf("```%s\n%s\n```", r.lang, r.code)
		lbl := "fenced block"
		if r.lang != "" {
			lbl = r.lang + " fenced"
		}
		return a.copyText(fenced, lbl)

	case hitToggleCode:
		if r.blockKey == "" {
			return nil
		}
		if a.collapsedCode == nil {
			a.collapsedCode = make(map[string]bool)
		}
		if a.collapsedCode[r.blockKey] {
			delete(a.collapsedCode, r.blockKey)
		} else {
			a.collapsedCode[r.blockKey] = true
		}
		a.refreshViewport()
		return nil
	}
	return nil
}

func (a *App) toggleEntryExpand(entryID uint64) {
	if a.expandOverrides == nil {
		a.expandOverrides = make(map[uint64]bool)
	}
	cur := a.expandTools
	if v, ok := a.expandOverrides[entryID]; ok {
		cur = v
	}
	a.expandOverrides[entryID] = !cur
	a.refreshViewport()
}

func (a *App) toggleLatestEntryOfKind(kind entryKind) bool {
	entries := a.currentEntriesSnapshot()
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].kind == kind && entries[i].id != 0 {
			a.toggleEntryExpand(entries[i].id)
			return true
		}
	}
	return false
}
