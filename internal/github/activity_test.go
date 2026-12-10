package github

import (
	"fmt"
	"os"
	"slices"
	"testing"
	"time"
)

// testdata/events.json is a recorded page of the events API, scrubbed.
func TestParseEvents(t *testing.T) {
	b, err := os.ReadFile("testdata/events.json")
	if err != nil {
		t.Fatal(err)
	}
	acts, n, oldest, err := parseEvents(b)
	if err != nil {
		t.Fatal(err)
	}
	if n != 20 || !oldest.Equal(time.Date(2026, 11, 30, 8, 57, 45, 0, time.UTC)) {
		t.Errorf("n = %d, oldest = %s", n, oldest)
	}
	var got []string
	for _, a := range acts {
		got = append(got, fmt.Sprintf("%s #%d %s %q", a.Action, a.Number, a.Branch, a.Detail))
	}
	want := []string{
		`reviewed #100  ""`, // a review that was dismissed later still counts
		`commented #101  "suggestion(non-blocking): Rename ` + "`foo` to `bar`" + `"`,
		`pushed #0 feature-3 ""`,
		`commented #102  "suggestion(non-blocking): Rename ` + "`foo` to `bar`" + `"`,
		`approved #103  ""`,
		`reviewed #101  ""`,
		`pushed #0 feature-3 ""`,
		`pushed #0 feature-1 ""`,
		`created branch #0 feature-1 ""`,
		`opened #100  ""`,
		`commented #105  "Update"`,
		`commented #105  "Update"`,
		`closed #106  ""`,
		`merged #107  ""`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("activities:\n%q\nwant:\n%q", got, want)
	}
	if a := acts[len(acts)-1]; !a.IsPR || a.URL != "https://github.com/acme/shop/pull/107" || a.Repo != "acme/shop" {
		t.Errorf("merged PR = %+v", a)
	}
	if a := acts[10]; a.IsPR || a.Title != "Fake issue title 105" {
		t.Errorf("issue comment = %+v", a)
	}
}

// A comment on a PR's conversation comes as an issue comment, marked by issue.pull_request.
func TestParseEventsPRConversation(t *testing.T) {
	page := `[{"type": "IssueCommentEvent", "created_at": "2026-12-01T10:00:00Z", "repo": {"name": "acme/shop"},
		"payload": {"action": "created", "issue": {"number": 7, "title": "Fix cart", "pull_request": {"url": "u"}},
		"comment": {"body": "LGTM", "html_url": "https://github.com/acme/shop/pull/7#issuecomment-1"}}}]`
	acts, _, _, err := parseEvents([]byte(page))
	if err != nil || len(acts) != 1 || !acts[0].IsPR || acts[0].Detail != "LGTM" {
		t.Errorf("acts = %+v, err = %v", acts, err)
	}
}

func TestFirstLine(t *testing.T) {
	cases := map[string]string{
		"[![issue(blocking)](https://img.shields.io/x)](https://pullpo.io/cc) \nSubject here\n\nWhy": "issue(blocking): Subject here",
		"\n\n## Heading\nbody": "Heading",
		"> quoted reply":       "quoted reply",
		"plain ![img](u) text": "plain img text",
	}
	for body, want := range cases {
		if got := firstLine(body); got != want {
			t.Errorf("firstLine(%q) = %q, want %q", body, got, want)
		}
	}
}

func TestInScope(t *testing.T) {
	cases := []struct {
		name, repo, org string
		want            bool
	}{
		{"acme/shop", "", "", true},
		{"acme/shop", "acme/shop", "", true},
		{"acme/api", "acme/shop", "acme", false},
		{"Acme/api", "", "acme", true},
		{"acmeco/api", "", "acme", false},
	}
	for _, c := range cases {
		if got := InScope(c.name, c.repo, c.org); got != c.want {
			t.Errorf("InScope(%q, %q, %q) = %v", c.name, c.repo, c.org, got)
		}
	}
}
