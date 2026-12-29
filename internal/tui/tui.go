// Package tui is the app in a terminal: the PRs to review with Claude's
// reviews, your own PRs, and the issues to test.
package tui

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"

	"pr-reviewer/internal/agent"
	"pr-reviewer/internal/github"
	"pr-reviewer/internal/prlist"
	"pr-reviewer/internal/queue"
	"pr-reviewer/internal/review"
	"pr-reviewer/internal/tasks"
	"pr-reviewer/internal/totest"
	"pr-reviewer/internal/uitest"
)

// This file has the program, its messages and what runs in the background;
// list.go the PR list; mine.go your own PRs; testing.go the UI tests; help.go the shortcuts; review.go a review; diff.go a PR's diff; text.go
// styles and text helpers.

// App is what the terminal UI works on.
type App struct {
	Tasks    *tasks.Store // your own tasks
	Hidden   *queue.Hidden
	PRs      *prlist.List // to review
	Mine     *prlist.Mine // your own
	ToTest   *totest.List
	Tester   *uitest.Tester // nil = UI tests are off
	Reviewer *review.Reviewer
	Notify   func(title, body string) // desktop notification, nil = off
	Agent    string                   // its name, like Claude
	Usage    *agent.UsageTracker

	ShowTasks bool // the task board, and tasks in the queue; off for now
}

// Run shows the app until the user quits or ctx is cancelled.
func (a App) Run(ctx context.Context) error {
	_, err := tea.NewProgram(newModel(ctx, a), tea.WithContext(ctx)).Run()
	return err
}

type screen int

const (
	listScreen   screen = iota
	nextScreen          // what needs you next
	tasksScreen         // your tasks
	mineScreen          // your PRs
	minePRScreen        // one of them: what it needs to merge, and its open threads
	testScreen          // the issues to test
	jobScreen           // the UI test of an issue or PR
	reviewScreen
	diffScreen
	fixScreen // what Claude proposes for one of your PRs
	helpScreen
)

type model struct {
	App
	ctx           context.Context // the app's lifetime: reviews run on it
	width, height int
	screen        screen
	home          screen // where you opened the review
	before        screen // what the help covers
	helpTop       int
	queue         nextModel
	tasks         tasksModel
	list          listModel
	mine          mineModel
	test          testModel
	job           *jobModel                  // the UI test shown
	jobs          map[string]*jobModel       // by key: your edits stay when you leave
	jobFrom       screen                     // where you opened it
	testing       string                     // key of what is being tested, "" = nothing
	merges        map[string]*mergeModel     // by PR key: conflicts being resolved, or waiting for your OK
	fix           *fixModel                  // the proposal shown
	fixes         map[string]*fixModel       // by its key
	known         map[string]prlist.MineItem // your PRs at the last look, for news; nil = none yet
	open          *reviewModel               // the PR shown, nil on the list
	opened        map[string]*reviewModel    // by PR key: what you ticked and edited stays when you leave
	diff          diffModel
	status        string // one-off message in the footer, cleared by the next key
	failed        bool   // status is an error
	quitting      bool   // q was pressed while reviews run: once more stops them
	spin          int
}

func newModel(ctx context.Context, a App) *model {
	in := textinput.New()
	in.Prompt = "/ "
	in.Placeholder = "filter, Enter searches GitHub"
	m := &model{
		App: a, ctx: ctx, width: 80, height: 24, screen: nextScreen,
		queue:  nextModel{dropped: map[string]bool{}},
		tasks:  newTasksModel(),
		list:   listModel{input: in, loading: true, filter: prlist.Filter{Sort: "updated"}},
		mine:   mineModel{loading: true},
		test:   testModel{loading: true},
		opened: map[string]*reviewModel{},
		jobs:   map[string]*jobModel{},
		merges: map[string]*mergeModel{},
		fixes:  map[string]*fixModel{},
	}
	m.loadTasks()
	return m
}

type (
	spinMsg    struct{}
	refreshMsg struct{}

	listMsg struct {
		filter prlist.Filter // what was asked for
		items  []prlist.Item
		err    error
	}
	mineMsg struct {
		items []prlist.MineItem
		err   error
	}
	threadsMsg struct {
		key     string
		threads []github.Thread
		err     error
	}
	reviewMsg struct {
		key      string
		rev      *review.Review
		outdated bool // commits were pushed after the review
		err      error
	}
	postedMsg struct {
		key    string
		review bool // a whole review, not one comment
		url    string
		err    error
	}
	diffMsg struct {
		key  string
		text string
		err  error
	}
	editedMsg struct {
		key   string
		index int // of the comment, or summaryIndex
		text  string
		err   error
	}
	browserMsg struct{ err error }
)

