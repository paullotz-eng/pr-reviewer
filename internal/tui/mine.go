package tui

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"

	"worklist/internal/github"
	"worklist/internal/prlist"
)

// My PRs: your open PRs with whether each can merge, those that can first.
// Opening one shows what it still needs and its unresolved threads.

type mineModel struct {
	items   []prlist.MineItem
	loading bool
	err     error
	cursor  string // key of the selected PR, so a refresh keeps it
	top     int

	threads        []github.Thread // of the PR shown
	threadsLoading bool
	threadsErr     error
	scroll         int
	from           screen // where you opened it
	queueing       string // key of the PR to confirm m for
}

func (l *mineModel) index() int {
	return max(0, slices.IndexFunc(l.items, func(p prlist.MineItem) bool { return p.Key() == l.cursor }))
}

func (m *model) gotMine(msg mineMsg) {
	l := &m.mine
	l.loading, l.err = false, msg.err
	if msg.err != nil {
		return
	}
	l.set(msg.items)
	m.news(msg.items)
}

// set shows items, those that can merge first.
func (l *mineModel) set(items []prlist.MineItem) {
	order := func(p prlist.MineItem) int {
		switch {
		case p.Ready.OK:
			return 0
		case p.IsDraft:
			return 2
		}
		return 1
	}
	slices.SortStableFunc(items, func(a, b prlist.MineItem) int { return cmp.Compare(order(a), order(b)) })
	l.items = items
}

func (m *model) mineKey(k tea.KeyPressMsg) tea.Cmd {
	l := &m.mine
	if k.String() == "r" {
		l.loading = true
		return m.loadMine(true)
	}
	if len(l.items) == 0 {
		return nil
	}
	pr := l.items[l.index()]
	l.cursor = pr.Key()
	switch k.String() {
	case "o":
		return openBrowser(pr.URL)
	case "enter", "l", "right":
		return m.openMine(pr)
	}
	l.cursor = l.items[move(k.String(), l.index(), len(l.items), m.mineRows()/2)].Key()
	return nil
}

// openMine shows what one of your PRs needs.
func (m *model) openMine(pr prlist.MineItem) tea.Cmd {
	l := &m.mine
	l.from, m.screen = m.screen, minePRScreen
	l.cursor, l.scroll, l.threads, l.threadsErr, l.threadsLoading = pr.Key(), 0, nil, nil, true
	return m.loadThreads(pr.PR)
}

// mineRows is how many PRs fit, at three lines each, below the count.
func (m *model) mineRows() int { return max(1, (m.bodyHeight()-1)/3) }

func (m *model) mineView() (head, body, keys string) {
	l := &m.mine
	head = spread(m.width, m.menu(), faint.Render(m.usage()))
	line := faint.Render(plural(len(l.items), "open pull request"))
	if l.loading {
		line += " " + m.spinner()
	}
	lines := []string{line}
	switch {
	case l.err != nil:
		lines = append(lines, red.Render(wrap(clean(l.err.Error()), m.width)))
	case len(l.items) == 0 && l.loading:
		lines = append(lines, faint.Render("Loading…"))
	case len(l.items) == 0:
		lines = append(lines, faint.Render("You have no open pull requests."))
	default:
		sel, rows := l.index(), m.mineRows()
		l.top = scrollTo(l.top, sel, rows, len(l.items))
		for i := l.top; i < min(l.top+rows, len(l.items)); i++ {
			lines = append(lines, m.mineItem(l.items[i], i == sel))
		}
	}
	return head, strings.Join(lines, "\n"), "enter what it needs · r refresh · o browser · tab next view · ? all keys · q quit"
}

func (m *model) mineItem(pr prlist.MineItem, selected bool) string {
	bar, title := "  ", oneLine(pr.Title)
	if selected {
		bar, title = blue.Render("▌ "), bold.Render(title)
	}
	_, repo, _ := strings.Cut(pr.Repo, "/")
	meta := []string{faint.Render(fmt.Sprintf("%s #%d", clean(repo), pr.Number)), faint.Render(ago(pr.UpdatedAt))}
	if pr.Unresolved > 0 && (pr.Merge == nil || !pr.Merge.ThreadsBlock()) { // else it's in what's missing
		meta = append(meta, plural(pr.Unresolved, "open thread"))
	}
	if s := m.mergeStatus(pr.Key()); s != "" {
		meta = append(meta, s)
	}
	if s := m.reviewStatus(pr.Key(), pr.Status, pr.StatusKind); s != "" {
		meta = append(meta, s)
	}
	return bar + title + "\n" + bar + ready(pr.Ready) + "\n" + bar + strings.Join(meta, faint.Render(" · "))
}

