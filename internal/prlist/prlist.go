// Package prlist is the list of PRs to review: loading it from GitHub, with
// your approvals and the state of their reviews, and filtering it.
package prlist

import (
	"cmp"
	"context"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"worklist/internal/db"
	"worklist/internal/github"
	"worklist/internal/review"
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
}

// Apply returns the matching PRs, sorted, without changing prs.
func (f Filter) Apply(prs []Item) []Item {
	var terms []string
	if f.Q != f.Searched { // else GitHub already matched it
		terms = strings.Fields(strings.ToLower(f.Q))
	}

	var matches []Item
	for _, pr := range prs {
		if f.Show == "team" && !pr.Team || f.Show == "approved" && pr.Approval == nil {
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
	loaded   time.Time              // when the default list was last loaded from GitHub
	saved    *db.Table[savedList]   // nil = not saved
}

// savedList is the default list as saved, to show at the next start.
type savedList struct {
	At       time.Time
	PRs      []github.PR
	Approved []github.Approval
}

func (l *List) savedKey() string { return fmt.Sprintf("reviews %s %s %s", l.Me, l.Org, l.Repo) }

// Restore fills the cache with the list saved in d, if there is one, and saves
// it there from now on.
func (l *List) Restore(d *db.DB) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.saved = db.NewTable[savedList](d, "lists")
	s := l.saved.Get(l.savedKey())
	if s == nil {
		return false
	}
	l.lists, l.approved, l.loaded = map[string][]github.PR{"": s.PRs}, s.Approved, s.At
	return true
}

// Loaded is when the default list was last loaded from GitHub, zero = not yet.
func (l *List) Loaded() time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.loaded
}

// save saves the default list; l.mu is held.
func (l *List) save() {
	if prs, ok := l.lists[""]; ok && l.saved != nil {
		l.saved.Put(l.savedKey(), &savedList{l.loaded, prs, l.approved})
	}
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
	l.save()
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
	// Without news about its reviews, what was known about a PR still holds.
	known := map[string]*github.Reviews{}
	for _, pr := range prs {
		known[pr.Key()] = pr.Reviews
	}
	for i, pr := range fresh {
		if pr.Reviews == nil {
			fresh[i].Reviews = known[pr.Key()]
		}
	}
	l.mu.Lock()
	if l.lists == nil {
		l.lists = map[string][]github.PR{}
	}
	l.lists[query] = fresh
	if query == "" {
		l.loaded = time.Now()
		l.save()
	}
	l.mu.Unlock()
	return slices.Clone(fresh), nil
}

// fetch loads the PRs for a GitHub search from GitHub.
func (l *List) fetch(ctx context.Context, query string) ([]github.PR, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	// Team PRs rarely request your review directly (they ask a team, or
	// you already reviewed), so add them to the default list.
	var team []github.PR
	var teamErr error
	var wg sync.WaitGroup
	if query == "" && len(l.Members) > 0 {
		wg.Go(func() { team, teamErr = github.TeamPRs(ctx, l.Repo, l.Org, l.Members) })
	}
	prs, err := github.ListPRs(ctx, l.Repo, l.Org, query, l.Limit)
	wg.Wait()
	if err := cmp.Or(err, teamErr); err != nil {
		return nil, err
	}
	if query != "" {
		return prs, nil
	}
	prs = github.MergePRs(prs, team)
	// The queue ranks by it; the list is still useful without.
	if err := github.AddReviews(ctx, prs); err != nil {
		log.Printf("loading the reviews of PRs: %v", err)
	}
	return prs, nil
}
