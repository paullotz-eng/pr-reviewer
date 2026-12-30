package tui

import (
	"fmt"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"worklist/internal/queue"
)

// The queue: what needs you next, from all the other views.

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

// loadHidden reads what is hidden: another open app may have changed it.
func (m *model) loadHidden() { m.queue.hidden = m.Hidden.Now(time.Now()) }

// index is the selected item. If it's done, the one that took its place.
func (q *nextModel) index(items []queue.Item) int {
	if i := slices.IndexFunc(items, func(i queue.Item) bool { return i.ID() == q.cursor }); i >= 0 {
		q.at = i
	}
	return max(0, min(q.at, len(items)-1))
}

func (m *model) nextKey(k tea.KeyPressMsg) tea.Cmd {
	q := &m.queue
	defer m.loadHidden()
	switch k.String() {
	case "r":
		m.list.loading, m.mine.loading, m.test.loading = true, true, true
		return tea.Batch(m.loadList(true), m.loadMine(true), m.loadBoard(true))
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
		return openBrowser(itemURL(it))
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
	}
	return i.Start.URL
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
