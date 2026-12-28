package github

import "testing"

func TestParseBoardItems(t *testing.T) {
	out := []byte(`{"items": [
		{"status": "Ready 2 Test", "assignees": ["ana"], "content": {"type": "Issue", "number": 7, "title": "Rules", "url": "u", "repository": "acme/shop"}},
		{"status": "Ready 2 Test", "content": {"type": "PullRequest", "number": 8, "repository": "acme/shop"}},
		{"status": "In Progress", "content": {"type": "Issue", "number": 9, "repository": "acme/shop"}}
	], "totalCount": 3}`)
	issues, err := parseBoardItems(out, []string{"ready 2 test", "In Test"})
	if err != nil {
		t.Fatal(err)
	}
	if len(issues) != 1 || issues[0].Key() != "acme/shop#7" || issues[0].Assignees[0] != "ana" {
		t.Errorf("got %+v", issues)
	}
}
