package prlist

import (
	"testing"

	"pr-reviewer/internal/github"
)

func TestReady(t *testing.T) {
	rule := github.Rule{Source: "r", Approvals: 1}
	approved := &github.MergeStatus{Rule: rule, Approvals: []string{"ann"}}
	open := &github.MergeStatus{Rule: rule}
	cases := []struct {
		name, state, checks string
		draft               bool
		m                   *github.MergeStatus
		ok                  bool
		text, kind          string
	}{
		{"clean", "CLEAN", "SUCCESS", false, approved, true, "✓ ready to merge", "good"},
		{"clean, merge status not loaded", "CLEAN", "SUCCESS", false, nil, true, "✓ ready to merge", "good"},
		{"optional check failing", "UNSTABLE", "FAILURE", false, approved, true, "✓ ready to merge · optional checks failing", "good"},
		{"rule GitHub doesn't enforce", "CLEAN", "SUCCESS", false, open, false, "GitHub would merge it, but: needs 1 approval", "warn"},
		{"waiting for review", "BLOCKED", "SUCCESS", false, open, false, "needs 1 approval", "warn"},
		{"approved, check running", "BLOCKED", "PENDING", false, approved, false, "checks running", "warn"},
		{"approved, check failed", "BLOCKED", "FAILURE", false, approved, false, "checks failing", "blocking"},
		{"approved, still blocked", "BLOCKED", "SUCCESS", false, approved, false, "blocked by a rule this app can't read", "warn"},
		{"conflicts", "DIRTY", "SUCCESS", false, approved, false, "merge conflicts", "blocking"},
		{"behind", "BEHIND", "SUCCESS", false, approved, false, "behind its base branch, update it", "warn"},
		{"draft", "DRAFT", "SUCCESS", true, approved, false, "draft", ""},
		{"not known yet", "UNKNOWN", "SUCCESS", false, approved, false, "reviews ✓ · GitHub is checking if it can merge", ""},
	}
	for _, c := range cases {
		pr := github.MyPR{PR: github.PR{IsDraft: c.draft}, MergeState: c.state, Checks: c.checks}
		if got, want := Ready(pr, c.m), (Readiness{c.ok, c.text, c.kind}); got != want {
			t.Errorf("%s: got %+v, want %+v", c.name, got, want)
		}
	}
}
