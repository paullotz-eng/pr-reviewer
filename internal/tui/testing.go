package tui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"pr-reviewer/internal/github"
	"pr-reviewer/internal/totest"
	"pr-reviewer/internal/uitest"
)

// To test: the issues ready to test on the team's board, and the UI test of
// one: what it covers, running it, its report (an HTML page in the browser)
// and the comment for the issue. A PR has the same screen without the comment.

// commentIndex is the "comment" editedMsg uses for a test's comment.
const commentIndex = -2

type testModel struct {
	items   []totest.Item
	loading bool
	err     error
	cursor  string // key of the selected issue, so a refresh keeps it
	top     int
}

type testPrompt int

const (
	noTestPrompt testPrompt = iota
	startPrompt
	stopPrompt
	checkoutPrompt
	commentPrompt
)

// jobModel is the UI test of one issue or PR.
type jobModel struct {
	repo       string
	n          int
	issue      bool
	title, url string

	plan        *uitest.IssuePlan // issues only
	planErr     error
	planLoading bool

	res      *uitest.Result // the last test, nil = none
	comment  string         // for the issue, with your edits
	edited   bool
	starting bool // checking whether the test can start
	posting  bool
	checking bool // checking out the code to test
	branch   int  // the PR to check out, 0 = the default branch
	err      error

	prompt testPrompt
	move   bool // move the issue on when posting
	scroll int
}

// target is what an issue's test checks out.
func (j *jobModel) target() string {
	if j.plan.Branch > 0 {
		return "the branch of " + github.Key(j.repo, j.plan.Branch)
	}
	return "the latest " + clean(j.plan.Base)
}

func (j *jobModel) key() string { return github.Key(j.repo, j.n) }

type (
	boardMsg struct {
		items []totest.Item
		err   error
	}
	planMsg struct {
		key  string
		plan *uitest.IssuePlan
		err  error
	}
	startedMsg struct {
		key string
		err error
	}
	testEndedMsg  struct{ key string }
	checkedOutMsg struct {
		key, now string
		stashed  bool
		err      error
	}
	commentedMsg struct {
		key, url string
		err      error
	}
)

func (m *model) loadBoard(refresh bool) tea.Cmd {
	return func() tea.Msg {
		items, err := m.ToTest.Load(m.ctx, refresh)
		return boardMsg{items, err}
	}
}

func (l *testModel) index() int {
	return max(0, slices.IndexFunc(l.items, func(i totest.Item) bool { return i.Key() == l.cursor }))
}

func (m *model) testListKey(k tea.KeyPressMsg) tea.Cmd {
	l := &m.test
	if k.String() == "r" {
		l.loading = true
		return m.loadBoard(true)
	}
	if len(l.items) == 0 {
		return nil
	}
	is := l.items[l.index()]
	l.cursor = is.Key()
	switch k.String() {
	case "o":
		return openBrowser(is.URL)
	case "enter", "l", "right":
		return m.openIssue(is.Issue)
	}
	l.cursor = l.items[move(k.String(), l.index(), len(l.items), m.listRows()/2)].Key()
	return nil
}

func (m *model) testListView() (head, body, keys string) {
	l := &m.test
	head = spread(m.width, m.menu(), faint.Render(m.usage()))
	line := faint.Render(plural(len(l.items), "issue") + " to test")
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
		lines = append(lines, faint.Render("No issues to test on the board."))
	default:
		sel, rows := l.index(), m.listRows()
		l.top = scrollTo(l.top, sel, rows, len(l.items))
		for i := l.top; i < min(l.top+rows, len(l.items)); i++ {
			lines = append(lines, m.testItem(l.items[i], i == sel))
		}
	}
	return head, strings.Join(lines, "\n"), "enter open · r refresh · o browser · tab next view · ? all keys · q quit"
}

func (m *model) testItem(is totest.Item, selected bool) string {
	bar, title := "  ", oneLine(is.Title)
	if selected {
		bar, title = blue.Render("▌ "), bold.Render(title)
	}
	_, repo, _ := strings.Cut(is.Repo, "/")
	meta := []string{faint.Render(fmt.Sprintf("%s #%d", clean(repo), is.Number)), faint.Render(clean(is.Column))}
	for _, a := range is.Assignees {
		meta = append(meta, faint.Render("@"+clean(a)))
	}
	if is.Mine {
		meta = append(meta, faint.Render("you solved it"))
	}
	text, kind := is.Status, is.StatusKind
	if m.testing == is.Key() {
		text, kind = "testing…", "running"
	}
	if text != "" {
		meta = append(meta, statusStyle(kind).Render(text))
	}
	return bar + title + "\n" + bar + strings.Join(meta, faint.Render(" · "))
}

