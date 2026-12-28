package web

import (
	"context"
	"strings"
	"testing"
	"time"

	"pr-reviewer/internal/github"
	"pr-reviewer/internal/prlist"
)

func TestMergeRequirements(t *testing.T) {
	s := newTestServer(t)
	now := time.Now()
	s.Mine.Seed([]github.MyPR{
		{PR: github.PR{Repo: "acme/shop", Number: 1, Title: "One", Author: "me", UpdatedAt: now}},
		{PR: github.PR{Repo: "acme/shop", Number: 2, Title: "Two", Author: "me", UpdatedAt: now}},
	})
	rule := github.Rule{Source: `ruleset "main"`, Approvals: 2, CodeOwners: true, ThreadsResolved: true}
	statuses := map[int]github.MergeStatus{
		1: {Base: "main", Decision: "REVIEW_REQUIRED", State: "BLOCKED", Rule: rule, Approvals: []string{"ann"}, Unresolved: 3,
			Requested: []string{"bob"},
			Owners: []github.OwnerGroup{
				{Pattern: "shared/", Owners: []string{"@acme/web", "@acme/api"}, Files: []string{"shared/a.ts"}, ApprovedBy: "ann"},
				{Pattern: "billing/", Owners: []string{"@acme/finance"}, Files: []string{"billing/<b>.ts"}},
			}},
		2: {Base: "main", Decision: "APPROVED", Rule: rule, Approvals: []string{"ann", "cat"}},
	}
	loads := 0
	s.Mine.LoadMerge = func(_ context.Context, _ string, n int) (github.MergeStatus, error) {
		loads++
		return statuses[n], nil
	}

	contains(t, "list", get(t, s, "GET", "/mine/prs", nil),
		"needs finance, 3 unresolved threads", "reviews ✓")
	get(t, s, "GET", "/mine/prs", nil)
	if loads != 2 {
		t.Errorf("loaded %d merge statuses, want 2: unchanged PRs come from the cache", loads)
	}

	contains(t, "PR page", get(t, s, "GET", "/pr/acme/shop/1", nil), `hx-get="/pr/acme/shop/1/merge"`)
	contains(t, "merge section", get(t, s, "GET", "/pr/acme/shop/1/merge", nil),
		"Still needed: <b>finance</b>, <b>3 unresolved threads</b>",
		"1 of 2 approvals: @ann", "3 unresolved threads: all must be resolved",
		"1 of 2 lines still need an approval", "needs one of", "✓ @ann",
		"billing/&lt;b&gt;.ts", "Also asked, not required: bob", "into main", `ruleset &#34;main&#34;`, "is blocked")
	contains(t, "done", get(t, s, "GET", "/pr/acme/shop/2/merge", nil), "All required reviews are in.", "2 of 2 approvals")
}

func TestNeeds(t *testing.T) {
	rule := github.Rule{Source: "r", Approvals: 2, CodeOwners: true}
	cases := []struct {
		m    github.MergeStatus
		want string
	}{
		{github.MergeStatus{Rule: rule}, "2 approvals"},
		{github.MergeStatus{Rule: rule, Approvals: []string{"a"}}, "1 approval"},
		{github.MergeStatus{Rule: rule, Owners: []github.OwnerGroup{{Owners: []string{"@o/x"}}}}, "x, 1 more approval"},
		{github.MergeStatus{Rule: rule, Approvals: []string{"a", "b"}, Changes: []string{"c"}}, "changes requested by @c"},
		{github.MergeStatus{Rule: rule, Approvals: []string{"a", "b"}}, ""},
	}
	for _, c := range cases {
		if got := strings.Join(prlist.Needs(c.m), ", "); got != c.want {
			t.Errorf("needs(%+v) = %q, want %q", c.m, got, c.want)
		}
	}
}

// Stacked on a branch without a readable rule: GitHub's decision counts, and
// code owners are only shown.
func TestMergeWithoutRule(t *testing.T) {
	m := github.MergeStatus{Base: "feature", Decision: "APPROVED", Owners: []github.OwnerGroup{{Owners: []string{"@o/x"}, Files: []string{"a"}}}}
	if got := prlist.Needs(m); len(got) != 0 || !m.ReviewsDone() {
		t.Errorf("approved, no rule: needs %v", got)
	}
	m.Decision = "REVIEW_REQUIRED"
	if got := strings.Join(prlist.Needs(m), ", "); got != "a review" || m.ReviewsDone() {
		t.Errorf("review required, no rule: needs %q", got)
	}
}
