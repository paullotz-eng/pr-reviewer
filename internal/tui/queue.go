package tui

import (
	"context"
	"fmt"
	"time"

	tea "charm.land/bubbletea/v2"

	"pr-reviewer/internal/github"
	"pr-reviewer/internal/prlist"
)

// The merge queue (m on one of your PRs), and news about your PRs.

type queuedMsg struct {
	key  string
	join bool
	err  error
}

// queueKey asks before it adds the PR to the merge queue or takes it out.
func (m *model) askQueue(pr prlist.MineItem) {
	switch {
	case !pr.HasQueue:
		m.fail(github.ErrNoQueue)
	case pr.IsDraft:
		m.status = "This is a draft: mark it as ready for review first."
	case pr.MergeState == "DIRTY" && !pr.AutoJoin:
		m.status = "It has merge conflicts: c resolves them."
	default:
		m.mine.queueing = pr.Key()
	}
}

func (m *model) queuePrompt(pr prlist.MineItem) string {
	key := pr.Key()
	switch {
	case pr.InQueue:
		return "Take " + key + " out of the merge queue?"
	case pr.AutoJoin:
		return "Keep " + key + " from joining the merge queue by itself?"
	case !pr.CanMerge():
		return "GitHub wouldn't merge " + key + " yet. Have it join the merge queue by itself as soon as it can?"
	case !pr.Ready.OK: // rules that only warn
		return "Add " + key + " to the merge queue? GitHub allows it, but: " + clean(pr.Ready.Text)
	}
	return "Add " + key + " to the merge queue?"
}

func (m *model) queueConfirm(k tea.KeyPressMsg, pr prlist.MineItem) tea.Cmd {
	m.mine.queueing = ""
	if k.String() != "y" {
		return nil
	}
	join := !pr.InQueue && !pr.AutoJoin
	m.mine.loading = true
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(m.ctx, 30*time.Second)
		defer cancel()
		do := github.LeaveQueue
		if join {
			do = github.JoinQueue
		}
		return queuedMsg{pr.Key(), join, do(ctx, pr.MyPR)}
	}
}

func (m *model) gotQueued(msg queuedMsg) tea.Cmd {
	switch {
	case msg.err != nil:
		m.fail(fmt.Errorf("the merge queue: %w", msg.err))
	case msg.join:
		m.status = "✓ " + msg.key + " is in the merge queue, or joins it when it can."
	default:
		if pr, ok := m.known[msg.key]; ok { // you took it out: that's no news
			pr.InQueue = false
			m.known[msg.key] = pr
		}
		m.status = "✓ " + msg.key + " stays out of the merge queue."
	}
	return m.loadMine(true)
}

// news notifies you of what happened to your PRs since the last look.
func (m *model) news(items []prlist.MineItem) {
	if m.known == nil { // just started
		m.known = map[string]prlist.MineItem{}
		for _, pr := range items {
			m.known[pr.Key()] = pr
		}
		return
	}
	open := map[string]bool{}
	for _, pr := range items {
		open[pr.Key()] = true
		if pr.InQueue || pr.AutoJoin {
			delete(m.queue.dropped, pr.Key())
		}
		if pr.MergeState == "UNKNOWN" { // GitHub is still working it out
			continue
		}
		if old, ok := m.known[pr.Key()]; ok {
			if old.InQueue && !pr.InQueue {
				m.queue.dropped[pr.Key()] = true
			}
			for _, text := range prlist.News(old, pr) {
				m.notify(pr.Key()+": "+text, pr.Title)
			}
		}
		m.known[pr.Key()] = pr
	}
	for key, pr := range m.known {
		if !open[key] {
			if pr.InQueue {
				m.notify(key+": out of the merge queue, merged or closed", pr.Title)
			}
			delete(m.known, key)
		}
	}
}

// notify shows a desktop notification, in the background.
func (m *model) notify(title, body string) {
	if m.Notify != nil {
		go m.Notify(clean(title), clean(body))
	}
}
