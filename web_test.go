package main

import (
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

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
		if got := numbers(parseFilter(v)); !equal(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
	if prs[0].Number != 1 || prs[1].Number != 2 {
		t.Error("apply reordered its input")
	}
}

func equal(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// Every template renders, and escapes what it shows.
func TestRender(t *testing.T) {
	a := &app{lists: map[string][]PR{}}
	a.routes()
	c := Comment{Label: "issue", Decoration: "blocking", Subject: "<b>x</b>", Discussion: "why", Severity: "high",
		Importance: 8, File: "a.go", Line: 3, Challenge: "confirmed: real bug"}
	c.Body = renderComment(c, false)
	edited := c
	edited.Body = "my own words"
	posted := c
	posted.PostedURL = "https://github.com/acme/shop/pull/1#r1"
	rev := &Review{Overview: "o", Summary: "s", Verdict: "request_changes", Comments: []Comment{c, edited, posted},
		Rejected: []Comment{{Body: "old style", Severity: "low", Challenge: "refuted: guarded"}}}
	now := time.Now()
	pr := PR{Repo: "acme/shop", Number: 1, Title: "<script>", Author: "ann", CreatedAt: now, UpdatedAt: now, Status: "1 blocking", StatusKind: "blocking"}
	usage := Usage{Windows: map[string]usageWindow{"five_hour": {Utilization: 0.75, ResetsAt: now.Add(time.Hour).Unix()}}}

	renders := map[string]func(w *httptest.ResponseRecorder){
		"index":   func(w *httptest.ResponseRecorder) { a.index(w, httptest.NewRequest("GET", "/", nil)) },
		"usage":   func(w *httptest.ResponseRecorder) { a.render(w, "usage", usageViewOf(usage, now)) },
		"prs":     func(w *httptest.ResponseRecorder) { a.render(w, "prs", map[string]any{"PRs": []PR{pr}, "Total": 3, "Sort": "updated", "Open": ""}) },
		"empty":   func(w *httptest.ResponseRecorder) { a.render(w, "prs", map[string]any{"PRs": []PR{}, "Total": 0, "Sort": "updated", "Open": ""}) },
		"pr":      func(w *httptest.ResponseRecorder) { a.render(w, "pr", map[string]any{"PR": pr, "Base": "/pr/acme/shop/1", "Force": true}) },
		"review":  func(w *httptest.ResponseRecorder) { a.renderReview(w, "/pr/acme/shop/1", rev, true) },
		"comment": func(w *httptest.ResponseRecorder) { a.render(w, "comment", commentView{Comment: c, Error: "nope"}) },
	}
	for name, render := range renders {
		w := httptest.NewRecorder()
		render(w)
		body := w.Body.String()
		if w.Code != 200 || strings.Contains(body, "<script>\"") || strings.Contains(body, "<b>x</b>") || strings.Contains(body, "ZgotmplZ") {
			t.Errorf("%s: code %d, body:\n%s", name, w.Code, body)
		}
	}

	w := httptest.NewRecorder()
	a.renderReview(w, "/pr/acme/shop/1", rev, false)
	body := w.Body.String()
	for _, want := range []string{"2 comments", `value="REQUEST_CHANGES" selected`, "my own words", `class="edited"`, "✓ posted",
		"challenger confirmed: real bug", "background:#EF4444", "request changes"} {
		if !strings.Contains(body, want) {
			t.Errorf("review is missing %q", want)
		}
	}
}
