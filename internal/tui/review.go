package tui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"

	"pr-reviewer/internal/github"
	"pr-reviewer/internal/review"
)

// A PR's review: read it, tick and edit its comments, then post one, or all
// ticked ones together as a GitHub review. Nothing is posted before you
// confirm it.

// summaryIndex is the "comment" editedMsg uses for the review's summary.
const summaryIndex = -1

type prompt int

const (
	noPrompt     prompt = iota
	postPrompt          // post the selected comment?
	submitPrompt        // the verdict and summary to submit
	rerunPrompt         // run the review again?
)

type reviewModel struct {
	pr        github.PR
	rev       *review.Review // nil until there is one
	outdated  bool
	reviewing bool // Claude writes a review, it isn't just loaded
	loading   bool // Claude is reviewing, or the stored review loads
	posting   bool
	err       error

	cursor  int            // selected comment
	scroll  int            // first line shown
	follow  bool           // scroll to the selected comment at the next view
	picked  map[int]bool   // ticked comments
	bodies  map[int]string // your edits, by comment
	refuted bool           // show findings the challenger refuted

	prompt  prompt
	event   string // verdict to submit
	summary string
}

// openPR shows a PR and loads its review, writing one if there is none yet.
func (m *model) openPR(pr github.PR) tea.Cmd {
	m.screen = reviewScreen
	r := m.opened[pr.Key()]
	if r == nil {
		r = &reviewModel{pr: pr}
		m.opened[pr.Key()] = r
	}
	m.open = r
	r.prompt = noPrompt
	if r.loading {
		return nil
	}
	r.loading, r.err = true, nil
	r.reviewing = r.rev == nil && m.Reviewer.Stored(pr.Key()) == nil
	return m.loadReview(pr, stored)
}

func (m *model) gotReview(msg reviewMsg) {
	r := m.opened[msg.key]
	if r == nil {
		return
	}
	r.loading, r.reviewing, r.err = false, false, msg.err
	if msg.err != nil {
		return
	}
	r.outdated = msg.outdated
	r.set(msg.rev)
}

// set shows a review. What you ticked and typed is kept if it's still the
// same one.
func (r *reviewModel) set(rev *review.Review) {
	if r.rev == nil || !sameFindings(r.rev, rev) {
		r.picked, r.bodies = map[int]bool{}, map[int]string{}
		r.cursor, r.scroll, r.summary = 0, 0, ""
		r.prompt = noPrompt
		r.event = strings.ToUpper(rev.Verdict)
		if !slices.Contains(review.Events, r.event) {
			r.event = "COMMENT"
		}
		for i := range rev.Comments {
			r.picked[i] = true
		}
	}
	for i, c := range rev.Comments {
		if c.PostedURL != "" { // maybe from another window
			delete(r.picked, i)
			delete(r.bodies, i)
		}
	}
	r.rev = rev
}

// sameFindings compares what the reviewer wrote: posting changes Body only.
func sameFindings(a, b *review.Review) bool {
	return a.HeadSHA == b.HeadSHA && a.Summary == b.Summary &&
		slices.EqualFunc(a.Comments, b.Comments, func(x, y review.Comment) bool {
			return x.Subject == y.Subject && x.Discussion == y.Discussion && x.File == y.File && x.Line == y.Line
		})
}

// selected is the selected comment, or nil.
func (r *reviewModel) selected() *review.Comment {
	if r.rev == nil || r.cursor >= len(r.rev.Comments) {
		return nil
	}
	return &r.rev.Comments[r.cursor]
}

// body is a comment's text as it will be posted.
func (r *reviewModel) body(i int) string {
	if b, ok := r.bodies[i]; ok {
		return b
	}
	return r.rev.Comments[i].Body
}

func (r *reviewModel) pickedCount() int {
	n := 0
	for _, ok := range r.picked {
		if ok {
			n++
		}
	}
	return n
}

func (m *model) gotEdit(msg editedMsg) {
	r := m.opened[msg.key]
	switch {
	case msg.err != nil:
		m.fail(msg.err)
	case r == nil || r.rev == nil:
	case msg.index == summaryIndex:
		r.summary = msg.text
	case msg.index >= len(r.rev.Comments):
	case msg.text == "":
		m.fail(errors.New("a comment can't be empty: kept the text as it was"))
	default:
		delete(r.bodies, msg.index)
		if msg.text != strings.TrimSpace(r.rev.Comments[msg.index].Body) {
			r.bodies[msg.index] = msg.text
		}
		r.follow = true
	}
}