func (m *model) Init() tea.Cmd {
	return tea.Batch(m.loadList(false), m.loadMine(false), m.loadBoard(false), m.checkLinks(), m.spinTick(), refreshTick())
}

// spinTick redraws: fast while a spinner shows, else just for the "5m ago"s.
func (m *model) spinTick() tea.Cmd {
	every := time.Second
	if m.busy() {
		every = 120 * time.Millisecond
	}
	return tea.Tick(every, func(time.Time) tea.Msg { return spinMsg{} })
}

func refreshTick() tea.Cmd {
	return tea.Tick(time.Minute, func(time.Time) tea.Msg { return refreshMsg{} })
}

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = max(msg.Width, 20), max(msg.Height, 8)
		m.list.input.SetWidth(m.width - 4)
		m.tasks.input.SetWidth(m.width - 14)
		m.diff.wrap(m.width)
	case spinMsg:
		m.spin++
		return m, tea.Batch(m.watchTest(), m.spinTick())
	case refreshMsg:
		m.loadTasks()
		return m, tea.Batch(m.loadList(true), m.loadMine(true), m.loadBoard(true), m.checkLinks(), refreshTick())
	case listMsg:
		m.gotList(msg)
	case reviewMsg:
		m.gotReview(msg)
		return m, tea.Batch(m.loadList(false), m.loadMine(false)) // for the status in the lists
	case mineMsg:
		m.gotMine(msg)
	case closedMsg:
		m.finish(msg.refs...)
	case boardMsg, planMsg, startedMsg, testEndedMsg, commentedMsg:
		return m, m.testUpdate(msg)
	case fixedMsg:
		m.gotFix(msg)
	case sentMsg:
		return m, m.gotSent(msg)
	case fixDiffMsg:
		if msg.err != nil {
			m.fail(msg.err)
			return m, nil
		}
		return m, tea.ExecProcess(msg.cmd, func(err error) tea.Msg { return browserMsg{err} })
	case queuedMsg:
		return m, m.gotQueued(msg)
	case checkedOutMsg:
		return m, m.gotCheckout(msg)
	case mergedMsg:
		m.gotMerged(msg)
	case pushedMsg:
		return m, m.gotPushed(msg)
	case threadsMsg:
		if msg.key == m.mine.cursor {
			m.mine.threadsLoading, m.mine.threads, m.mine.threadsErr = false, msg.threads, msg.err
		}
	case postedMsg:
		return m, m.gotPosted(msg)
	case editedMsg:
		switch {
		case m.fixes[msg.key] != nil:
			m.gotFixEdit(msg)
		case msg.index == taskIndex:
			m.gotTask(msg)
		case msg.index == commentIndex:
			m.gotComment(msg)
		default:
			m.gotEdit(msg)
		}
	case diffMsg:
		if m.screen == diffScreen && msg.key == m.diff.key {
			m.diff.got(msg, m.width, m.bodyHeight())
		}
	case browserMsg:
		if msg.err != nil {
			m.fail(msg.err)
		}
	case tea.KeyPressMsg:
		return m, m.key(msg)
	default: // the cursor's blinking, and pasted text
		var cmd tea.Cmd
		if m.tasks.input.Focused() {
			m.tasks.input, cmd = m.tasks.input.Update(msg)
			return m, cmd
		}
		m.list.input, cmd = m.list.input.Update(msg)
		return m, cmd
	}
	return m, nil
}

func (m *model) key(k tea.KeyPressMsg) tea.Cmd {
	m.status, m.failed = "", false
	typing := m.screen == listScreen && m.list.input.Focused() || m.screen == tasksScreen && (m.tasks.input.Focused() || m.tasks.confirm != nil)
	if k.String() == "ctrl+c" || k.String() == "q" && !typing {
		return m.quit()
	}
	m.quitting = false
	if !typing && m.screen != helpScreen && k.String() == "?" {
		m.before, m.screen, m.helpTop = m.screen, helpScreen, 0
		return nil
	}
	if k.String() == "T" && m.ShowTasks && !typing && !m.prompting() {
		m.addTask()
		return nil
	}
	views := m.views()
	if at := slices.Index(views, m.screen); at >= 0 && !typing {
		m.loadTasks() // another open app may have changed them
		switch k.String() {
		case "tab":
			m.screen = views[(at+1)%len(views)]
			return nil
		case "shift+tab":
			m.screen = views[(at+len(views)-1)%len(views)]
			return nil
		case "1", "2", "3", "4", "5":
			if i := int(k.String()[0] - '1'); i < len(views) {
				m.screen = views[i]
			}
			return nil
		}
	}
	switch m.screen {
	case nextScreen:
		return m.nextKey(k)
	case tasksScreen:
		return m.tasksKey(k)
	case mineScreen:
		return m.mineKey(k)
	case minePRScreen:
		return m.minePRKey(k)
	case testScreen:
		return m.testListKey(k)
	case jobScreen:
		return m.jobKey(k)
	case helpScreen:
		return m.helpKey(k)
	case reviewScreen:
		return m.reviewKey(k)
	case diffScreen:
		return m.diffKey(k)
	case fixScreen:
		return m.fixKey(k)
	}
	return m.listKey(k)
}

