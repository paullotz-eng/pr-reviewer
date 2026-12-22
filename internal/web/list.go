package web

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"pr-reviewer/internal/github"
)

// The sidebar: the page itself, and the PR list with its filters.

var dateOptions = []struct {
	Days  int
	Value string
	Label string
}{
	{0, "", "Any time"},
	{1, "1", "Last 24h"},
	{7, "7", "Last 7 days"},
	{30, "30", "Last 30 days"},
	{90, "90", "Last 90 days"},
}

// listItem is a PR as shown in the list.
type listItem struct {
	github.PR
	Team     bool             // author is in your team
	Approval *github.Approval // your approval, nil = none

	// Review status: Status is the text, StatusKind picks the colour. Empty when not reviewed.
	Status     string
	StatusKind string
}

// listFilter is what the sidebar form asks for.
type listFilter struct {
	Q        string // text filter
	Searched string // GitHub search the list came from ("" = default list)
	Open     string // key of the PR shown in the review pane
	Sort     string // "updated" or "created"
	Show     string // "" (all), "team" or "approved" (by you)
	Created  int    // only PRs created within this many days (0 = any time)
	Updated  int    // only PRs updated within this many days (0 = any time)
}

func parseFilter(v url.Values) listFilter {
	f := listFilter{
		Q:        strings.TrimSpace(v.Get("q")),
		Searched: strings.TrimSpace(v.Get("searched")),
		Open:     v.Get("open"),
		Sort:     v.Get("sort"),
		Show:     v.Get("show"),
	}
	if f.Sort != "created" {
		f.Sort = "updated"
	}
	f.Created, _ = strconv.Atoi(v.Get("created"))
	f.Updated, _ = strconv.Atoi(v.Get("updated"))
	return f
}

// prefs are the filter settings remembered across visits, in a cookie.
func (f listFilter) prefs() string {
	return url.Values{
		"sort":    {f.Sort},
		"created": {strconv.Itoa(f.Created)},
		"updated": {strconv.Itoa(f.Updated)},
	}.Encode()
}

// apply returns the matching PRs, sorted, without changing prs.
func (f listFilter) apply(prs []listItem, now time.Time) []listItem {
	var terms []string
	if f.Q != f.Searched { // else GitHub already matched it
		terms = strings.Fields(strings.ToLower(f.Q))
	}
	within := func(t time.Time, days int) bool {
		return days == 0 || now.Sub(t) <= time.Duration(days)*24*time.Hour
	}

	var matches []listItem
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

	sortTime := func(pr listItem) time.Time {
		if f.Sort == "created" {
			return pr.CreatedAt
		}
		return pr.UpdatedAt
	}
	slices.SortStableFunc(matches, func(a, b listItem) int { return sortTime(b).Compare(sortTime(a)) })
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

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) { s.index(w, r, "") }

// index renders the app. open is a PR page to load into the main pane ("" = none).
func (s *Server) index(w http.ResponseWriter, r *http.Request, open string) {
	var saved url.Values
	if c, err := r.Cookie("prefs"); err == nil {
		saved, _ = url.ParseQuery(c.Value)
	}
	s.renderPage(w, "review", map[string]any{
		"Filter": parseFilter(saved),
		"Dates":  dateOptions,
		"Open":   open,
	})
}

func (s *Server) handlePRs(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	f := parseFilter(query)
	http.SetCookie(w, &http.Cookie{
		Name:     "prefs",
		Value:    f.prefs(),
		Path:     "/",
		MaxAge:   365 * 24 * 3600,
		SameSite: http.SameSiteLaxMode,
	})

	refresh := query.Get("refresh") != ""
	var approved []github.Approval
	var approvedErr error
	var wg sync.WaitGroup
	wg.Go(func() { approved, approvedErr = s.approvedPRs(r.Context(), refresh) })
	prs, err := s.list(r.Context(), f.Searched, refresh)
	wg.Wait()
	switch {
	case approvedErr != nil && f.Show == "approved":
		err = approvedErr
	case approvedErr != nil: // the list is still useful without the tags
		log.Printf("loading approved PRs: %v", approvedErr)
	}
	if err != nil {
		render(w, "error", err.Error())
		return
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
	var items []listItem
	for _, pr := range prs {
		if s.Me != "" && pr.Author == s.Me {
			continue
		}
		item := listItem{PR: pr, Team: s.Members[pr.Author], Approval: approvals[pr.Key()]}
		item.Status, item.StatusKind = s.Reviewer.Status(pr.Key())
		items = append(items, item)
	}
	render(w, "prs", map[string]any{
		"PRs":   f.apply(items, time.Now()),
		"Total": len(items),
		"Sort":  f.Sort,
		"Open":  f.Open,
	})
}

// approvedPRs returns the open PRs you approved, from the cache unless refresh
// is set. If a refresh fails, the cached list is kept.
func (s *Server) approvedPRs(ctx context.Context, refresh bool) ([]github.Approval, error) {
	if s.Me == "" {
		return nil, nil
	}
	s.mu.Lock()
	prs := s.approved
	s.mu.Unlock()
	if prs != nil && !refresh {
		return slices.Clone(prs), nil
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	fresh, err := github.ApprovedPRs(ctx, s.Repo, s.Org, s.Me)
	switch {
	case err != nil && prs == nil:
		return nil, err
	case err != nil:
		log.Printf("refreshing approved PRs: %v", err)
		return slices.Clone(prs), nil
	}
	s.mu.Lock()
	s.approved = fresh
	s.mu.Unlock()
	return slices.Clone(fresh), nil
}

// list returns a copy of the PRs for a GitHub search, from the cache unless
// refresh is set. Filtering and sorting happen on the copy, so typing in the
// filter box doesn't call GitHub. If a refresh fails, the cached list is kept.
func (s *Server) list(ctx context.Context, query string, refresh bool) ([]github.PR, error) {
	s.mu.Lock()
	prs, cached := s.lists[query]
	s.mu.Unlock()
	if cached && !refresh {
		return slices.Clone(prs), nil
	}

	fresh, err := s.fetch(ctx, query)
	switch {
	case err != nil && !cached:
		return nil, err
	case err != nil:
		log.Printf("refreshing PRs: %v", err)
		return slices.Clone(prs), nil
	}
	s.mu.Lock()
	if s.lists == nil {
		s.lists = map[string][]github.PR{}
	}
	s.lists[query] = fresh
	s.mu.Unlock()
	return slices.Clone(fresh), nil
}

// fetch loads the PRs for a GitHub search from GitHub.
func (s *Server) fetch(ctx context.Context, query string) ([]github.PR, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	prs, err := github.ListPRs(ctx, s.Repo, s.Org, query, s.Limit)
	if err != nil || query != "" || len(s.Members) == 0 {
		return prs, err
	}
	// Team PRs rarely request your review directly (they ask a team, or
	// you already reviewed), so add them to the default list.
	team, err := github.TeamPRs(ctx, s.Repo, s.Org, s.Members)
	if err != nil {
		return nil, err
	}
	return github.MergePRs(prs, team), nil
}
