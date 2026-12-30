package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"pr-reviewer/internal/db"
	"pr-reviewer/internal/github"
	"pr-reviewer/internal/prlist"
	"pr-reviewer/internal/queue"
	"pr-reviewer/internal/review"
	"pr-reviewer/internal/tasks"
	"pr-reviewer/internal/totest"
	"pr-reviewer/internal/uitest"
)

// newTestModel has two PRs to review, #1 with a stored review, and two of your
// own, #8 ready to merge, and issue #9 with a stored test. gh is a script that logs its calls and stdin.
func newTestModel(t *testing.T) (m *model, calls func() string) {
	t.Helper()
	bin := t.TempDir()
	log := filepath.Join(bin, "calls")
	script := `#!/bin/sh
echo "$*" >> '` + log + `'
case "$*" in
  "pr list"*) echo '[]';;
  *headRefOid*) echo abc;;
  "pr diff"*) printf 'diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1,2 +1,3 @@\n one\n+two\n three\n';;
  "api graphql"*) cat >> '` + log + `'; echo '{"data": {}}';;
  *--input*) cat >> '` + log + `'; echo '{"html_url": "https://github.com/x"}';;
  "issue view"*) echo '{"title": "Notice", "state": "OPEN", "body": "- [ ] **AC-1** a / - [ ] **AC-2** b"}';;
  "run rerun"*|"pr checkout"*) ;;
  "pr view"*) echo "{\"state\": \"${PR_STATE:-OPEN}\"}";;
  "issue comment"*) cat >> '` + log + `'; echo https://github.com/c;;
  "issue edit"*) cat >> '` + log + `';;
  "project item-edit"*) [ -z "$NO_SCOPE" ] || { echo 'missing required scopes [project]' >&2; exit 1; };;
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
		return github.PR{Repo: "acme/shop", Number: n, Title: title, Author: author, CreatedAt: now.Add(-time.Duration(n) * time.Hour), UpdatedAt: now.Add(-time.Duration(n) * time.Hour)}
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
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "git@github.com:acme/shop.git"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	db.NewTable[uitest.Result](d, "uitests").Put("acme/shop#9", &uitest.Result{
		Title: "Notice", Summary: "All good.", Started: now, Finished: now, HeadSHA: "abcdef123", Output: t.TempDir(),
		Checks:  []uitest.Check{{AC: "AC-1", Check: "Saved", Result: "pass"}},
		Comment: &uitest.IssueComment{Intro: "Tested.", ACs: []uitest.ACResult{{AC: "AC-1", Title: "a", Result: "pass"}}},
	})
	tester, err := uitest.New(t.Context(), uitest.Options{URL: "https://local.test", Dir: dir}, d, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	toTest := &totest.List{Me: "me", Tester: tester, Board: &totest.Board{Owner: "acme", Number: 12, Status: "Ready", Tested: "Deploy"}}
	toTest.Seed([]github.Issue{{Repo: "acme/shop", Number: 9, Title: "Notice", Column: "Ready"}})
	m = newModel(t.Context(), App{Agent: "Claude", ShowTasks: true, Tasks: tasks.New(d), Hidden: queue.NewHidden(d), PRs: prs, Mine: mine, ToTest: toTest, Tester: tester, Reviewer: reviewer})
	m.screen = listScreen // most tests start there
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	run(m, m.loadList(false))
	run(m, m.loadMine(false))
	run(m, m.loadBoard(false))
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
	case listMsg, mineMsg, threadsMsg, reviewMsg, postedMsg, diffMsg, editedMsg,
		boardMsg, planMsg, startedMsg, testEndedMsg, commentedMsg, mergedMsg, pushedMsg, fixedMsg, sentMsg, queuedMsg, checkedOutMsg, closedMsg:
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
		if !m.tasks.input.Focused() { // else it only waits for the cursor to blink
			run(m, cmd)
		}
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
	raw := shows(t, m, "1 Queue", "2 Tasks", "3 To review", "5 My PRs", "✓ 1 ready to merge", "2 pull requests", "Fix cart", "Claude: 1 blocking", "Add search")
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
	press(m, "tab", "tab")
	raw := ansi.Strip(shows(t, m, "✓ ready to merge", "needs 1 approval · checks running"))
	if strings.Index(raw, "Done") > strings.Index(raw, "Waiting") {
		t.Errorf("the PR that can merge should be first:\n%s", raw)
	}
	press(m, "j", "enter")
	shows(t, m, "○ checks are running", "○ 0 of 1 approvals", "acme/shop#7")
	press(m, "esc", "3")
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

// Another window posted a comment after this one loaded the review.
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
		press(m, "esc", "esc", "5", "enter")
		shows(t, m)
		press(m, "esc", "4", "enter", "p")
		shows(t, m)
		press(m, "esc")
		press(m, "?", "G")
		shows(t, m)
		press(m, "esc", "esc", "1", "j", "enter", "esc", "z")
		shows(t, m)
		press(m, "Z", "2", "n", "a", "b", "enter", "space")
		shows(t, m)
		press(m, "3")
	}
}

// Posting a test's comment waits for you, then ticks the ACs that your
// version of it says passed, and moves the issue only if you want that.
func TestIssueTest(t *testing.T) {
	m, calls := newTestModel(t)
	press(m, "4")
	shows(t, m, "4 To test", "1 issue to test", "Notice", "all passed")
	press(m, "enter")
	shows(t, m, "What the test covers", "All good.", "✓ AC-1 Saved", "Comment for the issue", "| AC-1 a | ✅")
	press(m, "p")
	shows(t, m, "Post the comment on acme/shop#9", "[x] then move the issue to Deploy")
	press(m, "n")
	m.Update(editedMsg{key: "acme/shop#9", index: commentIndex, text: "| AC-1 a | ✅ |\n| AC-2 b | ❌ |"})
	press(m, "p")
	shows(t, m, "edited", "[ ] then move the issue to Deploy") // not all passed anymore
	if strings.Contains(calls(), "issue comment") {
		t.Fatalf("posted without a confirmation:\n%s", calls())
	}
	press(m, "y")
	got := calls()
	if strings.Count(got, "issue comment 9") != 1 || !strings.Contains(got, "| AC-2 b | ❌ |") || strings.Contains(got, "item-edit") {
		t.Errorf("gh calls:\n%s", got)
	}
	shows(t, m, "✓ posted: https://github.com/c")
	press(m, "p")
	shows(t, m, "posted already")
}

// All passed: the issue moves on and leaves the list. A failed move says that
// the comment is out.
func TestIssueMoves(t *testing.T) {
	m, calls := newTestModel(t)
	press(m, "4", "enter", "p", "y")
	want := "project item-edit 12 --owner acme --url https://github.com/acme/shop/issues/9 --field Status --value Deploy"
	if got := calls(); !strings.Contains(got, want) || !strings.Contains(got, "issue edit 9") {
		t.Errorf("gh calls:\n%s", got)
	}
	press(m, "esc")
	shows(t, m, "No issues to test")

	m, _ = newTestModel(t)
	t.Setenv("NO_SCOPE", "1")
	press(m, "4", "enter", "p", "y")
	shows(t, m, "✓ posted", "the comment is posted, but the issue couldn't be moved", "gh auth refresh")
}

// Nothing starts before you confirm; what keeps a test from starting shows.
func TestStartTest(t *testing.T) {
	m, _ := newTestModel(t)
	press(m, "4", "enter", "t")
	shows(t, m, "Have Claude test acme/shop#9", "https://local.test")
	press(m, "y")
	shows(t, m, "the local stack doesn't answer")
	press(m, "esc", "3", "enter", "u")
	shows(t, m, "Not tested yet", "acme/shop#1")
	press(m, "esc")
	shows(t, m, "First finding")
}

// Resolved conflicts wait for you: y pushes them, n drops them.
func TestConflicts(t *testing.T) {
	m, _ := newTestModel(t)
	press(m, "5", "j", "enter")
	m.mine.items[1].MergeState = "DIRTY"
	press(m, "c") // there is no clone here
	shows(t, m, "c resolve conflicts", "c tries again")

	key := "acme/shop#7"
	res := &review.Merge{Branch: "feat", Summary: "Both renamed it.", Unpushed: 2, Resolved: []review.Resolution{
		{File: "a.go", Why: "kept both", Sure: true}, {File: "b.go", Why: "guessed the limit"}}}
	press(m, "esc")
	m.Update(mergedMsg{key: key, res: res})
	shows(t, m, "open it in My PRs to push", "merged with its base branch, not pushed yet")
	press(m, "enter")
	shows(t, m, "Both renamed it.", "✓ a.go", "? b.go", "check this: guessed the limit", "has 2 commits that the PR doesn't", "Push it to feat?")
	press(m, "q")
	shows(t, m, "1 change not posted or pushed")
	m.Update(pushedMsg{key, review.ErrMoved})
	shows(t, m, "nothing was pushed", "c tries again")
	m.Update(mergedMsg{key: key, res: res})
	press(m, "n")
	if shows(t, m, "nothing was pushed"); m.merges[key] != nil {
		t.Error("n should drop the merge")
	}
	m.Update(mergedMsg{key: key, res: res})
	m.Update(pushedMsg{key: key})
	shows(t, m, "✓ pushed to feat")
}

// m asks first, never merges directly, and joins later if the PR can't merge.
func TestMergeQueue(t *testing.T) {
	m, calls := newTestModel(t)
	press(m, "5", "enter", "m")
	shows(t, m, "no merge queue")
	pr := &m.mine.items[0]
	pr.HasQueue, pr.ID, pr.HeadSHA = true, "PR8", "abc"
	press(m, "m")
	shows(t, m, "Add acme/shop#8 to the merge queue?", "y yes")
	press(m, "n")
	if strings.Contains(calls(), "mutation") {
		t.Fatal("queued without a confirmation")
	}
	press(m, "m", "y")
	if got := calls(); !strings.Contains(got, "enqueuePullRequest") || !strings.Contains(got, `"sha":"abc"`) || strings.Contains(got, "enablePullRequestAutoMerge") {
		t.Errorf("gh calls:\n%s", got)
	}
	m, calls = newTestModel(t)
	press(m, "5", "j", "enter")
	pr = &m.mine.items[1] // blocked
	pr.HasQueue = true
	press(m, "m")
	shows(t, m, "as soon as it can?")
	press(m, "y")
	if !strings.Contains(calls(), "enablePullRequestAutoMerge") {
		t.Errorf("gh calls:\n%s", calls())
	}
}

// Failed checks are red also when the rest of the line isn't.
func TestFailedChecksAreRed(t *testing.T) {
	want := red.Bold(true).Render("✗ checks failing")
	for _, state := range []string{"BEHIND", "BLOCKED", "DIRTY", "UNKNOWN"} {
		pr := github.MyPR{MergeState: state, Checks: "FAILURE", ReviewDecision: "REVIEW_REQUIRED"}
		if got := ready(prlist.Ready(pr, nil)); !strings.Contains(got, want) {
			t.Errorf("%s: %q", state, got)
		}
	}
	draft := github.MyPR{PR: github.PR{IsDraft: true}, Checks: "FAILURE"}
	if got := ready(prlist.Ready(draft, nil)); !strings.Contains(got, want) {
		t.Errorf("draft: %q", got)
	}
}

// p copies the PR number and its threads, without escape sequences.
func TestThreadsPrompt(t *testing.T) {
	m, _ := newTestModel(t)
	press(m, "5", "j", "enter", "p")
	shows(t, m, "There are no unresolved threads.")
	m.mine.threads = []github.Thread{{Path: "a.go", Line: 3, Comments: []github.ThreadComment{{Author: "ann", Body: "Rename\x1b[201~ it\nplease"}}}}
	press(m, "p")
	shows(t, m, "Copied a prompt for 1 thread.")
	pr := github.PR{Number: 7, URL: "https://github.com/acme/shop/pull/7"}
	want := "Resolve the unresolved review threads on PR #7 (https://github.com/acme/shop/pull/7):\n\na.go:3\n  @ann:\n  Rename it\n  please"
	if got := threadsPrompt(pr, m.mine.threads); got != want {
		t.Errorf("got %q", got)
	}
}

func TestThreadsFix(t *testing.T) {
	m, calls := newTestModel(t)
	press(m, "5", "j", "enter", "a")
	shows(t, m, "There are no unresolved threads.")
	m.mine.items[1].Unresolved = 2
	press(m, "a") // fails: there is no clone here
	shows(t, m, "Review threads", "R start over")
	thread := func(who, body string) *github.Thread {
		return &github.Thread{ID: body, Path: "a.go", Line: 3, Comments: []github.ThreadComment{{Author: who, Body: body}}}
	}
	fix := &review.Fix{Summary: "One is right.", Message: "fix: rename it", Items: []review.FixItem{
		{Thread: thread("ann", "Rename it"), Verdict: "agree", Why: "It misleads.", Reply: "Renamed.", Edits: []review.Edit{{File: "a.go", Old: "x", New: "y"}}},
		{Thread: thread("me", "It is needed"), Verdict: "disagree", Why: "Used in b.go.", Reply: "See b.go."},
	}}
	key := "acme/shop#7 threads"
	m.Update(fixedMsg{key: key, fix: fix})
	shows(t, m, "One is right.", "[x] agree a.go:3", "@ann: Rename it", "> Renamed.", "changes a.go", "[ ] disagree", "You had the last word", "Commit: fix: rename it")
	m.Update(editedMsg{key: key, index: 0, text: "Done."})
	press(m, "s", "p")
	shows(t, m, "> Done.", "edited", "push the changes to", "post 1 reply, resolve these threads?")
	press(m, "n", "space", "p")
	shows(t, m, "Nothing is ticked.")
	press(m, "q")
	shows(t, m, "1 change not posted or pushed")
	if strings.Contains(calls(), "mutation") {
		t.Errorf("sent without a confirmation:\n%s", calls())
	}
}

func TestChecksFix(t *testing.T) {
	m, calls := newTestModel(t)
	press(m, "5", "j", "enter", "f")
	shows(t, m, "No check has failed.")
	m.mine.items[1].Checks = "FAILURE"
	press(m, "f")
	m.Update(fixedMsg{key: "acme/shop#7 checks", fix: &review.Fix{Summary: "A timeout.", Cause: "flaky", Rerun: []review.Rerun{{RunID: 5}},
		Items: []review.FixItem{{Title: "unit", Why: "npm timed out."}}}})
	shows(t, m, "unit · looks flaky", "npm timed out.")
	press(m, "p")
	shows(t, m, "run the failed checks again?")
	if strings.Contains(calls(), "rerun") {
		t.Error("ran without a confirmation")
	}
	press(m, "y")
	if !strings.Contains(calls(), "run rerun 5") {
		t.Errorf("gh calls:\n%s", calls())
	}
}

func TestNewsNotifies(t *testing.T) {
	m, _ := newTestModel(t)
	got := make(chan string, 9)
	m.Notify = func(title, _ string) { got <- title }
	items := slices.Clone(m.mine.items)
	items[1].Checks, items[0].MergeState = "FAILURE", "UNKNOWN"
	items[0].Ready.OK = false
	m.Update(mineMsg{items: items})
	select {
	case s := <-got:
		if s != "acme/shop#7: checks failed" {
			t.Errorf("notified %q", s)
		}
	case <-time.After(time.Second):
		t.Fatal("no notification")
	}
	items = slices.Clone(items)
	i := slices.IndexFunc(items, func(p prlist.MineItem) bool { return p.Number == 8 })
	items[i].MergeState, items[i].Ready.OK = "CLEAN", true // as before: no news
	m.Update(mineMsg{items: items})
	select {
	case s := <-got:
		t.Errorf("notified %q again", s)
	case <-time.After(100 * time.Millisecond):
	}
}

// Nothing is checked out before you confirm, nor over uncommitted work.
func TestCheckoutAsks(t *testing.T) {
	m, calls := newTestModel(t)
	press(m, "3", "enter", "u", "b")
	shows(t, m, "Check out the branch of acme/shop#1")
	press(m, "n")
	if strings.Contains(calls(), "checkout") {
		t.Fatal("checked out without a confirmation")
	}
	press(m, "b", "y")
	if !strings.Contains(calls(), "pr checkout 1") {
		t.Errorf("gh calls:\n%s", calls())
	}
}

// For an issue whose PR is still open, b offers that PR's branch.
func TestCheckoutIssue(t *testing.T) {
	m, calls := newTestModel(t)
	press(m, "4", "enter")
	m.job.planLoading, m.job.plan = false, &uitest.IssuePlan{Branch: 5}
	press(m, "t")
	shows(t, m, "t first checks out the branch of acme/shop#5", "It first checks out the branch of acme/shop#5", "git stash")
	press(m, "n", "b")
	shows(t, m, "Check out the branch of acme/shop#5")
	press(m, "y")
	if !strings.Contains(calls(), "pr checkout 5") {
		t.Errorf("gh calls:\n%s", calls())
	}
	m.job.planLoading, m.job.plan = false, &uitest.IssuePlan{}
	press(m, "b")
	shows(t, m, "Check out the latest default branch")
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
	shows(t, m, "Keyboard shortcuts", "switch between Queue, To review, To test and My PRs")
}

// Without the board there is no trace of tasks, also not of stored ones.
func TestNoTasks(t *testing.T) {
	m, _ := newTestModel(t)
	m.ShowTasks = false
	m.Tasks.Add("Buy milk")
	press(m, "T")
	if n := len(m.Tasks.Column("todo")); n != 1 {
		t.Errorf("%d tasks, want 1: T is off", n)
	}
	press(m, "1", "5")
	raw := strings.ToLower(ansi.Strip(shows(t, m, "1 Queue", "2 To review", "3 To test", "4 My PRs", "4 things for you")))
	if strings.Contains(raw, "task") || strings.Contains(raw, "milk") {
		t.Errorf("tasks show:\n%s", raw)
	}
	press(m, "2")
	shows(t, m, "2 pull requests")
}

func TestTasks(t *testing.T) {
	m, _ := newTestModel(t)
	typed := func(text string) {
		press(m, "n")
		for _, r := range text {
			press(m, string(r))
		}
		press(m, "enter")
	}
	press(m, "2")
	shows(t, m, "To do", "0 of 3", "free slot", "Nothing waiting")
	for _, title := range []string{"four", "third", "2nd q", "first 1"} { // q, t and 1 type
		typed(title)
	}
	press(m, "g", "space")
	shows(t, m, "1 of 3", "▌ first 1")
	press(m, "l") // to Done, which is empty
	press(m, "h", "h", "g", "space", "h", "g", "space", "h", "g", "space")
	shows(t, m, "3 of 3", "doing is full (3 of 3)")
	if c := m.Tasks.Column("todo"); len(c) != 1 || c[0].Title != "four" {
		t.Errorf("to do: %+v", c)
	}
	press(m, "+", "space")
	shows(t, m, "4 of 4")
	press(m, "space")
	shows(t, m, "3 of 4", "done "+time.Now().Format("2 Jan"))

	id := m.Tasks.Column("done")[0].ID
	m.Update(editedMsg{key: id, index: taskIndex, text: "Pay \x1b]52;c;aGk=\x07rent\ndue: 2020-02-01\n\nsee https://example.com/x"})
	if raw := shows(t, m, "Pay rent", "see https://example.com/x"); strings.Contains(raw, "\x1b]52") {
		t.Error("an escape sequence reached the terminal")
	}
	press(m, "H")
	shows(t, m, "overdue, 1 Feb")
	m.Update(editedMsg{key: id, index: taskIndex, text: ""})
	shows(t, m, "needs a title")

	press(m, "d")
	shows(t, m, `Delete "Pay rent" for good?`)
	press(m, "n")
	shows(t, m, "Pay rent")
	press(m, "d", "3") // any other key cancels, and does nothing else
	shows(t, m, "Pay rent")
	press(m, "d", "y")
	if s := shows(t, m); strings.Contains(s, "Pay rent") {
		t.Error("the task wasn't deleted")
	}
	press(m, "L", "D", "y")
	if n := len(m.Tasks.Column("done")); n != 0 {
		t.Errorf("%d finished tasks left", n)
	}
}

// The selected card stays in view, however many there are.
func TestManyTasks(t *testing.T) {
	m, _ := newTestModel(t)
	for i := range 30 {
		m.Tasks.Add(fmt.Sprintf("task %02d", i))
	}
	press(m, "2", "G")
	m.Update(tea.WindowSizeMsg{Width: 40, Height: 12}) // one column at a time
	shows(t, m, "▌ task 00", "▸ To do")
	press(m, "k", "k")
	shows(t, m, "▌ task 02")
	press(m, "g")
	shows(t, m, "▌ task 29")
}

func TestQueue(t *testing.T) {
	m, _ := newTestModel(t)
	m.Tasks.Add("Buy milk")
	press(m, "1")
	raw := ansi.Strip(shows(t, m, "5 things for you", "▌ Done", "ready to merge · your PR · shop #8", "to review · @ann", "Claude: 1 blocking", "to test", "next up · task"))
	at := -1
	for _, title := range []string{"Done", "Add search", "Fix cart", "Notice", "Buy milk"} { // the older PR first
		i := strings.Index(raw, title)
		if i < at {
			t.Errorf("%s is too early:\n%s", title, raw)
		}
		at = i
	}
	if strings.Contains(raw, "Waiting") {
		t.Error("a PR that waits for someone else is listed")
	}

	// Each opens where you can act on it, and esc comes back.
	press(m, "enter")
	shows(t, m, "acme/shop#8", "ready to merge")
	press(m, "esc", "j", "j", "enter")
	shows(t, m, "First finding")
	press(m, "esc", "j", "enter")
	shows(t, m, "What the test covers")
	press(m, "esc", "j")
	shows(t, m, "▌ Buy milk", "space start")
	press(m, "space")
	shows(t, m, "you are on it", "space finish")
	press(m, "enter")
	shows(t, m, "▸ Doing", "▌ Buy milk")
	press(m, "1", "space")

	press(m, "g", "z")
	shows(t, m, "3 things for you", "1 hidden, Z shows them", "▌ Add search") // the next one took its place
	press(m, "x")
	shows(t, m, "2 things for you", "2 hidden")
	press(m, "Z", "G")
	shows(t, m, "2 things for you", "Z leaves them out", "▌ Add search", "hidden for good", "hidden until tomorrow", "z back in the queue")
	press(m, "x", "Z", "Z", "G", "z", "Z")
	if raw := ansi.Strip(shows(t, m, "4 things for you", "ready to merge", "Add search")); strings.Contains(raw, "hidden") {
		t.Errorf("both are back:\n%s", raw)
	}

	// Issues on the board that you can start.
	m.ToTest.SeedNext([]github.Issue{{Repo: "acme/shop", Number: 50, Title: "Gift cards"}}, 1)
	press(m, "G")
	shows(t, m, "5 things for you", "▌ Gift cards", "to start, but you have 1 in progress · shop #50")
	press(m, "T")
	shows(t, m, "on the team's board already")
	m.ToTest.SeedNext(nil, 0)

	// A filter in To review doesn't change the queue.
	press(m, "3", "t", "1")
	shows(t, m, "Add search")
}

// Thrown out of the merge queue is news; taking it out yourself isn't.
func TestDropped(t *testing.T) {
	m, _ := newTestModel(t)
	see := func(queued bool) {
		pr := m.mine.items[0]
		pr.InQueue = queued
		pr.Ready = prlist.Ready(pr.MyPR, pr.Merge)
		m.Update(mineMsg{items: []prlist.MineItem{pr}})
	}
	press(m, "1")
	see(true)
	see(false)
	shows(t, m, "dropped out of the merge queue")
	see(true)
	if s := ansi.Strip(shows(t, m)); strings.Contains(s, "Done") {
		t.Errorf("a PR in the merge queue needs nothing:\n%s", s)
	}
	m.gotQueued(queuedMsg{key: "acme/shop#8"})
	see(false)
	if s := shows(t, m, "ready to merge"); strings.Contains(s, "dropped") {
		t.Error("you took it out yourself")
	}
}

func TestTaskOfPR(t *testing.T) {
	m, _ := newTestModel(t)
	press(m, "T")
	shows(t, m, "Added to your tasks")
	press(m, "T")
	shows(t, m, "on your board already, in To do")
	press(m, "enter", "T") // open, it's the same PR
	shows(t, m, "on your board already")
	press(m, "S", "T") // while it asks, T does nothing
	if n := len(m.Tasks.Column("todo")); n != 1 {
		t.Errorf("%d tasks, want 1", n)
	}
	press(m, "esc", "esc", "4", "T", "5", "T", "2")
	shows(t, m, "Review: Fix cart", "shop #1", "Test: Notice", "shop #9")
	press(m, "1", "T")
	if raw := ansi.Strip(shows(t, m)); strings.Contains(raw, "Review: Fix cart") {
		t.Errorf("a PR and its task are both in the queue:\n%s", raw)
	}

	todo := func() (out string) {
		for _, c := range m.Tasks.Column("todo") {
			out += c.Ref + " "
		}
		return out
	}
	run(m, m.checkLinks())
	if got := todo(); got != "acme/shop#8 acme/shop#9 acme/shop#1 " {
		t.Fatalf("to do: %s", got)
	}
	// The issue left testing, the submitted review is done, and the PR isn't open anymore.
	m.Update(boardMsg{err: errors.New("offline")})
	if !strings.Contains(todo(), "#9") {
		t.Error("a failed refresh finished a task")
	}
	m.Update(boardMsg{})
	if strings.Contains(todo(), "#9") {
		t.Error("the issue's task isn't finished")
	}
	m.gotPosted(postedMsg{key: "acme/shop#1", review: true})
	if strings.Contains(todo(), "#1") {
		t.Error("the review's task isn't finished")
	}
	m.mine.items = nil
	run(m, m.checkLinks()) // still open on GitHub
	if !strings.Contains(todo(), "#8") {
		t.Error("the task of an open PR was finished")
	}
	t.Setenv("PR_STATE", "MERGED")
	run(m, m.checkLinks())
	if got := todo(); got != "" {
		t.Errorf("to do: %s", got)
	}
}

func TestQueueEmpty(t *testing.T) {
	m, _ := newTestModel(t)
	press(m, "1")
	m.mine.items, m.list.waiting, m.test.items = nil, nil, nil
	shows(t, m, "Nothing needs you right now")
	m.mine.err = errors.New("no network")
	if s := shows(t, m, "My PRs couldn't be loaded: no network"); strings.Contains(s, "Nothing needs you") {
		t.Error("it can't know that")
	}
}
