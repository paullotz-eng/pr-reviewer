package github

import "testing"

func TestParseApproved(t *testing.T) {
	node := func(n, reviews string) string {
		return `{"number": ` + n + `, "headRefOid": "new", "repository": {"nameWithOwner": "acme/shop"}, "reviews": {"nodes": [` + reviews + `]}}`
	}
	prs, err := parseApproved([]byte(`{"search": {"nodes": [` +
		node("1", `{"state": "APPROVED", "submittedAt": "2026-12-01T10:00:00Z", "commit": {"oid": "new"}}`) + "," +
		node("2", `{"state": "APPROVED", "commit": {"oid": "old"}}`) + "," +
		node("3", `{"state": "DISMISSED", "commit": {"oid": "old"}}`) + "," +
		node("4", `{"state": "CHANGES_REQUESTED", "commit": {"oid": "new"}}`) + "," +
		node("5", ``) + `]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(prs) != 3 {
		t.Fatalf("got %d PRs, want 3 (only approved or dismissed): %+v", len(prs), prs)
	}
	if p := prs[0]; p.Key() != "acme/shop#1" || p.At.IsZero() || p.Dismissed || p.NewCommits {
		t.Errorf("approved = %+v", p)
	}
	if p := prs[1]; p.Dismissed || !p.NewCommits {
		t.Errorf("pushed since = %+v", p)
	}
	if p := prs[2]; !p.Dismissed || p.NewCommits {
		t.Errorf("dismissed = %+v", p)
	}
}
