package tui

import (
	"context"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"pr-reviewer/internal/github"
	"pr-reviewer/internal/queue"
	"pr-reviewer/internal/tasks"
	"pr-reviewer/internal/totest"
)

// The queue: what needs you next, from all the other views. And T, which puts
// a PR or issue on your board; its task is finished when the PR or issue is.

type nextModel struct {
	cursor  string // ID of the selected item
	at      int    // its position, for when it's gone
	top     int
	hidden  queue.HiddenNow
	all     bool            // also list what you hid, at the end
	dropped map[string]bool // your PRs the merge queue threw out
}

// next returns the queue, how many items you hid and how many old reviews
// were left out. The hidden ones are at the end if you asked to see them.
func (m *model) next() (items []queue.Item, hidden, old int) {
	s := queue.Sources{Mine: m.mine.items, Dropped: m.queue.dropped, Reviews: m.list.waiting, Issues: m.test.items}
	s.Start, s.Busy = m.ToTest.Next()
	if m.ShowTasks {
		s.Todo, s.Doing, s.Limit = m.tasks.columns[0], m.tasks.columns[1], m.tasks.limit
	}
	all, old := queue.Build(s, time.Now())
	var away []queue.Item
	for _, i := range all {
		if m.queue.hidden.Until(i) != "" {
			away = append(away, i)
		} else {
			items = append(items, i)
		}
	}
	hidden = len(away)
	if m.queue.all {
		items = append(items, away...)
	}
	return items, hidden, old
}

// index is the selected item. If it's done, the one that took its place.
func (q *nextModel) index(items []queue.Item) int {
	if i := slices.IndexFunc(items, func(i queue.Item) bool { return i.ID() == q.cursor }); i >= 0 {
		q.at = i
	}
	return max(0, min(q.at, len(items)-1))
}

func (m *model) nextKey(k tea.KeyPressMsg) tea.Cmd {
	q := &m.queue
	defer m.loadTasks()
	switch k.String() {
	case "r":
		m.list.loading, m.mine.loading, m.test.loading = true, true, true
		return tea.Batch(m.loadList(true), m.loadMine(true), m.loadBoard(true), m.checkLinks())
	case "Z":
		if _, hidden, _ := m.next(); hidden == 0 && !q.all {
			m.status = "Nothing is hidden."
			return nil
		}
		q.all = !q.all
		return nil
	}
	items, _, _ := m.next()
	if len(items) == 0 {
		return nil
	}
	i := q.index(items)
	it := items[i]
	q.cursor = it.ID()
	switch k.String() {
	case "z", "x":
		switch {
		case q.hidden.Until(it) != "":
			m.Hidden.Show(it)
			m.status = "It is back in the queue."
		case k.String() == "z":
			m.Hidden.Hide(it, time.Now())
			m.status = "Hidden until tomorrow. Z shows what you hid."
		default:
			m.Hidden.HideAlways(it)
			m.status = "Hidden for good. Z shows what you hid."
		}
		return nil
	case "o":
		if url := itemURL(it); url != "" {
			return openBrowser(url)
		}
		m.status = "this task has no link"
		return nil
	case "space":
		if it.Task != nil {
			to := tasks.Statuses[slices.Index(tasks.Statuses, it.Task.Status)+1]
			if err := m.Tasks.Move(it.Task.ID, to, 0); err != nil {
				m.fail(err)
			}
			// It gets another reason, and so another place: stay on it.
			m.loadTasks()
			items, _, _ = m.next()
			if i := slices.IndexFunc(items, func(i queue.Item) bool { return i.Task != nil && i.Task.ID == it.Task.ID }); i >= 0 {
				q.cursor = items[i].ID()
			}
		}
		return nil
	case "enter", "l", "right":
		switch {
		case it.Mine != nil:
			return m.openMine(*it.Mine)
		case it.Review != nil:
			m.home = nextScreen
			return m.openPR(it.Review.PR)
		case it.Issue != nil:
			return m.openIssue(it.Issue.Issue)
		case it.Start != nil:
			return openBrowser(it.Start.URL)
		}
		m.screen = tasksScreen
		m.tasks.column, m.tasks.cursor = slices.Index(tasks.Statuses, it.Task.Status), it.Task.ID
		return nil
	}
	q.at = move(k.String(), i, len(items), m.listRows()/2)
	q.cursor = items[q.at].ID()
	return nil
}

func itemURL(i queue.Item) string {
	switch {
	case i.Mine != nil:
		return i.Mine.URL
	case i.Review != nil:
		return i.Review.URL
	case i.Issue != nil:
		return i.Issue.URL
	case i.Start != nil:
		return i.Start.URL
	}
	return taskURL(*i.Task)
}

