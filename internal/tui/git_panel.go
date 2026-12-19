package tui

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"ovalcode/internal/git"
)

type gitStatusLoadedMsg struct {
	status    *git.StatusReport
	worktrees []git.Worktree
	err       error
}

type gitActionResultMsg struct {
	msg        string
	closePanel bool
	err        error
}

type gitDiffLoadedMsg struct {
	title string
	diff  string
	err   error
}

type gitPushPreviewMsg struct {
	plan *git.PushPlan
	err  error
}

type gitMergeCheckMsg struct {
	branch    string
	clean     bool
	conflicts []string
	diffStat  string
	err       error
}

type gitCommitDraftMsg struct {
	message string
	err     error
}

func (a *App) openGitPanel(tab int) tea.Cmd {
	a.helpOpen = false
	a.closeModelPicker()
	a.closeSettings()
	a.closeSessionPicker()
	a.setTileFocus("")
	a.composer.Blur()
	a.gitOpen = true
	if tab >= 0 && tab <= 2 {
		a.gitTab = tab
	}
	a.gitMode = ""
	a.gitDiffOpen = false
	a.gitMsg = ""
	a.gitLoading = true
	a.layout()
	return a.reloadGitCmd()
}

func (a *App) closeGitPanel() {
	if !a.gitOpen {
		return
	}
	a.gitOpen = false
	a.gitMode = ""
	a.gitDiffOpen = false
	a.gitInput.Blur()
	a.composer.Focus()
	a.layout()
}

func (a *App) reloadGitCmd() tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		st, err := a.eng.GitStatus(ctx)
		if err != nil {
			return gitStatusLoadedMsg{err: err}
		}
		var wts []git.Worktree
		if st != nil && st.Repo.IsGitRepo {
			wts, _ = a.eng.GitWorktreeList(ctx)
		}
		return gitStatusLoadedMsg{status: st, worktrees: wts}
	}
}

func (a *App) handleGitLoaded(m gitStatusLoadedMsg) {
	a.gitLoading = false
	if m.err != nil {
		a.gitMsg = "✖ " + m.err.Error()
		return
	}
	a.gitStatus = m.status
	a.gitWorktrees = m.worktrees
	if a.gitStatus != nil {
		a.applyGitRepoInfo(a.gitStatus.Repo)
		if a.gitFileIdx >= len(a.gitStatus.Files) {
			a.gitFileIdx = max(0, len(a.gitStatus.Files)-1)
		}
	}
	if a.gitWTIdx >= len(a.gitWorktrees) {
		a.gitWTIdx = max(0, len(a.gitWorktrees)-1)
	}
}

func (a *App) applyGitRepoInfo(info git.RepoInfo) {
	if !info.IsGitRepo {
		a.branch = ""
		a.upstream = ""
		a.ahead = 0
		a.behind = 0
		a.dirtyTree = false
		a.isWorktree = false
		return
	}
	a.branch = info.Branch
	a.upstream = info.Upstream
	a.ahead = info.Ahead
	a.behind = info.Behind
	a.dirtyTree = info.Dirty
	a.isWorktree = info.IsWorktree
}

