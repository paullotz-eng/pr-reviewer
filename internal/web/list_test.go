package web

import (
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"pr-reviewer/internal/github"
	"pr-reviewer/internal/prlist"
)

func TestListFilter(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	days := func(n int) time.Time { return now.Add(-time.Duration(n) * 24 * time.Hour) }
	pr := func(repo string, n int, title, author string, created, updated int) github.PR {
		return github.PR{Repo: repo, Number: n, Title: title, Author: author, CreatedAt: days(created), UpdatedAt: days(updated)}
	}
	prs := []prlist.Item{
		{PR: pr("acme/shop", 1, "Fix cart", "ann", 40, 1), Team: true},
		{PR: pr("acme/shop", 2, "Add search", "bob", 3, 2)},
		{PR: pr("acme/api", 3, "Bump deps", "cy", 10, 10)},
	}
	numbers := func(f listFilter) (out []int) {
		for _, pr := range f.Apply(prs, now) {
			out = append(out, pr.Number)
		}
		return out
	}
	cases := []struct {
		name  string
		query string
		want  []int
	}{
		{"default sorts by last update", "", []int{1, 2, 3}},
		{"newest first", "sort=created", []int{2, 3, 1}},
		{"created within 7 days", "created=7", []int{2}},
		{"updated within 7 days", "updated=7", []int{1, 2}},
		{"both", "created=30&updated=7", []int{2}},
		{"team only", "show=team", []int{1}},
		{"text filter", "q=SHOP+bob", []int{2}},
		{"no text filter on GitHub results", "q=zzz&searched=zzz", []int{1, 2, 3}},
	}
	for _, c := range cases {
		v, _ := url.ParseQuery(c.query)
		if got := numbers(parseFilter(v)); !slices.Equal(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
	if prs[0].Number != 1 || prs[1].Number != 2 {
		t.Error("Apply reordered its input")
	}
}

// Your own PRs are in My PRs, so To review leaves them out.
func TestListLeavesOutYourPRs(t *testing.T) {
	s := newTestServer(t)
	s.PRs.Seed(map[string][]github.PR{"": {
		{Repo: "acme/shop", Number: 1, Title: "Mine", Author: "me"},
		{Repo: "acme/shop", Number: 2, Title: "Theirs", Author: "ann"},
	}}, []github.Approval{})
	body := get(t, s, "GET", "/prs", nil)
	contains(t, "list", body, "Theirs", "1 pull request")
	if strings.Contains(body, "Mine") {
		t.Error("To review lists your own PR")
	}
}

func TestListApproved(t *testing.T) {
	s := newTestServer(t)
	cart := github.PR{Repo: "acme/shop", Number: 1, Title: "Fix cart", Author: "ann"}
	search := github.PR{Repo: "acme/shop", Number: 2, Title: "Add search", Author: "bob"}
	deps := github.PR{Repo: "acme/api", Number: 3, Title: "Bump deps", Author: "cy"}
	s.PRs.Seed(map[string][]github.PR{"": {cart, search}, "zzz": {cart, search}},
		[]github.Approval{{PR: cart}, {PR: deps, Dismissed: true}})

	body := get(t, s, "GET", "/prs", nil)
	contains(t, "all", body, "Fix cart", "Add search", ">✓ approved</span>", "2 pull requests")
	if strings.Contains(body, "Bump deps") {
		t.Error("All lists an approved PR that isn't in the default list")
	}
	body = get(t, s, "GET", "/prs?show=approved", nil)
	contains(t, "approved", body, "Fix cart", ">✓ approved</span>", "Bump deps", ">review dismissed</span>", "2 pull requests")
	if strings.Contains(body, "Add search") {
		t.Error("Approved lists a PR you didn't approve")
	}
	body = get(t, s, "GET", "/prs?show=approved&q=zzz&searched=zzz", nil)
	contains(t, "approved in a search", body, "Fix cart", "1 of 2")
}
