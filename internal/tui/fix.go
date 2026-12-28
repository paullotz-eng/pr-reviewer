package tui

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"pr-reviewer/internal/github"
	"pr-reviewer/internal/review"
)

// What Claude proposes for one of your PRs: answers to its review threads
// (a on its page), or a fix for its failed checks (f). You look at it, tick
// what you want, edit the replies, and send it. Nothing leaves before that.

type fixKind string

const (
	threadsFix fixKind = "threads"
	checksFix  fixKind = "checks"
)

type fixPrompt int

const (
	noFixPrompt fixPrompt = iota
	sendPrompt
	againPrompt
)

type fixModel struct {
	pr   github.PR
	kind fixKind

	running bool
	fix     *review.Fix // nil until there is one
	err     error
	picked  map[int]bool
	replies map[int]string // your edits
	resolve bool           // resolve the threads too
	sending bool
	done    bool // everything ticked was sent

	prompt fixPrompt
	cursor int
	scroll int
	follow bool
}

// key identifies it among the fixes, and in editedMsg: no PR key has a space.
func (f *fixModel) key() string { return f.pr.Key() + " " + string(f.kind) }

type (
	fixedMsg struct {
		key string
		fix *review.Fix
		err error
	}
	sentMsg struct {
		key   string
		fix   *review.Fix // with what was sent
		rerun bool
		err   error
	}
	fixDiffMsg struct {
		cmd *exec.Cmd
		err error
	}
)

// openFix shows the proposal, and has Claude write it if there is none.
func (m *model) openFix(pr github.PR, kind fixKind) tea.Cmd {
	f := &fixModel{pr: pr, kind: kind}
	if old := m.fixes[f.key()]; old != nil {
		f = old
	}
	m.fixes[f.key()] = f
	m.fix, m.screen = f, fixScreen
	f.prompt = noFixPrompt
	if f.fix != nil && !f.done || f.running {
		return nil
	}
	return m.startFix(f)
}

func (m *model) startFix(f *fixModel) tea.Cmd {
	*f = fixModel{pr: f.pr, kind: f.kind, running: true}
	key, repo, n := f.key(), f.pr.Repo, f.pr.Number
	do := m.Reviewer.AddressThreads
	if f.kind == checksFix {
		do = m.Reviewer.FixChecks
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(m.ctx, 20*time.Minute)
		defer cancel()
		fix, err := do(ctx, repo, n)
		return fixedMsg{key, fix, err}
	}
}

func (m *model) gotFix(msg fixedMsg) {
	f := m.fixes[msg.key]
	if f == nil {
		return
	}
	f.running, f.fix, f.err = false, msg.fix, msg.err
	f.picked, f.replies = map[int]bool{}, map[int]string{}
	what := map[fixKind]string{threadsFix: "Answers to the threads", checksFix: "A look at the failed checks"}[f.kind]
	if msg.err == nil {
		for i, it := range msg.fix.Items {
			f.picked[i] = true
			// You had the last word: the reviewer's turn, unless you say so.
			if it.Thread != nil && len(it.Thread.Comments) > 0 && it.Thread.Comments[len(it.Thread.Comments)-1].Author == m.Mine.Me {
				f.picked[i] = false
			}
		}
		m.notify(what+" of "+f.pr.Key()+" ready", msg.fix.Summary)
	}
	if m.fix != f || m.screen != fixScreen {
		if msg.err != nil {
			m.fail(fmt.Errorf("%s %s: %w", f.pr.Key(), f.kind, msg.err))
			return
		}
		m.status = what + " of " + f.pr.Key() + " ready: open it in My PRs."
	}
}

