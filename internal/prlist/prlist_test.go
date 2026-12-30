package prlist

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"worklist/internal/db"
	"worklist/internal/github"
	"worklist/internal/review"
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

// The next start has the lists as they were, but not those of other settings.
func TestRestore(t *testing.T) {
	d := db.MustOpen(filepath.Join(t.TempDir(), "t.db"))
	defer d.Close()
	reviewer := review.NewReviewer(review.Options{}, d)
	at := time.Now().Add(-time.Hour)

	a := &List{Me: "me", Org: "acme", Reviewer: reviewer}
	if a.Restore(d) {
		t.Error("restored from nothing")
	}
	pr := github.PR{Repo: "a/b", Number: 1, Title: "x", Reviews: &github.Reviews{Count: 2}}
	a.Seed(map[string][]github.PR{"": {pr}}, []github.Approval{{PR: pr, Dismissed: true}})
	a.loaded = at
	a.save()
	b := &List{Me: "me", Org: "acme", Reviewer: reviewer}
	if !b.Restore(d) || !b.Loaded().Equal(at) {
		t.Fatalf("loaded %s", b.Loaded())
	}
	items, err := b.Load(t.Context(), Filter{}, false)
	if err != nil || len(items) != 1 || items[0].Reviews.Count != 2 || !items[0].Approval.Dismissed {
		t.Errorf("%+v, %v", items, err)
	}
	if (&List{Me: "me", Org: "other"}).Restore(d) {
		t.Error("restored the list of another org")
	}

	mine := github.MyPR{PR: pr, MergeState: "CLEAN"}
	c := &Mine{Me: "me", Reviewer: reviewer}
	c.Seed([]github.MyPR{mine})
	c.Restore(d)
	c.loaded = at
	c.store(mine, github.MergeStatus{Base: "main"})
	c.store(github.MyPR{PR: github.PR{Repo: "a/b", Number: 9}}, github.MergeStatus{}) // merged since
	c.save()
	e := &Mine{Me: "me", Reviewer: reviewer, LoadMerge: func(context.Context, string, int) (github.MergeStatus, error) {
		t.Error("the merge status is saved too")
		return github.MergeStatus{}, nil
	}}
	if !e.Restore(d) || len(e.merges) != 1 {
		t.Fatalf("merges: %v", e.merges)
	}
	if got, err := e.Load(t.Context(), false); err != nil || len(got) != 1 || got[0].Merge.Base != "main" || !got[0].Ready.OK {
		t.Errorf("%+v, %v", got, err)
	}
}

// Your PRs are saved after the first load already, not only after a refresh.
func TestMineSavedAtOnce(t *testing.T) {
	bin := t.TempDir()
	reply := `{"data": {"search": {"nodes": [{"number": 1, "title": "x", "repository": {"nameWithOwner": "a/b"}}]}}}`
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\necho '"+reply+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	d := db.MustOpen(filepath.Join(t.TempDir(), "t.db"))
	defer d.Close()
	merge := func(context.Context, string, int) (github.MergeStatus, error) {
		return github.MergeStatus{Base: "main"}, nil
	}
	l := &Mine{Me: "me", Reviewer: review.NewReviewer(review.Options{}, d), LoadMerge: merge}
	l.Restore(d)
	if _, err := l.Load(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	next := &Mine{Me: "me"}
	if !next.Restore(d) || len(next.prs) != 1 || next.merges["a/b#1"].Status.Base != "main" {
		t.Errorf("saved %+v, %+v", next.prs, next.merges)
	}
}