func (m *model) openIssue(is github.Issue) tea.Cmd {
	return m.openJob(jobModel{repo: is.Repo, n: is.Number, issue: true, title: is.Title, url: is.URL})
}

// openPRTest shows the UI test of a PR, if the local stack runs its repo.
func (m *model) openPRTest(pr github.PR) tea.Cmd {
	if !m.Tester.Supports(pr.Repo) {
		m.fail(errors.New("UI tests are off for this repo: see ui-test-url and ui-test-dir in the config"))
		return nil
	}
	return m.openJob(jobModel{repo: pr.Repo, n: pr.Number, title: pr.Title, url: pr.URL})
}

// openJob shows a UI test. It keeps your edits from the last time.
func (m *model) openJob(j jobModel) tea.Cmd {
	m.jobFrom, m.screen = m.screen, jobScreen
	if m.jobs[j.key()] == nil {
		m.jobs[j.key()] = &j
	}
	m.job = m.jobs[j.key()]
	m.job.prompt, m.job.err = noTestPrompt, nil
	m.readResult(m.job)
	return m.loadPlan(m.job)
}

// loadPlan works out what an issue's test covers.
func (m *model) loadPlan(j *jobModel) tea.Cmd {
	if !j.issue || j.planLoading || !m.Tester.Supports(j.repo) {
		return nil
	}
	j.planLoading = true
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(m.ctx, 30*time.Second)
		defer cancel()
		plan, err := m.Tester.Plan(ctx, j.repo, j.n)
		return planMsg{j.key(), plan, err}
	}
}

// readResult loads the last test. Your edits of its comment stay, until
// there is a newer test.
func (m *model) readResult(j *jobModel) {
	if m.Tester == nil {
		return
	}
	res, _, _ := m.Tester.Get(j.key())
	newer := res != nil && (j.res == nil || !res.Started.Equal(j.res.Started))
	j.res = res
	if res == nil || !newer && j.edited && res.CommentURL == "" {
		return
	}
	j.comment, j.edited = res.Posted, false
	if j.comment == "" {
		j.comment = res.Markdown()
	}
	j.move = uitest.Passed(j.comment)
}

// watchTest notices that a test ended: it runs in the background.
func (m *model) watchTest() tea.Cmd {
	was := m.testing
	m.testing = m.Tester.Running()
	if was == "" || was == m.testing {
		return nil
	}
	return func() tea.Msg { return testEndedMsg{was} }
}

func (m *model) testEnded(key string) tea.Cmd {
	if j := m.jobs[key]; j != nil {
		m.readResult(j)
	}
	text, _ := totest.Status(m.Tester, key)
	m.status = fmt.Sprintf("UI test of %s: %s", key, text)
	m.notify("UI test of "+key+" is done", text)
	if j := m.jobs[key]; j != nil { // it may have checked out other code
		return tea.Batch(m.loadPlan(j), m.loadBoard(false))
	}
	return m.loadBoard(false)
}

// testUpdate handles the messages of this file.
func (m *model) testUpdate(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case boardMsg:
		m.test.loading, m.test.err = false, msg.err
		if msg.err == nil {
			m.test.items = msg.items
			m.issuesLeft()
		}
	case planMsg:
		if j := m.jobs[msg.key]; j != nil {
			j.planLoading, j.plan, j.planErr = false, msg.plan, msg.err
		}
	case startedMsg:
		if j := m.jobs[msg.key]; j != nil {
			j.starting, j.err = false, msg.err
		}
		return m.watchTest()
	case testEndedMsg:
		return m.testEnded(msg.key)
	case commentedMsg:
		j := m.jobs[msg.key]
		if j == nil {
			return nil
		}
		j.posting = false
		if msg.url != "" {
			j.prompt, m.status = noTestPrompt, "✓ posted: "+msg.url
			m.readResult(j)
		}
		j.err = msg.err // with a URL: what failed after posting
		return m.loadBoard(false)
	}
	return nil
}

