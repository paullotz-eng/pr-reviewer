package github

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeGH puts a gh in PATH that logs its calls and runs body, and returns the calls.
func fakeGH(t *testing.T, body string) func() string {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte("#!/bin/sh\necho \"$*\" >> '"+log+"'\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	reset := func() {
		limits.Lock()
		clear(limits.until)
		limits.Unlock()
	}
	reset()
	t.Cleanup(reset)
	return func() string { b, _ := os.ReadFile(log); return string(b) }
}

// Once GraphQL is used up it isn't asked again, but REST still is.
func TestRateLimit(t *testing.T) {
	reset := time.Now().Add(time.Hour).Unix()
	calls := fakeGH(t, fmt.Sprintf(`case "$*" in
  "api rate_limit") echo '{"resources": {"graphql": {"remaining": 0, "reset": %d}, "core": {"remaining": 9, "reset": %d}}}';;
  "api user"*) echo me;;
  "project"*) echo "unknown owner type" >&2; exit 1;;
  *) echo "gh: API rate limit already exceeded for user ID 1." >&2; exit 1;;
esac`, reset, reset))
	ctx := context.Background()
	if !LimitedUntil().IsZero() {
		t.Fatal("limited before the first call")
	}
	// The first error is the one gh project hides the limit behind.
	_, err := BoardIssues(ctx, "acme", 1, "To do")
	var l Limited
	if !errors.As(err, &l) || l.Until.Unix() != reset {
		t.Fatalf("err = %v", err)
	}
	if LimitedUntil().Unix() != reset {
		t.Errorf("limited until %s", LimitedUntil())
	}
	before := calls()
	if _, err := MyOpenPRs(ctx, "", "acme"); !errors.As(err, &l) {
		t.Errorf("err = %v", err)
	}
	if calls() != before {
		t.Errorf("asked again:\n%s", calls())
	}
	if me, err := CurrentUser(ctx); me != "me" || err != nil {
		t.Errorf("REST has requests left: %q, %v", me, err)
	}
}

func TestRateLimitElse(t *testing.T) {
	calls := fakeGH(t, `case "$*" in
  "api rate_limit") echo '{"resources": {"graphql": {"remaining": 9, "reset": 1}}}';;
  "project"*) echo "unknown owner type" >&2; exit 1;;
  *) echo "You have exceeded a secondary rate limit" >&2; exit 1;;
esac`)
	ctx := context.Background()
	var l Limited
	if _, err := BoardIssues(ctx, "typo", 1, "To do"); err == nil || errors.As(err, &l) {
		t.Errorf("a wrong owner is no rate limit: %v", err)
	}
	if _, err := MyOpenPRs(ctx, "", "acme"); !errors.As(err, &l) || time.Until(l.Until) > secondaryPause {
		t.Errorf("a burst pauses for a while: %v\n%s", err, calls())
	}
}

func TestAPIOf(t *testing.T) {
	for args, want := range map[string]string{
		"api graphql --input -": "graphql", "api -X GET search/issues -f q=x": "search",
		"api user -q .login": "core", "run rerun 1": "core", "pr view 1": "graphql",
	} {
		if got := apiOf(strings.Fields(args)); got != want {
			t.Errorf("%s: %s, want %s", args, got, want)
		}
	}
}

// Many PRs of one repo ask for its CODEOWNERS at once: it is loaded once.
func TestCachedValueOnce(t *testing.T) {
	var loads atomic.Int32
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			v, err := cachedValue("test once", func() (int, error) {
				if loads.Add(1) == 1 {
					return 0, errors.New("offline") // not kept
				}
				time.Sleep(10 * time.Millisecond)
				return 7, nil
			})
			if err == nil && v != 7 {
				t.Errorf("v = %d", v)
			}
		})
	}
	wg.Wait()
	if n := loads.Load(); n != 2 {
		t.Errorf("loaded %d times, want a failure and a success", n)
	}
}

// More than a page of a search's results takes several.
func TestSearchPages(t *testing.T) {
	page := `{"number": 1, "repository_url": "https://api.github.com/repos/a/b"}` + strings.Repeat(`, {"number": 1}`, 99)
	calls := fakeGH(t, `case "$*" in
  *page=1) echo '{"items": [`+page+`]}';;
  *page=2) echo '{"items": [{"number": 2}]}';;
esac`)
	prs, err := ListPRs(context.Background(), "", "acme", "", 150)
	if err != nil || len(prs) != 101 || prs[0].Key() != "a/b#1" {
		t.Errorf("%d PRs, %v\n%s", len(prs), err, calls())
	}
	if c := calls(); strings.Count(c, "\n") != 2 || !strings.Contains(c, "review-requested:@me") {
		t.Errorf("calls:\n%s", c)
	}
}