func (m *model) gotPosted(msg postedMsg) tea.Cmd {
	r := m.opened[msg.key]
	if r == nil {
		return nil
	}
	r.posting = false
	if msg.err != nil {
		m.fail(msg.err)
		return nil
	}
	r.prompt = noPrompt
	m.status = "✓ posted: " + msg.url
	if msg.review { // the summary went out with it
		r.summary = ""
		m.finish(msg.key)
	}
	if rev := m.Reviewer.Stored(msg.key); rev != nil {
		r.set(rev)
	}
	return m.loadList(true)
}

func (m *model) reviewKey(k tea.KeyPressMsg) tea.Cmd {
	r := m.open
	if r.prompt != noPrompt {
		return m.promptKey(k)
	}
	c := r.selected()
	half := max(1, m.bodyHeight()/2)
	switch k.String() {
	case "esc", "h", "left":
		m.screen, m.open = m.home, nil
	case "j", "down":
		r.move(1)
	case "k", "up":
		r.move(-1)
	case "ctrl+d", "pgdown":
		r.scroll += half
	case "ctrl+u", "pgup":
		r.scroll -= half
	case "g", "home":
		r.cursor, r.scroll = 0, 0
	case "G", "end":
		if r.rev != nil {
			r.move(len(r.rev.Comments))
		}
	case "x":
		r.refuted = !r.refuted
	case "o":
		if c != nil && c.PostedURL != "" {
			return openBrowser(c.PostedURL)
		}
		return openBrowser(r.pr.URL)
	case "d":
		return m.openDiff()
	case "u":
		return m.openPRTest(r.pr)
	case "R":
		switch {
		case r.loading || r.posting:
		case r.rev == nil: // it failed: nothing to lose
			r.loading, r.reviewing, r.err = true, true, nil
			return m.loadReview(r.pr, again)
		default:
			r.prompt = rerunPrompt
		}
	case "n":
		switch {
		case r.rev == nil || r.loading || r.posting:
		case !r.outdated:
			m.status = "There are no new commits since this review."
		default:
			r.loading, r.reviewing, r.err = true, true, nil
			return m.loadReview(r.pr, onlyNew)
		}
	case "S":
		if r.rev != nil && !r.loading && !r.posting && !m.own(r) {
			r.prompt = submitPrompt
		}
	case "space", "e", "p":
		if c == nil || r.loading || r.posting || m.own(r) {
			return nil
		}
		if c.PostedURL != "" {
			m.status = "This comment is posted already."
			return nil
		}
		r.follow = true
		switch k.String() {
		case "space":
			r.picked[r.cursor] = !r.picked[r.cursor]
		case "e":
			return edit(r.pr.Key(), r.cursor, r.body(r.cursor))
		case "p":
			r.prompt = postPrompt
		}
	}
	return nil
}

func (r *reviewModel) move(by int) {
	if r.rev == nil || len(r.rev.Comments) == 0 {
		r.scroll += by
		return
	}
	r.cursor = min(max(r.cursor+by, 0), len(r.rev.Comments)-1)
	r.follow = true
}

// own reports whether it's your own PR: GitHub takes no verdict on it.
func (m *model) own(r *reviewModel) bool {
	if m.PRs.Me == "" || r.pr.Author != m.PRs.Me && (r.rev == nil || r.rev.Author != m.PRs.Me) {
		return false
	}
	m.status = "This is your own PR: nothing is posted on it."
	return true
}

func (m *model) promptKey(k tea.KeyPressMsg) tea.Cmd {
	r := m.open
	if r.posting {
		return nil
	}
	key := r.pr.Key()
	repo, n := r.pr.Repo, r.pr.Number
	if k.String() == "esc" || k.String() == "n" {
		r.prompt = noPrompt
		return nil
	}
	switch r.prompt {
	case rerunPrompt:
		if k.String() == "y" {
			r.prompt, r.loading, r.reviewing, r.err = noPrompt, true, true, nil
			return m.loadReview(r.pr, again)
		}
	case postPrompt:
		if k.String() == "y" {
			if m.changed(r, r.cursor) {
				return nil
			}
			i, body := r.cursor, r.body(r.cursor)
			r.posting = true
			return m.post(key, false, func(ctx context.Context) (string, error) {
				return m.Reviewer.PostComment(ctx, repo, n, i, body)
			})
		}
	case submitPrompt:
		switch k.String() {
		case "c":
			r.event = "COMMENT"
		case "a":
			r.event = "APPROVE"
		case "x":
			r.event = "REQUEST_CHANGES"
		case "e":
			return edit(key, summaryIndex, r.summary)
		case "enter":
			bodies := map[int]string{}
			var picked []int
			for i, ok := range r.picked {
				if ok {
					bodies[i] = r.body(i)
					picked = append(picked, i)
				}
			}
			if m.changed(r, picked...) {
				return nil
			}
			event, summary := r.event, r.summary
			r.posting = true
			return m.post(key, true, func(ctx context.Context) (string, error) {
				return m.Reviewer.Submit(ctx, repo, n, event, summary, bodies)
			})
		}
	}
	return nil
}

