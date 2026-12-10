package github

import (
	"os"
	"testing"
)

// testdata/threads.json is a recorded reviewThreads response, scrubbed.
func TestParseThreads(t *testing.T) {
	b, err := os.ReadFile("testdata/threads.json")
	if err != nil {
		t.Fatal(err)
	}
	threads, err := parseThreads(b)
	if err != nil {
		t.Fatal(err)
	}
	if len(threads) != 3 {
		t.Fatalf("got %d threads", len(threads))
	}
	outdated, current, resolved := threads[0], threads[1], threads[2]
	if !outdated.Outdated || outdated.Line != 34 || outdated.Path != "src/cart.ts" || outdated.ID != "PRRT_fake0" {
		t.Errorf("outdated thread should fall back to its original line: %+v", outdated)
	}
	if current.Line != 28 || len(current.Comments) != 3 || current.Comments[0].Author != "ghost" {
		t.Errorf("current thread = %+v", current)
	}
	c := outdated.Comments[0]
	if c.Author != "ann" || c.ID != "PRRC_fake0_0" || c.DiffHunk == "" || c.CreatedAt.IsZero() ||
		c.URL != "https://github.com/acme/shop/pull/7#discussion_r1000" {
		t.Errorf("comment = %+v", c)
	}
	if !resolved.Resolved || outdated.Resolved {
		t.Error("resolved flags are wrong")
	}
}

// testdata/my-prs.json is a recorded search for your open PRs, scrubbed.
func TestParseMyPRs(t *testing.T) {
	b, err := os.ReadFile("testdata/my-prs.json")
	if err != nil {
		t.Fatal(err)
	}
	prs, err := parseMyPRs(b)
	if err != nil {
		t.Fatal(err)
	}
	if len(prs) != 4 {
		t.Fatalf("got %d PRs, want 4 (issues are skipped)", len(prs))
	}
	first := prs[0]
	if first.Key() != "acme/shop#200" || first.Author != "octo-me" || first.ReviewDecision != "APPROVED" ||
		first.Threads != 6 || first.Unresolved != 1 || first.HeadRef != "feature-1" || first.State != "OPEN" {
		t.Errorf("first = %+v", first)
	}
	if prs[1].ReviewRequests != 5 || !prs[2].IsDraft || !prs[2].MergedAt.IsZero() {
		t.Errorf("prs = %+v", prs)
	}
}
