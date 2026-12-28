package web

import (
	"context"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"pr-reviewer/internal/db"
	"pr-reviewer/internal/github"
	"pr-reviewer/internal/uitest"
)

// newIssueTestServer serves a stored issue test of acme/shop#7: AC-1.1 with
// two screenshots, AC-1.2 with one.
func newIssueTestServer(t *testing.T) (*Server, *uitest.Tester) {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "git@github.com:acme/shop.git"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	shots := t.TempDir()
	for _, f := range []string{"a.png", "b.png", "c.png"} {
		os.WriteFile(filepath.Join(shots, f), []byte("png"), 0o600)
	}
	store := filepath.Join(t.TempDir(), "uitests.json")
	report := `{"acme/shop#7": {"summary": "AC-1.2 fails", "headSha": "abcdef123456", "output": ` + strconv.Quote(shots) + `,
		"finished": "2026-12-22T10:00:00Z",
		"checks": [
			{"ac": "AC-1.1", "check": "Notice is saved", "expected": "2 hours", "observed": "2 hours", "result": "pass", "details": "",
			 "screenshots": [{"file": "a.png", "verify": "Before: the field is empty"}, {"file": "b.png", "verify": "The field reads <b>2 hours</b>"}]},
			{"ac": "AC-1.2", "check": "Late booking refused", "expected": "refused", "observed": "booked", "result": "fail", "details": "",
			 "screenshots": [{"file": "c.png", "verify": "The sheet says the slot can't be booked"}]}],
		"comment": {"intro": "Tested at ` + "`mtk001`" + ` on ` + "`abcdef1`" + `, which includes #1.",
			"acs": [{"ac": "AC-1.1", "title": "Minimum notice", "result": "pass", "value": "2 hours"},
			        {"ac": "AC-1.2", "title": "Late booking", "result": "fail", "value": "booked anyway"}],
			"server": "", "missing": ["#2 isn't merged"], "note": ""}}}`
	os.WriteFile(store, []byte(report), 0o600)
	d := db.MustOpen(filepath.Join(t.TempDir(), "test.db"))
	db.NewTable[uitest.Result](d, "uitests").Import(store, "")
	tester, err := uitest.New(context.Background(), uitest.Options{URL: "https://local.test", Dir: dir}, d, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return &Server{UITest: tester}, tester
}

func serve(t *testing.T, s *Server, method, path string, form url.Values) string {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
	if form != nil {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	w := httptest.NewRecorder()
	s.routes().ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("%s %s: code %d: %s", method, path, w.Code, w.Body)
	}
	return w.Body.String()
}

// The carousel starts at the first screenshot without a verdict, shows what
// to look for, escaped, and the check it belongs to.
func TestIssueCarousel(t *testing.T) {
	s, _ := newIssueTestServer(t)
	body := serve(t, s, "GET", "/issue/acme/shop/7/uitest", nil)
	for _, want := range []string{"Check the screenshots", "0 of 3 checked", "1 / 3", "Before: the field is empty",
		`hx-post="/issue/acme/shop/7/uitest/shots/a.png"`, `hx-get="/issue/acme/shop/7/uitest?shot=2"`, "AC-1.1",
		"Post on the issue", "| AC-1.2 Late booking | ❌ booked anyway |", "1. #2 isn&#39;t merged"} {
		if !strings.Contains(body, want) {
			t.Errorf("section is missing %q:\n%s", want, body)
		}
	}
	body = serve(t, s, "GET", "/issue/acme/shop/7/uitest?shot=1", nil)
	if !strings.Contains(body, "2 / 3") || strings.Contains(body, "<b>2 hours</b>") {
		t.Errorf("shot 1 should show escaped:\n%s", body)
	}
	if text, kind := s.testStatus("acme/shop#7"); text != "1 failed" || kind != "blocking" {
		t.Errorf("status %q %q", text, kind)
	}
}

// A verdict moves on to the next unchecked screenshot and sets the AC's row
// in the comment; a rejection carries its note.
func TestIssueShotVerdicts(t *testing.T) {
	s, tester := newIssueTestServer(t)
	body := serve(t, s, "POST", "/issue/acme/shop/7/uitest/shots/a.png", url.Values{"verdict": {"approved"}})
	if !strings.Contains(body, "1 of 3 checked") || !strings.Contains(body, "2 / 3") {
		t.Errorf("after approving a.png, want shot 2 of 3:\n%s", body)
	}
	serve(t, s, "POST", "/issue/acme/shop/7/uitest/shots/b.png", url.Values{"verdict": {"approved"}})
	body = serve(t, s, "POST", "/issue/acme/shop/7/uitest/shots/c.png",
		url.Values{"verdict": {"rejected"}, "note": {"the sheet offers the slot"}})
	for _, want := range []string{"3 of 3 checked", "| AC-1.1 Minimum notice | ✅ 2 hours (checked by hand) |",
		"| AC-1.2 Late booking | ❌ checked by hand: the sheet offers the slot |", "Screenshots checked by hand: 3 of 3."} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q:\n%s", want, body)
		}
	}

	// Kept across a reload of the report.
	res, _, _ := tester.Get("acme/shop#7")
	if sh := res.Checks[1].Screenshots[0]; sh.Verdict != "rejected" || sh.Note != "the sheet offers the slot" {
		t.Errorf("stored shot: %+v", sh)
	}

	// Undo, and an unknown screenshot.
	serve(t, s, "POST", "/issue/acme/shop/7/uitest/shots/c.png", url.Values{"verdict": {""}})
	if res, _, _ = tester.Get("acme/shop#7"); res.Checks[1].Screenshots[0].Verdict != "" {
		t.Error("undo left the verdict")
	}
	body = serve(t, s, "POST", "/issue/acme/shop/7/uitest/shots/x.png", url.Values{"verdict": {"approved"}})
	if !strings.Contains(body, "no screenshot x.png") {
		t.Errorf("unknown shot should say so:\n%s", body)
	}
}