func (a *App) updateGitPanelKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := msg.String()

	// 1. Sub-mode: commit message input or new worktree branch input.
	if a.gitMode == "commit" || a.gitMode == "wt_add" {
		switch key {
		case "esc":
			a.gitMode = ""
			a.gitInput.Blur()
			return a, nil
		case "ctrl+g":
			if a.gitMode == "commit" {
				a.gitLoading = true
				a.gitMsg = "Drafting commit message from staged diff..."
				return a, func() tea.Msg {
					ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
					defer cancel()
					draft, err := a.eng.GitGenerateCommitMessage(ctx)
					return gitCommitDraftMsg{message: draft, err: err}
				}
			}
		case "enter":
			val := strings.TrimSpace(a.gitInput.Value())
			if val == "" {
				a.gitMsg = "✖ Input cannot be empty"
				return a, nil
			}
			mode := a.gitMode
			a.gitMode = ""
			a.gitInput.Blur()
			a.gitLoading = true
			if mode == "commit" {
				a.gitMsg = "Committing staged changes..."
				return a, func() tea.Msg {
					ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
					defer cancel()
					res, err := a.eng.GitCommit(ctx, val)
					if err != nil {
						return gitActionResultMsg{err: err}
					}
					return gitActionResultMsg{msg: fmt.Sprintf("✓ Committed %s: %s", res.ShortSHA, res.Subject)}
				}
			}
			a.gitMsg = fmt.Sprintf("Creating worktree %s...", val)
			return a, func() tea.Msg {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				wt, err := a.eng.GitWorktreeAdd(ctx, val, "")
				if err != nil {
					return gitActionResultMsg{err: err}
				}
				return gitActionResultMsg{msg: fmt.Sprintf("✓ Created worktree %s — press Enter to switch into it", wt.Branch)}
			}
		}
		var cmd tea.Cmd
		a.gitInput, cmd = a.gitInput.Update(msg)
		return a, cmd
	}

	// 2. Sub-mode: inline [y/N] confirmations.
	switch a.gitMode {
	case "confirm_discard":
		switch key {
		case "y", "Y", "enter":
			f := a.gitDiscardFile
			a.gitMode = ""
			a.gitDiscardFile = nil
			if f == nil {
				return a, nil
			}
			a.gitLoading = true
			return a, func() tea.Msg {
				ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				if err := a.eng.GitDiscard(ctx, f.Path, f.Untracked); err != nil {
					return gitActionResultMsg{err: err}
				}
				return gitActionResultMsg{msg: "✓ Discarded " + f.Path}
			}
		case "n", "N", "esc":
			a.gitMode = ""
			a.gitDiscardFile = nil
			a.gitMsg = "Discard cancelled."
			return a, nil
		}
		return a, nil

	case "confirm_push":
		switch key {
		case "y", "Y", "enter":
			plan := a.gitPushPlan
			a.gitMode = ""
			a.gitPushPlan = nil
			if plan == nil {
				return a, nil
			}
			a.gitLoading = true
			a.gitMsg = fmt.Sprintf("Pushing %s -> %s/%s...", plan.Branch, plan.Remote, plan.Branch)
			return a, func() tea.Msg {
				ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
				defer cancel()
				out, err := a.eng.GitPush(ctx, plan.Remote, plan.Branch)
				if err != nil {
					return gitActionResultMsg{err: err}
				}
				return gitActionResultMsg{msg: "✓ " + out}
			}
		case "n", "N", "esc":
			a.gitMode = ""
			a.gitPushPlan = nil
			a.gitMsg = "Push cancelled."
			return a, nil
		}
		return a, nil

	case "confirm_wt_merge":
		switch key {
		case "y", "Y", "enter":
			if !a.gitMergeClean {
				a.gitMsg = "✖ Cannot merge automatically: resolve conflicts first"
				a.gitMode = ""
				return a, nil
			}
			br := a.gitMergeBranch
			a.gitMode = ""
			a.gitLoading = true
			a.gitMsg = fmt.Sprintf("Merging %s...", br)
			return a, func() tea.Msg {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				if _, err := a.eng.GitMergeBranch(ctx, br); err != nil {
					return gitActionResultMsg{err: err}
				}
				return gitActionResultMsg{msg: fmt.Sprintf("✓ Merged %s into %s", br, a.branch)}
			}
		case "n", "N", "esc":
			a.gitMode = ""
			a.gitMsg = "Merge cancelled."
			return a, nil
		}
		return a, nil

	case "confirm_wt_remove":
		switch key {
		case "y", "Y", "enter":
			wt := a.gitRemoveWT
			a.gitMode = ""
			a.gitRemoveWT = nil
			if wt == nil {
				return a, nil
			}
			a.gitLoading = true
			return a, func() tea.Msg {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				if err := a.eng.GitWorktreeRemove(ctx, wt.Path, false); err != nil {
					return gitActionResultMsg{err: err}
				}
				return gitActionResultMsg{msg: "✓ Removed worktree " + wt.Branch}
			}
		case "n", "N", "esc":
			a.gitMode = ""
			a.gitRemoveWT = nil
			a.gitMsg = "Worktree removal cancelled."
			return a, nil
		}
		return a, nil
	}

	// 3. Sub-mode: scrollable inline colored diff viewer.
	if a.gitDiffOpen {
		switch key {
		case "esc", "d", "q":
			a.gitDiffOpen = false
			return a, nil
		case "up", "k":
			a.gitDiffVP.ScrollUp(1)
			return a, nil
		case "down", "j":
			a.gitDiffVP.ScrollDown(1)
			return a, nil
		case "pgup":
			a.gitDiffVP.PageUp()
			return a, nil
		case "pgdown":
			a.gitDiffVP.PageDown()
			return a, nil
		}
		return a, nil
	}

	// 4. Top-level /git drawer keys.
	switch key {
	case "esc", "q", "ctrl+c":
		a.closeGitPanel()
		a.refreshViewport()
		return a, nil
	case "tab":
		a.gitTab = (a.gitTab + 1) % 3
		a.gitMsg = ""
		return a, nil
	case "shift+tab":
		a.gitTab = (a.gitTab + 2) % 3
		a.gitMsg = ""
		return a, nil
	case "r":
		a.gitLoading = true
		a.gitMsg = "Refreshing git status..."
		return a, a.reloadGitCmd()
	}

	// Non-git folder quick init.
	if a.gitStatus != nil && !a.gitStatus.Repo.IsGitRepo {
		if key == "i" {
			a.gitLoading = true
			a.gitMsg = "Running git init..."
			return a, func() tea.Msg {
				ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				if err := a.eng.GitInit(ctx); err != nil {
					return gitActionResultMsg{err: err}
				}
				return gitActionResultMsg{msg: "✓ Initialized Git repository"}
			}
		}
		return a, nil
	}

	switch a.gitTab {
	case 0: // Changes tab
		return a.updateGitChangesKey(key)
	case 1: // Sync tab
		return a.updateGitSyncKey(key)
	case 2: // Worktrees tab
		return a.updateGitWorktreesKey(key)
	}
	return a, nil
}