// quit asks once more if that would stop a review or lose what you typed.
func (m *model) quit() tea.Cmd {
	running, edits := 0, 0
	for _, r := range m.opened {
		if r.reviewing || r.posting {
			running++
		}
		edits += len(r.bodies)
		if r.summary != "" {
			edits++
		}
	}
	for _, j := range m.jobs {
		if j.posting || j.starting {
			running++
		}
		if j.edited {
			edits++
		}
	}
	for _, mg := range m.merges {
		if mg.running || mg.pushing {
			running++
		} else if mg.res != nil {
			edits++
		}
	}
	for _, f := range m.fixes {
		if f.running || f.sending {
			running++
		} else if f.fix != nil && !f.done {
			edits++
		}
	}
	if m.Tester.Running() != "" {
		running++
	}
	if running+edits == 0 || m.quitting {
		return tea.Quit
	}
	m.quitting = true
	m.status = fmt.Sprintf("%s running, %s not posted or pushed: press again to quit anyway", plural(running, "job"), plural(edits, "change"))
	return nil
}

func (m *model) fail(err error) { m.status, m.failed = err.Error(), true }

// bodyHeight is the lines between the header and the footer.
func (m *model) bodyHeight() int { return m.height - 3 }

func (m *model) View() tea.View {
	var head, body, keys string
	switch m.screen {
	case nextScreen:
		head, body, keys = m.nextView()
	case tasksScreen:
		head, body, keys = m.tasksView()
	case mineScreen:
		head, body, keys = m.mineView()
	case minePRScreen:
		head, body, keys = m.minePRView()
	case testScreen:
		head, body, keys = m.testListView()
	case jobScreen:
		head, body, keys = m.jobView()
	case helpScreen:
		head, body, keys = m.helpView()
	case reviewScreen:
		head, body, keys = m.reviewView()
	case diffScreen:
		head, body, keys = m.diffView()
	case fixScreen:
		head, body, keys = m.fixView()
	default:
		head, body, keys = m.listView()
	}
	foot := faint.Render(keys)
	switch {
	case m.failed:
		foot = red.Render(oneLine(m.status))
	case m.status != "":
		foot = yellow.Render(oneLine(m.status))
	}
	v := tea.NewView(frame(m.width, m.height, head, body, foot))
	v.AltScreen = true
	v.WindowTitle = "pr-reviewer"
	return v
}

// busy reports whether something is loading, being reviewed or posted.
func (m *model) busy() bool {
	if m.list.loading || m.mine.loading || m.mine.threadsLoading || m.diff.loading || m.test.loading || m.testing != "" {
		return true
	}
	for _, r := range m.opened {
		if r.loading || r.posting {
			return true
		}
	}
	for _, j := range m.jobs {
		if j.planLoading || j.starting || j.posting || j.checking {
			return true
		}
	}
	for _, f := range m.fixes {
		if f.running || f.sending {
			return true
		}
	}
	for _, mg := range m.merges {
		if mg.running || mg.pushing {
			return true
		}
	}
	return false
}

// views are the tabs, in order.
func (m *model) views() []screen {
	if m.ShowTasks {
		return []screen{nextScreen, tasksScreen, listScreen, testScreen, mineScreen}
	}
	return []screen{nextScreen, listScreen, testScreen, mineScreen}
}

// menu is the header of the lists: the views, the current one highlighted.
func (m *model) menu() string {
	ready := 0
	for _, pr := range m.mine.items {
		if pr.Ready.OK {
			ready++
		}
	}
	tab := func(s screen, text string) string {
		if m.screen == s {
			return bold.Reverse(true).Render(" " + text + " ")
		}
		return faint.Render(" " + text + " ")
	}
	names := map[screen]string{nextScreen: "Queue", tasksScreen: "Tasks", listScreen: "To review", testScreen: "To test", mineScreen: "My PRs"}
	var tabs []string
	for i, s := range m.views() {
		tabs = append(tabs, tab(s, fmt.Sprintf("%d %s", i+1, names[s])))
	}
	menu := strings.Join(tabs, " ")
	if ready > 0 {
		menu += green.Render(fmt.Sprintf(" ✓ %d ready to merge", ready))
	}
	if m.testing != "" {
		menu += yellow.Render(" " + m.spinner() + " testing " + m.testing)
	}
	return menu
}

