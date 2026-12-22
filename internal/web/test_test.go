package web

import (
	"context"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"pr-reviewer/internal/db"
	"pr-reviewer/internal/uitest"
)

// An issue's UI test renders its AC labels and the comment to post, under
// /issue/ URLs; a posted comment is shown, not edited.
func TestIssueUITestSection(t *testing.T) {
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "git@github.com:acme/shop.git"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	store := filepath.Join(t.TempDir(), "uitests.json")
	report := `{"acme/shop#7": {"summary": "AC-1.2 fails", "headSha": "abcdef123456", "comment": "## UI test on the local stack",
		"checks": [{"ac": "AC-1.2", "check": "Late booking refused", "expected": "e", "observed": "o", "result": "fail", "details": ""}]}}`
	os.WriteFile(store, []byte(report), 0o600)
	d := db.MustOpen(filepath.Join(t.TempDir(), "test.db"))
	db.NewTable[uitest.Result](d, "uitests").Import(store, "")
	tester, err := uitest.New(context.Background(), uitest.Options{URL: "https://local.test", Dir: dir}, d, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{UITest: tester}

	get := func(path string) string {
		w := httptest.NewRecorder()
		s.routes().ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 200 {
			t.Fatalf("%s: code %d: %s", path, w.Code, w.Body)
		}
		return w.Body.String()
	}
	body := get("/issue/acme/shop/7/uitest")
	for _, want := range []string{"AC-1.2", "1 failed", `hx-post="/issue/acme/shop/7/comment"`, "## UI test on the local stack", "Post on the issue",
		`hx-post="/issue/acme/shop/7/uitest"`} {
		if !strings.Contains(body, want) {
			t.Errorf("section is missing %q:\n%s", want, body)
		}
	}
	if text, kind := s.testStatus("acme/shop#7"); text != "1 failed" || kind != "blocking" {
		t.Errorf("status %q %q", text, kind)
	}

	tester.MarkCommented("acme/shop#7", "## posted", "https://github.com/acme/shop/issues/7#issuecomment-1")
	body = get("/issue/acme/shop/7/uitest")
	if strings.Contains(body, "Post on the issue") || !strings.Contains(body, "✓ posted") {
		t.Errorf("a posted comment should show as posted:\n%s", body)
	}
	if text, _ := s.testStatus("acme/shop#7"); text != "✓ commented" {
		t.Errorf("status after posting: %q", text)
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