func (a *App) updateGitChangesKey(key string) (tea.Model, tea.Cmd) {
	var files []git.FileChange
	if a.gitStatus != nil {
		files = a.gitStatus.Files
	}
	switch key {
	case "up", "k":
		if len(files) > 0 {
			a.gitFileIdx = (a.gitFileIdx - 1 + len(files)) % len(files)
		}
	case "down", "j":
		if len(files) > 0 {
			a.gitFileIdx = (a.gitFileIdx + 1) % len(files)
		}
	case "space":
		if len(files) == 0 {
			return a, nil
		}
		f := files[a.gitFileIdx]
		a.gitLoading = true
		return a, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			if f.Staged && !f.Unstaged {
				if err := a.eng.GitUnstage(ctx, f.Path); err != nil {
					return gitActionResultMsg{err: err}
				}
				return gitActionResultMsg{msg: "✓ Unstaged " + f.Path}
			}
			if err := a.eng.GitStage(ctx, f.Path); err != nil {
				return gitActionResultMsg{err: err}
			}
			return gitActionResultMsg{msg: "✓ Staged " + f.Path}
		}
	case "a":
		a.gitLoading = true
		return a, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			if err := a.eng.GitStageAll(ctx); err != nil {
				return gitActionResultMsg{err: err}
			}
			return gitActionResultMsg{msg: "✓ Staged all changes"}
		}
	case "u":
		a.gitLoading = true
		return a, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			if err := a.eng.GitUnstageAll(ctx); err != nil {
				return gitActionResultMsg{err: err}
			}
			return gitActionResultMsg{msg: "✓ Unstaged all changes"}
		}
	case "enter", "d":
		if len(files) == 0 {
			a.gitMsg = "Working tree is clean."
			return a, nil
		}
		f := files[a.gitFileIdx]
		staged := f.Staged && !f.Unstaged && !f.Untracked
		title := f.Path
		if staged {
			title += " (staged)"
		}
		a.gitLoading = true
		return a, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			out, err := a.eng.GitDiff(ctx, staged, f.Path)
			return gitDiffLoadedMsg{title: title, diff: out, err: err}
		}
	case "x":
		if len(files) == 0 {
			return a, nil
		}
		f := files[a.gitFileIdx]
		a.gitDiscardFile = &f
		a.gitMode = "confirm_discard"
	case "c":
		if a.gitStatus == nil || a.gitStatus.Repo.StagedCount == 0 {
			a.gitMsg = "✖ Stage at least one file first (`Space` or `a`)"
			return a, nil
		}
		a.gitMode = "commit"
		a.gitInput.Placeholder = "Commit message (Ctrl+G to AI-draft)"
		a.gitInput.SetValue("")
		a.gitInput.Focus()
		a.gitMsg = ""
	}
	return a, nil
}

