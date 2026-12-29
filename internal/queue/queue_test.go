package queue

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"pr-reviewer/internal/db"
	"pr-reviewer/internal/github"
	"pr-reviewer/internal/prlist"
	"pr-reviewer/internal/tasks"
	"pr-reviewer/internal/totest"
)

var now = time.Date(2026, 12, 28, 12, 0, 0, 0, time.Local)

func pr(n int, title string, days int) github.PR {
	at := now.AddDate(0, 0, -days)
	return github.PR{Repo: "a/b", Number: n, Title: title, CreatedAt: at, UpdatedAt: at}
}

func TestBuild(t *testing.T) {
	mine := func(n int, title string, p github.MyPR) prlist.MineItem {
		draft := p.IsDraft
		p.PR = pr(n, title, 9) // your own stay, however old
		p.IsDraft = draft
		return prlist.MineItem{MyPR: p, Ready: prlist.Ready(p, nil)}
	}
	review := func(n int, title string, days int, change func(*prlist.Item)) prlist.Item {
		i := prlist.Item{PR: pr(n, title, days)}
		if change != nil {
			change(&i)
		}
		return i
	}
	s := Sources{
		Mine: []prlist.MineItem{
			mine(1, "threads", github.MyPR{MergeState: "BLOCKED", Unresolved: 2}),
			mine(2, "failing", github.MyPR{MergeState: "BEHIND", Checks: "FAILURE", Unresolved: 1}),
			mine(3, "waits for approval", github.MyPR{MergeState: "BLOCKED", ReviewDecision: "REVIEW_REQUIRED"}),
			mine(4, "ready", github.MyPR{MergeState: "CLEAN"}),
			mine(5, "queued", github.MyPR{MergeState: "CLEAN", InQueue: true}),
			mine(6, "joins alone", github.MyPR{MergeState: "CLEAN", AutoJoin: true}),
			mine(7, "draft", github.MyPR{MergeState: "DIRTY", PR: github.PR{IsDraft: true}}),
			mine(8, "behind", github.MyPR{MergeState: "BEHIND"}),
			mine(9, "behind, waits", github.MyPR{MergeState: "BEHIND", ReviewDecision: "REVIEW_REQUIRED"}),
			mine(10, "dropped", github.MyPR{MergeState: "BLOCKED", Checks: "FAILURE"}),
		},
		Dropped: map[string]bool{"a/b#10": true},
		Reviews: []prlist.Item{
			review(20, "newer", 1, nil),
			review(21, "older", 5, nil),
			review(22, "teammate", 1, func(i *prlist.Item) { i.Team = true }),
			review(23, "forgotten", 8, nil),
			review(24, "draft", 1, func(i *prlist.Item) { i.IsDraft = true }),
			review(25, "reviewed", 1, func(i *prlist.Item) { i.StatusKind = "posted" }),
			review(26, "approved", 1, func(i *prlist.Item) { i.Approval = &github.Approval{} }),
			review(28, "team, reviewed", 6, func(i *prlist.Item) { i.Team, i.Reviews = true, &github.Reviews{Count: 2} }),
			review(29, "team, approved", 6, func(i *prlist.Item) { i.Team, i.Reviews = true, &github.Reviews{Count: 1, Approved: true} }),
			review(32, "team, older", 3, func(i *prlist.Item) { i.Team, i.Reviews = true, &github.Reviews{} }),
			review(33, "team, dismissed", 4, func(i *prlist.Item) { i.Team, i.Approval = true, &github.Approval{Dismissed: true} }),
			review(34, "reviewed by one", 7, func(i *prlist.Item) { i.Reviews = &github.Reviews{Count: 1} }),
			review(27, "approved, pushed", 7, func(i *prlist.Item) { i.Approval = &github.Approval{NewCommits: true} }),
		},
		Issues: []totest.Item{{Issue: github.Issue{Repo: "a/b", Number: 30, Title: "issue"}}, {Issue: github.Issue{Repo: "a/b", Number: 31, Title: "tested"}, StatusKind: "posted"},
			{Issue: github.Issue{Repo: "a/b", Number: 35, Title: "solved by you"}, Mine: true}},
		Doing: []tasks.Card{{ID: "x", Title: "doing"}, {ID: "y", Title: "doing, about #20", Link: tasks.Link{Ref: "a/b#20"}}},
		Todo:  []tasks.Card{{ID: "1", Title: "today", Due: "2026-12-28"}, {ID: "2", Title: "next", Due: "2026-12-29"}, {ID: "3", Title: "late", Due: "2026-12-01"}, {ID: "4", Title: "after"}},
		Limit: 3,
	}
	list := func() (out string) {
		items, _ := Build(s, now)
		for _, i := range items {
			out += i.Title + ": " + i.Why + "\n"
		}
		return out
	}
	want := `team, older: no review yet
teammate: to review
team, dismissed: your approval was dismissed
ready: ready to merge
behind: only behind its base branch
dropped: dropped out of the merge queue · checks failing
failing: checks failing
threads: 2 unresolved threads
team, reviewed: 2 people reviewed it
older: to review
newer: to review
late: overdue
today: due today
doing: you are on it
issue: to test
reviewed by one: 1 person reviewed it
approved, pushed: new commits since you approved
team, approved: has its approvals already
next: next up
`
	if got := list(); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	if _, old := Build(s, now); old != 1 {
		t.Errorf("old = %d, want 1", old)
	}
	s.Limit = 2
	if got := list(); strings.Contains(got, "next up") {
		t.Error("doing is full: no new task should start")
	}

	s.Start = []github.Issue{{Repo: "a/b", Number: 40, Title: "todo"}}
	if got := list(); !strings.Contains(got, "issue: to test\ntodo: to start\nreviewed by one") {
		t.Errorf("free: starting comes after testing:\n%s", got)
	}
	s.Busy = 1
	if got := list(); !strings.HasSuffix(got, "\ntodo: to start, but you have 1 in progress\n") {
		t.Errorf("busy: starting comes last:\n%s", got)
	}
}

