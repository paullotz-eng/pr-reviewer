package review

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"pr-reviewer/internal/claude"
	"pr-reviewer/internal/db"
)

// conflictRepo has a PR branch "feat" and a "main" that clash in list.ts (one
// long line), app/[id]/page.ts and old.ts (deleted on main). gh and claude are
// scripts; claude logs its prompt and gives reply.
func conflictRepo(t *testing.T, reply string) (r *Reviewer, origin, clone string, sh func(dir, script string) string) {
	t.Helper()
	tmp := t.TempDir()
	sh = func(dir, script string) string {
		t.Helper()
		cmd := exec.Command("sh", "-ec", script)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", script, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	for k, v := range map[string]string{"GIT_CONFIG_GLOBAL": "/dev/null", "GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@t",
		"GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@t"} {
		t.Setenv(k, v)
	}
	origin, clone = filepath.Join(tmp, "acme", "conflicts.git"), filepath.Join(tmp, "clones", "shop")
	sh(tmp, `git init -q --bare -b main acme/conflicts.git; mkdir -p clones bin; git clone -q acme/conflicts.git clones/shop 2>/dev/null
		cd clones/shop; git checkout -q -b main; mkdir -p 'app/[id]'
		echo "type A = a | b | c | d | e" > list.ts; printf 'top\nx = 1\nend\n' > 'app/[id]/page.ts'; echo old > old.ts; echo "use(old)" > use.ts
		git add .; git commit -qm init; git push -q origin main
		git checkout -q -b feat; echo "type A = a | a2 | b | c | d | e" > list.ts; printf 'top\nx = 2\nend\n' > 'app/[id]/page.ts'; echo "old, new" > old.ts
		git commit -qam feat; git push -q origin feat
		git checkout -q main; echo "type A = a | b | c | d" > list.ts; printf 'top\ny = 1\nend\n' > 'app/[id]/page.ts'; git rm -q old.ts; echo "use(moved)" > use.ts
		git commit -qam "Rename x to y"; git push -q origin main; git checkout -q --detach`)
	bin := filepath.Join(tmp, "bin")
	os.WriteFile(filepath.Join(bin, "gh"), []byte(`#!/bin/sh
echo '{"title": "Feat", "baseRefName": "main", "headRefName": "feat"}'`), 0o755)
	os.WriteFile(filepath.Join(bin, "reply"), []byte(`{"type":"result","structured_output":`+strings.ReplaceAll(reply, "\n", " ")+"}\n"), 0o644)
	os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\ncat > '"+bin+"/prompt'\ncat '"+bin+"/reply'\n"), 0o755)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	clonesMu.Lock()
	delete(clones, "acme/conflicts")
	clonesMu.Unlock()
	d := db.MustOpen(filepath.Join(tmp, "t.db"))
	t.Cleanup(func() { d.Close() })
	return NewReviewer(Options{Claude: &claude.Client{}, ClonesRoot: filepath.Dir(clone)}, d), origin, clone, sh
}

const goodReply = `{"summary": "Both.", "conflicts": [
	{"id": 1, "take": "text", "text": "y = 2", "why": "renamed, new value", "sure": true},
	{"id": 2, "take": "merged", "why": "both", "sure": true},
	{"id": 3, "take": "theirs", "why": "moved", "sure": false}],
	"edits": [{"file": "use.ts", "old": "moved", "new": "moved, new", "why": "the PR's change to old.ts"}]}`

func TestResolveConflicts(t *testing.T) {
	r, origin, clone, sh := conflictRepo(t, goodReply)
	before := sh(origin, "git rev-parse feat")
	m, err := r.ResolveConflicts(context.Background(), "acme/conflicts", 1)
	if err != nil {
		t.Fatal(err)
	}
	if now := sh(origin, "git rev-parse feat"); now != before {
		t.Fatal("pushed before it was asked to")
	}
	for file, want := range map[string]string{"app/[id]/page.ts": "top\ny = 2\nend", "list.ts": "type A = a | a2 | b | c | d", "use.ts": "use(moved, new)"} {
		if got := sh(clone, "git show '"+m.SHA+":"+file+"'"); got != want {
			t.Errorf("%s = %q, want %q", file, got, want)
		}
	}
	if files := sh(clone, "git ls-tree -r --name-only "+m.SHA); strings.Contains(files, "old.ts") {
		t.Error("old.ts should be deleted")
	}
	if len(m.Resolved) != 4 || m.Resolved[2].Sure || m.Unpushed != 0 {
		t.Errorf("merge = %+v", m)
	}
	if out := sh(clone, "git worktree list; git status --short"); strings.Contains(out, checkoutPrefix) || strings.Contains(out, "\n") {
		t.Errorf("the clone was left changed:\n%s", out)
	}
	prompt := sh(clone, "cat ../../bin/prompt")
	for _, want := range []string{"Rename x to y", "<merged>\ntype A = a | a2 | b | c | d\n</merged>", `"theirs" deleted this file`, "+old, new"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("the prompt misses %q:\n%s", want, prompt)
		}
	}

	if err := r.PushMerge(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	if got := sh(origin, "git log -1 --format='%H %s %P' feat"); !strings.HasPrefix(got, m.SHA+" Merge remote-tracking branch 'origin/main' into feat "+before) {
		t.Errorf("pushed %q", got)
	}
}

// Someone pushed to the PR after the merge: their commit stays.
func TestPushMergeMoved(t *testing.T) {
	r, origin, clone, sh := conflictRepo(t, goodReply)
	m, err := r.ResolveConflicts(context.Background(), "acme/conflicts", 1)
	if err != nil {
		t.Fatal(err)
	}
	sh(clone, "git checkout -q feat; git commit -q --allow-empty -m theirs; git push -q origin feat")
	if err := r.PushMerge(context.Background(), m); !errors.Is(err, ErrMoved) {
		t.Errorf("err = %v", err)
	}
	if got := sh(origin, "git log -1 --format=%s feat"); got != "theirs" {
		t.Errorf("the PR's last commit is %q", got)
	}
}

func TestResolveConflictsRefuses(t *testing.T) {
	for name, c := range map[string]struct{ old, new, want string }{
		"open conflict":   {`{"id": 3, "take"`, `{"id": 2, "take"`, "old.ts open"},
		"markers":         {`"y = 2"`, `"<<<<<<< x"`, "no usable answer"},
		"outside":         {`"use.ts"`, `"../../../etc/hosts"`, "isn't in the merge"},
		"git's own files": {`"use.ts"`, `".git"`, "isn't in the merge"},
		"edit misses":     {`"old": "moved"`, `"old": "nope"`, "doesn't fit"},
	} {
		t.Run(name, func(t *testing.T) {
			r, _, clone, sh := conflictRepo(t, strings.Replace(goodReply, c.old, c.new, 1))
			if m, err := r.ResolveConflicts(context.Background(), "acme/conflicts", 1); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("got %+v, %v, want an error with %q", m, err, c.want)
			}
			if out := sh(clone, "git worktree list"); strings.Contains(out, "\n") {
				t.Errorf("checkout left behind:\n%s", out)
			}
		})
	}
}