// changed reports whether the stored review isn't the one shown, or one of
// these comments was posted meanwhile, by another window of this app.
// It then shows the current one.
func (m *model) changed(r *reviewModel, comments ...int) bool {
	now := m.Reviewer.Stored(r.pr.Key())
	if now == nil {
		return false // posting says what's wrong
	}
	same := sameFindings(r.rev, now)
	for _, i := range comments {
		same = same && now.Comments[i].PostedURL == ""
	}
	if same {
		return false
	}
	r.set(now)
	r.prompt = noPrompt
	m.fail(errors.New("the review changed in another window: nothing was posted, check it again"))
	return true
}

var eventText = map[string]string{"COMMENT": "Comment", "APPROVE": "Approve", "REQUEST_CHANGES": "Request changes"}

func (m *model) reviewView() (head, body, keys string) {
	r := m.open
	head = bold.Render(oneLine(r.pr.Title))
	head = spread(m.width, head, faint.Render(fmt.Sprintf("%s · @%s", r.pr.Key(), clean(r.pr.Author))))
	keys = "j/k comment · space tick · e edit · p post · S submit · d diff · u UI test · ? all keys · esc back"

	switch {
	case r.loading && r.rev == nil:
		return head, m.spinner() + " " + m.Agent + " is reviewing this PR… (this can take a minute or two)\n\n" +
			faint.Render("Go back with esc if you like: it goes on."), "d diff · o browser · esc back"
	case r.err != nil && r.rev == nil:
		return head, red.Render(wrap(clean(r.err.Error()), m.width)), "R try again · d diff · o browser · esc back"
	case r.rev == nil:
		return head, "", keys
	}

	bottom := m.promptView(r)
	height := max(1, m.bodyHeight()-len(bottom))
	lines, start, end := m.reviewLines(r)
	if r.follow {
		r.follow = false
		if end > r.scroll+height {
			r.scroll = end - height
		}
		r.scroll = min(r.scroll, start)
	}
	r.scroll = max(0, min(r.scroll, len(lines)-height))
	lines = lines[r.scroll:min(r.scroll+height, len(lines))]
	for len(lines) < height {
		lines = append(lines, "")
	}
	return head, strings.Join(append(lines, bottom...), "\n"), keys
}

// reviewLines is the whole review, and where the selected comment is in it.
func (m *model) reviewLines(r *reviewModel) (lines []string, start, end int) {
	rev, width := r.rev, min(m.width, 110) // long lines read badly
	add := func(s string) { lines = append(lines, strings.Split(s, "\n")...) }

	if r.loading {
		text := "Checking for new commits…"
		if r.reviewing {
			text = m.Agent + " is reviewing this PR…"
		}
		add(m.spinner() + " " + faint.Render(text))
	}
	if r.err != nil {
		add(red.Render(wrap(clean(r.err.Error()), width)))
	}
	if r.outdated {
		add(yellow.Render("Commits were pushed after this review. n reviews what is new, R everything again."))
	}
	if rev.Overview != "" {
		add(prose(rev.Overview, width))
		add("")
	}
	verdict := eventText[strings.ToUpper(rev.Verdict)]
	style := map[string]string{"approve": "clean", "comment": "comments", "request_changes": "blocking"}[rev.Verdict]
	add(statusStyle(style).Bold(true).Render(verdict))
	add(prose(rev.Summary, width))
	var notes []string
	for _, n := range []string{rev.Context, rev.Conventions, rev.Challenge} {
		if n != "" {
			notes = append(notes, oneLine(n))
		}
	}
	if len(rev.Skipped) > 0 {
		notes = append(notes, "not reviewed: "+oneLine(strings.Join(rev.Skipped, ", ")))
	}
	if notes != nil {
		add(faint.Render(wrap(strings.Join(notes, " · "), width)))
	}
	add("")
	if len(rev.Fixed) > 0 {
		add(green.Render("Settled since the last review:"))
		for _, c := range rev.Fixed {
			add(green.Render("✓ ") + faint.Render(strings.ReplaceAll(wrap(oneLine(c.Subject), width-2), "\n", "\n  ")))
		}
		add("")
	}
	if len(rev.Comments) == 0 {
		add(faint.Render("No comments."))
	}
	for i, c := range rev.Comments {
		at := len(lines)
		add(m.commentView(r, i, c, width))
		if i == r.cursor {
			start, end = at, len(lines)
		}
		add("")
	}
	if n := len(rev.Rejected); n > 0 {
		add(faint.Render(fmt.Sprintf("%s refuted by the challenger (x shows or hides)", plural(n, "finding"))))
		for _, c := range rev.Rejected {
			if r.refuted {
				add("")
				add(faint.Render(indent(wrap(clean(c.Label+": "+c.Subject+"\n"+c.Challenge), width-2), "  ")))
			}
		}
	}
	return lines, start, end
}