func (m *model) jobKey(k tea.KeyPressMsg) tea.Cmd {
	j := m.job
	if j.prompt != noTestPrompt {
		return m.jobPromptKey(k)
	}
	running := m.testing == j.key()
	canPost := j.issue && j.res != nil && j.res.Comment != nil && !running && !j.posting
	half := max(1, m.bodyHeight()/2)
	switch k.String() {
	case "esc", "h", "left":
		m.screen, m.job = m.jobFrom, nil
	case "j", "down":
		j.scroll++
	case "k", "up":
		j.scroll--
	case "ctrl+d", "pgdown", "space":
		j.scroll += half
	case "ctrl+u", "pgup":
		j.scroll -= half
	case "g", "home":
		j.scroll = 0
	case "G", "end":
		j.scroll = len(m.jobLines(j))
	case "o":
		return openBrowser(j.url)
	case "r":
		m.readResult(j)
		return m.loadPlan(j)
	case "t":
		switch {
		case !m.Tester.Supports(j.repo):
			m.fail(errors.New("UI tests are off for this repo: see ui-test-url and ui-test-dir in the config"))
		case j.planLoading && j.plan == nil:
			m.status = "Still looking up the issue's PRs."
		case m.testing != "":
			m.status = m.testing + " is being tested: wait for it, or stop it with x on its page."
		case !j.starting && !j.checking:
			j.prompt = startPrompt
		}
	case "b":
		switch {
		case !m.Tester.Supports(j.repo):
			m.fail(errors.New("UI tests are off for this repo: see ui-test-url and ui-test-dir in the config"))
		case m.testing != "":
			m.status = m.testing + " is being tested on this checkout."
		case j.planLoading && j.plan == nil:
			m.status = "Still looking up the issue's PRs."
		case !j.checking && !j.starting:
			j.branch = 0
			if !j.issue {
				j.branch = j.n
			} else if j.plan != nil {
				j.branch = j.plan.Branch
			}
			j.prompt = checkoutPrompt
		}
	case "x":
		if running {
			j.prompt = stopPrompt
		}
	case "v", "enter":
		if j.res == nil || running {
			m.status = "There is no report yet: t runs a test."
			return nil
		}
		return func() tea.Msg {
			path, err := m.Tester.Report(j.key())
			if err != nil {
				return browserMsg{err}
			}
			return openBrowser(path)()
		}
	case "e", "p":
		switch {
		case !canPost:
			m.status = "There is no comment to post: it comes with a finished test of an issue."
		case j.res.CommentURL != "":
			m.status = "The comment is posted already."
		case k.String() == "e":
			return edit(j.key(), commentIndex, j.comment)
		default:
			j.prompt = commentPrompt
		}
	}
	return nil
}

func (m *model) jobPromptKey(k tea.KeyPressMsg) tea.Cmd {
	j := m.job
	if j.posting {
		return nil
	}
	if k.String() == "esc" || k.String() == "n" {
		j.prompt = noTestPrompt
		return nil
	}
	if j.prompt == commentPrompt && k.String() == "m" {
		j.move = !j.move
		return nil
	}
	if k.String() != "y" {
		return nil
	}
	switch j.prompt {
	case startPrompt:
		j.prompt, j.starting, j.err, j.scroll = noTestPrompt, true, nil, 0
		start := m.Tester.Start
		if j.issue {
			start = m.Tester.StartIssue
		}
		return func() tea.Msg {
			ctx, cancel := context.WithTimeout(m.ctx, time.Minute)
			defer cancel()
			return startedMsg{j.key(), start(ctx, j.repo, j.n)}
		}
	case checkoutPrompt:
		j.prompt, j.checking, j.err, j.scroll = noTestPrompt, true, nil, 0
		branch := j.branch
		return func() tea.Msg {
			ctx, cancel := context.WithTimeout(m.ctx, 3*time.Minute)
			defer cancel()
			now, stashed, err := m.Tester.Checkout(ctx, j.repo, branch, branch == 0)
			return checkedOutMsg{j.key(), now, stashed, err}
		}
	case stopPrompt:
		j.prompt = noTestPrompt
		if err := m.Tester.Stop(j.key()); err != nil {
			m.fail(err)
		}
	case commentPrompt:
		// Another window may have posted it, or have run a newer test.
		if now, _, _ := m.Tester.Get(j.key()); now == nil || now.CommentURL != "" || !now.Started.Equal(j.res.Started) {
			m.readResult(j)
			j.prompt = noTestPrompt
			m.fail(errors.New("the test changed in another window: nothing was posted, check it again"))
			return nil
		}
		j.posting, j.err = true, nil
		comment, move := j.comment, j.move
		return func() tea.Msg {
			url, err := m.ToTest.Post(m.ctx, j.repo, j.n, comment, move)
			return commentedMsg{j.key(), url, err}
		}
	}
	return nil
}

