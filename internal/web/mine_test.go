package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"pr-reviewer/internal/github"
	"pr-reviewer/internal/prlist"
	"pr-reviewer/internal/review"
	"pr-reviewer/internal/standup"

	"pr-reviewer/internal/db"
)

func newTestServer(t *testing.T) *Server {
	dir := t.TempDir()
	stored := `{"acme/shop#1": {"verdict": "request_changes", "author": "me", "headSha": "abc",
		"comments": [{"label": "issue", "decoration": "blocking", "subject": "s", "severity": "high", "importance": 5, "body": "b"}]}}`
	os.WriteFile(filepath.Join(dir, "reviews.json"), []byte(stored), 0o600)
	d := db.MustOpen(filepath.Join(dir, "test.db"))
	db.NewTable[review.Review](d, "reviews").Import(filepath.Join(dir, "reviews.json"), "")
	reviewer := review.NewReviewer(review.Options{}, d)
	return &Server{
		Me:  "me",
		PRs: &prlist.List{Me: "me", Reviewer: reviewer},
		// Never call GitHub from tests.
		Mine: &prlist.Mine{Me: "me", Reviewer: reviewer, LoadMerge: func(context.Context, string, int) (github.MergeStatus, error) {
			return github.MergeStatus{}, errors.New("no GitHub in tests")
		}},
		Reviewer: reviewer,
		Drafter:  review.NewDrafter(review.Options{}, d),
		Standups: standup.NewNotes(standup.Options{}, d),
	}
}

func get(t *testing.T, s *Server, method, path string, form url.Values) string {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
	req.Header.Set("HX-Request", "true") // as htmx sends it
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	w := httptest.NewRecorder()
	s.routes().ServeHTTP(w, req)
	body := w.Body.String()
	if w.Code != 200 || strings.Contains(body, "<script>alert") || strings.Contains(body, "ZgotmplZ") {
		t.Fatalf("%s %s: code %d, body:\n%s", method, path, w.Code, body)
	}
	return body
}

func contains(t *testing.T, what, body string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(body, want) {
			t.Errorf("%s is missing %q:\n%s", what, want, body)
		}
	}
}

func TestMyPRs(t *testing.T) {
	s := newTestServer(t)
	now := time.Now()
	s.Mine.Seed([]github.MyPR{
		{PR: github.PR{Repo: "acme/shop", Number: 1, Title: "<script>alert(1)</script>", Author: "me", UpdatedAt: now},
			ReviewDecision: "CHANGES_REQUESTED", Unresolved: 2},
		{PR: github.PR{Repo: "acme/shop", Number: 2, Title: "Search", Author: "me", IsDraft: true, UpdatedAt: now}},
	})

	contains(t, "page", get(t, s, "GET", "/mine", nil), `href="/mine" aria-current="page"`, `hx-get="/mine/prs"`, "toggleTheme()")
	contains(t, "list", get(t, s, "GET", "/mine/prs", nil),
		"&lt;script&gt;", "changes requested", "2 open threads", "1 blocking", "<span>draft</span>")

	// Opened directly, not by htmx: the whole app, loading the PR.
	page := httptest.NewRecorder()
	s.routes().ServeHTTP(page, httptest.NewRequest("GET", "/pr/acme/shop/2", nil))
	contains(t, "direct link", page.Body.String(), "<!doctype html>", `hx-get="/pr/acme/shop/2" hx-trigger="load"`)

	// Your own PR, not reviewed yet: threads load, the review waits for a click.
	body := get(t, s, "GET", "/pr/acme/shop/2", nil)
	contains(t, "own PR", body, `hx-get="/pr/acme/shop/2/threads"`, "Self-review")
	if strings.Contains(body, `hx-post="/pr/acme/shop/2/review"`) {
		t.Error("an own PR's review started on open")
	}

	// A stored review of your own PR has no verdict and posts nothing: the
	// ticked comments are copied for your agent, in plain form.
	w := httptest.NewRecorder()
	rev := s.Reviewer.Stored("acme/shop#1")
	s.renderReview(w, prRef{Repo: "acme/shop", Number: 1}, rev, false)
	own := w.Body.String()
	contains(t, "own review", own, "Self-review", `data-pr="acme/shop#1"`, `data-url="https://github.com/acme/shop/pull/1"`, "copyForAgent(this)",
		`data-location="general"`, "issue(blocking): s</textarea>")
	for _, unwanted := range []string{"Request changes", `name="event"`, "Post now", "Submit review"} {
		if strings.Contains(own, unwanted) {
			t.Errorf("own review shows %q", unwanted)
		}
	}
	contains(t, "own submit", get(t, s, "POST", "/pr/acme/shop/1/submit", url.Values{"event": {"COMMENT"}}),
		"copy the comments for your agent")
}

func TestThreadCard(t *testing.T) {
	s := newTestServer(t)
	pr := prRef{Repo: "acme/shop", Number: 1}
	thread := github.Thread{ID: "PRRT_1", Path: "a.go", Line: 3, Outdated: true, Comments: []github.ThreadComment{
		{ID: "C1", Author: "ann", Body: "<script>alert(1)</script>", URL: "https://github.com/acme/shop/pull/1#r1"},
	}}

	w := httptest.NewRecorder()
	s.renderThread(w, pr, thread, nil)
	contains(t, "undrafted thread", w.Body.String(), "a.go:3", "outdated", "&lt;script&gt;", `hx-post="/pr/acme/shop/1/threads/PRRT_1/draft"`)

	s.Drafter.MarkReplied("PRRT_1", "", "") // posted or resolved without a draft
	w = httptest.NewRecorder()
	s.renderThread(w, pr, thread, nil)
	contains(t, "thread without a draft", w.Body.String(), "Draft an answer")

	diff := "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-x\n+<b>y</b>\n"
	drafts, _ := json.Marshal(map[string]review.Draft{"PRRT_1": {
		Verdict: "agree", Assessment: "right", Reply: "Fixed <b>it</b>", Diff: diff, LastComment: "C1", HeadSHA: "abcdef12",
	}})
	path := filepath.Join(t.TempDir(), "drafts.json")
	os.WriteFile(path, drafts, 0o600)
	d := db.MustOpen(filepath.Join(t.TempDir(), "test.db"))
	db.NewTable[review.Draft](d, "drafts").Import(path, "")
	s.Drafter = review.NewDrafter(review.Options{}, d)
	w = httptest.NewRecorder()
	s.renderThread(w, pr, thread, nil)
	body := w.Body.String()
	contains(t, "drafted thread", body, `class="pill agree"`, `<span class="add">&#43;&lt;b&gt;y&lt;/b&gt;</span>`,
		`<span class="del">-x</span>`, `<span class="hunk">`, "Fixed &lt;b&gt;it&lt;/b&gt;</textarea>", "Post reply", "Resolve thread", "Copy diff")
	if strings.Contains(body, "new comments since this draft") {
		t.Error("draft marked stale without new comments")
	}

	thread.Comments = append(thread.Comments, github.ThreadComment{ID: "C2", Author: "me", Body: "ok"})
	if s.newComments(thread, "C1") {
		t.Error("your own reply made the draft stale")
	}
	thread.Comments = append(thread.Comments, github.ThreadComment{ID: "C3", Author: "ann", Body: "and?"})
	if !s.newComments(thread, "C1") {
		t.Error("a reviewer's new comment should make the draft stale")
	}
}