func (m *model) commentView(r *reviewModel, i int, c review.Comment, width int) string {
	box := "[ ]"
	switch {
	case c.PostedURL != "":
		box = green.Render("[✓]")
	case r.picked[i]:
		box = "[x]"
	}
	label := c.Label
	if c.Decoration != "" {
		label += " (" + c.Decoration + ")"
	}
	where := "general"
	if c.File != "" {
		where = fmt.Sprintf("%s:%d", clean(c.File), c.Line)
	}
	meta := fmt.Sprintf(" · %s %d/10", clean(c.Severity), c.Importance)
	if len(c.Topics) > 0 {
		meta += " · " + clean(strings.Join(c.Topics, ", "))
	}
	parts := []string{box + " " + labelStyle(c.Label).Bold(true).Render(clean(label)) + faint.Render(meta)}
	if c.Earlier {
		parts[0] += yellow.Render(" · still open")
	}
	if c.PostedURL != "" {
		parts[0] += green.Render(" · posted")
	}
	parts = append(parts, faint.Render(wrap(where, width-2)))

	_, edited := r.bodies[i]
	if edited || c.Decoration == "" || m.Reviewer.Edited(c) {
		parts = append(parts, prose(r.body(i), width-2))
		if edited {
			parts = append(parts, yellow.Render("edited"))
		}
	} else {
		parts = append(parts, bold.Render(wrap(clean(c.Subject), width-2)))
		if strings.TrimSpace(c.Discussion) != "" {
			parts = append(parts, prose(c.Discussion, width-2))
		}
	}
	if c.Challenge != "" {
		parts = append(parts, faint.Render(wrap("Challenger: "+clean(c.Challenge), width-2)))
	}
	bar := "  "
	if i == r.cursor {
		bar = blue.Render("▌ ")
	}
	return indent(strings.Join(parts, "\n"), bar)
}

// promptView is the lines above the footer while something waits for you.
func (m *model) promptView(r *reviewModel) []string {
	var s string
	switch r.prompt {
	case noPrompt:
		return nil
	case rerunPrompt:
		s = "Run the review again? Your ticks and edits are lost, and what was posted isn't marked anymore.\n" +
			yellow.Render("y run · n cancel")
	case postPrompt:
		s = fmt.Sprintf("Post this comment on %s now?\n", r.pr.Key()) + yellow.Render("y post · n cancel")
	case submitPrompt:
		var events []string
		for _, e := range []struct{ key, event string }{{"c", "COMMENT"}, {"a", "APPROVE"}, {"x", "REQUEST_CHANGES"}} {
			t := e.key + " " + eventText[e.event]
			if e.event == r.event {
				t = bold.Reverse(true).Render(" " + t + " ")
			}
			events = append(events, t)
		}
		summary := faint.Render("no summary")
		if r.summary != "" {
			summary = "Summary: " + oneLine(r.summary)
		}
		s = fmt.Sprintf("Submit a review on %s with %s\n%s\n%s\n", r.pr.Key(), plural(r.pickedCount(), "comment"),
			strings.Join(events, "   "), summary) + yellow.Render("enter submit · e edit the summary · esc cancel")
	}
	if r.posting {
		s = m.spinner() + " Posting…"
	}
	return append([]string{faint.Render(strings.Repeat("─", m.width))}, strings.Split(s, "\n")...)
}