func (m *model) gotSent(msg sentMsg) tea.Cmd {
	f := m.fixes[msg.key]
	if f == nil {
		return nil
	}
	f.sending, f.err = false, msg.err
	if msg.fix != nil {
		f.fix = msg.fix
	}
	if msg.err == nil {
		f.done, f.prompt = true, noFixPrompt
		m.status = "✓ sent"
		if msg.rerun {
			m.status = "✓ the failed checks run again"
		} else if f.fix.Pushed != "" {
			m.status = "✓ sent. Pull " + f.fix.Branch + " if you have it checked out."
		}
	}
	m.mine.loading = true
	return tea.Batch(m.loadMine(true), m.loadThreads(f.pr))
}

func (f *fixModel) reply(i int) string {
	if s, ok := f.replies[i]; ok {
		return s
	}
	return f.fix.Items[i].Reply
}

func (f *fixModel) ticked() []int {
	var out []int
	for i := range f.fix.Items {
		if f.picked[i] {
			out = append(out, i)
		}
	}
	return out
}

// reruns reports whether sending means running the checks again: Claude found
// nothing to change.
func (f *fixModel) reruns() bool {
	return f.kind == checksFix && !f.fix.HasEdits(f.ticked()) && len(f.fix.Rerun) > 0
}

func (m *model) gotFixEdit(msg editedMsg) {
	f := m.fixes[msg.key]
	switch {
	case msg.err != nil:
		m.fail(msg.err)
	case f == nil || f.fix == nil || msg.index >= len(f.fix.Items):
	case msg.text == "":
		m.fail(errors.New("a reply can't be empty: kept the text as it was. Untick the thread to leave it out"))
	default:
		delete(f.replies, msg.index)
		if msg.text != strings.TrimSpace(f.fix.Items[msg.index].Reply) {
			f.replies[msg.index] = msg.text
		}
		f.follow = true
	}
}

func (m *model) fixKey(k tea.KeyPressMsg) tea.Cmd {
	f := m.fix
	if f.prompt != noFixPrompt {
		return m.fixPromptKey(k)
	}
	half := max(1, m.bodyHeight()/2)
	switch k.String() {
	case "esc", "h", "left":
		m.screen, m.fix = minePRScreen, nil
		return nil
	case "o":
		return openBrowser(f.pr.URL)
	case "ctrl+d", "pgdown":
		f.scroll += half
	case "ctrl+u", "pgup":
		f.scroll -= half
	case "R":
		if !f.running && !f.sending {
			if f.fix == nil || f.done {
				return m.startFix(f)
			}
			f.prompt = againPrompt
		}
		return nil
	}
	if f.fix == nil || f.running || f.sending {
		return nil
	}
	move := func(by int) {
		f.cursor, f.follow = min(max(f.cursor+by, 0), len(f.fix.Items)-1), true
	}
	it := f.fix.Items[f.cursor]
	switch k.String() {
	case "j", "down":
		move(1)
	case "k", "up":
		move(-1)
	case "g", "home":
		f.cursor, f.scroll = 0, 0
	case "G", "end":
		move(len(f.fix.Items))
	case "d":
		if !f.fix.HasEdits(f.ticked()) {
			m.status = "What is ticked changes no code."
			return nil
		}
		fix, picked := f.fix, f.ticked()
		return func() tea.Msg {
			cmd, err := fix.Diff(m.ctx, picked)
			return fixDiffMsg{cmd, err}
		}
	case "space", "e":
		switch {
		case f.kind != threadsFix:
		case it.ReplyURL != "" || f.fix.Pushed != "" && len(it.Edits) > 0:
			m.status = "This one was sent already."
		case k.String() == "e":
			return edit(f.key(), f.cursor, f.reply(f.cursor))
		default:
			f.picked[f.cursor] = !f.picked[f.cursor]
			f.follow = true
		}
	case "s":
		if f.kind == threadsFix {
			f.resolve = !f.resolve
		}
	case "p":
		switch {
		case f.done:
			m.status = "This was sent already. R starts over."
		case len(f.ticked()) == 0:
			m.status = "Nothing is ticked."
		case f.kind == checksFix && !f.fix.HasEdits(f.ticked()) && !f.reruns():
			m.status = "There is nothing to send: no change, and no run this app can start again."
		default:
			f.prompt = sendPrompt
		}
	}
	return nil
}

