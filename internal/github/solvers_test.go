package github

import (
	"slices"
	"testing"
)

func TestParseSolvers(t *testing.T) {
	issues := []Issue{{Number: 12}, {Number: 13}}
	err := parseSolvers([]byte(`{"i0": {"issue": {
		"closedByPullRequestsReferences": {"nodes": [
			{"title": "a", "state": "MERGED", "author": {"login": "ann"}},
			{"title": "b", "state": "CLOSED", "author": {"login": "gave-up"}},
			{"title": "c", "state": "MERGED", "author": null}]},
		"timelineItems": {"nodes": [
			{"source": {"title": "#12: part 2", "state": "OPEN", "author": {"login": "bob"}}},
			{"source": {"title": "#123: other", "state": "MERGED", "author": {"login": "cy"}}},
			{"source": {"title": "after #1", "state": "MERGED", "author": {"login": "di"}}},
			{"source": {}}]}}}, "i1": null}`), issues)
	if err != nil {
		t.Fatal(err)
	}
	if got := issues[0].Solvers; !slices.Equal(got, []string{"ann", "bob"}) {
		t.Errorf("solvers: %v", got)
	}
	if issues[1].Solvers != nil {
		t.Error("nothing is known about the second")
	}
}
