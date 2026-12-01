package web

import (
	"net/url"
	"slices"
	"testing"
	"time"

	"pr-reviewer/internal/github"
)

func TestListFilter(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	days := func(n int) time.Time { return now.Add(-time.Duration(n) * 24 * time.Hour) }
	pr := func(repo string, n int, title, author string, created, updated int) github.PR {
		return github.PR{Repo: repo, Number: n, Title: title, Author: author, CreatedAt: days(created), UpdatedAt: days(updated)}
	}
	prs := []listItem{
		{PR: pr("acme/shop", 1, "Fix cart", "ann", 40, 1), Team: true},
		{PR: pr("acme/shop", 2, "Add search", "bob", 3, 2)},
		{PR: pr("acme/api", 3, "Bump deps", "me", 10, 10), Mine: true},
	}
	numbers := func(f listFilter) (out []int) {
		for _, pr := range f.apply(prs, now) {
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
		{"team only keeps yours too", "team=1", []int{1, 3}},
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
		t.Error("apply reordered its input")
	}
}
