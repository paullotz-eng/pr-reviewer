package github

import (
	"strings"
	"testing"
)

func TestReviews(t *testing.T) {
	prs := []PR{{Repo: "acme/shop", Number: 1, Author: "ann"}, {Repo: "acme/api", Number: 2, Author: "bob"}, {Repo: "acme/api", Number: 3}}
	if q := reviewsQuery(prs); !strings.Contains(q, `p1: repository(owner: "acme", name: "api") { pullRequest(number: 2)`) {
		t.Errorf("query:\n%s", q)
	}
	err := parseReviews([]byte(`{
		"p0": {"pullRequest": {"reviewDecision": null, "reviews": {"nodes": [
			{"state": "COMMENTED", "author": {"__typename": "User", "login": "ann"}},
			{"state": "COMMENTED", "author": {"__typename": "Bot", "login": "linter"}},
			{"state": "PENDING", "author": {"__typename": "User", "login": "me"}},
			{"state": "COMMENTED", "author": null}]}}},
		"p1": {"pullRequest": {"reviewDecision": "APPROVED", "reviews": {"nodes": [
			{"state": "COMMENTED", "author": {"__typename": "User", "login": "cy"}},
			{"state": "APPROVED", "author": {"__typename": "User", "login": "cy"}}]}}},
		"p2": null}`), prs)
	if err != nil {
		t.Fatal(err)
	}
	if r := prs[0].Reviews; r == nil || *r != (Reviews{}) {
		t.Errorf("its author, bots and drafts don't count: %+v", r)
	}
	if r := prs[1].Reviews; r == nil || *r != (Reviews{Count: 1, Approved: true}) {
		t.Errorf("approved: %+v", r)
	}
	if prs[2].Reviews != nil {
		t.Error("nothing is known about the third")
	}
}
