package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"pr-reviewer/internal/prlist"
	"pr-reviewer/internal/review"
)

// Bringing one of your PRs up to date with its base branch: c merges that, has
// Claude resolve the conflicts if there are any, and you push the result or not.

// mergeModel is the state of that for one PR.
type mergeModel struct {
	running bool
	res     *review.Merge // done, waits for your OK to push
	pushing bool
	err     error
}

type (
	mergedMsg struct {
		key string
		res *review.Merge
		err error
	}
	pushedMsg struct {
		key string
		err error
	}
)

// resolveConflicts starts the merge.
func (m *model) resolveConflicts(pr prlist.MineItem) tea.Cmd {
	key := pr.Key()
	mg := m.merges[key]
	switch {
	case mg != nil && (mg.running || mg.res != nil):
		return nil // the screen says what to do
	}
	m.merges[key] = &mergeModel{running: true}
	m.mine.scroll = 0
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(m.ctx, 15*time.Minute)
		defer cancel()
		res, err := m.Reviewer.ResolveConflicts(ctx, pr.Repo, pr.Number)
		return mergedMsg{key, res, err}
	}
}

// mergeKey handles the keys of a resolved merge; ok = it was one of them.
func (m *model) mergeKey(key, pressed string) (cmd tea.Cmd, ok bool) {
	mg := m.merges[key]
	if mg == nil || mg.res == nil || mg.pushing {
		return nil, false
	}
	switch pressed {
	case "y":
		mg.pushing, mg.err = true, nil
		return func() tea.Msg {
			ctx, cancel := context.WithTimeout(m.ctx, 2*time.Minute)
			defer cancel()
			return pushedMsg{key, m.Reviewer.PushMerge(ctx, mg.res)}
		}, true
	case "n":
		delete(m.merges, key)
		m.status = "Dropped: nothing was pushed."
		return nil, true
	case "d":
		return tea.ExecProcess(mg.res.Diff(), func(err error) tea.Msg { return browserMsg{err} }), true
	}
	return nil, false
}

func (m *model) gotMerged(msg mergedMsg) {
	m.merges[msg.key] = &mergeModel{res: msg.res, err: msg.err}
	if m.screen == minePRScreen && m.mine.cursor == msg.key {
		return // it's on the screen
	}
	if msg.err != nil {
		m.fail(fmt.Errorf("merging the base branch into %s failed: %w", msg.key, msg.err))
		return
	}
	m.status = msg.key + " is merged with its base branch: open it in My PRs to push."
}

func (m *model) gotPushed(msg pushedMsg) tea.Cmd {
	mg := m.merges[msg.key]
	if mg == nil {
		return nil
	}
	mg.pushing, mg.err = false, msg.err
	if msg.err != nil {
		if errors.Is(msg.err, review.ErrMoved) {
			mg.res = nil // c starts over
		}
		return nil
	}
	m.status = "✓ pushed to " + mg.res.Branch + ". Pull it if you have that branch checked out."
	delete(m.merges, msg.key)
	m.mine.loading = true
	return m.loadMine(true)
}

// mergeStatus is a few words for the list.
func (m *model) mergeStatus(key string) string {
	switch mg := m.merges[key]; {
	case mg == nil:
		return ""
	case mg.running:
		return yellow.Render(m.spinner() + " merging the base branch…")
	case mg.res != nil:
		return yellow.Render("merged with its base branch, not pushed yet")
	}
	return red.Render("merging the base branch failed")
}

// mergeLines is what the PR's page shows about it.
func (m *model) mergeLines(key string, width int) string {
	mg := m.merges[key]
	if mg == nil {
		return ""
	}
	if mg.running {
		return m.spinner() + " Merging the base branch. With conflicts, " + m.Agent + " takes a few minutes. You can go on.\n" +
			faint.Render("Nothing is pushed before you have seen it.")
	}
	var lines []string
	if mg.err != nil {
		lines = append(lines, red.Render(wrap(clean(mg.err.Error()), width)))
	}
	res := mg.res
	if res == nil {
		return strings.Join(append(lines, faint.Render("c tries again.")), "\n")
	}
	title := "Merge conflicts resolved"
	if len(res.Resolved) == 0 {
		title = "Merged with " + clean(res.Base)
	}
	lines = append(lines, bold.Render(title)+yellow.Render(" · not pushed yet"), prose(res.Summary, width))
	for _, r := range res.Resolved {
		mark, why := green.Render("✓ "), r.Why
		if !r.Sure {
			mark, why = yellow.Render("? "), "check this: "+why
		}
		lines = append(lines, mark+strings.ReplaceAll(wrap(clean(r.File), width-2), "\n", "\n  "),
			faint.Render(indent(wrap(clean(why), width-2), "  ")))
	}
	if res.Unpushed > 0 {
		lines = append(lines, yellow.Render(wrap(fmt.Sprintf("Your local %s has %s that the PR doesn't: this merge is without them.",
			clean(res.Branch), plural(res.Unpushed, "commit")), width)))
	}
	for _, pr := range m.mine.items {
		if s := pr.Merge; pr.Key() == key && s != nil && s.Rule.DismissStale && len(s.Approvals) > 0 {
			lines = append(lines, yellow.Render("Pushing drops the approvals it has."))
		}
	}
	lines = append(lines, faint.Render("Not compiled or tested here: the PR's checks do that after the push."))
	if mg.pushing {
		lines = append(lines, m.spinner()+" Pushing…")
	} else {
		lines = append(lines, yellow.Render("Push it to "+clean(res.Branch)+"?  y push · d see the changes · n drop it"))
	}
	return strings.Join(lines, "\n")
}