func (a *App) updateGitSyncKey(key string) (tea.Model, tea.Cmd) {
	switch key {
	case "f":
		a.gitLoading = true
		a.gitMsg = "Fetching remote (--prune)..."
		return a, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			out, err := a.eng.GitFetch(ctx, "")
			if err != nil {
				return gitActionResultMsg{err: err}
			}
			return gitActionResultMsg{msg: "✓ " + out}
		}
	case "l":
		a.gitLoading = true
		a.gitMsg = "Pulling fast-forward (--ff-only)..."
		return a, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			out, err := a.eng.GitPullFF(ctx, "")
			if err != nil {
				return gitActionResultMsg{err: err}
			}
			return gitActionResultMsg{msg: "✓ " + out}
		}
	case "p":
		a.gitLoading = true
		a.gitMsg = "Preparing push preview..."
		return a, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			plan, err := a.eng.GitPushPreview(ctx, "", "")
			return gitPushPreviewMsg{plan: plan, err: err}
		}
	}
	return a, nil
}

func (a *App) updateGitWorktreesKey(key string) (tea.Model, tea.Cmd) {
	switch key {
	case "up", "k":
		if len(a.gitWorktrees) > 0 {
			a.gitWTIdx = (a.gitWTIdx - 1 + len(a.gitWorktrees)) % len(a.gitWorktrees)
		}
	case "down", "j":
		if len(a.gitWorktrees) > 0 {
			a.gitWTIdx = (a.gitWTIdx + 1) % len(a.gitWorktrees)
		}
	case "enter":
		if len(a.gitWorktrees) == 0 {
			return a, nil
		}
		wt := a.gitWorktrees[a.gitWTIdx]
		if filepath.Clean(wt.Path) == filepath.Clean(a.workspace) {
			a.gitMsg = "Already active in " + wt.Branch
			return a, nil
		}
		targetPath := wt.Path
		targetBranch := wt.Branch
		if targetBranch == "" {
			targetBranch = filepath.Base(wt.Path)
		}
		a.gitLoading = true
		a.gitMsg = fmt.Sprintf("Switching to %s (starting sandbox)...", targetBranch)
		return a, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			defer cancel()
			if err := a.eng.SwitchWorkspace(ctx, targetPath); err != nil {
				return gitActionResultMsg{err: err}
			}
			return gitActionResultMsg{msg: "✓ Switched to " + targetBranch, closePanel: true}
		}
	case "n":
		a.gitMode = "wt_add"
		a.gitInput.Placeholder = "new branch name (e.g. feat/enemy-ai)"
		a.gitInput.SetValue("")
		a.gitInput.Focus()
		a.gitMsg = ""
	case "m":
		if len(a.gitWorktrees) == 0 {
			return a, nil
		}
		wt := a.gitWorktrees[a.gitWTIdx]
		if wt.Branch == "" || wt.Branch == a.branch {
			a.gitMsg = "✖ Select a different worktree branch to merge into " + a.branch
			return a, nil
		}
		a.gitLoading = true
		a.gitMsg = fmt.Sprintf("Checking merge conflicts for %s...", wt.Branch)
		br := wt.Branch
		return a, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			clean, conflicts, stat, err := a.eng.GitCheckMerge(ctx, br)
			return gitMergeCheckMsg{branch: br, clean: clean, conflicts: conflicts, diffStat: stat, err: err}
		}
	case "D":
		if len(a.gitWorktrees) == 0 {
			return a, nil
		}
		wt := a.gitWorktrees[a.gitWTIdx]
		if wt.IsMain {
			a.gitMsg = "✖ Cannot remove the main repository worktree"
			return a, nil
		}
		if filepath.Clean(wt.Path) == filepath.Clean(a.workspace) {
			a.gitMsg = "✖ Switch back to main (Enter) before removing the active worktree"
			return a, nil
		}
		a.gitRemoveWT = &wt
		a.gitMode = "confirm_wt_remove"
	}
	return a, nil
}