func (m *model) nextView() (head, body, keys string) {
	q := &m.queue
	head = spread(m.width, m.menu(), faint.Render(m.usage()))
	items, hidden, old := m.next()
	loading := m.list.loading || m.mine.loading || m.test.loading

	things, does := len(items), "shows them"
	if q.all {
		things, does = things-hidden, "leaves them out"
	}
	parts := []string{plural(things, "thing") + " for you"}
	if hidden > 0 {
		parts = append(parts, fmt.Sprintf("%d hidden, Z %s", hidden, does))
	}
	if old > 0 {
		parts = append(parts, plural(old, "review")+" without an update for 7 days, only in To review")
	}
	line := faint.Render(strings.Join(parts, " · "))
	if loading {
		line += " " + m.spinner()
	}
	lines := []string{line}
	// Otherwise the queue would look emptier than it is.
	for _, s := range []struct {
		name string
		err  error
	}{{"To review", m.list.err}, {"My PRs", m.mine.err}, {"To test", m.test.err}} {
		if s.err != nil && !(s.name == "To test" && (m.ToTest == nil || m.ToTest.Board == nil)) {
			lines = append(lines, red.Render(s.name+" couldn't be loaded: ")+oneLine(s.err.Error()))
		}
	}
	failed := len(lines) > 1
	sel, rows := q.index(items), max(1, (m.bodyHeight()-len(lines))/2)
	q.top = scrollTo(q.top, sel, rows, len(items))
	for i := q.top; i < min(q.top+rows, len(items)); i++ {
		lines = append(lines, m.nextItem(items[i], i == sel))
	}
	if len(items) == 0 && !failed {
		if loading {
			lines = append(lines, faint.Render("Loading…"))
		} else {
			lines = append(lines, "", green.Render("✓ Nothing needs you right now."))
		}
	}
	hide := "z hide until tomorrow · x hide for good"
	if len(items) > 0 && q.hidden.Until(items[sel]) != "" {
		hide = "z back in the queue"
	}
	keys = "enter open · " + hide
	if m.ShowTasks {
		keys += " · T add to tasks"
	}
	if len(items) > 0 && items[sel].Task != nil {
		keys = "enter show on the board · space " + map[tasks.Status]string{"todo": "start", "doing": "finish"}[items[sel].Task.Status] + " · " + hide
	}
	return head, strings.Join(lines, "\n"), keys + " · o browser · r refresh · tab next view · ? all keys · q quit"
}

func (m *model) nextItem(it queue.Item, selected bool) string {
	bar, title := "  ", oneLine(it.Title)
	if selected {
		bar, title = blue.Render("▌ "), bold.Render(title)
	}
	style := plain
	switch it.Rank {
	case queue.TeamNew, queue.TeamAgain:
		style = yellow
	case queue.Unblock:
		style = green
		if m.queue.dropped[it.Ref()] {
			style = red
		}
	case queue.Broken:
		style = red
	case queue.Threads, queue.TeamReviewed, queue.OtherNew:
		style = yellow
	case queue.Due:
		style = yellow
		if it.Why == "overdue" {
			style = red
		}
	case queue.Test:
		style = purple
	case queue.Start:
		style = blue
	}
	until := m.queue.hidden.Until(it)
	if until != "" && !selected {
		title = faint.Render(title)
	}
	meta := []string{style.Bold(it.Rank <= queue.Broken).Render(it.Why)}
	if it.Mine != nil {
		meta = append(meta, faint.Render("your PR"))
	}
	if pr := it.Review; pr != nil {
		author := faint.Render("@" + clean(pr.Author))
		if pr.Team {
			author = blue.Render("@" + clean(pr.Author))
		}
		meta = append(meta, author, faint.Render("opened "+ago(pr.CreatedAt)))
		if s := m.reviewStatus(pr.Key(), pr.Status, pr.StatusKind); s != "" {
			meta = append(meta, s)
		}
	}
	if is := it.Issue; is != nil && is.Status != "" {
		meta = append(meta, statusStyle(is.StatusKind).Render(is.Status))
	}
	if it.Task != nil {
		meta = append(meta, faint.Render("task"))
	}
	switch until {
	case "tomorrow":
		meta = append(meta, "hidden until tomorrow")
	case "always":
		meta = append(meta, "hidden for good")
	}
	if ref := it.Ref(); ref != "" {
		meta = append(meta, faint.Render(shortRef(ref)))
	}
	return bar + title + "\n" + bar + strings.Join(meta, faint.Render(" · "))
}

// shortRef drops the owner: "acme/shop#8" → "shop #8".
func shortRef(ref string) string {
	_, name, _ := strings.Cut(clean(ref), "/")
	return strings.Replace(name, "#", " #", 1)
}

