package main

import (
	"net/url"
	"slices"
	"testing"
	"time"
)

func TestReviewStatus(t *testing.T) {
	cases := []struct {
		name     string
		rev      *Review
		running  bool
		text     string
		wantKind string
	}{
		{"not reviewed", nil, false, "", ""},
		{"running", nil, true, "reviewing…", "running"},
		{"clean", &Review{}, false, "looks good", "clean"},
		{"one", &Review{Comments: []Comment{{}}}, false, "1 comment", "comments"},
		{"blocking", &Review{Comments: []Comment{{Decoration: "blocking"}, {}, {Decoration: "blocking"}}}, false, "2 blocking", "blocking"},
		{"posted", &Review{Comments: []Comment{{Decoration: "blocking"}, {PostedURL: "u"}}}, false, "✓ posted", "posted"},
	}
	for _, c := range cases {
		if text, kind := reviewStatus(c.rev, c.running); text != c.text || kind != c.wantKind {
			t.Errorf("%s: got %q/%q, want %q/%q", c.name, text, kind, c.text, c.wantKind)
		}
	}
}

func TestListFilter(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	days := func(n int) time.Time { return now.Add(-time.Duration(n) * 24 * time.Hour) }
	prs := []PR{
		{Repo: "acme/shop", Number: 1, Title: "Fix cart", Author: "ann", CreatedAt: days(40), UpdatedAt: days(1), Team: true},
		{Repo: "acme/shop", Number: 2, Title: "Add search", Author: "bob", CreatedAt: days(3), UpdatedAt: days(2)},
		{Repo: "acme/api", Number: 3, Title: "Bump deps", Author: "me", CreatedAt: days(10), UpdatedAt: days(10), Mine: true},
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