// A posted comment shows as posted, with the text that went out.
func TestIssueCommentPosted(t *testing.T) {
	s, tester := newIssueTestServer(t)
	tester.MarkCommented("acme/shop#7", "## posted text", "https://github.com/acme/shop/issues/7#issuecomment-1")
	body := serve(t, s, "GET", "/issue/acme/shop/7/uitest", nil)
	if strings.Contains(body, "Post on the issue") || !strings.Contains(body, "✓ posted") || !strings.Contains(body, "## posted text") {
		t.Errorf("a posted comment should show as posted:\n%s", body)
	}
	if text, _ := s.testStatus("acme/shop#7"); text != "✓ commented" {
		t.Errorf("status after posting: %q", text)
	}
}

func TestNextShot(t *testing.T) {
	shots := []shotView{{Index: 0}, {Index: 1}, {Index: 2}}
	shots[0].Verdict, shots[2].Verdict = "approved", "rejected"
	for from, want := range map[int]int{autoShot: 1, 0: 1, 1: 1, 2: 1} {
		if got := nextShot(shots, from); got != want {
			t.Errorf("nextShot(%d) = %d, want %d", from, got, want)
		}
	}
	shots[1].Verdict = "approved"
	if got := nextShot(shots, 2); got != 2 {
		t.Errorf("all checked: nextShot(2) = %d, want 2", got)
	}
	if got := nextShot(shots, autoShot); got != 0 {
		t.Errorf("all checked: nextShot(auto) = %d, want 0", got)
	}
}

func TestParseBoard(t *testing.T) {
	if b, err := ParseBoard("eversport/165", "Ready 2 Test"); err != nil || b.Owner != "eversport" || b.Number != 165 {
		t.Errorf("got %+v, %v", b, err)
	}
	for _, bad := range []string{"eversport", "eversport/x", "/1"} {
		if _, err := ParseBoard(bad, "Ready"); err == nil {
			t.Errorf("%q: want an error", bad)
		}
	}
	if _, err := ParseBoard("eversport/165", ""); err == nil {
		t.Error("no status: want an error")
	}
}

// An issue in test stays listed for its assignee only.
func TestBoardToTest(t *testing.T) {
	b := &Board{Status: "Ready for testing", InTest: "In Test"}
	got := b.toTest([]github.Issue{
		{Number: 1, Column: "Ready for testing"},
		{Number: 2, Column: "In Test", Assignees: []string{"ana", "Me"}},
		{Number: 3, Column: "In Test", Assignees: []string{"ana"}},
		{Number: 4, Column: "In Test"},
	}, "me")
	if len(got) != 2 || got[0].Number != 1 || got[1].Number != 2 {
		t.Errorf("got %+v", got)
	}
	if b.toTest(nil, "me") == nil {
		t.Error("an empty board should count as loaded")
	}
}

// Posting ticks the passed ACs, and moves the issue when the form asks for it; a failed move says the
// comment is out.
func TestIssueCommentMoves(t *testing.T) {
	for _, tc := range []struct {
		name, move, ghMove string
		moved              bool
		want               string
	}{
		{"moves", "1", "exit 0", true, "✓ posted"},
		{"box not ticked", "", "exit 0", false, "✓ posted"},
		{"missing scope", "1", "echo 'missing required scopes [project]' >&2; exit 1", false, "gh auth refresh -s project"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := newIssueTestServer(t)
			s.Board = &Board{Owner: "acme", Number: 12, Status: "Ready", Tested: "Ready for deployment"}
			s.issues = []github.Issue{{Repo: "acme/shop", Number: 7, Column: "Ready"}}
			bin := t.TempDir()
			calls := filepath.Join(bin, "calls")
			script := "#!/bin/sh\necho \"$*\" >> '" + calls + "'\nif [ \"$1\" = project ]; then " + tc.ghMove + "; fi\n" +
				"if [ \"$2\" = view ]; then cat '" + bin + "/view.json'; exit; fi\n" +
				"if [ \"$2\" = edit ]; then cat > '" + bin + "/body'; exit; fi\ncat >/dev/null\necho https://github.com/c/1\n"
			view := `{"body": "- [ ] **AC-1.1** a\n- [ ] **AC-1.2** b"}`
			os.WriteFile(filepath.Join(bin, "view.json"), []byte(view), 0o600)
			os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o755)
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

			if body := serve(t, s, "GET", "/issue/acme/shop/7/uitest", nil); !strings.Contains(body, `value="1"> Move to Ready for deployment`) {
				t.Errorf("a failed test should offer the move, not ticked:\n%s", body)
			}
			body := serve(t, s, "POST", "/issue/acme/shop/7/comment", url.Values{"comment": {"done"}, "move": {tc.move}})
			if !strings.Contains(body, tc.want) || !strings.Contains(body, "✓ posted") {
				t.Errorf("missing %q:\n%s", tc.want, body)
			}
			if b, _ := os.ReadFile(filepath.Join(bin, "body")); string(b) != "- [x] **AC-1.1** a\n- [ ] **AC-1.2** b" {
				t.Errorf("description after: %q", b)
			}
			got, _ := os.ReadFile(calls)
			edit := "project item-edit 12 --owner acme --url https://github.com/acme/shop/issues/7 --field Status --value Ready for deployment"
			if strings.Contains(string(got), edit) != (tc.move != "") {
				t.Errorf("gh calls:\n%s", got)
			}
			if (len(s.issues) == 0) != tc.moved {
				t.Errorf("listed after: %+v", s.issues)
			}
		})
	}
}
