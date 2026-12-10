package standup

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"pr-reviewer/internal/github"
)

// PreviousWorkday returns the start of the working day before now's: Friday
// for a Monday or a weekend day.
func PreviousWorkday(now time.Time) time.Time {
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	day = day.AddDate(0, 0, -1)
	for day.Weekday() == time.Saturday || day.Weekday() == time.Sunday {
		day = day.AddDate(0, 0, -1)
	}
	return day
}

// Item is a PR, issue or branch you worked on, and what you did there.
type Item struct {
	Repo    string   `json:"repo"`
	Number  int      `json:"number,omitempty"` // 0 for a branch without a PR
	IsPR    bool     `json:"isPr,omitempty"`
	Branch  string   `json:"branch,omitempty"`
	Title   string   `json:"title,omitempty"`
	URL     string   `json:"url,omitempty"`
	Author  string   `json:"author,omitempty"`
	Mine    bool     `json:"mine,omitempty"`
	State   string   `json:"state,omitempty"` // open, draft, merged, closed
	Actions []Action `json:"actions"`
}

// Action is one kind of thing you did on an item; repeats are counted.
type Action struct {
	Time   time.Time `json:"time"` // the first one
	What   string    `json:"what"`
	Count  int       `json:"count"`
	Detail string    `json:"detail,omitempty"` // the first comment's gist
	URL    string    `json:"url,omitempty"`
}

// Name is how the item is referred to: "owner/name#12" or "owner/name branch x".
func (it Item) Name() string {
	if it.Number > 0 {
		return github.Key(it.Repo, it.Number)
	}
	return it.Repo + " branch " + it.Branch
}

// Kind says whose item it is, for the prompt and the page.
func (it Item) Kind() string {
	switch {
	case it.Number == 0:
		return "branch"
	case !it.IsPR:
		return "issue"
	case it.Mine:
		return "my PR"
	case it.Author != "":
		return "PR by @" + it.Author
	}
	return "PR"
}

// sources is what the standup is built from.
type sources struct {
	events   []github.Activity
	authored []github.MyPR          // your PRs updated in the range
	reviewed []github.MyPR          // PRs you reviewed that were updated in the range
	looked   map[string]github.Item // the other PRs and issues the events mention
}

// group merges events and search results into one item per PR, issue or
// branch, most recent first. Pushes and new branches go to their PR when there
// is one; search results add what the events API missed or has not caught up
// with yet; repeated actions are counted instead of listed.
func group(src sources, me string, since time.Time) []Item {
	known := map[string]github.Item{}
	for key, it := range src.looked {
		known[key] = it
	}
	prOfBranch := map[string]int{} // "owner/name branch" -> PR number
	for _, list := range [][]github.MyPR{src.reviewed, src.authored} {
		for _, pr := range list {
			state := pr.State
			if pr.IsDraft && state == "OPEN" {
				state = "DRAFT"
			}
			known[pr.Key()] = github.Item{
				IsPR: true, Title: pr.Title, URL: pr.URL, State: state,
				Author: pr.Author, HeadRef: pr.HeadRef,
			}
			prOfBranch[pr.Repo+" "+pr.HeadRef] = pr.Number
		}
	}

	items := map[string]*Item{}
	var order []string
	add := func(a github.Activity) {
		if n, ok := prOfBranch[a.Repo+" "+a.Branch]; ok && a.Number == 0 && a.Branch != "" {
			a.Number, a.IsPR = n, true
		}
		key := a.Repo + " branch " + a.Branch
		if a.Number > 0 {
			key = github.Key(a.Repo, a.Number)
		}
		it := items[key]
		if it == nil {
			it = &Item{Repo: a.Repo, Number: a.Number, IsPR: a.IsPR, Branch: a.Branch, Title: a.Title, URL: a.URL}
			if a.Number > 0 {
				it.URL = github.URL(a.Repo, a.Number)
				if !a.IsPR {
					it.URL = fmt.Sprintf("https://github.com/%s/issues/%d", a.Repo, a.Number)
				}
			}
			items[key] = it
			order = append(order, key)
		}
		if a.Branch != "" && it.Branch == "" {
			it.Branch = a.Branch
		}
		for i := range it.Actions {
			if it.Actions[i].What == a.Action {
				it.Actions[i].Count++
				if it.Actions[i].Detail == "" {
					it.Actions[i].Detail = a.Detail
				}
				return
			}
		}
		it.Actions = append(it.Actions, Action{Time: a.Time, What: a.Action, Count: 1, Detail: a.Detail, URL: a.URL})
	}

	events := slices.Clone(src.events)
	slices.SortStableFunc(events, func(a, b github.Activity) int { return a.Time.Compare(b.Time) })
	for _, a := range events {
		add(a)
	}

	has := func(key string, whats ...string) bool {
		it := items[key]
		return it != nil && slices.ContainsFunc(it.Actions, func(a Action) bool { return slices.Contains(whats, a.What) })
	}
	for _, pr := range src.authored {
		switch key := pr.Key(); {
		case !pr.MergedAt.IsZero() && !pr.MergedAt.Before(since) && !has(key, "merged"):
			add(github.Activity{Time: pr.MergedAt, Repo: pr.Repo, Number: pr.Number, IsPR: true, Action: "merged"})
		case !pr.CreatedAt.Before(since) && !has(key, "opened"):
			add(github.Activity{Time: pr.CreatedAt, Repo: pr.Repo, Number: pr.Number, IsPR: true, Action: "opened"})
		case items[key] == nil:
			add(github.Activity{Time: pr.UpdatedAt, Repo: pr.Repo, Number: pr.Number, IsPR: true, Action: "updated (by anyone)"})
		}
	}
	reviewActions := map[string]string{"APPROVED": "approved", "CHANGES_REQUESTED": "requested changes"}
	for _, pr := range src.reviewed {
		if pr.Author == me || pr.MyReview == "" || pr.MyReviewAt.Before(since) ||
			has(pr.Key(), "approved", "requested changes", "reviewed") {
			continue
		}
		what := reviewActions[pr.MyReview]
		if what == "" {
			what = "reviewed"
		}
		add(github.Activity{Time: pr.MyReviewAt, Repo: pr.Repo, Number: pr.Number, IsPR: true, Action: what})
	}

	var out []Item
	for _, key := range order {
		it := *items[key]
		if k, ok := known[key]; ok {
			it.IsPR, it.Author, it.State = k.IsPR, k.Author, strings.ToLower(k.State)
			it.Title = cmp.Or(it.Title, k.Title)
			it.URL = cmp.Or(k.URL, it.URL)
		}
		it.Mine = it.IsPR && it.Author == me
		if it.Mine {
			// Replying in a review thread of your own PR also creates a "review".
			it.Actions = slices.DeleteFunc(it.Actions, func(a Action) bool { return a.What == "reviewed" })
		}
		if len(it.Actions) > 0 {
			out = append(out, it)
		}
	}
	slices.SortStableFunc(out, func(a, b Item) int { return b.last().Compare(a.last()) })
	return out
}