func ready(r prlist.Readiness) string {
	style := statusStyle(r.Kind)
	if r.OK {
		style = style.Bold(true)
	}
	// Failed checks are red, whatever else the PR still needs.
	parts := strings.Split(clean(r.Text), " · ")
	for i, p := range parts {
		if strings.HasSuffix(p, "checks failing") {
			parts[i] = red.Bold(true).Render("✗ " + p)
		} else {
			parts[i] = style.Render(p)
		}
	}
	return strings.Join(parts, style.Render(" · "))
}

func (m *model) minePRKey(k tea.KeyPressMsg) tea.Cmd {
	l := &m.mine
	if len(l.items) == 0 || l.items[l.index()].Key() != l.cursor { // merged meanwhile
		m.screen = l.from
		return nil
	}
	pr := l.items[l.index()]
	if l.queueing != "" {
		return m.queueConfirm(k, pr)
	}
	if cmd, ok := m.mergeKey(pr.Key(), k.String()); ok {
		return cmd
	}
	half := max(1, m.bodyHeight()/2)
	switch k.String() {
	case "esc", "h", "left":
		m.screen = l.from
	case "j", "down":
		l.scroll++
	case "k", "up":
		l.scroll--
	case "ctrl+d", "pgdown", "space":
		l.scroll += half
	case "ctrl+u", "pgup":
		l.scroll -= half
	case "g", "home":
		l.scroll = 0
	case "G", "end":
		l.scroll = len(m.minePRLines(pr))
	case "r":
		l.loading, l.threadsLoading = true, true
		return tea.Batch(m.loadMine(true), m.loadThreads(pr.PR))
	case "c":
		return m.resolveConflicts(pr)
	case "m":
		m.askQueue(pr)
	case "a":
		if pr.Unresolved == 0 && len(l.threads) == 0 && m.fixes[pr.Key()+" "+string(threadsFix)] == nil {
			m.status = "There are no unresolved threads."
			return nil
		}
		return m.openFix(pr.PR, threadsFix)
	case "p":
		switch {
		case l.threadsLoading:
			m.status = "The review threads are still loading."
		case l.threadsErr != nil:
			m.status = "The review threads couldn't be loaded: r tries again."
		case len(l.threads) == 0:
			m.status = "There are no unresolved threads."
		default:
			m.status = "Copied a prompt for " + plural(len(l.threads), "thread") + "."
			return tea.SetClipboard(threadsPrompt(pr.PR, l.threads))
		}
	case "f":
		if pr.Checks != "FAILURE" && pr.Checks != "ERROR" && m.fixes[pr.Key()+" "+string(checksFix)] == nil {
			m.status = "No check has failed."
			return nil
		}
		return m.openFix(pr.PR, checksFix)
	case "u":
		return m.openPRTest(pr.PR)
	case "v":
		m.home = minePRScreen
		return m.openPR(pr.PR)
	case "o":
		return openBrowser(pr.URL)
	}
	return nil
}

// threadsPrompt asks a coding agent to resolve the threads, to paste in its session.
func threadsPrompt(pr github.PR, threads []github.Thread) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Resolve the unresolved review threads on PR #%d (%s):", pr.Number, clean(pr.URL))
	for _, t := range threads {
		fmt.Fprintf(&b, "\n\n%s:%d", oneLine(t.Path), t.Line)
		if t.Outdated {
			b.WriteString(" (outdated)")
		}
		for _, c := range t.Comments {
			b.WriteString("\n  @" + oneLine(c.Author) + ":\n" + indent(strings.TrimSpace(clean(c.Body)), "  "))
		}
	}
	return b.String()
}

func (m *model) minePRView() (head, body, keys string) {
	l := &m.mine
	keys = "j/k scroll · v self-review · u UI test · r refresh · o browser · ? all keys · esc back"
	// Merged meanwhile: don't show another PR in its place.
	if len(l.items) == 0 || l.items[l.index()].Key() != l.cursor {
		return bold.Render("My PRs"), faint.Render("This PR isn't open anymore."), "esc back"
	}
	pr := l.items[l.index()]
	var more []string
	for _, k := range []struct {
		on   bool
		text string
	}{
		{pr.MergeState == "DIRTY", "c resolve conflicts"}, {pr.MergeState == "BEHIND", "c update"},
		{pr.Checks == "FAILURE" || pr.Checks == "ERROR", "f failed checks"}, {pr.Unresolved > 0, "a answer threads · p copy prompt"},
		{pr.HasQueue, "m merge queue"},
	} {
		if k.on {
			more = append(more, k.text)
		}
	}
	if more != nil {
		keys = strings.Join(more, " · ") + " · " + strings.TrimPrefix(keys, "j/k scroll · ")
	}
	if l.queueing == pr.Key() {
		keys = m.queuePrompt(pr) + "  y yes · n cancel"
	}
	head = spread(m.width, bold.Render(oneLine(pr.Title)), faint.Render(pr.Key()))
	lines := m.minePRLines(pr)
	h := m.bodyHeight()
	l.scroll = max(0, min(l.scroll, len(lines)-h))
	return head, strings.Join(lines[l.scroll:min(l.scroll+h, len(lines))], "\n"), keys
}

