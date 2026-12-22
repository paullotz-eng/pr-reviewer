package uitest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pr-reviewer/internal/github"
)

func TestCheckPRs(t *testing.T) {
	merge := func(sha string) *struct {
		Oid string `json:"oid"`
	} {
		return &struct {
			Oid string `json:"oid"`
		}{sha}
	}
	prs := []github.IssuePR{
		{Number: 1, State: "MERGED", BaseRefName: "master", MergeCommit: merge("in")},
		{Number: 2, State: "MERGED", BaseRefName: "feature", MergeCommit: merge("x")},
		{Number: 3, State: "OPEN", BaseRefName: "master", HeadRefOid: "in"},
		{Number: 4, State: "OPEN", BaseRefName: "master", HeadRefOid: "x"},
		{Number: 5, State: "CLOSED", BaseRefName: "master"},
	}
	has := func(sha string) bool { return sha == "in" }

	got, blocked := checkPRs(prs, "master", "/code", has)
	if blocked != "" {
		t.Errorf("blocked: %s", blocked)
	}
	want := []bool{true, true, true, false, false}
	for i, p := range got {
		if p.Has != want[i] {
			t.Errorf("#%d: has %v, want %v (%s)", p.Number, p.Has, want[i], p.Status)
		}
	}

	prs = append(prs, github.IssuePR{Number: 6, State: "MERGED", BaseRefName: "master", MergeCommit: merge("x")})
	if _, blocked = checkPRs(prs, "master", "/code", has); !strings.Contains(blocked, "#6") || !strings.Contains(blocked, "pull master") {
		t.Errorf("a missing merge should block, got %q", blocked)
	}
}

func TestFindChange(t *testing.T) {
	team := t.TempDir()
	write := func(dir, proposal string) {
		path := filepath.Join(team, "openspec", "changes", dir)
		os.MkdirAll(path, 0o700)
		os.WriteFile(filepath.Join(path, "proposal.md"), []byte(proposal), 0o600)
	}
	write("archive/2026-12-01-100-old", "Ticket: [x](https://github.com/acme/shop/issues/100)")
	write("1000-other", "Ticket: [x](https://github.com/acme/shop/issues/1000)")
	write("101-new", "Ticket: [x](https://github.com/acme/shop/issues/101)")

	for n, want := range map[int]string{100: "archive/2026-12-01-100-old", 101: "101-new", 1000: "1000-other", 10: ""} {
		got := findChange(team, n)
		if want != "" {
			want = filepath.Join(team, "openspec", "changes", want)
		}
		if got != want {
			t.Errorf("findChange(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestIssueSchema(t *testing.T) {
	var s struct {
		Required   []string
		Properties struct {
			Comment *struct{}
			Checks  struct{ Items struct{ Required []string } }
		}
	}
	if err := json.Unmarshal([]byte(issueSchema), &s); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(s.Required, ","), "comment") || s.Properties.Comment == nil ||
		s.Properties.Checks.Items.Required[0] != "ac" {
		t.Errorf("issue schema lacks comment or ac:\n%s", issueSchema)
	}
}