func (it Item) last() time.Time {
	var t time.Time
	for _, a := range it.Actions {
		if a.Time.After(t) {
			t = a.Time
		}
	}
	return t
}

// missing returns the keys of PRs and issues the events mention that neither
// carry a title nor were found by the searches, so they can be looked up.
func missing(events []github.Activity, found ...[]github.MyPR) []string {
	seen := map[string]bool{}
	for _, list := range found {
		for _, pr := range list {
			seen[pr.Key()] = true
		}
	}
	var keys []string
	for _, a := range events {
		key := github.Key(a.Repo, a.Number)
		if a.Number > 0 && a.Title == "" && !seen[key] {
			seen[key] = true
			keys = append(keys, key)
		}
	}
	return keys
}

// describe writes the activity and your open PRs as the prompt for Claude.
func describe(n *Note, now time.Time) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Standup on %s. Activity since %s:\n\n", now.Format("Mon 2 Jan 15:04"), n.Since.Format("Mon 2 Jan 15:04"))
	if len(n.Activity) == 0 {
		b.WriteString("(no GitHub activity found)\n")
	}
	for _, it := range n.Activity {
		fmt.Fprintf(&b, "## %s %q (%s", it.Name(), it.Title, it.Kind())
		if it.State != "" {
			fmt.Fprintf(&b, ", %s", it.State)
		}
		if it.Branch != "" && it.Number > 0 {
			fmt.Fprintf(&b, ", branch %s", it.Branch)
		}
		b.WriteString(")\n")
		for _, a := range it.Actions {
			fmt.Fprintf(&b, "- %s %s", a.Time.In(now.Location()).Format("Mon 15:04"), a.What)
			if a.Count > 1 {
				fmt.Fprintf(&b, " ×%d", a.Count)
			}
			if a.Detail != "" {
				fmt.Fprintf(&b, ": %q", a.Detail)
			}
			b.WriteString("\n")
		}
	}

	b.WriteString("\nMy open PRs now:\n")
	if len(n.Open) == 0 {
		b.WriteString("(none)\n")
	}
	for _, pr := range n.Open {
		fmt.Fprintf(&b, "- %s %q: %s\n", pr.Key(), pr.Title, OpenState(pr, now))
	}
	return b.String()
}

// OpenState describes where an open PR of yours stands.
func OpenState(pr github.MyPR, now time.Time) string {
	days := int(now.Sub(pr.CreatedAt).Hours() / 24)
	var parts []string
	switch {
	case pr.IsDraft:
		parts = append(parts, fmt.Sprintf("draft, opened %d days ago", days))
	case pr.ReviewDecision == "CHANGES_REQUESTED":
		parts = append(parts, "changes requested")
	case pr.ReviewDecision == "APPROVED":
		parts = append(parts, "approved, not merged yet")
	default:
		parts = append(parts, fmt.Sprintf("waiting for review, opened %d days ago", days))
	}
	if pr.ReviewRequests > 0 {
		parts = append(parts, fmt.Sprintf("%d review requests pending", pr.ReviewRequests))
	}
	if pr.Unresolved > 0 {
		parts = append(parts, fmt.Sprintf("%d unresolved review threads", pr.Unresolved))
	}
	parts = append(parts, fmt.Sprintf("last updated %s", pr.UpdatedAt.In(now.Location()).Format("Mon 2 Jan")))
	return strings.Join(parts, ", ")
}