func (m *model) fixPromptKey(k tea.KeyPressMsg) tea.Cmd {
	f := m.fix
	switch {
	case f.sending:
		return nil
	case k.String() == "esc" || k.String() == "n":
		f.prompt = noFixPrompt
		return nil
	case k.String() != "y":
		return nil
	case f.prompt == againPrompt:
		return m.startFix(f)
	}
	f.sending, f.err, f.prompt = true, nil, noFixPrompt
	key, fix, picked, resolve, rerun := f.key(), f.fix, f.ticked(), f.resolve, f.reruns()
	replies := map[int]string{}
	for _, i := range picked {
		replies[i] = f.reply(i)
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(m.ctx, 3*time.Minute)
		defer cancel()
		if rerun {
			return sentMsg{key, nil, true, m.Reviewer.RerunChecks(ctx, fix)}
		}
		sent, err := m.Reviewer.Send(ctx, fix, picked, replies, resolve)
		return sentMsg{key, sent, false, err}
	}
}

func (m *model) fixView() (head, body, keys string) {
	f := m.fix
	title := map[fixKind]string{threadsFix: "Review threads", checksFix: "Failed checks"}[f.kind]
	head = spread(m.width, bold.Render(title+" · "+oneLine(f.pr.Title)), faint.Render(f.pr.Key()))
	keys = "R start over · o browser · ? all keys · esc back"
	switch {
	case f.running:
		return head, m.spinner() + " " + m.Agent + " is working on it… (this can take some minutes)\n\n" +
			faint.Render("Go back with esc if you like: it goes on. Nothing is sent before you have seen it."), "o browser · esc back"
	case f.fix == nil:
		text := ""
		if f.err != nil {
			text = red.Render(wrap(clean(f.err.Error()), m.width))
		}
		return head, text, keys
	case f.kind == threadsFix:
		keys = "j/k thread · space tick · e edit reply · s resolve too · d changes · p send · " + keys
	default:
		keys = "d changes · p send · " + keys
	}
	bottom := m.fixPromptView(f)
	height := max(1, m.bodyHeight()-len(bottom))
	lines, start, end := m.fixLines(f)
	if f.follow {
		f.follow = false
		if end > f.scroll+height {
			f.scroll = end - height
		}
		f.scroll = min(f.scroll, start)
	}
	f.scroll = max(0, min(f.scroll, len(lines)-height))
	lines = lines[f.scroll:min(f.scroll+height, len(lines))]
	for len(lines) < height {
		lines = append(lines, "")
	}
	return head, strings.Join(append(lines, bottom...), "\n"), keys
}

