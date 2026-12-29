// Package queue ranks what needs you next: your PRs, reviews, issues to test
// and tasks in one list. What waits for someone else is left out.
package queue

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"pr-reviewer/internal/db"
	"pr-reviewer/internal/github"
	"pr-reviewer/internal/prlist"
	"pr-reviewer/internal/tasks"
	"pr-reviewer/internal/totest"
)

// Rank is why an item is in the queue. Lower comes first; within a rank, the
// PR that is open longest.
type Rank int

const (
	TeamNew       Rank = iota // a teammate's PR that nobody reviewed yet
	TeamAgain                 // a teammate's PR that lost your approval
	Unblock                   // one key and a PR of yours moves on
	Broken                    // a PR of yours has failed checks or conflicts
	Threads                   // a PR of yours has threads or change requests to answer
	TeamReviewed              // a teammate's PR that others reviewed, but that isn't approved
	OtherNew                  // anyone else's PR that nobody reviewed yet, or that lost your approval
	Due                       // tasks due today or before
	Doing                     // tasks you started
	Test                      // issues to test that someone else solved
	Start                     // issues to start, while you work on none and the board has room
	OtherReviewed             // anyone else's PR that others reviewed
	Approved                  // PRs that don't need your review to merge
	StartNew                  // the next task, while there is room for one
	StartMore                 // issues to start while you already work on one
)

// Item is a line of the queue. One of Mine, Review, Issue, Start and Task is set.
type Item struct {
	Rank   Rank
	Title  string
	Why    string
	Mine   *prlist.MineItem
	Review *prlist.Item
	Issue  *totest.Item  // to test
	Start  *github.Issue // to work on
	Task   *tasks.Card
}

// Ref is the PR or issue the item is about, "" = none.
func (i Item) Ref() string {
	switch {
	case i.Mine != nil:
		return i.Mine.Key()
	case i.Review != nil:
		return i.Review.Key()
	case i.Issue != nil:
		return i.Issue.Key()
	case i.Start != nil:
		return i.Start.Key()
	case i.Task != nil:
		return i.Task.Ref
	}
	return ""
}

// key identifies the item, whatever its reason.
func (i Item) key() string {
	if i.Task != nil {
		return i.Task.ID
	}
	return i.Ref()
}

// ID identifies the item with its reason: what you hid until tomorrow comes
// back earlier when there is another reason for it.
func (i Item) ID() string {
	id := i.key()
	if i.Review != nil { // a review by someone else changes its rank, but is no reason to come back
		reason := "review"
		if a := i.Review.Approval; a != nil && a.Dismissed {
			reason = "dismissed"
		} else if a != nil {
			reason = "new commits"
		}
		return id + " " + reason
	}
	if i.Start != nil { // whether you are busy is no reason to come back
		return id + " start"
	}
	return fmt.Sprintf("%s %d", id, i.Rank)
}

// Sources is what the queue is made of.
type Sources struct {
	Mine    []prlist.MineItem
	Dropped map[string]bool // your PRs that the merge queue threw out
	Reviews []prlist.Item
	Issues  []totest.Item
	Start   []github.Issue // issues there is room to start
	Busy    int            // issues you are working on
	Todo    []tasks.Card
	Doing   []tasks.Card
	Limit   int // tasks in doing
}

// stale is how long a PR can go without an update before its review is left out.
const stale = 7 * 24 * time.Hour

// Build returns the queue, most urgent first, and how many reviews it left
// out because nothing happened on the PR for a week. Your own PRs always stay.
func Build(s Sources, now time.Time) (items []Item, old int) {
	for _, pr := range s.Mine {
		if rank, why, ok := mine(pr, s.Dropped[pr.Key()]); ok {
			items = append(items, Item{Rank: rank, Title: pr.Title, Why: why, Mine: &pr})
		}
	}

	for _, pr := range s.Reviews {
		rank, why, ok := review(pr)
		if !ok {
			continue
		}
		if now.Sub(pr.UpdatedAt) > stale {
			old++
			continue
		}
		items = append(items, Item{Rank: rank, Title: pr.Title, Why: why, Review: &pr})
	}

	today := tasks.Day(now)
	task := func(c tasks.Card, rank Rank, why string) {
		items = append(items, Item{Rank: rank, Title: c.Title, Why: why, Task: &c})
	}
	due := func(c tasks.Card) bool { return c.Due != "" && c.Due <= today }
	all := slices.DeleteFunc(slices.Concat(s.Doing, s.Todo), func(c tasks.Card) bool { return !due(c) })
	slices.SortStableFunc(all, func(a, b tasks.Card) int { return cmp.Compare(a.Due, b.Due) })
	for _, c := range all {
		if c.Due < today {
			task(c, Due, "overdue")
		} else {
			task(c, Due, "due today")
		}
	}
	for _, c := range s.Doing {
		if !due(c) {
			task(c, Doing, "you are on it")
		}
	}
	for _, is := range s.Issues {
		if is.StatusKind != "posted" && !is.Mine {
			items = append(items, Item{Rank: Test, Title: is.Title, Why: "to test", Issue: &is})
		}
	}
	for _, is := range s.Start {
		rank, why := Start, "to start"
		if s.Busy > 0 {
			rank, why = StartMore, fmt.Sprintf("to start, but you have %d in progress", s.Busy)
		}
		items = append(items, Item{Rank: rank, Title: is.Title, Why: why, Start: &is})
	}
	if len(s.Doing) < s.Limit {
		if i := slices.IndexFunc(s.Todo, func(c tasks.Card) bool { return !due(c) }); i >= 0 {
			task(s.Todo[i], StartNew, "next up")
		}
	}

	// Issues and tasks have no date here: they keep the order of their board.
	slices.SortStableFunc(items, func(a, b Item) int {
		return cmp.Or(cmp.Compare(a.Rank, b.Rank), a.opened().Compare(b.opened()))
	})
	// A task about a PR or issue that is listed itself would be there twice.
	seen := map[string]bool{}
	items = slices.DeleteFunc(items, func(i Item) bool {
		ref := i.Ref()
		dup := ref != "" && seen[ref]
		seen[ref] = true
		return dup
	})
	return items, old
}

