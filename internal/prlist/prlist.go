// Package prlist is the list of PRs to review: loading it from GitHub, with
// your approvals and the state of their reviews, and filtering it. The web
// app and the terminal UI share it.
package prlist

import (
	"context"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"pr-reviewer/internal/github"
	"pr-reviewer/internal/review"
)

// Item is a PR as shown in the list.
type Item struct {
	github.PR
	Team     bool             // author is in your team
	Approval *github.Approval // your approval, nil = none

	// Review status: Status is the text, StatusKind picks the colour. Empty when not reviewed.
	Status     string
	StatusKind string
}

// Filter picks and sorts items.
type Filter struct {
	Q        string // text filter
	Searched string // GitHub search the list came from ("" = default list)
	Sort     string // "updated" (default) or "created"
	Show     string // "" (all), "team" or "approved" (by you)
	Created  int    // only PRs created within this many days (0 = any time)
	Updated  int    // only PRs updated within this many days (0 = any time)
}

// Apply returns the matching PRs, sorted, without changing prs.
func (f Filter) Apply(prs []Item, now time.Time) []Item {
	var terms []string
	if f.Q != f.Searched { // else GitHub already matched it
		terms = strings.Fields(strings.ToLower(f.Q))
	}
	within := func(t time.Time, days int) bool {
		return days == 0 || now.Sub(t) <= time.Duration(days)*24*time.Hour
	}

	var matches []Item
	for _, pr := range prs {
		if f.Show == "team" && !pr.Team || f.Show == "approved" && pr.Approval == nil {
			continue
		}
		if !within(pr.CreatedAt, f.Created) || !within(pr.UpdatedAt, f.Updated) {
			continue
		}
		text := strings.ToLower(fmt.Sprintf("%s %s %s #%d", pr.Title, pr.Author, pr.Repo, pr.Number))
		if containsAll(text, terms) {
			matches = append(matches, pr)
		}
	}

	sortTime := func(pr Item) time.Time {
		if f.Sort == "created" {
			return pr.CreatedAt
		}
		return pr.UpdatedAt
	}
	slices.SortStableFunc(matches, func(a, b Item) int { return sortTime(b).Compare(sortTime(a)) })
	return matches
}

func containsAll(s string, terms []string) bool {
	for _, t := range terms {
		if !strings.Contains(s, t) {
			return false
		}
	}
	return true
}

// List loads PRs and caches them.
type List struct {
	Repo     string // list PRs from this repo only ("" = where your review is requested)
	Org      string // the team's org, for searches
	Me       string // your GitHub login
	Limit    int    // how many PRs to list
	Members  map[string]bool
	Reviewer *review.Reviewer

	mu       sync.Mutex
	lists    map[string][]github.PR // by GitHub search query ("" = the default list)
	approved []github.Approval      // open PRs you approved (nil = not loaded yet)
}

// Seed fills the cache, so tests don't call GitHub.
func (l *List) Seed(lists map[string][]github.PR, approved []github.Approval) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lists, l.approved = lists, approved
}

// Load returns the PRs f asks for, not filtered or sorted yet (see
// Filter.Apply): from the cache unless refresh is set, so typing in a filter
// doesn't call GitHub.
func (l *List) Load(ctx context.Context, f Filter, refresh bool) ([]Item, error) {
	var approved []github.Approval
	var approvedErr error
	var wg sync.WaitGroup
	wg.Go(func() { approved, approvedErr = l.approvedPRs(ctx, refresh) })
	prs, err := l.list(ctx, f.Searched, refresh)
	wg.Wait()
	switch {
	case approvedErr != nil && f.Show == "approved":
		err = approvedErr
	case approvedErr != nil: // the list is still useful without the tags
		log.Printf("loading approved PRs: %v", approvedErr)
	}
	if err != nil {
		return nil, err
	}
	approvals := map[string]*github.Approval{}
	for i, a := range approved {
		approvals[a.Key()] = &approved[i]
	}
	// The default list leaves out most PRs you approved: they no longer
	// request your review. A search is narrowed to them by the filter.
	if f.Show == "approved" && f.Searched == "" {
		prs = nil
		for _, a := range approved {
			prs = append(prs, a.PR)
		}
	}
	// Your own PRs are in My PRs, not here.
	var items []Item
	for _, pr := range prs {
		if l.Me != "" && pr.Author == l.Me {
			continue
		}
		item := Item{PR: pr, Team: l.Members[pr.Author], Approval: approvals[pr.Key()]}
		item.Status, item.StatusKind = l.Reviewer.Status(pr.Key())
		items = append(items, item)
	}
	return items, nil
}

// Find returns a PR that was listed before.
func (l *List) Find(key string) (github.PR, bool) {
	if l == nil {
		return github.PR{}, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, prs := range l.lists {
		for _, pr := range prs {
			if pr.Key() == key {
				return pr, true
			}
		}
	}
	return github.PR{}, false
}

// approvedPRs returns the open PRs you approved, from the cache unless refresh
// is set. If a refresh fails, the cached list is kept.
func (l *List) approvedPRs(ctx context.Context, refresh bool) ([]github.Approval, error) {
	if l.Me == "" {
		return nil, nil
	}
	l.mu.Lock()
	prs := l.approved
	l.mu.Unlock()
	if prs != nil && !refresh {
		return slices.Clone(prs), nil
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	fresh, err := github.ApprovedPRs(ctx, l.Repo, l.Org, l.Me)
	switch {
	case err != nil && prs == nil:
		return nil, err
	case err != nil:
		log.Printf("refreshing approved PRs: %v", err)
		return slices.Clone(prs), nil
	}
	l.mu.Lock()
	l.approved = fresh
	l.mu.Unlock()
	return slices.Clone(fresh), nil
}

// list returns a copy of the PRs for a GitHub search, from the cache unless
// refresh is set. If a refresh fails, the cached list is kept.
func (l *List) list(ctx context.Context, query string, refresh bool) ([]github.PR, error) {
	l.mu.Lock()
	prs, cached := l.lists[query]
	l.mu.Unlock()
	if cached && !refresh {
		return slices.Clone(prs), nil
	}

	fresh, err := l.fetch(ctx, query)
	switch {
	case err != nil && !cached:
		return nil, err
	case err != nil:
		log.Printf("refreshing PRs: %v", err)
		return slices.Clone(prs), nil
	}
	l.mu.Lock()
	if l.lists == nil {
		l.lists = map[string][]github.PR{}
	}
	l.lists[query] = fresh
	l.mu.Unlock()
	return slices.Clone(fresh), nil
}

// fetch loads the PRs for a GitHub search from GitHub.
func (l *List) fetch(ctx context.Context, query string) ([]github.PR, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	prs, err := github.ListPRs(ctx, l.Repo, l.Org, query, l.Limit)
	if err != nil || query != "" || len(l.Members) == 0 {
		return prs, err
	}
	// Team PRs rarely request your review directly (they ask a team, or
	// you already reviewed), so add them to the default list.
	team, err := github.TeamPRs(ctx, l.Repo, l.Org, l.Members)
	if err != nil {
		return nil, err
	}
	return github.MergePRs(prs, team), nil
}
