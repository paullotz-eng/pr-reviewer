package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"pr-reviewer/internal/claude"
	"pr-reviewer/internal/github"
	"pr-reviewer/internal/prlist"
	"pr-reviewer/internal/review"

	"pr-reviewer/internal/db"
)

func TestGuard(t *testing.T) {
	h := guard("127.0.0.1:7777", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	cases := []struct {
		name, method, host, origin string
		htmx                       bool
		want                       int
	}{
		{"page load", "GET", "127.0.0.1:7777", "", false, 200},
		{"localhost alias", "GET", "localhost:7777", "", false, 200},
		{"dns rebinding", "GET", "evil.example:7777", "", false, 403},
		{"app POST", "POST", "127.0.0.1:7777", "http://127.0.0.1:7777", true, 200},
		{"cross-site POST", "POST", "127.0.0.1:7777", "https://evil.example", true, 403},
		{"no origin POST", "POST", "127.0.0.1:7777", "", true, 403},
		{"plain form POST", "POST", "127.0.0.1:7777", "http://127.0.0.1:7777", false, 403},
	}
	for _, c := range cases {
		req := httptest.NewRequest(c.method, "/pr/acme/shop/1/submit", nil)
		req.Host = c.host
		if c.origin != "" {
			req.Header.Set("Origin", c.origin)
		}
		if c.htmx {
			req.Header.Set("HX-Request", "true")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != c.want {
			t.Errorf("%s: got %d, want %d", c.name, rec.Code, c.want)
		}
	}
}

// Every template renders, and escapes what it shows.
func TestTemplates(t *testing.T) {
	s := &Server{Reviewer: review.NewReviewer(review.Options{}, db.MustOpen(t.TempDir()+"/test.db"))}
	pr := prRef{Repo: "acme/shop", Number: 1}
	now := time.Now()

	c := review.Comment{
		Label: "issue", Decoration: "blocking", Subject: "<b>x</b>", Discussion: "why",
		Severity: "high", Importance: 8, File: "a.go", Line: 3, Challenge: "confirmed: real bug",
	}
	c.Body = review.RenderComment(c, false)
	edited := c
	edited.Body = "my own words"
	posted := c
	posted.PostedURL = "https://github.com/acme/shop/pull/1#r1"
	rev := &review.Review{
		Overview: "o",
		Summary:  "s",
		Verdict:  "request_changes",
		Comments: []review.Comment{c, edited, posted},
		Rejected: []review.Comment{{Body: "old style", Severity: "low", Challenge: "refuted: guarded"}},
	}
	listed := prlist.Item{
		PR:     github.PR{Repo: "acme/shop", Number: 1, Title: "<script>", Author: "ann", CreatedAt: now, UpdatedAt: now},
		Status: "1 blocking", StatusKind: "blocking",
	}
	usage := claude.Usage{Windows: map[string]claude.UsageWindow{
		"five_hour": {Utilization: 0.75, ResetsAt: now.Add(time.Hour).Unix()},
	}}

	pages := map[string]func(w http.ResponseWriter){
		"index": func(w http.ResponseWriter) { s.handleIndex(w, httptest.NewRequest("GET", "/", nil)) },
		"usage": func(w http.ResponseWriter) { render(w, "usage", newUsageView(usage, now)) },
		"prs": func(w http.ResponseWriter) {
			render(w, "prs", map[string]any{"PRs": []prlist.Item{listed}, "Total": 3, "Sort": "updated", "Open": ""})
		},
		"empty list": func(w http.ResponseWriter) {
			render(w, "prs", map[string]any{"PRs": []prlist.Item{}, "Total": 0, "Sort": "updated", "Open": ""})
		},
		"pr": func(w http.ResponseWriter) {
			render(w, "pr", map[string]any{"PR": listed, "Base": pr.path(), "Force": true})
		},
		"review":  func(w http.ResponseWriter) { s.renderReview(w, pr, rev, true) },
		"comment": func(w http.ResponseWriter) { render(w, "comment", commentView{Comment: c, Error: "nope"}) },
	}
	for name, page := range pages {
		w := httptest.NewRecorder()
		page(w)
		body := w.Body.String()
		unescaped := strings.Contains(body, "<b>x</b>") || strings.Contains(body, "<script>\"")
		if w.Code != 200 || unescaped || strings.Contains(body, "ZgotmplZ") {
			t.Errorf("%s: code %d, body:\n%s", name, w.Code, body)
		}
	}

	w := httptest.NewRecorder()
	s.renderReview(w, pr, rev, false)
	body := w.Body.String()
	for _, want := range []string{
		"2 comments",
		`value="REQUEST_CHANGES" selected`,
		"my own words",
		`class="edited"`,
		"✓ posted",
		"challenger confirmed: real bug",
		"background: #EF4444",
		"request changes",
		`class="verdict verdict-request_changes"`,
		"Post now",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("review is missing %q", want)
		}
	}
}