func (m *model) minePRLines(pr prlist.MineItem) []string {
	l, width := &m.mine, min(m.width, 110)
	var lines []string
	add := func(s string) { lines = append(lines, strings.Split(s, "\n")...) }
	check := func(done bool, text string) {
		mark := yellow.Render("○ ")
		if done {
			mark = green.Render("✓ ")
		}
		add(mark + strings.ReplaceAll(wrap(clean(text), width-2), "\n", "\n  "))
	}

	state := ready(pr.Ready)
	if l.loading {
		state += " " + m.spinner()
	}
	add(state)
	add("")
	if s := m.mergeLines(pr.Key(), width); s != "" {
		add(s)
		add("")
	}
	switch pr.Checks {
	case "SUCCESS":
		check(true, "checks passed")
	case "PENDING", "EXPECTED":
		check(false, "checks are running")
	case "FAILURE", "ERROR":
		add(red.Bold(true).Render("✗ checks are failing") + red.Render(": f has "+m.Agent+" look into it"))
	}
	switch pr.MergeState {
	case "DIRTY":
		check(false, "has merge conflicts: c has "+m.Agent+" resolve them")
	case "BEHIND":
		check(false, "is behind its base branch: c brings it up to date")
	}
	if s := pr.Merge; s == nil {
		add(faint.Render("What it needs review-wise couldn't be loaded: r tries again."))
	} else {
		approvals := plural(len(s.Approvals), "approval")
		if s.Rule.Approvals > 0 {
			approvals = fmt.Sprintf("%d of %d approvals", len(s.Approvals), s.Rule.Approvals)
		}
		if len(s.Approvals) > 0 {
			approvals += ": @" + strings.Join(s.Approvals, ", @")
		}
		check(s.MissingApprovals() == 0 && (s.Rule.Source != "" || s.Decision != "REVIEW_REQUIRED"), approvals)
		for _, who := range s.Changes {
			check(false, "@"+who+" requested changes")
		}
		if s.Rule.CodeOwners {
			for _, g := range s.Owners {
				var owners []string
				for _, o := range g.Owners {
					owners = append(owners, prlist.OwnerName(o))
				}
				text := fmt.Sprintf("%s · %s", plural(len(g.Files), "file"), g.Pattern)
				if g.ApprovedBy != "" {
					check(true, "code owner @"+g.ApprovedBy+" approved: "+text)
				} else {
					check(false, "needs one of "+strings.Join(owners, " / ")+": "+text)
				}
			}
		}
		if s.Rule.ThreadsResolved {
			check(s.Unresolved == 0, plural(s.Unresolved, "unresolved thread"))
		}
		if len(s.Requested) > 0 {
			add(faint.Render(wrap("Also asked, not required: "+clean(strings.Join(s.Requested, ", ")), width)))
		}
	}

	add("")
	switch {
	case l.threadsLoading:
		add(m.spinner() + faint.Render(" Loading the review threads…"))
	case l.threadsErr != nil:
		add(red.Render(wrap(clean(l.threadsErr.Error()), width)))
	case len(l.threads) == 0:
		add(faint.Render("No unresolved review threads."))
	default:
		add(bold.Render(plural(len(l.threads), "unresolved thread")) + faint.Render("  (a has "+m.Agent+" prepare answers, p copies a prompt)"))
	}
	for _, t := range l.threads {
		add("")
		where := fmt.Sprintf("%s:%d", clean(t.Path), t.Line)
		if t.Outdated {
			where += " (outdated)"
		}
		add(cyan.Render(wrap(where, width)))
		for _, c := range t.Comments {
			add(faint.Render("  @" + clean(c.Author) + " · " + ago(c.CreatedAt)))
			add(indent(prose(c.Body, width-2), "  "))
		}
	}
	return lines
}