// addTask puts the selected PR or issue on the board.
func (m *model) addTask() {
	title, link, ok := m.selection()
	if !ok {
		return
	}
	if status, added := m.Tasks.AddLinked(oneLine(title), link); added {
		m.status = "✓ Added to your tasks. It moves to Done when the " + map[bool]string{false: "PR", true: "issue"}[link.Issue] + " is done."
	} else {
		m.status = "It is on your board already, in " + columnNames[status] + "."
	}
	m.loadTasks()
}

// selection is the PR or issue that is selected or open, as a task.
func (m *model) selection() (title string, link tasks.Link, ok bool) {
	pr := func(p github.PR) (string, tasks.Link, bool) {
		title := p.Title
		if m.Mine == nil || p.Author != m.Mine.Me {
			title = "Review: " + title
		}
		return title, tasks.Link{Ref: p.Key(), URL: p.URL}, true
	}
	issue := func(repo string, n int, title, url string) (string, tasks.Link, bool) {
		return "Test: " + title, tasks.Link{Ref: github.Key(repo, n), URL: url, Issue: true}, true
	}
	switch m.screen {
	case nextScreen:
		items, _, _ := m.next()
		if len(items) == 0 {
			break
		}
		switch it := items[m.queue.index(items)]; {
		case it.Mine != nil:
			return pr(it.Mine.PR)
		case it.Review != nil:
			return pr(it.Review.PR)
		case it.Issue != nil:
			return issue(it.Issue.Repo, it.Issue.Number, it.Issue.Title, it.Issue.URL)
		case it.Start != nil:
			m.status = "It is on the team's board already."
			return "", tasks.Link{}, false
		}
		m.status = "It is a task already."
	case listScreen:
		if prs := m.list.shown(); len(prs) > 0 {
			return pr(prs[m.list.index(prs)].PR)
		}
	case mineScreen, minePRScreen:
		if l := &m.mine; len(l.items) > 0 {
			return pr(l.items[l.index()].PR)
		}
	case testScreen:
		if l := &m.test; len(l.items) > 0 {
			is := l.items[l.index()]
			return issue(is.Repo, is.Number, is.Title, is.URL)
		}
	case reviewScreen:
		return pr(m.open.pr)
	case jobScreen:
		if j := m.job; j.issue {
			return issue(j.repo, j.n, j.title, j.url)
		}
		m.status = "Add the PR from its own page."
	}
	return "", tasks.Link{}, false
}

// prompting reports whether the screen waits for an answer.
func (m *model) prompting() bool {
	return m.screen == reviewScreen && m.open.prompt != noPrompt ||
		m.screen == jobScreen && m.job.prompt != noTestPrompt ||
		m.screen == minePRScreen && m.mine.queueing != ""
}

type closedMsg struct{ refs []string }

// checkLinks looks up the PRs your open tasks are about, unless the lists
// have them: those are open.
func (m *model) checkLinks() tea.Cmd {
	open := map[string]bool{}
	for _, pr := range m.mine.items {
		open[pr.Key()] = true
	}
	for _, pr := range m.list.waiting {
		open[pr.Key()] = true
	}
	var refs []string
	for _, c := range slices.Concat(m.tasks.columns[0], m.tasks.columns[1]) {
		if c.Ref != "" && !c.Issue && !open[c.Ref] {
			refs = append(refs, c.Ref)
		}
	}
	if refs == nil {
		return nil
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(m.ctx, 30*time.Second)
		defer cancel()
		var closed []string
		for _, ref := range refs {
			var n int
			repo, num, _ := strings.Cut(ref, "#")
			fmt.Sscan(num, &n)
			if _, isOpen, err := github.View(ctx, repo, n); err != nil {
				log.Printf("looking up %s: %v", ref, err)
			} else if !isOpen {
				closed = append(closed, ref)
			}
		}
		return closedMsg{closed}
	}
}

// issuesLeft finishes the tasks about issues that aren't in testing anymore.
func (m *model) issuesLeft() {
	var gone []string
	for _, c := range slices.Concat(m.tasks.columns[0], m.tasks.columns[1]) {
		if c.Issue && !slices.ContainsFunc(m.test.items, func(i totest.Item) bool { return i.Key() == c.Ref }) {
			gone = append(gone, c.Ref)
		}
	}
	m.finish(gone...)
}

// finish moves the tasks about these PRs and issues to Done.
func (m *model) finish(refs ...string) {
	for _, c := range slices.Concat(m.tasks.columns[0], m.tasks.columns[1]) {
		if c.Ref != "" && slices.Contains(refs, c.Ref) {
			if err := m.Tasks.Move(c.ID, "done", 0); err != nil {
				log.Printf("finishing the task about %s: %v", c.Ref, err)
				continue
			}
			log.Printf("finished the task %q: %s is done", c.Title, c.Ref)
		}
	}
	m.loadTasks()
}
