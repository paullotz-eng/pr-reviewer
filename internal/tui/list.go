package tui

import (
	"fmt"
	"slices"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"

	"pr-reviewer/internal/prlist"
)

// The PR list: two lines per PR.

type listModel struct {
	filter  prlist.Filter
	input   textinput.Model // the text filter
	items   []prlist.Item   // as loaded
	waiting []prlist.Item   // without a filter, for the queue
	loading bool
	err     error
	cursor  string // key of the selected PR, so a refresh keeps it
	top     int    // first PR shown
}

// shown are the PRs that match the filter.
func (l *listModel) shown() []prlist.Item { return l.filter.Apply(l.items) }

// index is the selected PR's position in prs; the first if it's gone.
func (l *listModel) index(prs []prlist.Item) int {
	return max(0, slices.IndexFunc(prs, func(p prlist.Item) bool { return p.Key() == l.cursor }))
}

func (m *model) gotList(msg listMsg) {
	l := &m.list
	if msg.err == nil && msg.filter.Searched == "" && msg.filter.Show == "" {
		l.waiting = msg.items
	}
	if msg.filter.Searched != l.filter.Searched || msg.filter.Show != l.filter.Show {
		return // you asked for another list meanwhile
	}
	l.loading, l.err = false, msg.err
	if msg.err == nil {
		l.items = msg.items
	}
}

func (m *model) listKey(k tea.KeyPressMsg) tea.Cmd {
	l := &m.list
	if l.input.Focused() {
		switch k.String() {
		case "esc":
			l.input.Blur()
			return m.setQuery("", "")
		case "enter":
			l.input.Blur()
			q := strings.TrimSpace(l.input.Value())
			if q == l.filter.Searched {
				return nil
			}
			return m.setQuery(q, q)
		case "down", "up":
			l.input.Blur() // go on to the results
		default:
			var cmd tea.Cmd
			l.input, cmd = l.input.Update(k)
			l.filter.Q = strings.TrimSpace(l.input.Value())
			return cmd
		}
	}

	prs := l.shown()
	i := l.index(prs)
	switch k.String() {
	case "/":
		return l.input.Focus()
	case "esc":
		if l.filter.Q != "" || l.filter.Searched != "" {
			return m.setQuery("", "")
		}
	case "t":
		next := map[string]string{"": "team", "team": "approved", "approved": ""}
		l.filter.Show = next[l.filter.Show]
		l.top, l.loading = 0, true
		return m.loadList(false)
	case "s":
		if l.filter.Sort == "created" {
			l.filter.Sort = "updated"
		} else {
			l.filter.Sort = "created"
		}
		return nil
	case "r":
		l.loading = true
		return m.loadList(true)
	case "o":
		if len(prs) > 0 {
			return openBrowser(prs[i].URL)
		}
	case "enter", "l", "right":
		if len(prs) > 0 {
			l.cursor = prs[i].Key()
			m.home = listScreen
			return m.openPR(prs[i].PR)
		}
	}
	if len(prs) > 0 {
		l.cursor = prs[move(k.String(), i, len(prs), m.listRows()/2)].Key()
	}
	return nil
}

// move is the position a movement key goes to from i, in a list of n.
func move(key string, i, n, page int) int {
	page = max(1, page)
	switch key {
	case "j", "down":
		i++
	case "k", "up":
		i--
	case "ctrl+d", "pgdown":
		i += page
	case "ctrl+u", "pgup":
		i -= page
	case "g", "home":
		i = 0
	case "G", "end":
		i = n - 1
	}
	return max(0, min(i, n-1))
}

// scrollTo is the first of n items to show, from top, so that sel is among
// the rows that fit.
func scrollTo(top, sel, rows, n int) int {
	top = min(max(top, sel-rows+1), sel)
	return max(0, min(top, n-rows))
}

// setQuery sets the text filter and the GitHub search, and loads the list if
// the search changed.
func (m *model) setQuery(q, searched string) tea.Cmd {
	l := &m.list
	reload := searched != l.filter.Searched
	l.input.SetValue(q)
	l.filter.Q, l.filter.Searched = q, searched
	if !reload {
		return nil
	}
	l.items, l.top, l.loading = nil, 0, true
	return m.loadList(false)
}