func (a *App) renderGitPanel(width, height int) string {
	innerW := max(22, width-4)
	tabNames := []string{"Changes", "Sync", "Worktrees"}
	var tabs []string
	for i, name := range tabNames {
		if i == a.gitTab {
			tabs = append(tabs, a.theme.helpTabActive.Render(name))
		} else {
			tabs = append(tabs, a.theme.helpTabIdle.Render(name))
		}
	}

	title := a.theme.helpTitle.Render("Git")
	if a.gitLoading {
		title += "  " + a.theme.metaMuted.Render("loading…")
	} else if a.branch != "" {
		br := a.branch
		if a.dirtyTree {
			br += "*"
		}
		if a.ahead > 0 {
			br += fmt.Sprintf(" ↑%d", a.ahead)
		}
		if a.behind > 0 {
			br += fmt.Sprintf(" ↓%d", a.behind)
		}
		title += "  " + a.theme.effortPill.Render(truncatePlain(br, max(12, innerW-16)))
	}

	header := title + "\n" + strings.Join(tabs, " ")

	var body string
	switch {
	case a.gitDiffOpen:
		body = a.theme.helpKey.Render("Diff: "+truncatePlain(a.gitDiffTitle, max(12, innerW-6))) + "\n" +
			a.gitDiffVP.View() + "\n" +
			a.theme.metaMuted.Render("↑/↓/PgUp/PgDn scroll • d/Esc back")
	case a.gitStatus != nil && !a.gitStatus.Repo.IsGitRepo:
		body = strings.Join([]string{
			a.theme.warnBanner.Render("Not a Git repository."),
			"",
			a.theme.helpDesc.Width(innerW).Render("Press [i] to run `git init` in this workspace."),
		}, "\n")
	case a.gitTab == 0:
		body = a.renderGitChangesTab(innerW, height-8)
	case a.gitTab == 1:
		body = a.renderGitSyncTab(innerW, height-8)
	case a.gitTab == 2:
		body = a.renderGitWorktreesTab(innerW, height-8)
	}

	statusLine := a.theme.metaMuted.Render("Tab switch • r refresh • Esc close")
	if a.gitMsg != "" {
		if strings.HasPrefix(a.gitMsg, "✖") {
			statusLine = a.theme.errBanner.Width(innerW).Render(a.gitMsg)
		} else {
			statusLine = a.theme.statusRunning.Width(innerW).Render(a.gitMsg)
		}
	}

	content := lipgloss.JoinVertical(
		lipgloss.Left,
		header,
		"",
		body,
		"",
		statusLine,
	)
	return a.theme.helpBox.Width(width).Height(height).MaxHeight(height).Render(content)
}

