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
	"pr-reviewer/internal/prlist"
	"pr-reviewer/internal/tasks"
	"pr-reviewer/internal/totest"
)

// Rank is why an item is in the queue. Lower comes first.
type Rank int

const (
	Unblock  Rank = iota // one key and a PR of yours moves on
	Broken               // a PR of yours has failed checks or conflicts
	Waiting              // someone waits for you: threads on your PRs, then reviews
	Due                  // tasks due today or before
	Doing                // tasks you started
	Test                 // issues to test
	StartNew             // the next task, while there is room for one
)

// Item is a line of the queue. One of Mine, Review, Issue and Task is set.
type Item struct {
	Rank   Rank
	Title  string
	Why    string
	Mine   *prlist.MineItem
	Review *prlist.Item
	Issue  *totest.Item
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
	case i.Task != nil:
		return i.Task.Ref
	}
	return ""
}

// ID identifies the item with its reason: what you hid comes back when there
// is another reason for it.
func (i Item) ID() string {
	id := i.Ref()
	if i.Task != nil {
		id = i.Task.ID
	}
	return fmt.Sprintf("%s %d", id, i.Rank)
}

// Sources is what the queue is made of.
type Sources struct {
	Mine    []prlist.MineItem
	Dropped map[string]bool // your PRs that the merge queue threw out
	Reviews []prlist.Item
	Issues  []totest.Item
	Todo    []tasks.Card
	Doing   []tasks.Card
	Limit   int // tasks in doing
}

// stale is how long a PR can go without an update before its review is left out.
const stale = 14 * 24 * time.Hour

// Build returns the queue, most urgent first, and how many reviews it left
// out because nothing happened on the PR for two weeks.
func Build(s Sources, now time.Time) (items []Item, old int) {
	for _, pr := range s.Mine {
		if rank, why, ok := mine(pr, s.Dropped[pr.Key()]); ok {
			items = append(items, Item{Rank: rank, Title: pr.Title, Why: why, Mine: &pr})
		}
	}

	var reviews []Item
	for _, pr := range s.Reviews {
		why := "to review"
		switch a := pr.Approval; {
		case pr.IsDraft, pr.StatusKind == "posted":
			continue // it's the author's turn
		case a != nil && a.Dismissed:
			why = "your approval was dismissed"
		case a != nil && a.NewCommits:
			why = "new commits since you approved"
		case a != nil:
			continue
		}
		if now.Sub(pr.UpdatedAt) > stale {
			old++
			continue
		}
		reviews = append(reviews, Item{Rank: Waiting, Title: pr.Title, Why: why, Review: &pr})
	}
	slices.SortStableFunc(reviews, func(a, b Item) int { // your team, then the oldest
		if a.Review.Team != b.Review.Team {
			if a.Review.Team {
				return -1
			}
			return 1
		}
		return a.Review.CreatedAt.Compare(b.Review.CreatedAt)
	})
	items = append(items, reviews...)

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
		if is.StatusKind != "posted" {
			items = append(items, Item{Rank: Test, Title: is.Title, Why: "to test", Issue: &is})
		}
	}
	if len(s.Doing) < s.Limit {
		if i := slices.IndexFunc(s.Todo, func(c tasks.Card) bool { return !due(c) }); i >= 0 {
			task(s.Todo[i], StartNew, "next up")
		}
	}

	slices.SortStableFunc(items, func(a, b Item) int { return cmp.Compare(a.Rank, b.Rank) })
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
		return Waiting, strings.Join(open, " · "), true
	case pr.MergeState == "BEHIND" && !waits:
		return Unblock, "only behind its base branch", true
	}
	return 0, "", false
}

// Hidden is what you hid from the queue for today.
type Hidden struct{ table *db.Table[string] }

// NewHidden returns what is stored in d.
func NewHidden(d *db.DB) *Hidden { return &Hidden{db.NewTable[string](d, "hidden")} }

// Hide leaves an item out until tomorrow.
func (h *Hidden) Hide(id string, now time.Time) {
	day := tasks.Day(now)
	h.table.Put(id, &day)
}

// Today returns the IDs hidden today, and forgets older ones.
func (h *Hidden) Today(now time.Time) map[string]bool {
	ids := map[string]bool{}
	for id, day := range h.table.All() {
		if *day == tasks.Day(now) {
			ids[id] = true
		} else {
			h.table.Delete(id)
		}
	}
	return ids
}

// Clear shows everything again.
func (h *Hidden) Clear() {
	for id := range h.table.All() {
		h.table.Delete(id)
	}
}
