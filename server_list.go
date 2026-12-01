package main

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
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

// listFilter is what the sidebar form asks for.
type listFilter struct {
	Q        string // text filter
	Searched string // GitHub search the list came from ("" = default list)
	Open     string // key of the PR shown in the review pane
	Sort     string // "updated" or "created"
	TeamOnly bool
	Created  int // only PRs created within this many days (0 = any time)
	Updated  int // only PRs updated within this many days (0 = any time)
}

func parseFilter(v url.Values) listFilter {
	f := listFilter{
		Q:        strings.TrimSpace(v.Get("q")),
		Searched: strings.TrimSpace(v.Get("searched")),
		Open:     v.Get("open"),
		Sort:     v.Get("sort"),
		TeamOnly: v.Get("team") != "",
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
func (f listFilter) apply(prs []PR, now time.Time) []PR {
	var terms []string
	if f.Q != f.Searched { // else GitHub already matched it
		terms = strings.Fields(strings.ToLower(f.Q))
	}
	within := func(t time.Time, days int) bool {
		return days == 0 || now.Sub(t) <= time.Duration(days)*24*time.Hour
	}

	var matches []PR
	for _, pr := range prs {
		if f.TeamOnly && !pr.Team && !pr.Mine {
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

	sortTime := func(pr PR) time.Time {
		if f.Sort == "created" {
			return pr.CreatedAt
		}
		return pr.UpdatedAt
	}
	slices.SortStableFunc(matches, func(a, b PR) int { return sortTime(b).Compare(sortTime(a)) })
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

func (a *app) handleIndex(w http.ResponseWriter, r *http.Request) {
	var saved url.Values
	if c, err := r.Cookie("prefs"); err == nil {
		saved, _ = url.ParseQuery(c.Value)
	}
	render(w, "index.html", map[string]any{
		"Filter": parseFilter(saved),
		"Dates":  dateOptions,
		"Usage":  newUsageView(a.usage.get(), time.Now()),
	})
}

func (a *app) handlePRs(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	f := parseFilter(query)
	http.SetCookie(w, &http.Cookie{
		Name:     "prefs",
		Value:    f.prefs(),
		Path:     "/",
		MaxAge:   365 * 24 * 3600,
		SameSite: http.SameSiteLaxMode,
	})

	prs, err := a.list(r.Context(), f.Searched, query.Get("refresh") != "")
	if err != nil {
		render(w, "error", err.Error())
		return
	}
	for i := range prs {
		pr := &prs[i]
		pr.Mine = pr.Author == a.me
		pr.Team = a.members[pr.Author]
		key := prKey(pr.Repo, pr.Number)
		pr.Status, pr.StatusKind = reviewStatus(a.reviewer.store.get(key), a.reviewer.runs.isRunning(key))
	}
	render(w, "prs", map[string]any{
		"PRs":   f.apply(prs, time.Now()),
		"Total": len(prs),
		"Sort":  f.Sort,
		"Open":  f.Open,
	})
}

// list returns a copy of the PRs for a GitHub search, from the cache unless
// refresh is set. Filtering and sorting happen on the copy, so typing in the
// filter box doesn't call GitHub. If a refresh fails, the cached list is kept.
func (a *app) list(ctx context.Context, query string, refresh bool) ([]PR, error) {
	a.mu.Lock()
	prs, cached := a.lists[query]
	a.mu.Unlock()
	if cached && !refresh {
		return slices.Clone(prs), nil
	}

	fresh, err := a.fetch(ctx, query)
	switch {
	case err != nil && !cached:
		return nil, err
	case err != nil:
		log.Printf("refreshing PRs: %v", err)
		return slices.Clone(prs), nil
	}
	a.mu.Lock()
	a.lists[query] = fresh
	a.mu.Unlock()
	return slices.Clone(fresh), nil
}

// fetch loads the PRs for a GitHub search from GitHub.
func (a *app) fetch(ctx context.Context, query string) ([]PR, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	prs, err := listPRs(ctx, a.repo, a.org, query, a.limit)
	if err != nil || query != "" || len(a.members) == 0 {
		return prs, err
	}
	// Team PRs rarely request your review directly (they ask a team, or
	// you already reviewed), so add them to the default list.
	team, err := teamPRs(ctx, a.repo, a.org, a.members)
	if err != nil {
		return nil, err
	}
	return mergePRs(prs, team), nil
}

// reviewStatus summarises a PR's review for the list.
func reviewStatus(rev *Review, running bool) (text, kind string) {
	switch {
	case running:
		return "reviewing…", "running"
	case rev == nil:
		return "", ""
	case slices.ContainsFunc(rev.Comments, func(c Comment) bool { return c.PostedURL != "" }):
		return "✓ posted", "posted"
	}

	blocking := 0
	for _, c := range rev.Comments {
		if c.Decoration == "blocking" {
			blocking++
		}
	}
	switch n := len(rev.Comments); {
	case blocking > 0:
		return fmt.Sprintf("%d blocking", blocking), "blocking"
	case n == 0:
		return "looks good", "clean"
	case n == 1:
		return "1 comment", "comments"
	default:
		return fmt.Sprintf("%d comments", n), "comments"
	}
}