// Someone else's review moves a PR down, but doesn't bring it back.
func TestReviewID(t *testing.T) {
	p := prlist.Item{PR: pr(1, "a", 1), Team: true}
	p.Reviews = &github.Reviews{}
	id := func() string {
		items, _ := Build(Sources{Reviews: []prlist.Item{p}}, now)
		return items[0].ID()
	}
	before := id()
	p.Reviews = &github.Reviews{Count: 1}
	if got := id(); got != before {
		t.Errorf("ID went from %q to %q", before, got)
	}
	p.Approval = &github.Approval{Dismissed: true}
	if id() == before {
		t.Error("a dismissed approval is another reason")
	}
}

func TestHidden(t *testing.T) {
	d := db.MustOpen(filepath.Join(t.TempDir(), "t.db"))
	defer d.Close()
	h := NewHidden(d)
	a, b := prlist.Item{PR: pr(1, "a", 1)}, prlist.Item{PR: pr(2, "b", 1)}
	item := func(p prlist.Item) Item {
		items, _ := Build(Sources{Reviews: []prlist.Item{p}}, now)
		return items[0]
	}
	check := func(at time.Time, wantA, wantB string) {
		t.Helper()
		if got := h.Now(at); got.Until(item(a)) != wantA || got.Until(item(b)) != wantB {
			t.Errorf("hidden: %v", got)
		}
	}
	h.Hide(item(a), now)
	h.HideAlways(item(b))
	check(now, "tomorrow", "always")
	a.Approval, b.Approval = &github.Approval{Dismissed: true}, &github.Approval{Dismissed: true} // another reason
	check(now, "", "always")
	a.Approval = nil
	check(now.AddDate(0, 0, 1), "", "always")
	h.Hide(item(b), now) // hidden both ways: showing it undoes both
	h.Show(item(b))
	check(now, "", "")
	h.HideAlways(item(a))
	h.Clear()
	check(now, "", "")
}