func (m *model) gotCheckout(msg checkedOutMsg) tea.Cmd {
	j := m.jobs[msg.key]
	if j == nil {
		return nil
	}
	j.checking, j.err = false, msg.err
	if msg.err != nil {
		return nil
	}
	m.status = "✓ checked out " + msg.now
	if msg.stashed {
		m.status += " · your uncommitted changes are in the git stash"
	}
	return m.loadPlan(j)
}

func (m *model) gotComment(msg editedMsg) {
	j := m.jobs[msg.key]
	switch {
	case msg.err != nil:
		m.fail(msg.err)
	case j == nil || msg.text == strings.TrimSpace(j.comment):
	case msg.text == "":
		m.fail(errors.New("the comment can't be empty: kept the text as it was"))
	default:
		j.comment, j.edited = msg.text, true
		j.move = uitest.Passed(j.comment)
	}
}

func (m *model) jobView() (head, body, keys string) {
	j := m.job
	keys = "t test · b check out · v report"
	if j.issue {
		keys += " · e edit comment · p post it"
	}
	if m.testing == j.key() {
		keys = "x stop the test"
	}
	keys += " · o browser · ? all keys · esc back"
	head = spread(m.width, bold.Render(oneLine(j.title)), faint.Render(j.key()))

	bottom := m.jobPromptView(j)
	height := max(1, m.bodyHeight()-len(bottom))
	lines := m.jobLines(j)
	j.scroll = max(0, min(j.scroll, len(lines)-height))
	lines = lines[j.scroll:min(j.scroll+height, len(lines))]
	for len(lines) < height {
		lines = append(lines, "")
	}
	return head, strings.Join(append(lines, bottom...), "\n"), keys
}