// opened is when the item's PR was opened, zero for issues and tasks.
func (i Item) opened() time.Time {
	switch {
	case i.Mine != nil:
		return i.Mine.CreatedAt
	case i.Review != nil:
		return i.Review.CreatedAt
	}
	return time.Time{}
}

// review says how much someone else's PR needs your review, if at all.
func review(pr prlist.Item) (Rank, string, bool) {
	team := func(yes, no Rank) Rank {
		if pr.Team {
			return yes
		}
		return no
	}
	a, r := pr.Approval, pr.Reviews
	switch {
	case pr.IsDraft, pr.StatusKind == "posted":
		return 0, "", false // it's the author's turn
	case a != nil && a.Dismissed:
		return team(TeamAgain, OtherNew), "your approval was dismissed", true
	case a != nil && a.NewCommits:
		return Approved, "new commits since you approved", true
	case a != nil:
		return 0, "", false
	case r == nil: // not known: rather too early than too late
		return team(TeamNew, OtherNew), "to review", true
	case r.Approved:
		return Approved, "has its approvals already", true
	case r.Count == 0:
		return team(TeamNew, OtherNew), "no review yet", true
	case r.Count == 1:
		return team(TeamReviewed, OtherReviewed), "1 person reviewed it", true
	}
	return team(TeamReviewed, OtherReviewed), fmt.Sprintf("%d people reviewed it", r.Count), true
}

// mine says what one of your PRs needs from you, if anything.
func mine(pr prlist.MineItem, dropped bool) (Rank, string, bool) {
	failing := pr.Checks == "FAILURE" || pr.Checks == "ERROR"
	changes := pr.ReviewDecision == "CHANGES_REQUESTED"
	waits := pr.ReviewDecision == "REVIEW_REQUIRED" // for someone else
	if pr.Merge != nil {
		changes = changes || len(pr.Merge.Changes) > 0
		waits = waits || len(prlist.Needs(*pr.Merge)) > 0
	}
	var broken []string
	if pr.MergeState == "DIRTY" {
		broken = append(broken, "merge conflicts")
	}
	if failing {
		broken = append(broken, "checks failing")
	}
	var open []string
	if changes {
		open = append(open, "changes requested")
	}
	if pr.Unresolved == 1 {
		open = append(open, "1 unresolved thread")
	} else if pr.Unresolved > 1 {
		open = append(open, fmt.Sprintf("%d unresolved threads", pr.Unresolved))
	}
	switch {
	case pr.IsDraft, pr.InQueue:
		return 0, "", false
	case dropped:
		return Unblock, strings.Join(append([]string{"dropped out of the merge queue"}, broken...), " · "), true
	case pr.Ready.OK && !pr.AutoJoin:
		return Unblock, "ready to merge", true
	case len(broken) > 0:
		return Broken, strings.Join(broken, " · "), true
	case len(open) > 0:
		return Threads, strings.Join(open, " · "), true
	case pr.MergeState == "BEHIND" && !waits:
		return Unblock, "only behind its base branch", true
	}
	return 0, "", false
}

// Hidden is what you hid from the queue: until tomorrow or another reason, by
// the item's ID, or always, by its key.
type Hidden struct{ table *db.Table[string] }

const always = "always" // stored instead of the day

// NewHidden returns what is stored in d.
func NewHidden(d *db.DB) *Hidden { return &Hidden{db.NewTable[string](d, "hidden")} }

// Hide leaves an item out until tomorrow, or until there is another reason for it.
func (h *Hidden) Hide(i Item, now time.Time) {
	day := tasks.Day(now)
	h.table.Put(i.ID(), &day)
}

// HideAlways leaves an item out, whatever the reason, until you show it again.
func (h *Hidden) HideAlways(i Item) {
	v := always
	h.table.Put(i.key(), &v)
}

// Show puts an item back.
func (h *Hidden) Show(i Item) {
	h.table.Delete(i.ID())
	h.table.Delete(i.key())
}

// Clear shows everything again.
func (h *Hidden) Clear() {
	for id := range h.table.All() {
		h.table.Delete(id)
	}
}

// HiddenNow is what is hidden at some moment.
type HiddenNow map[string]string

// Now returns what is hidden now, and forgets what was hidden before today.
func (h *Hidden) Now(now time.Time) HiddenNow {
	out := HiddenNow{}
	for id, v := range h.table.All() {
		if *v == always || *v == tasks.Day(now) {
			out[id] = *v
		} else {
			h.table.Delete(id)
		}
	}
	return out
}

// Until says how long an item is hidden: "always", "tomorrow" or "" = it isn't.
func (h HiddenNow) Until(i Item) string {
	switch {
	case h[i.key()] == always:
		return always
	case h[i.ID()] != "":
		return "tomorrow"
	}
	return ""
}
