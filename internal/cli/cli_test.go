package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"pr-reviewer/internal/db"
	"pr-reviewer/internal/github"
	"pr-reviewer/internal/prlist"
	"pr-reviewer/internal/queue"
	"pr-reviewer/internal/review"
	"pr-reviewer/internal/totest"
	"pr-reviewer/internal/uitest"
)

func TestRef(t *testing.T) {
	a := App{Repo: "acme/shop"}
	for in, want := range map[string]string{
		"12": "acme/shop#12", "#12": "acme/shop#12", "acme/api#3": "acme/api#3",
		"https://github.com/acme/api/pull/3/files#r1": "acme/api#3", "https://github.com/acme/api/issues/3": "acme/api#3",
		"": "", "x": "", "acme/api": "", "https://example.com/acme/api/pull/3": "",
	} {
		repo, n, err := a.ref(in)
		if got := github.Key(repo, n); want == "" && err == nil || want != "" && got != want {
			t.Errorf("%q: %s, %v", in, got, err)
		}
	}
	if _, _, err := (App{}).ref("12"); err == nil {
		t.Error("a number without a repo")
	}
}

// Nothing goes to GitHub without -yes, wherever the flag is.
func TestCommands(t *testing.T) {
	bin := t.TempDir()
	log := filepath.Join(bin, "calls")
	os.WriteFile(filepath.Join(bin, "gh"), []byte(`#!/bin/sh
echo "$*" >> '`+log+`'
case "$*" in
  *headRefOid*) echo new;;
  *) cat >> '`+log+`'; echo '{"html_url": "https://github.com/x"}';;
esac
`), 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	d := db.MustOpen(filepath.Join(t.TempDir(), "t.db"))
	defer d.Close()
	reviews := db.NewTable[review.Review](d, "reviews")
	reviews.Put("acme/shop#1", &review.Review{HeadSHA: "old", Author: "ann", Comments: []review.Comment{{Body: "zero"}, {Body: "one"}, {Body: "two", PostedURL: "x"}}})
	reviews.Put("acme/shop#2", &review.Review{Author: "me"})
	reviewer := review.NewReviewer(review.Options{}, d)
	a := App{
		Repo: "acme/shop", Reviewer: reviewer, Hidden: queue.NewHidden(d), ToTest: &totest.List{},
		Me: func(context.Context) (string, error) { return "me", nil },
		Lists: func() (*prlist.List, *prlist.Mine) {
			return &prlist.List{Reviewer: reviewer}, &prlist.Mine{Reviewer: reviewer}
		},
	}
	run := func(want int, args ...string) string {
		t.Helper()
		var out bytes.Buffer
		if code := a.Run(t.Context(), args, &out); code != want {
			t.Errorf("%v: exit code %d, want %d: %s", args, code, want, out.String())
		}
		if !json.Valid(out.Bytes()) {
			t.Errorf("%v printed no JSON: %s", args, out.String())
		}
		return out.String()
	}
	calls := func() string { b, _ := os.ReadFile(log); return string(b) }

	if out := run(0, "review", "1"); !strings.Contains(out, `"outdated": true`) {
		t.Error(out)
	}
	if out := run(0, "submit", "1", "-event", "comment"); !strings.Contains(out, `"done": false`) || !strings.Contains(out, "one") || strings.Contains(out, "two") {
		t.Error(out)
	}
	run(1, "submit", "1", "-event", "nope", "-yes")
	run(1, "submit", "1", "-event", "comment", "-comments", "2", "-yes") // posted already
	run(1, "submit", "1", "-event", "comment", "-comments", "7", "-yes")
	run(1, "submit", "2", "-event", "approve", "-yes") // your own
	if strings.Contains(calls(), "reviews") {
		t.Fatalf("something was submitted:\n%s", calls())
	}
	if out := run(0, "submit", "-yes", "1", "-event", "comment", "-comments", "1"); !strings.Contains(out, "https://github.com/x") {
		t.Error(out)
	}
	if got := calls(); !strings.Contains(got, `"one`) || strings.Contains(got, `"zero`) {
		t.Errorf("only comment 1 should go out:\n%s", got)
	}

	for _, args := range [][]string{{"nope"}, {"review"}, {"review", "1", "2"}, {"review", "3"}, {"test", "1"}, {"post", "1"}, {"report", "1"}, {"stop"}, {"queue", "-nope"}} {
		if out := run(1, args...); !strings.Contains(out, `"error"`) {
			t.Errorf("%v: %s", args, out)
		}
	}
	if out := run(0, "status"); !strings.Contains(out, `"testing": null`) {
		t.Error(out)
	}
}

func TestPost(t *testing.T) {
	d := db.MustOpen(filepath.Join(t.TempDir(), "t.db"))
	defer d.Close()
	dir := t.TempDir()
	db.NewTable[uitest.Result](d, "uitests").Put("acme/shop#9", &uitest.Result{Finished: time.Now(), Output: dir,
		Checks: []uitest.Check{{Check: "c", Result: "pass"}}, Comment: &uitest.IssueComment{Intro: "Tested."}})
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, ".git/objects"), 0o755); err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(repo, ".git/refs"), 0o755)
	os.WriteFile(filepath.Join(repo, ".git/HEAD"), []byte("ref: refs/heads/main\n"), 0o644)
	os.WriteFile(filepath.Join(repo, ".git/config"), []byte("[remote \"origin\"]\n\turl = git@github.com:acme/shop.git\n"), 0o644)
	tester, err := uitest.New(t.Context(), uitest.Options{Dir: repo}, d, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a := App{Repo: tester.Repo(), Tester: tester, ToTest: &totest.List{Tester: tester, Board: &totest.Board{Tested: "Deploy"}}}
	var out bytes.Buffer
	if code := a.Run(t.Context(), []string{"post", "9", "-move"}, &out); code != 0 || !strings.Contains(out.String(), `"moveTo": "Deploy"`) || !strings.Contains(out.String(), "Tested.") {
		t.Errorf("%d %s", code, out.String())
	}
	out.Reset()
	if code := a.Run(t.Context(), []string{"report", "9"}, &out); code != 0 || !strings.Contains(out.String(), "report.html") {
		t.Errorf("%d %s", code, out.String())
	}
}
