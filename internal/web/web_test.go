package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"worklist/internal/db"
	"worklist/internal/github"
	"worklist/internal/prlist"
	"worklist/internal/queue"
	"worklist/internal/review"
	"worklist/internal/totest"
)

// newServer is a server with saved lists and a fake gh that logs its calls.
func newServer(t *testing.T) (h http.Handler, calls func() string, rev *review.Review) {
	t.Helper()
	bin := t.TempDir()
	file := filepath.Join(bin, "calls")
	os.WriteFile(filepath.Join(bin, "gh"), []byte(`#!/bin/sh
echo "$*" >> '`+file+`'
case "$*" in
  *headRefOid*) echo sha;;
  *reviews*) cat >> '`+file+`'; echo '{"html_url": "https://github.com/x"}';;
  *) echo "gh: offline" >&2; exit 1;;
esac
`), 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	d := db.MustOpen(filepath.Join(t.TempDir(), "t.db"))
	t.Cleanup(func() { d.Close() })
	now := time.Now()
	type saved struct {
		At  time.Time
		PRs any
	}
	pr := func(n int, author, title string) github.PR {
		return github.PR{Repo: "acme/shop", Number: n, Author: author, Title: title, URL: "https://github.com/acme/shop/pull/1", CreatedAt: now, UpdatedAt: now}
	}
	db.NewTable[saved](d, "lists").Put("reviews me  ", &saved{now, []github.PR{pr(1, "ann", "<script>alert(1)</script> title")}})
	db.NewTable[saved](d, "lists").Put("mine me  ", &saved{now, []github.MyPR{{PR: pr(2, "me", "My change"), MergeState: "DIRTY"}}})
	rev = &review.Review{HeadSHA: "sha", Author: "ann", Verdict: "comment", Comments: []review.Comment{
		{Subject: "zero", Body: "body zero", File: "a.go", Line: 3}, {Subject: "one", Body: "body one"}, {Subject: "two", Body: "body two", PostedURL: "https://github.com/p"}}}
	reviews := db.NewTable[review.Review](d, "reviews")
	reviews.Put("acme/shop#1", rev)
	reviews.Put("acme/shop#2", &review.Review{HeadSHA: "sha", Author: "me"})

	reviewer := review.NewReviewer(review.Options{}, d)
	s := &Server{Code: "SECRET", Ctx: t.Context(), Me: "me", Reviewer: reviewer, Hidden: queue.NewHidden(d), ToTest: &totest.List{},
		PRs: &prlist.List{Me: "me", Reviewer: reviewer}, Mine: &prlist.Mine{Me: "me", Reviewer: reviewer}}
	if !s.PRs.Restore(d) || !s.Mine.Restore(d) {
		t.Fatal("the lists weren't restored")
	}
	s.tried = now // no refresh
	return s.Handler(), func() string { b, _ := os.ReadFile(file); return string(b) }, rev
}

func do(h http.Handler, method, target, code string, form url.Values, header ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if code != "" {
		r.AddCookie(&http.Cookie{Name: cookie, Value: code})
	}
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Set(header[i], header[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestLogin(t *testing.T) {
	h, calls, _ := newServer(t)
	for _, path := range []string{"/", "/reviews", "/mine", "/test", "/pr/acme/shop/1", "/pr/acme/shop/1/diff", "/mine/acme/shop/2", "/report/acme/shop/1"} {
		for _, code := range []string{"", "WRONG"} {
			if w := do(h, "GET", path, code, nil); w.Code != 303 || w.Header().Get("Location") != "/login" {
				t.Errorf("%s with code %q: %d", path, code, w.Code)
			}
		}
	}
	do(h, "POST", "/pr/acme/shop/1/submit", "", url.Values{"event": {"APPROVE"}})
	if w := do(h, "POST", "/pr/acme/shop/1/submit", "SECRET", url.Values{"event": {"APPROVE"}}, "Sec-Fetch-Site", "cross-site"); w.Code != 403 {
		t.Errorf("a post from another site: %d", w.Code)
	}
	if calls() != "" {
		t.Errorf("GitHub was called: %s", calls())
	}
	if w := do(h, "POST", "/login", "", url.Values{"code": {"nope"}}); w.Code != 401 || w.Header().Get("Set-Cookie") != "" {
		t.Errorf("a wrong code: %d", w.Code)
	}
	w := do(h, "POST", "/login", "", url.Values{"code": {" secret "}}, "X-Forwarded-Proto", "https")
	if c := w.Header().Get("Set-Cookie"); w.Code != 303 || !strings.Contains(c, "HttpOnly") || !strings.Contains(c, "Secure") {
		t.Errorf("login: %d %s", w.Code, c)
	}
	for _, path := range []string{"/login", "/sw.js", "/static/app.js", "/static/app.webmanifest", "/static/icon-180.png"} {
		if w := do(h, "GET", path, "", nil); w.Code != 200 {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
}

func TestPages(t *testing.T) {
	h, _, _ := newServer(t)
	for path, want := range map[string]string{
		"/": "merge conflicts", "/reviews": "&lt;script&gt;alert(1)", "/mine": "My change", "/test": "Set test-board",
		"/pr/acme/shop/1": "Submit on GitHub", "/pr/acme/shop/2": "This is your own PR", "/mine/acme/shop/2": "merge conflicts",
	} {
		w := do(h, "GET", path, "SECRET", nil)
		if body := w.Body.String(); w.Code != 200 || !strings.Contains(body, want) || strings.Contains(body, "<script>alert") || !strings.HasSuffix(body, "</html>") {
			t.Errorf("%s: %d, want %q in:\n%s", path, w.Code, want, body)
		}
	}
	for path, want := range map[string]int{"/pr/acme/shop/x": 404, "/mine/acme/shop/9": 404, "/report/acme/shop/1": 404, "/nope": 404} {
		if w := do(h, "GET", path, "SECRET", nil); w.Code != want {
			t.Errorf("%s: %d, want %d", path, w.Code, want)
		}
	}
}

func TestSubmit(t *testing.T) {
	h, calls, rev := newServer(t)
	form := func(kv ...string) url.Values {
		f := url.Values{"print": {fingerprint(rev)}, "event": {"COMMENT"}, "body0": {"edited zero"}, "body1": {"body one"}}
		for i := 0; i < len(kv); i += 2 {
			f.Set(kv[i], kv[i+1])
		}
		return f
	}
	submitted := func() bool { return strings.Contains(calls(), "reviews") }

	if w := do(h, "POST", "/pr/acme/shop/1/submit", "SECRET", form("print", "old")); w.Code != 409 || submitted() {
		t.Errorf("the form of another review: %d", w.Code)
	}
	if w := do(h, "POST", "/pr/acme/shop/2/submit", "SECRET", form()); w.Code != 403 || submitted() {
		t.Errorf("your own PR: %d", w.Code)
	}
	w := do(h, "POST", "/pr/acme/shop/1/submit", "SECRET", form("event", "NOPE", "pick0", "on", "summary", "typed"))
	if body := w.Body.String(); w.Code != 502 || submitted() || !strings.Contains(body, "edited zero") || !strings.Contains(body, "typed") {
		t.Errorf("what was typed should stay: %d %s", w.Code, body)
	}
	w = do(h, "POST", "/pr/acme/shop/1/submit", "SECRET", form("pick0", "on", "pick2", "on", "body2", "again"))
	if w.Code != 303 || !strings.Contains(w.Header().Get("Location"), "done=submitted") {
		t.Errorf("submit: %d %s", w.Code, w.Body)
	}
	if got := calls(); !strings.Contains(got, "edited zero") || strings.Contains(got, "body one") || strings.Contains(got, "again") {
		t.Errorf("only the ticked, unposted comment should go out:\n%s", got)
	}
}

func TestHide(t *testing.T) {
	h, _, _ := newServer(t)
	id := "acme/shop#2 3"
	do(h, "POST", "/hide", "SECRET", url.Values{"id": {id}, "until": {"tomorrow"}})
	if body := do(h, "GET", "/", "SECRET", nil).Body.String(); strings.Contains(body, id) || !strings.Contains(body, "Show 1 hidden") {
		t.Error(body)
	}
	do(h, "POST", "/hide", "SECRET", url.Values{"id": {id}, "until": {""}})
	if body := do(h, "GET", "/", "SECRET", nil).Body.String(); !strings.Contains(body, id) {
		t.Error(body)
	}
}

func TestProse(t *testing.T) {
	for in, want := range map[string]string{
		"a `<b>` **c** <img src=x>": "a <code>&lt;b&gt;</code> <strong>c</strong> ",
		"![issue](http://x) y":      "issue y",
		"x\n```go\na < b\n```\ny":   "x<pre>a &lt; b</pre>y",
		"<script>x</script>":        "&lt;script&gt;x&lt;/script&gt;",
	} {
		if got := string(prose(in)); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestParseDiff(t *testing.T) {
	files := parseDiff("diff --git a/x.go b/x.go\n--- a/x.go\n+++ b/x.go\n@@ -1,2 +4,3 @@ f\n a\n--- gone\n+new\n b\ndiff --git a/y.go b/y.go\n@@ -1 +1 @@\n+z\n", "x.go", 5)
	if len(files) != 2 || files[0].Added != 1 || files[0].Cut != 1 || !files[0].Open || files[1].Open {
		t.Fatalf("%+v", files)
	}
	for _, l := range files[0].Lines {
		if l.At != (l.Text == "+new") {
			t.Errorf("%+v", l)
		}
	}
}

func TestLoadCode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "code")
	a, err := LoadCode(path)
	b, _ := LoadCode(path)
	if err != nil || len(a) < 20 || a != b {
		t.Errorf("%q %q %v", a, b, err)
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Error(st.Mode())
	}
}
