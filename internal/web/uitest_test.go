package web

import (
	"context"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"pr-reviewer/internal/uitest"

	"pr-reviewer/internal/db"
)

// The UI test section renders a stored report, escaped, and only for the
// repo the local stack runs.
func TestUITestSection(t *testing.T) {
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "git@github.com:acme/shop.git"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}

	store := filepath.Join(t.TempDir(), "uitests.json")
	shots := t.TempDir()
	os.WriteFile(filepath.Join(shots, "page-1.png"), []byte("png"), 0o600)
	report := `{"acme/shop#1": {"summary": "1 of 2 passed", "headSha": "abcdef123456", "output": ` + strconv.Quote(shots) + `,
		"checks": [{"check": "<b>x</b>", "expected": "10 €", "observed": "12 €", "result": "fail", "details": "req", "screenshots": ["page-1.png"]},
		           {"check": "c2", "expected": "e", "observed": "e", "result": "pass", "details": ""}],
		"testSteps": ["Open Courts"], "cleanup": "restored", "observations": ""}}`
	os.WriteFile(store, []byte(report), 0o600)
	d := db.MustOpen(filepath.Join(t.TempDir(), "test.db"))
	db.NewTable[uitest.Result](d, "uitests").Import(store, "")

	tester, err := uitest.New(context.Background(), uitest.Options{URL: "https://local.test", Dir: dir}, d, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{UITest: tester}

	w := httptest.NewRecorder()
	s.routes().ServeHTTP(w, httptest.NewRequest("GET", "/pr/acme/shop/1/uitest", nil))
	body := w.Body.String()
	if w.Code != 200 || strings.Contains(body, "<b>x</b>") {
		t.Fatalf("code %d, body:\n%s", w.Code, body)
	}
	for _, want := range []string{"1 passed", "1 failed", "commit abcdef1", "Run again", "12 €", "Open Courts", "restored",
		`<img src="/pr/acme/shop/1/uitest/shot/page-1.png"`} {
		if !strings.Contains(body, want) {
			t.Errorf("section is missing %q:\n%s", want, body)
		}
	}

	for path, want := range map[string]int{
		"/pr/acme/shop/1/uitest/shot/page-1.png":        200,
		"/pr/acme/shop/1/uitest/shot/other.png":         404,
		"/pr/acme/shop/1/uitest/shot/..%2Fuitests.json": 404,
		"/pr/acme/shop/2/uitest/shot/page-1.png":        404,
	} {
		w = httptest.NewRecorder()
		s.routes().ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != want {
			t.Errorf("%s: got %d, want %d", path, w.Code, want)
		}
	}

	w = httptest.NewRecorder()
	s.routes().ServeHTTP(w, httptest.NewRequest("GET", "/pr/acme/other/1/uitest", nil))
	if w.Code != 400 {
		t.Errorf("other repo: got %d, want 400", w.Code)
	}
}
