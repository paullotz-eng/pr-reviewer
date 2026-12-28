package tui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"pr-reviewer/internal/db"
	"pr-reviewer/internal/github"
	"pr-reviewer/internal/prlist"
	"pr-reviewer/internal/review"
)

// newTestModel has two PRs to review, #1 with a stored review, and two of your
// own, #8 ready to merge. gh is a script that logs its calls and stdin.
func newTestModel(t *testing.T) (m *model, calls func() string) {
	t.Helper()
	bin := t.TempDir()
	log := filepath.Join(bin, "calls")
	script := `#!/bin/sh
echo "$*" >> '` + log + `'
case "$*" in
  *headRefOid*) echo abc;;
  "pr diff"*) printf 'diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1,2 +1,3 @@\n one\n+two\n three\n';;
  *--input*) cat >> '` + log + `'; echo '{"html_url": "https://github.com/x"}';;
  *) echo 'unexpected call' >&2; exit 1;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	d := db.MustOpen(filepath.Join(t.TempDir(), "test.db"))
	t.Cleanup(func() { d.Close() })
	rev := &review.Review{Overview: "Adds two.", Summary: "Fine.", Verdict: "comment", HeadSHA: "abc", Author: "ann", Comments: []review.Comment{
		{Label: "issue", Decoration: "blocking", Subject: "First finding", Severity: "high", File: "a.go", Line: 2, Inline: true},
		{Label: "nitpick", Decoration: "non-blocking", Subject: "Second finding", Severity: "low"},
	}}
	for i, c := range rev.Comments {
		rev.Comments[i].Body = review.RenderComment(c, false)
	}
	db.NewTable[review.Review](d, "reviews").Put("acme/shop#1", rev)

	reviewer := review.NewReviewer(review.Options{}, d)
	now := time.Now()
	pr := func(n int, title, author string) github.PR {
		return github.PR{Repo: "acme/shop", Number: n, Title: title, Author: author, UpdatedAt: now.Add(-time.Duration(n) * time.Hour)}
	}
	prs := &prlist.List{Me: "me", Reviewer: reviewer}
	prs.Seed(map[string][]github.PR{"": {pr(1, "Fix cart", "ann"), pr(2, "Add \x1b]52;c;aGk=\x07search", "bob")}}, []github.Approval{})
	mine := &prlist.Mine{Me: "me", Reviewer: reviewer, LoadMerge: func(_ context.Context, _ string, n int) (github.MergeStatus, error) {
		s := github.MergeStatus{Rule: github.Rule{Source: "r", Approvals: 1}}
		if n == 8 {
			s.Approvals = []string{"ann"}
		}
		return s, nil
	}}
	mine.Seed([]github.MyPR{
		{PR: pr(7, "Waiting", "me"), MergeState: "BLOCKED", Checks: "PENDING"},
		{PR: pr(8, "Done", "me"), MergeState: "CLEAN", Checks: "SUCCESS"},
	})
	m = newModel(t.Context(), App{PRs: prs, Mine: mine, Reviewer: reviewer})
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	run(m, m.loadList(false))
	run(m, m.loadMine(false))
	return m, func() string { b, _ := os.ReadFile(log); return string(b) }
}

// run executes a command and what follows from it, except the timers: the
// cursor blinks forever.
func run(m *model, cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	switch msg := cmd().(type) {
	case nil:
	case tea.BatchMsg:
		for _, c := range msg {
			run(m, c)
		}
	case listMsg, mineMsg, threadsMsg, reviewMsg, postedMsg, diffMsg, editedMsg:
		_, next := m.Update(msg)
		run(m, next)
	}
}

func press(m *model, keys ...string) {
	special := map[string]tea.KeyPressMsg{
		"enter": {Code: tea.KeyEnter}, "esc": {Code: tea.KeyEscape}, "tab": {Code: tea.KeyTab}, "space": {Code: tea.KeySpace, Text: " "},
	}
	for _, k := range keys {
		msg, ok := special[k]
		if !ok {
			msg = tea.KeyPressMsg{Code: []rune(k)[0], Text: k}
		}
		_, cmd := m.Update(msg)
		run(m, cmd)
	}
}

func shows(t *testing.T, m *model, wants ...string) string {
	t.Helper()
	raw := m.View().Content
	s := ansi.Strip(raw)
	for _, want := range wants {
		if !strings.Contains(s, want) {
			t.Errorf("screen is missing %q:\n%s", want, s)
		}
	}
	if n := strings.Count(s, "\n") + 1; n != m.height {
		t.Errorf("screen has %d lines, want %d", n, m.height)
	}
	return raw
}

func TestList(t *testing.T) {
	m, _ := newTestModel(t)
	raw := shows(t, m, "1 To review", "2 My PRs", "✓ 1 ready to merge", "2 pull requests", "Fix cart", "Claude: 1 blocking", "Add search")
	if strings.Contains(raw, "\x1b]52") {
		t.Error("a PR title's escape sequence reached the terminal")
	}
	m.list.input.Focus()
	press(m, "q", "x")
	if m.list.filter.Q != "qx" {
		t.Errorf("filter = %q: q must type while filtering", m.list.filter.Q)
	}
	shows(t, m, "No matching pull requests")
	press(m, "esc")
	shows(t, m, "Fix cart")
}

func TestMine(t *testing.T) {
	m, _ := newTestModel(t)
	press(m, "tab")
	raw := ansi.Strip(shows(t, m, "✓ ready to merge", "needs 1 approval · checks running"))
	if strings.Index(raw, "Done") > strings.Index(raw, "Waiting") {
		t.Errorf("the PR that can merge should be first:\n%s", raw)
	}
	press(m, "j", "enter")
	shows(t, m, "○ checks are running", "○ 0 of 1 approvals", "acme/shop#7")
	press(m, "esc", "1")
	shows(t, m, "Fix cart")
}

// Nothing is posted before you confirm, then exactly the ticked comments are.
func TestSubmit(t *testing.T) {
	m, calls := newTestModel(t)
	press(m, "enter")
	shows(t, m, "Adds two.", "[x] issue (blocking)", "a.go:2", "First finding", "[x] nitpick")
	press(m, "j", "space", "S", "a")
	shows(t, m, "with 1 comment", " a Approve ")
	press(m, "esc")
	if strings.Contains(calls(), "--input") {
		t.Fatalf("posted without a confirmation:\n%s", calls())
	}
	press(m, "S", "enter")
	got := calls()
	if !strings.Contains(got, "repos/acme/shop/pulls/1/reviews") || !strings.Contains(got, `"event":"APPROVE"`) ||
		!strings.Contains(got, "First finding") || strings.Contains(got, "Second finding") {
		t.Errorf("gh calls:\n%s", got)
	}
	shows(t, m, "✓ posted: https://github.com/x", "[✓] issue", "[ ] nitpick")
}

func TestPostOne(t *testing.T) {
	m, calls := newTestModel(t)
	press(m, "enter", "p", "n", "p")
	shows(t, m, "Post this comment on acme/shop#1 now?")
	m.gotEdit(editedMsg{key: "acme/shop#1", index: 0, text: "my words"})
	press(m, "y")
	if got := calls(); strings.Count(got, "comments --input") != 1 || !strings.Contains(got, "my words") {
		t.Errorf("gh calls:\n%s", got)
	}
	press(m, "p") // posted already
	if m.open.prompt != noPrompt {
		t.Error("offers to post a comment twice")
	}
}

// The web app posted a comment after this one loaded the review.
func TestPostedElsewhere(t *testing.T) {
	m, calls := newTestModel(t)
	press(m, "enter")
	m.Reviewer.MarkPosted("acme/shop#1", map[int]string{0: "b"}, "https://github.com/y")
	press(m, "S", "enter")
	if strings.Contains(calls(), "--input") {
		t.Errorf("posted it again:\n%s", calls())
	}
	shows(t, m, "nothing was posted", "[✓] issue")
}

func TestOwnPR(t *testing.T) {
	m, calls := newTestModel(t)
	press(m, "enter")
	m.PRs.Me = "ann"
	press(m, "S", "enter", "p", "y")
	if strings.Contains(calls(), "--input") {
		t.Errorf("posted on an own PR:\n%s", calls())
	}
}

func TestDiff(t *testing.T) {
	m, _ := newTestModel(t)
	press(m, "enter", "d")
	raw := shows(t, m, "▌    2 +two", "      @@ -1,2 +1,3 @@")
	_ = raw
	press(m, "esc")
	shows(t, m, "First finding")

	// A removed "-- x" isn't a file header, and the nearest line is found.
	lines := parseDiff("diff --git a/q.sql b/q.sql\n--- a/q.sql\n+++ b/q.sql\n@@ -1,2 +1 @@\n--- old\n keep\ndiff --git a/z b/z\nBinary files differ")
	if l := lines[4]; l.kind != '-' || l.file != "q.sql" {
		t.Errorf("removed line = %+v", l)
	}
	if i := find(lines, "q.sql", 9); i != 5 || lines[i].n != 1 {
		t.Errorf("find = %d", i)
	}
	if i := find(lines, "nope", 1); i != -1 {
		t.Errorf("find of another file = %d", i)
	}
}

func TestSmallScreen(t *testing.T) {
	m, _ := newTestModel(t)
	for _, size := range [][2]int{{20, 8}, {1, 1}, {300, 90}} {
		m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		press(m, "enter", "S")
		shows(t, m)
		press(m, "esc", "d")
		shows(t, m)
		press(m, "esc", "esc", "2", "enter")
		shows(t, m)
		press(m, "?", "G")
		shows(t, m)
		press(m, "esc", "esc", "1")
	}
}

// README.md lists the same shortcuts as the help screen.
func TestShortcutsInReadme(t *testing.T) {
	b, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range shortcuts {
		for _, k := range s.keys {
			if row := "| `" + k.keys + "` | " + k.does + " |"; !strings.Contains(string(b), row) {
				t.Errorf("README.md is missing the row: %s", row)
			}
		}
	}
	m, _ := newTestModel(t)
	press(m, "?")
	shows(t, m, "Keyboard shortcuts", "switch between To review and My PRs")
}
