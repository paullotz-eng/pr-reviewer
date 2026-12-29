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

	got, branch, blocked := checkPRs(prs, "master", "/code", has)
	if blocked != "" || branch != 4 {
		t.Errorf("branch %d, blocked: %s", branch, blocked)
	}
	want := []bool{true, true, true, false, false}
	for i, p := range got {
		if p.Has != want[i] {
			t.Errorf("#%d: has %v, want %v (%s)", p.Number, p.Has, want[i], p.Status)
		}
	}

	// With only open PRs that aren't checked out, every check would be "not run".
	if _, branch, blocked = checkPRs(prs[3:], "master", "/code", has); branch != 4 || !strings.Contains(blocked, "b checks out #4") {
		t.Errorf("nothing to test: branch %d, blocked %q", branch, blocked)
	}

	prs = append(prs, github.IssuePR{Number: 6, State: "MERGED", BaseRefName: "master", MergeCommit: merge("x")})
	if _, branch, blocked = checkPRs(prs, "master", "/code", has); branch != 0 || !strings.Contains(blocked, "#6") || !strings.Contains(blocked, "pull master") {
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

// comment is a test's comment with these AC rows.
func comment(missing []string, acs ...ACResult) string {
	return (&Result{Comment: &IssueComment{Intro: "Tested.", ACs: acs, Missing: missing}}).Markdown()
}

func TestTickACs(t *testing.T) {
	text := comment(nil,
		ACResult{AC: "AC-1.1", Title: "a | see AC-7", Result: "pass", Value: "x | y"}, ACResult{AC: "AC-1.2", Result: "pass"},
		ACResult{AC: "AC-2.1", Result: "pass"}, // AC-2.2 has no row
		ACResult{AC: "AC-3.1", Result: "pass"},
		ACResult{AC: "AC-4", Result: "pass"},
		ACResult{AC: "AC-5", Result: "pass"}, ACResult{AC: "AC-5.1", Result: "not_run"},
		ACResult{AC: "AC-10, AC-11", Result: "pass"})
	text = strings.Replace(text, "| AC-3.1  | ✅", "| AC-3.1  | ❌", 1) // your edit
	body := "See AC-2.\r\n- [ ] **AC-1** one\r\n  - **AC-1.1 ✅ a**\r\n  - **AC-1.2 ❌ b** as in AC-2.2\r\n" +
		"- [ ] **AC-2** two\n  - **AC-2.1 ✅ a**\n  - **AC-2.2 ✅ b**\n- [ ] **AC-3** three\n  - **AC-3.1 ✅ a**\n" +
		"- [ ] AC-4 four\n- [ ] **AC-5** five\n- [x] **AC-6** six\n- [ ] **AC-7** (removed)\n- [ ] **AC-10** ten\n- [ ] **AC-11** eleven\n- [ ] no AC\n"
	want := body
	for _, ac := range []string{"**AC-1** one", "AC-4 four", "**AC-10** ten", "**AC-11** eleven"} {
		want = strings.Replace(want, "[ ] "+ac, "[x] "+ac, 1)
	}
	if got := TickACs(body, text); got != want {
		t.Errorf("got:\n%s\nwant:\n%s\ncomment:\n%s", got, want, text)
	}
}

func TestPassed(t *testing.T) {
	pass, fail, notRun := ACResult{AC: "AC-1", Result: "pass"}, ACResult{AC: "AC-2", Result: "fail"}, ACResult{AC: "AC-3", Result: "not_run"}
	for name, c := range map[string]struct {
		text string
		want bool
	}{
		"pass":             {comment(nil, pass), true},
		"one failed":       {comment(nil, pass, fail), false},
		"one not run":      {comment(nil, pass, notRun), false},
		"something absent": {comment([]string{"#2 isn't merged"}, pass), false},
		"no ACs":           {comment(nil), false},
		"your own words":   {"looks good", false},
	} {
		if got := Passed(c.text); got != c.want {
			t.Errorf("%s: got %v for:\n%s", name, got, c.text)
		}
	}
}

// A table cell can't break the comment's table.
func TestMarkdown(t *testing.T) {
	md := comment(nil, ACResult{AC: "AC-1", Title: "a | b", Result: "not_run", Value: "needs a\nterminal"})
	if !strings.Contains(md, "| AC-1 a \\| b | not run: needs a terminal |") || strings.Contains(md, "### Missing") {
		t.Errorf("got:\n%s", md)
	}
}

// The report holds everything, escaped, with the screenshots inside.
func TestReport(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "a.png"), []byte("\x89PNG\r\n\x1a\nrest"), 0o600)
	os.WriteFile(filepath.Join(dir, "b.png"), []byte("<script>not an image</script>"), 0o600)
	r := &Result{Title: "<b>Notice</b>", Summary: "One `fails`.", Output: dir, Checks: []Check{
		{AC: "AC-1", Check: "Saved", Result: "pass", Screenshots: []Shot{{File: "a.png", Verify: "reads `2 hours`"}}},
		{AC: "AC-2", Check: "Refused", Result: "fail", Observed: "<img src=x>", Screenshots: []Shot{{File: "b.png"}}},
	}, Comment: &IssueComment{ACs: []ACResult{{AC: "AC-1", Result: "pass"}}}}
	path, err := r.writeReport("acme/shop#7")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	html := string(b)
	for _, want := range []string{"&lt;b&gt;Notice", "One <code>fails</code>.", "1 failed", "1 passed", `src="data:image/png;base64,`,
		"reads <code>2 hours</code>", "&lt;img src=x&gt;", "b.png is gone", "| AC-1  | ✅", "https://github.com/acme/shop/issues/7"} {
		if !strings.Contains(html, want) {
			t.Errorf("report is missing %q", want)
		}
	}
	if strings.Index(html, "Refused") > strings.Index(html, "Saved") {
		t.Error("failed checks should come first")
	}
}