func (m *model) jobLines(j *jobModel) []string {
	width := min(m.width, 110)
	var lines []string
	add := func(s string) { lines = append(lines, strings.Split(s, "\n")...) }
	item := func(mark, text string) {
		add(mark + " " + strings.ReplaceAll(wrap(clean(text), width-2), "\n", "\n  "))
	}

	if j.err != nil {
		add(red.Render(wrap(clean(j.err.Error()), width)))
		add("")
	}
	switch {
	case j.checking:
		add(m.spinner() + " Checking out the code in " + m.Tester.Dir() + "…")
		add("")
	case j.starting:
		add(m.spinner() + " Checking the local stack…")
		add("")
	case m.testing == j.key():
		add(m.spinner() + " " + m.Tester.Phase() + "… " + time.Since(m.Tester.Started()).Round(time.Second).String())
		add(faint.Render("You can go on: this shows here when it's done."))
		add("")
	}

	if j.issue {
		add(bold.Render("What the test covers"))
		switch {
		case j.planLoading && j.plan == nil:
			add(m.spinner() + faint.Render(" Looking up the issue's PRs and OpenSpec change…"))
		case j.planErr != nil:
			add(red.Render(wrap(clean(j.planErr.Error()), width)))
		case j.plan == nil:
			add(faint.Render("UI tests are off for this repo."))
		default:
			if j.plan.Blocked != "" {
				add(yellow.Render(wrap(clean(j.plan.Blocked), width)))
			}
			if j.plan.Switch() && m.testing != j.key() {
				add(yellow.Render("t first checks out " + j.target()))
			}
			for _, pr := range j.plan.PRs {
				mark := yellow.Render("○")
				if pr.Has {
					mark = green.Render("✓")
				}
				item(mark, fmt.Sprintf("#%d %s · %s", pr.Number, pr.Title, pr.Status))
			}
			if len(j.plan.PRs) == 0 {
				add(faint.Render("No PR mentions this issue: its ACs will be reported as missing."))
			}
			change := "none, the checks come from the acceptance criteria"
			if j.plan.Change != "" {
				change = j.plan.Change
			}
			add(faint.Render(wrap("OpenSpec change: "+clean(change), width)))
		}
		add("")
	}

	res := j.res
	if res == nil {
		if m.testing != j.key() && !j.starting {
			add(faint.Render("Not tested yet. t has " + m.Agent + " test it in a browser on " + m.Tester.URL() + "."))
		}
		return lines
	}
	add(bold.Render("Last test") + faint.Render(fmt.Sprintf(" · %s · commit %.7s", ago(res.Finished), clean(res.HeadSHA))))
	if res.Error != "" {
		add(red.Render(wrap(clean(res.Error), width)))
	}
	if res.Stashed {
		add(yellow.Render(wrap("Your uncommitted changes in "+m.Tester.Dir()+" went into its git stash before this test.", width)))
	}
	if res.Summary != "" {
		add(prose(res.Summary, width))
	}
	var counts []string
	n := res.Counts()
	for _, c := range []struct{ result, text, kind string }{
		{"fail", "failed", "blocking"}, {"not_run", "not run", "warn"}, {"pass", "passed", "good"},
	} {
		if n[c.result] > 0 {
			counts = append(counts, statusStyle(c.kind).Render(fmt.Sprintf("%d %s", n[c.result], c.text)))
		}
	}
	if counts != nil {
		add(strings.Join(counts, " · ") + faint.Render("  (v opens the report with the screenshots)"))
		add("")
	}
	for _, c := range res.Sorted() {
		mark := map[string]string{"pass": green.Render("✓"), "fail": red.Render("✗")}[c.Result]
		if mark == "" {
			mark = yellow.Render("○")
		}
		item(mark, strings.TrimSpace(c.AC+" "+c.Check))
		if c.Result == "fail" {
			add(faint.Render(indent(wrap("expected: "+clean(c.Expected), width-2), "  ")))
			add(faint.Render(indent(wrap("seen: "+clean(c.Observed), width-2), "  ")))
		}
	}
	if j.issue && j.comment != "" {
		add("")
		title := bold.Render("Comment for the issue")
		switch {
		case res.CommentURL != "":
			title += green.Render(" · posted")
		case j.edited:
			title += yellow.Render(" · edited")
		}
		add(title)
		add(wrap(clean(j.comment), width))
	}
	return lines
}

func (m *model) jobPromptView(j *jobModel) []string {
	var s string
	switch j.prompt {
	case noTestPrompt:
		return nil
	case startPrompt:
		s = fmt.Sprintf("Have %s test %s in a browser on %s? It can take up to an hour", m.Agent, j.key(), m.Tester.URL())
		if j.res != nil {
			s += " and replaces the last report"
		}
		s += "."
		switch {
		case !j.issue:
			s += " If its code isn't in " + m.Tester.Dir() + ", it is checked out there first; uncommitted changes go into the git stash."
		case j.plan != nil && j.plan.Switch():
			s += " It first checks out " + j.target() + " in " + m.Tester.Dir() + "; uncommitted changes there go into the git stash."
		}
		s = wrap(s, m.width) + "\n" + yellow.Render("y start · n cancel")
	case checkoutPrompt:
		what := "the latest default branch"
		if j.branch > 0 {
			what = "the branch of " + github.Key(j.repo, j.branch)
		}
		s = wrap("Check out "+what+" in "+m.Tester.Dir()+"? Uncommitted changes there go into the git stash.", m.width) + "\n" + yellow.Render("y check out · n cancel")
	case stopPrompt:
		s = wrap("Stop the test? What it changed on the local stack may not be cleaned up.", m.width) + "\n" + yellow.Render("y stop · n go on")
	case commentPrompt:
		s = fmt.Sprintf("Post the comment on %s and tick the ACs it says passed?\n", j.key())
		keys := "y post · n cancel"
		if to := m.ToTest.MoveTo(); to != "" {
			box := "[ ]"
			if j.move {
				box = "[x]"
			}
			s += box + " then move the issue to " + clean(to) + "\n"
			keys = "y post · m move or not · n cancel"
		}
		s += yellow.Render(keys)
	}
	if j.posting {
		s = m.spinner() + " Posting…"
	}
	return append([]string{faint.Render(strings.Repeat("─", m.width))}, strings.Split(s, "\n")...)
}
