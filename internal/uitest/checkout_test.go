package uitest

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCheckout(t *testing.T) {
	tmp := t.TempDir()
	sh := func(script string) string {
		t.Helper()
		cmd := exec.Command("sh", "-ec", script)
		cmd.Dir = tmp
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	sh(`git init -q --bare -b main origin; git clone -q origin work 2>/dev/null; cd work; git checkout -q -b main; echo 1 > a; git add a; git commit -qm one
		git push -q origin main; git remote set-head origin main; git clone -q ../origin ../other; cd ../other; echo 2 > a; git commit -qam two; git push -q origin main
		cd ../work; git checkout -q -b mine`)
	tester := &Tester{opts: Options{Dir: filepath.Join(tmp, "work")}, repo: "acme/shop", shots: t.TempDir()}

	os.WriteFile(filepath.Join(tmp, "work", "a"), []byte("my work"), 0o644)
	t.Setenv("GIT_AUTHOR_NAME", "t") // a stash is a commit
	t.Setenv("GIT_AUTHOR_EMAIL", "t@t")
	t.Setenv("GIT_COMMITTER_NAME", "t")
	t.Setenv("GIT_COMMITTER_EMAIL", "t@t")
	now, stashed, err := tester.Checkout(t.Context(), "acme/shop", 1, true)
	if err != nil || !stashed || !strings.HasPrefix(now, "main ") || !strings.HasSuffix(now, " two") {
		t.Errorf("with uncommitted changes: %q, stashed %v, %v", now, stashed, err)
	}
	if got := sh("git -C work show stash@{0}:a"); got != "my work" {
		t.Errorf("the changes aren't in the stash: %q", got)
	}
	if now, stashed, err := tester.Checkout(t.Context(), "acme/shop", 1, true); err != nil || stashed || !strings.HasPrefix(now, "main ") {
		t.Errorf("got %q, stashed %v, %v", now, stashed, err)
	}
}

// The stack answers from the old build at first, then breaks while it rebuilds.
func TestSettle(t *testing.T) {
	first, every, most := settleFirst, settleEvery, settleMax
	settleFirst, settleEvery = time.Millisecond, time.Millisecond
	defer func() { settleFirst, settleEvery, settleMax = first, every, most }()
	calls, broken := 0, 5
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls++; calls > 2 && calls <= 2+broken {
			w.WriteHeader(http.StatusBadGateway)
		}
	}))
	defer srv.Close()
	tester := &Tester{opts: Options{URL: srv.URL}}
	if err := tester.settle(t.Context()); err != nil || calls != 2+broken+settleTimes {
		t.Errorf("%d calls, %v", calls, err)
	}
	broken, settleMax = 1<<30, 50*time.Millisecond
	if err := tester.settle(t.Context()); err == nil || !strings.Contains(err.Error(), "didn't come back") {
		t.Errorf("a stack that stays broken: %v", err)
	}
}

// An issue whose PR is open gets that PR's branch. If that lacks a merged PR,
// it gets the default branch.
func TestGetCode(t *testing.T) {
	first, every := settleFirst, settleEvery
	settleFirst, settleEvery = time.Millisecond, time.Millisecond
	defer func() { settleFirst, settleEvery = first, every }()
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()

	tmp := t.TempDir()
	cmd := exec.Command("sh", "-ec", `git init -q --bare -b main origin; git clone -q origin work 2>/dev/null; cd work; git checkout -q -b main
		git commit -q --allow-empty -m one; git push -q origin main; git remote set-head origin main
		git checkout -q -b pr; git commit -q --allow-empty -m pr; git rev-parse HEAD > ../pr.sha
		git checkout -q main; git commit -q --allow-empty -m merged; git push -q origin main; git rev-parse HEAD > ../merged.sha; git reset -q --hard HEAD~1`)
	cmd.Dir = tmp
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	sha := func(name string) string {
		b, _ := os.ReadFile(filepath.Join(tmp, name+".sha"))
		return strings.TrimSpace(string(b))
	}
	gh := `#!/bin/sh
case "$*" in
  "issue view"*) echo '{"title": "Notice", "state": "OPEN", "number": 9}';;
  "pr checkout 5"*) git switch -q pr;;
  "pr list"*) cat "` + tmp + `/prs";;
  *) echo "unexpected: $*" >&2; exit 1;;
esac
`
	os.WriteFile(filepath.Join(tmp, "gh"), []byte(gh), 0o755)
	t.Setenv("PATH", tmp+string(os.PathListSeparator)+os.Getenv("PATH"))
	tester := &Tester{opts: Options{Dir: filepath.Join(tmp, "work"), URL: srv.URL}, repo: "acme/shop"}

	open := `{"number": 5, "state": "OPEN", "baseRefName": "main", "headRefOid": "` + sha("pr") + `", "body": "#9"}`
	merged := `{"number": 6, "state": "MERGED", "baseRefName": "main", "mergeCommit": {"oid": "` + sha("merged") + `"}, "body": "#9"}`
	for _, c := range []struct{ prs, head string }{{open, "pr"}, {open + "," + merged, "merged"}} {
		os.WriteFile(filepath.Join(tmp, "prs"), []byte("["+c.prs+"]"), 0o644)
		p, err := tester.Plan(t.Context(), "acme/shop", 9)
		if err != nil {
			t.Fatal(err)
		}
		if !p.Switch() {
			t.Errorf("%s: it should switch: %+v", c.head, p)
		}
		if p, err = tester.getCode(t.Context(), &Result{}, p); err != nil || p.Head != sha(c.head) {
			t.Errorf("%s: %+v, %v", c.head, p, err)
		}
	}
}