// fixLines is the whole proposal, and where the selected item is in it.
func (m *model) fixLines(f *fixModel) (lines []string, start, end int) {
	width := min(m.width, 110)
	add := func(s string) { lines = append(lines, strings.Split(s, "\n")...) }
	fix := f.fix
	if f.err != nil {
		add(red.Render(wrap(clean(f.err.Error()), width)))
		add("")
	}
	if f.sending {
		add(m.spinner() + " Sending…")
	}
	add(prose(fix.Summary, width))
	if fix.HasEdits(f.ticked()) {
		state := yellow.Render("not pushed yet, not compiled or tested here")
		if fix.Pushed != "" {
			state = green.Render(fmt.Sprintf("pushed as %.7s", fix.Pushed))
		}
		add(faint.Render("Commit: "+oneLine(fix.Message)+" · ") + state)
	}
	if fix.Unpushed > 0 {
		add(yellow.Render(wrap(fmt.Sprintf("Your local %s has %s that the PR doesn't: this is based on the PR.",
			clean(fix.Branch), plural(fix.Unpushed, "commit")), width)))
	}
	if f.kind == threadsFix && f.resolve {
		add(faint.Render("The threads are resolved too (s)."))
	}
	for i, it := range fix.Items {
		add("")
		at := len(lines)
		var parts []string
		if it.Thread == nil {
			cause := map[string]string{"pr": "caused by this PR", "base": "fails without this PR too", "flaky": "looks flaky"}[fix.Cause]
			if cause == "" {
				cause = "cause not found"
			}
			parts = append(parts, bold.Render(oneLine(it.Title))+" · "+yellow.Render(cause), prose(it.Why, width-2))
		} else {
			parts = append(parts, m.threadItem(f, i, width-2))
		}
		for _, e := range it.Edits {
			change := "changes "
			if e.Old == "" {
				change = "adds "
			}
			parts = append(parts, cyan.Render(change+oneLine(e.File)))
		}
		bar := "  "
		if i == f.cursor && f.kind == threadsFix {
			bar = blue.Render("▌ ")
		}
		add(indent(strings.Join(parts, "\n"), bar))
		if i == f.cursor {
			start, end = at, len(lines)
		}
	}
	return lines, start, end
}

func (m *model) threadItem(f *fixModel, i, width int) string {
	it := f.fix.Items[i]
	box := "[ ]"
	switch {
	case it.ReplyURL != "":
		box = green.Render("[✓]")
	case f.picked[i]:
		box = "[x]"
	}
	style := map[string]string{"agree": "good", "partly": "warn", "disagree": "blocking"}[it.Verdict]
	verdict := map[string]string{"agree": "agree", "partly": "agree in part", "disagree": "disagree"}[it.Verdict]
	parts := []string{fmt.Sprintf("%s %s %s", box, statusStyle(style).Bold(true).Render(verdict), faint.Render(fmt.Sprintf("%s:%d", clean(it.Thread.Path), it.Thread.Line)))}
	if n := len(it.Thread.Comments); n > 0 {
		c := it.Thread.Comments[n-1]
		parts = append(parts, faint.Render(wrap("@"+clean(c.Author)+": "+oneLine(c.Body), width)))
		if !f.picked[i] && c.Author == m.Mine.Me {
			parts = append(parts, faint.Render("You had the last word here, so it isn't ticked."))
		}
	}
	parts = append(parts, prose(it.Why, width), indent(prose(f.reply(i), width-2), cyan.Render("> ")))
	if _, ok := f.replies[i]; ok {
		parts = append(parts, yellow.Render("edited"))
	}
	return strings.Join(parts, "\n")
}

func (m *model) fixPromptView(f *fixModel) []string {
	var s string
	switch f.prompt {
	case noFixPrompt:
		return nil
	case againPrompt:
		s = "Have " + m.Agent + " start over? This proposal and your edits are lost.\n" + yellow.Render("y start over · n cancel")
	case sendPrompt:
		var what []string
		if f.reruns() {
			what = append(what, "run the failed checks again")
		} else {
			if f.fix.HasEdits(f.ticked()) && f.fix.Pushed == "" {
				what = append(what, "push the changes to "+clean(f.fix.Branch))
			}
			if f.kind == threadsFix {
				replies := 0
				for _, i := range f.ticked() {
					if f.reply(i) != "" && f.fix.Items[i].ReplyURL == "" {
						replies++
					}
				}
				word := "replies"
				if replies == 1 {
					word = "reply"
				}
				what = append(what, fmt.Sprintf("post %d %s", replies, word))
				if f.resolve {
					what = append(what, "resolve these threads")
				}
			}
		}
		text := strings.Join(what, ", ") + "?"
		s = wrap(f.pr.Key()+": "+text, m.width) + "\n" + yellow.Render("y yes · n cancel")
	}
	return append([]string{faint.Render(strings.Repeat("─", m.width))}, strings.Split(s, "\n")...)
}
