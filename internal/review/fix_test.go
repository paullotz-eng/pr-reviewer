package review

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fixRepo is conflictRepo with a gh that has two threads and a failed check.
func fixRepo(t *testing.T, reply string) (r *Reviewer, origin, clone string, sh func(dir, script string) string, bin string) {
	r, origin, clone, sh = conflictRepo(t, reply)
	bin = filepath.Join(filepath.Dir(filepath.Dir(clone)), "bin")
	os.WriteFile(filepath.Join(bin, "threads"), []byte(`{"data":{"repository":{"pullRequest":{"reviewThreads":{"nodes":[
		{"id":"T1","path":"use.ts","line":1,"comments":{"nodes":[{"id":"1","body":"Rename it","author":{"login":"ann"}}]}},
		{"id":"T2","path":"list.ts","line":1,"comments":{"nodes":[{"id":"2","body":"Why a2?","author":{"login":"ann"}}]}}]}}}}}`), 0o644)
	os.WriteFile(filepath.Join(bin, "gh"), []byte(`#!/bin/sh
in=$([ "$4" = - ] && cat); echo "$* $in" >> '`+bin+`/calls'
case "$* $in" in
  *addPullRequestReviewThreadReply*) echo '{"data":{"addPullRequestReviewThreadReply":{"comment":{"url":"https://x/r"}}}}';;
  *resolveReviewThread*) echo '{"data":{}}';;
  *reviewThreads*) cat '`+bin+`/threads';;
  *statusCheckRollup*) echo '{"data":{"repository":{"pullRequest":{"commits":{"nodes":[{"commit":{"statusCheckRollup":{"contexts":{"nodes":[
    {"name":"lint","conclusion":"SUCCESS"},{"name":"unit","conclusion":"FAILURE","databaseId":7,"checkSuite":{"workflowRun":{"databaseId":5}}}]}}}}]}}}}}';;
  "run view"*) echo "use.ts:1 is wrong";;
  "run rerun"*) ;;
  "pr view"*) echo '{"title": "Feat", "baseRefName": "main", "headRefName": "feat"}';;
  *) echo "unexpected $*" >&2; exit 1;;
esac`), 0o755)
	return r, origin, clone, sh, bin
}

const threadsReply = `{"summary": "s", "message": "fix: rename it", "items": [
	{"id": 1, "verdict": "agree", "why": "w", "reply": "Renamed.", "edits": [{"file": "use.ts", "old": "old", "new": "renamed"}, {"file": "new/b.ts", "old": "", "new": "b\n"}]},
	{"id": 2, "verdict": "disagree", "why": "w", "reply": "Needed.", "edits": [{"file": "list.ts", "old": "a2", "new": "a3"}]}]}`

func TestAddressThreads(t *testing.T) {
	r, origin, clone, sh, bin := fixRepo(t, threadsReply)
	before := sh(origin, "git rev-parse feat")
	f, err := r.AddressThreads(t.Context(), "acme/conflicts", 1)
	if err != nil {
		t.Fatal(err)
	}
	if sh(origin, "git rev-parse feat") != before || strings.Contains(sh(bin, "cat calls"), "mutation") {
		t.Fatal("something was sent before it was asked for")
	}
	f, err = r.Send(t.Context(), f, []int{0}, map[int]string{0: "My words."}, true)
	if err != nil {
		t.Fatal(err)
	}
	if got := sh(origin, "git log -1 --format='%s %P' feat; git show feat:use.ts; git show feat:new/b.ts; git show feat:list.ts"); got !=
		"fix: rename it "+before+"\nuse(renamed)\nb\ntype A = a | a2 | b | c | d | e" {
		t.Errorf("pushed:\n%s", got)
	}
	calls := sh(bin, "cat calls")
	if !strings.Contains(calls, "My words.") || strings.Contains(calls, "Needed.") || strings.Count(calls, "resolveReviewThread(") != 1 {
		t.Errorf("calls:\n%s", calls)
	}
	if out := sh(clone, "git worktree list; git status --short; git diff --cached --stat"); strings.Contains(out, "\n") {
		t.Errorf("the clone was left changed:\n%s", out)
	}
	// Sending again must not push or reply twice.
	if _, err := r.Send(t.Context(), f, []int{0}, map[int]string{0: "My words."}, true); err != nil {
		t.Fatal(err)
	}
	if again := sh(bin, "cat calls"); strings.Count(again, "My words.") != 1 {
		t.Errorf("replied twice:\n%s", again)
	}
}

// A new comment in a thread: nothing goes out before you read it.
func TestSendAfterNewComment(t *testing.T) {
	r, origin, _, sh, bin := fixRepo(t, threadsReply)
	f, err := r.AddressThreads(t.Context(), "acme/conflicts", 1)
	if err != nil {
		t.Fatal(err)
	}
	before := sh(origin, "git rev-parse feat")
	b, _ := os.ReadFile(filepath.Join(bin, "threads"))
	os.WriteFile(filepath.Join(bin, "threads"), []byte(strings.Replace(string(b), `{"id":"1",`, `{"id":"0","body":"Wait"},{"id":"1",`, 1)), 0o644)
	if _, err := r.Send(t.Context(), f, []int{0}, map[int]string{0: "x"}, false); err == nil || !strings.Contains(err.Error(), "new comment") {
		t.Errorf("err = %v", err)
	}
	if sh(origin, "git rev-parse feat") != before {
		t.Error("pushed anyway")
	}
}

func TestFixRefuses(t *testing.T) {
	for name, file := range map[string]string{"git's files": ".git/config", "outside": "../x", "exists": "list.ts"} {
		t.Run(name, func(t *testing.T) {
			r, _, _, _, _ := fixRepo(t, strings.Replace(threadsReply, "new/b.ts", file, 1))
			if _, err := r.AddressThreads(t.Context(), "acme/conflicts", 1); err == nil || !strings.Contains(err.Error(), "can't be used") {
				t.Errorf("err = %v", err)
			}
		})
	}
}

func TestFixChecks(t *testing.T) {
	r, _, _, sh, bin := fixRepo(t, `{"summary": "Flaky.", "message": "", "cause": "flaky", "why": "timeout", "edits": []}`)
	f, err := r.FixChecks(t.Context(), "acme/conflicts", 1)
	if err != nil {
		t.Fatal(err)
	}
	if f.Cause != "flaky" || f.Items[0].Title != "unit" || !strings.Contains(sh(bin, "cat prompt"), "use.ts:1 is wrong") {
		t.Errorf("fix = %+v", f)
	}
	if err := r.RerunChecks(t.Context(), f); err != nil || !strings.Contains(sh(bin, "cat calls"), "run rerun 5 -R acme/conflicts --failed") {
		t.Errorf("rerun: %v", err)
	}
}