func (a *App) renderGitChangesTab(innerW, availH int) string {
	var lines []string
	if a.gitStatus == nil || len(a.gitStatus.Files) == 0 {
		lines = append(lines, a.theme.statusRunning.Render("✓ Working tree clean"))
	} else {
		files := a.gitStatus.Files
		lines = append(lines, a.theme.metaMuted.Render(fmt.Sprintf("%d changed (%d staged, %d unstaged, %d untracked)",
			len(files), a.gitStatus.Repo.StagedCount, a.gitStatus.Repo.UnstagedCount, a.gitStatus.Repo.UntrackedCount)))

		maxRows := max(3, availH-5)
		if a.gitFileIdx < a.gitFileScroll {
			a.gitFileScroll = a.gitFileIdx
		}
		if a.gitFileIdx >= a.gitFileScroll+maxRows {
			a.gitFileScroll = a.gitFileIdx - maxRows + 1
		}
		endIdx := min(len(files), a.gitFileScroll+maxRows)
		for i := a.gitFileScroll; i < endIdx; i++ {
			f := files[i]
			cursor := "  "
			if i == a.gitFileIdx {
				cursor = a.theme.suggestSel.Render("▸ ")
			}
			badge := f.StatusBadge()
			badgeStyle := a.theme.warnBanner
			if f.Staged && !f.Unstaged {
				badgeStyle = a.theme.statusRunning
			} else if f.Deleted {
				badgeStyle = a.theme.errBanner
			} else if f.Untracked {
				badgeStyle = a.theme.helpKey
			}
			pathText := truncatePlain(f.Path, max(10, innerW-7))
			if i == a.gitFileIdx {
				pathText = a.theme.suggestSel.Render(pathText)
			} else {
				pathText = a.theme.suggestItem.Render(pathText)
			}
			lines = append(lines, cursor+badgeStyle.Render(badge)+" "+pathText)
		}
	}

	if a.gitMode == "commit" {
		lines = append(lines, "", a.theme.helpKey.Render("Commit message (Ctrl+G AI draft • Enter commit • Esc cancel):"))
		lines = append(lines, a.gitInput.View())
	} else if a.gitMode == "confirm_discard" && a.gitDiscardFile != nil {
		verb := "Discard unstaged changes to"
		if a.gitDiscardFile.Untracked {
			verb = "Delete untracked file"
		}
		lines = append(lines, "", a.theme.errBanner.Width(innerW).Render(fmt.Sprintf("%s %s? [y] Yes / [n] Cancel", verb, a.gitDiscardFile.Path)))
	} else {
		lines = append(lines, "", a.theme.metaMuted.Width(innerW).Render("Space stage • a all • u unstage • d diff • x discard • c commit"))
	}
	return strings.Join(lines, "\n")
}

func (a *App) renderGitSyncTab(innerW, availH int) string {
	var lines []string
	if a.gitStatus != nil {
		up := a.gitStatus.Repo.Upstream
		if up == "" {
			up = "none (first push sets upstream)"
		}
		lines = append(lines, a.theme.helpKey.Render("Upstream: ")+a.theme.helpDesc.Render(truncatePlain(up, max(10, innerW-12))))
		lines = append(lines, a.theme.helpKey.Render("Sync:     ")+a.theme.helpDesc.Render(fmt.Sprintf("↑%d ahead  •  ↓%d behind", a.gitStatus.Repo.Ahead, a.gitStatus.Repo.Behind)))
		if len(a.gitStatus.Remotes) > 0 {
			lines = append(lines, a.theme.helpKey.Render("Remotes:  ")+a.theme.helpDesc.Render(strings.Join(a.gitStatus.Remotes, ", ")))
		} else {
			lines = append(lines, a.theme.warnBanner.Render("No remotes configured"))
		}
		lines = append(lines, "")
		if len(a.gitStatus.RecentCommits) > 0 {
			lines = append(lines, a.theme.helpTitle.Render("Recent Commits"))
			maxC := max(3, availH-9)
			for i, c := range a.gitStatus.RecentCommits {
				if i >= maxC {
					break
				}
				row := a.theme.helpKey.Render(c.ShortSHA) + " " +
					a.theme.helpDesc.Render(truncatePlain(c.Subject, max(10, innerW-10)))
				lines = append(lines, row)
			}
		}
	}

	if a.gitMode == "confirm_push" && a.gitPushPlan != nil {
		p := a.gitPushPlan
		lines = append(lines, "")
		lines = append(lines, a.theme.helpKey.Render(fmt.Sprintf("Push %s -> %s/%s (%d commit(s))?", p.Branch, p.Remote, p.Branch, len(p.Commits))))
		if p.IsProtected {
			lines = append(lines, a.theme.errBanner.Render("⚠ Pushing directly to protected branch "+p.Branch))
		}
		lines = append(lines, a.theme.statusRunning.Render("[y] Confirm push")+"  •  "+a.theme.metaMuted.Render("[n] Cancel"))
	} else {
		lines = append(lines, "", a.theme.metaMuted.Width(innerW).Render("f fetch --prune • l pull --ff-only • p push (uses host SSH)"))
	}
	return strings.Join(lines, "\n")
}