func (m *model) spinner() string {
	frames := []rune("⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏")
	return string(frames[m.spin%len(frames)])
}

// usage is what is left of the Claude plan, like "5h 80% · week 40% left".
func (m *model) usage() string {
	windows := m.Usage.Get().Windows
	var parts []string
	for _, w := range []struct{ key, name string }{{"five_hour", "5h"}, {"seven_day", "week"}} {
		if u, ok := windows[w.key]; ok {
			left := 100
			if u.ResetsAt > time.Now().Unix() {
				left = max(0, 100-int(u.Utilization*100+0.5))
			}
			parts = append(parts, fmt.Sprintf("%s %d%%", w.name, left))
		}
	}
	if parts == nil {
		return ""
	}
	return "Claude " + strings.Join(parts, " · ") + " left"
}

func (m *model) loadList(refresh bool) tea.Cmd {
	load := func(f prlist.Filter) tea.Cmd {
		return func() tea.Msg {
			items, err := m.PRs.Load(m.ctx, f, refresh)
			return listMsg{f, items, err}
		}
	}
	f := m.list.filter
	if f.Searched != "" || f.Show != "" {
		return tea.Batch(load(f), load(prlist.Filter{Sort: f.Sort})) // the second is for the queue
	}
	return load(f)
}

func (m *model) loadMine(refresh bool) tea.Cmd {
	return func() tea.Msg {
		items, err := m.Mine.Load(m.ctx, refresh)
		return mineMsg{items, err}
	}
}

func (m *model) loadThreads(pr github.PR) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(m.ctx, 30*time.Second)
		defer cancel()
		threads, err := github.UnresolvedThreads(ctx, pr.Repo, pr.Number)
		return threadsMsg{pr.Key(), threads, err}
	}
}

// how a review is loaded.
type how int

const (
	stored  how = iota // the stored one, or have Claude write one if there is none
	again              // have Claude write a new one
	onlyNew            // have Claude review what is new since the stored one
)

// loadReview returns a PR's review.
func (m *model) loadReview(pr github.PR, how how) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(m.ctx, 15*time.Minute)
		defer cancel()
		rev := m.Reviewer.Stored(pr.Key())
		var err error
		if rev == nil || how != stored {
			do := m.Reviewer.Review
			if rev != nil && how == onlyNew {
				do = m.Reviewer.Update
			}
			if rev, err = do(ctx, pr.Repo, pr.Number); err != nil {
				return reviewMsg{key: pr.Key(), err: err}
			}
		}
		// Not knowing the head only costs the warning.
		sha, err := github.HeadSHA(ctx, pr.Repo, pr.Number)
		return reviewMsg{key: pr.Key(), rev: rev, outdated: err == nil && sha != rev.HeadSHA}
	}
}

func (m *model) loadDiff(pr github.PR) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(m.ctx, time.Minute)
		defer cancel()
		text, err := github.Diff(ctx, pr.Repo, pr.Number)
		return diffMsg{pr.Key(), text, err}
	}
}

// post runs a post to GitHub.
func (m *model) post(key string, review bool, do func(ctx context.Context) (string, error)) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(m.ctx, 30*time.Second)
		defer cancel()
		url, err := do(ctx)
		return postedMsg{key, review, url, err}
	}
}

// edit opens text in your editor ($VISUAL or $EDITOR) and sends it back.
func edit(key string, index int, text string) tea.Cmd {
	fail := func(err error) tea.Cmd {
		return func() tea.Msg { return editedMsg{key: key, index: index, err: err} }
	}
	f, err := os.CreateTemp("", "pr-reviewer-*.md")
	if err != nil {
		return fail(err)
	}
	_, err = f.WriteString(text + "\n")
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(f.Name())
		return fail(err)
	}
	// Through the shell: an editor can come with flags, like "code --wait".
	c := exec.Command("sh", "-c", `${VISUAL:-${EDITOR:-vi}} "$1"`, "sh", f.Name())
	return tea.ExecProcess(c, func(err error) tea.Msg {
		defer os.Remove(f.Name())
		if err != nil {
			return editedMsg{key: key, index: index, err: fmt.Errorf("editor: %w", err)}
		}
		b, err := os.ReadFile(f.Name())
		return editedMsg{key, index, strings.TrimSpace(string(b)), err}
	})
}

func openBrowser(url string) tea.Cmd {
	return func() tea.Msg {
		cmd := "xdg-open"
		if runtime.GOOS == "darwin" {
			cmd = "open"
		}
		return browserMsg{exec.Command(cmd, url).Run()}
	}
}
