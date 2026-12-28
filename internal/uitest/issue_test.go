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
			Comment *struct{ Required []string }
			Checks  struct {
				Items struct {
					Required   []string
					Properties struct {
						Screenshots struct{ Items struct{ Required []string } }
					}
				}
			}
		}
	}
	if err := json.Unmarshal([]byte(issueSchema), &s); err != nil {
		t.Fatal(err)
	}
	if s.Properties.Comment == nil || s.Properties.Checks.Items.Required[0] != "ac" ||
		strings.Join(s.Properties.Checks.Items.Properties.Screenshots.Items.Required, ",") != "file,verify" {
		t.Errorf("issue schema lacks the comment, ac or screenshot texts:\n%s", issueSchema)
	}
}

// Old reports and PR tests give screenshots as bare paths.
func TestShotFromPath(t *testing.T) {
	var c Check
	if err := json.Unmarshal([]byte(`{"screenshots": ["/out/a.png", {"file": "b.png", "verify": "v"}]}`), &c); err != nil {
		t.Fatal(err)
	}
	if c.Screenshots[0].File != "/out/a.png" || c.Screenshots[1].Verify != "v" {
		t.Errorf("got %+v", c.Screenshots)
	}
}

// Without screenshot verdicts, the comment keeps Claude's results; a table
// cell can't break the table.
func TestTickACs(t *testing.T) {
	r := &Result{
		Checks: []Check{{AC: "AC-3.1", Screenshots: []Shot{{File: "a.png", Verdict: "rejected"}}}},
		Comment: &IssueComment{ACs: []ACResult{
			{AC: "AC-1.1", Result: "pass"}, {AC: "AC-1.2", Result: "pass"},
			{AC: "AC-2.1", Result: "pass"}, // AC-2.2 has no row
			{AC: "AC-3.1", Result: "pass"}, // rejected by hand
			{AC: "AC-4", Result: "pass"},
			{AC: "AC-5", Result: "pass"}, {AC: "AC-5.1", Result: "not_run"},
			{AC: "AC-10", Result: "pass"},
		}},
	}
	body := "See AC-2.\r\n- [ ] **AC-1** one\r\n  - **AC-1.1 ✅ a**\r\n  - **AC-1.2 ❌ b** as in AC-2.2\r\n" +
		"- [ ] **AC-2** two\n  - **AC-2.1 ✅ a**\n  - **AC-2.2 ✅ b**\n- [ ] **AC-3** three\n  - **AC-3.1 ✅ a**\n" +
		"- [ ] AC-4 four\n- [ ] **AC-5** five\n- [x] **AC-6** six\n- [ ] **AC-7** (removed)\n- [ ] **AC-10** ten\n- [ ] no AC\n"
	want := body
	for _, ac := range []string{"**AC-1** one", "AC-4 four", "**AC-10** ten"} {
		want = strings.Replace(want, "[ ] "+ac, "[x] "+ac, 1)
	}
	if got := r.TickACs(body); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestPassed(t *testing.T) {
	result := func(ac, verdict string, missing ...string) *Result {
		return &Result{
			Checks:  []Check{{AC: "AC-1", Screenshots: []Shot{{File: "a.png", Verdict: verdict}}}},
			Comment: &IssueComment{ACs: []ACResult{{AC: "AC-1", Result: ac}}, Missing: missing},
		}
	}
	for name, c := range map[string]struct {
		r    *Result
		want bool
	}{
		"pass":             {result("pass", ""), true},
		"fail":             {result("fail", ""), false},
		"not run":          {result("not_run", ""), false},
		"fail, approved":   {result("fail", "approved"), true},
		"pass, rejected":   {result("pass", "rejected"), false},
		"something absent": {result("pass", "approved", "#2 isn't merged"), false},
		"no comment":       {&Result{}, false},
	} {
		if got := c.r.Passed(); got != c.want {
			t.Errorf("%s: got %v", name, got)
		}
	}
}

func TestMarkdownWithoutVerdicts(t *testing.T) {
	r := &Result{Comment: &IssueComment{Intro: "Tested.", ACs: []ACResult{
		{AC: "AC-1", Title: "a | b", Result: "not_run", Value: "needs a\nterminal"},
	}}}
	md := r.Markdown()
	if !strings.Contains(md, "| AC-1 a \\| b | not run: needs a terminal |") || strings.Contains(md, "checked by hand") ||
		strings.Contains(md, "### Missing") {
		t.Errorf("got:\n%s", md)
	}
}