func (a *App) renderGitWorktreesTab(innerW, availH int) string {
	var lines []string
	if len(a.gitWorktrees) == 0 {
		lines = append(lines, a.theme.metaMuted.Render("No worktrees detected."))
	} else {
		maxRows := max(2, (availH-5)/2)
		for i, wt := range a.gitWorktrees {
			if i >= maxRows {
				break
			}
			cursor := "  "
			if i == a.gitWTIdx {
				cursor = a.theme.suggestSel.Render("▸ ")
			}
			br := wt.Branch
			if br == "" {
				br = "(detached " + wt.HeadSHA + ")"
			}
			var tags []string
			isActive := a.workspace != "" && filepath.Clean(wt.Path) == filepath.Clean(a.workspace)
			if wt.IsMain {
				tags = append(tags, "main")
			}
			if wt.Managed {
				tags = append(tags, "oval")
			}
			if wt.Dirty {
				tags = append(tags, "*")
			}
			tagStr := ""
			if len(tags) > 0 {
				tagStr = " [" + strings.Join(tags, ",") + "]"
			}
			activeBadge := ""
			if isActive {
				activeBadge = " " + a.theme.statusRunning.Render("● active")
			}
			title := br + tagStr
			if i == a.gitWTIdx {
				title = a.theme.suggestSel.Render(title)
			} else {
				title = a.theme.suggestItem.Render(title)
			}
			lines = append(lines, cursor+title+activeBadge)
			shortPath := wt.Path
			if home, err := filepath.Abs(wt.Path); err == nil {
				shortPath = home
			}
			lines = append(lines, "    "+a.theme.metaMuted.Render(truncatePlain(shortPath, max(12, innerW-6))))
		}
	}

	switch a.gitMode {
	case "wt_add":
		lines = append(lines, "", a.theme.helpKey.Render("New worktree branch (~/.oval/worktrees/<repo>/<branch>):"))
		lines = append(lines, a.gitInput.View())
	case "confirm_wt_merge":
		lines = append(lines, "")
		if a.gitMergeClean {
			lines = append(lines, a.theme.statusRunning.Width(innerW).Render(fmt.Sprintf("✓ Clean merge check for %s -> %s", a.gitMergeBranch, a.branch)))
			if a.gitMergeSummary != "" {
				lines = append(lines, a.theme.metaMuted.Width(innerW).Render(truncatePlain(a.gitMergeSummary, innerW*2)))
			}
			lines = append(lines, a.theme.statusRunning.Render("[y] Merge now")+"  •  "+a.theme.metaMuted.Render("[n] Cancel"))
		} else {
			lines = append(lines, a.theme.errBanner.Width(innerW).Render("✖ Merge conflicts detected:\n"+truncatePlain(a.gitMergeSummary, innerW*3)))
			lines = append(lines, a.theme.metaMuted.Render("[Esc] Dismiss"))
		}
	case "confirm_wt_remove":
		if a.gitRemoveWT != nil {
			lines = append(lines, "", a.theme.errBanner.Width(innerW).Render(fmt.Sprintf("Remove worktree %s? [y] Yes / [n] Cancel", a.gitRemoveWT.Branch)))
		}
	default:
		lines = append(lines, "", a.theme.metaMuted.Width(innerW).Render("Enter switch • n new • m check & merge • D remove"))
	}
	return strings.Join(lines, "\n")
}

func colorizeUnifiedDiff(raw string, width int) string {
	addStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#9ece6a")).Width(width)
	delStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#f7768e")).Width(width)
	hunkStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#7dcfff")).Bold(true).Width(width)
	hdrStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#bb9af7")).Bold(true).Width(width)
	ctxStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#a9b1d6")).Width(width)

	rawLines := strings.Split(strings.TrimRight(raw, "\n"), "\n")
	if len(rawLines) == 1 && rawLines[0] == "" {
		return ctxStyle.Render("(no diff)")
	}
	out := make([]string, 0, len(rawLines))
	for _, l := range rawLines {
		switch {
		case strings.HasPrefix(l, "diff --git"), strings.HasPrefix(l, "+++"), strings.HasPrefix(l, "---"):
			out = append(out, hdrStyle.Render(l))
		case strings.HasPrefix(l, "@@"):
			out = append(out, hunkStyle.Render(l))
		case strings.HasPrefix(l, "+"):
			out = append(out, addStyle.Render(l))
		case strings.HasPrefix(l, "-"):
			out = append(out, delStyle.Render(l))
		default:
			out = append(out, ctxStyle.Render(l))
		}
	}
	return strings.Join(out, "\n")
}