// listRows is how many PRs fit, below the filter line.
func (m *model) listRows() int { return max(1, (m.bodyHeight()-1)/2) }

func (m *model) listView() (head, body, keys string) {
	l := &m.list
	prs := l.shown()

	show := map[string]string{"": "All", "team": "My team", "approved": "Approved"}[l.filter.Show]
	count := plural(len(l.items), "pull request")
	if len(prs) != len(l.items) {
		count = fmt.Sprintf("%d of %d", len(prs), len(l.items))
	}
	head = spread(m.width, m.menu(), faint.Render(m.usage()))

	// The line above the list: what it shows, or the filter.
	line := faint.Render(fmt.Sprintf("%s · %s · by last %s", show, count,
		map[string]string{"created": "created", "updated": "update"}[l.filter.Sort]))
	if l.loading {
		line += " " + m.spinner()
	}
	lines := []string{line}
	switch {
	case l.input.Focused():
		lines[0] = l.input.View()
	case l.filter.Searched != "":
		lines[0] = faint.Render("GitHub search: ") + clean(l.filter.Searched) + faint.Render("  (esc clears) · ") + line
	case l.filter.Q != "":
		lines[0] = faint.Render("Filter: ") + clean(l.filter.Q) + faint.Render("  (esc clears) · ") + line
	}
	switch {
	case l.err != nil:
		lines = append(lines, red.Render(wrap(clean(l.err.Error()), m.width)))
	case len(prs) == 0 && l.loading:
		lines = append(lines, faint.Render("Loading…"))
	case len(prs) == 0:
		lines = append(lines, faint.Render("No matching pull requests. Type / and a query, then Enter, to search GitHub."))
	default:
		sel, rows := l.index(prs), m.listRows()
		l.top = scrollTo(l.top, sel, rows, len(prs))
		for i := l.top; i < min(l.top+rows, len(prs)); i++ {
			lines = append(lines, m.listItem(prs[i], i == sel))
		}
	}
	keys = "enter review · / filter · t " + strings.ToLower(show) + " · s sort · r refresh · tab next view · ? all keys · q quit"
	return head, strings.Join(lines, "\n"), keys
}

func (m *model) listItem(pr prlist.Item, selected bool) string {
	bar, title := "  ", oneLine(pr.Title)
	if selected {
		bar, title = blue.Render("▌ "), bold.Render(title)
	}
	_, repo, _ := strings.Cut(pr.Repo, "/")
	author := faint.Render("@" + clean(pr.Author))
	if pr.Team {
		author = blue.Render("@" + clean(pr.Author))
	}
	when := pr.UpdatedAt
	if m.list.filter.Sort == "created" {
		when = pr.CreatedAt
	}
	meta := []string{faint.Render(fmt.Sprintf("%s #%d", clean(repo), pr.Number)), author, faint.Render(ago(when))}
	if pr.IsDraft {
		meta = append(meta, faint.Render("draft"))
	}
	if a := pr.Approval; a != nil {
		switch {
		case a.Dismissed:
			meta = append(meta, yellow.Render("review dismissed"))
		case a.NewCommits:
			meta = append(meta, yellow.Render("approved, new commits"))
		default:
			meta = append(meta, green.Render("✓ approved"))
		}
	}
	if s := m.reviewStatus(pr.Key(), pr.Status, pr.StatusKind); s != "" {
		meta = append(meta, s)
	}
	return bar + title + "\n" + bar + strings.Join(meta, faint.Render(" · "))
}

// reviewStatus is the state of a PR's review: as loaded with the list, or
// running since.
func (m *model) reviewStatus(key, text, kind string) string {
	if r := m.opened[key]; r != nil && r.loading && r.reviewing {
		text, kind = "reviewing…", "running"
	}
	if text == "" {
		return ""
	}
	if kind != "posted" {
		text = m.Agent + ": " + text
	}
	return statusStyle(kind).Render(text)
}
