package prlist

import (
	"path/filepath"
	"slices"
	"testing"
	"time"

	"pr-reviewer/internal/db"
	"pr-reviewer/internal/github"
	"pr-reviewer/internal/review"
)

func numbers(items []Item) (out []int) {
	for _, pr := range items {
		out = append(out, pr.Number)
	}
	return out
}

func TestFilter(t *testing.T) {
	now := time.Now()
	pr := func(repo string, n int, title, author string, created, updated int) github.PR {
		day := 24 * time.Hour
		return github.PR{Repo: repo, Number: n, Title: title, Author: author,
			CreatedAt: now.Add(-time.Duration(created) * day), UpdatedAt: now.Add(-time.Duration(updated) * day)}
	}
	prs := []Item{
		{PR: pr("acme/api", 3, "Bump deps", "cy", 10, 10)},
		{PR: pr("acme/shop", 1, "Fix cart", "ann", 40, 1), Team: true},
		{PR: pr("acme/shop", 2, "Add search", "bob", 3, 2)},
	}
	for _, c := range []struct {
		name string
		f    Filter
		want []int
	}{
		{"by last update", Filter{}, []int{1, 2, 3}},
		{"newest first", Filter{Sort: "created"}, []int{2, 3, 1}},
		{"team only", Filter{Show: "team"}, []int{1}},
		{"text", Filter{Q: "SHOP bob"}, []int{2}},
		{"no text filter on GitHub results", Filter{Q: "zzz", Searched: "zzz"}, []int{1, 2, 3}},
	} {
		if got := numbers(c.f.Apply(prs)); !slices.Equal(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
	if prs[0].Number != 3 {
		t.Error("Apply reordered its input")
	}
}

// Your own PRs are left out, and Approved also lists PRs that the default
// list doesn't have.
func TestLoad(t *testing.T) {
	pr := func(n int, author string) github.PR {
		return github.PR{Repo: "acme/shop", Number: n, Author: author, UpdatedAt: time.Unix(int64(-n), 0)}
	}
	d := db.MustOpen(filepath.Join(t.TempDir(), "test.db"))
	defer d.Close()
	l := &List{Me: "me", Reviewer: review.NewReviewer(review.Options{}, d)}
	l.Seed(map[string][]github.PR{"": {pr(1, "ann"), pr(2, "bob"), pr(4, "me")}},
		[]github.Approval{{PR: pr(1, "ann")}, {PR: pr(3, "cy"), Dismissed: true}})
	for show, want := range map[string][]int{"": {1, 2}, "approved": {1, 3}} {
		f := Filter{Show: show}
		items, err := l.Load(t.Context(), f, false)
		if got := numbers(f.Apply(items)); err != nil || !slices.Equal(got, want) {
			t.Errorf("show %q: got %v, %v, want %v", show, got, err, want)
		}
	}
}
