package review

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"pr-reviewer/internal/agent"
	"pr-reviewer/internal/db"
)

func fileDiffOf(name, line string, at int) string {
	return fmt.Sprintf("diff --git a/%s b/%s\nindex %d..2 100644\n--- a/%s\n+++ b/%s\n@@ -%d,1 +%d,2 @@\n one\n+%s\n", name, name, at, name, name, at, at, line)
}

func TestChangedFiles(t *testing.T) {
	before := fileDiffOf("same.go", "x", 1) + fileDiffOf("changed.go", "x", 1) + fileDiffOf("gone.go", "x", 1)
	now := fileDiffOf("same.go", "x", 9) + fileDiffOf("changed.go", "y", 1) + fileDiffOf("new.go", "x", 1)
	is, was := changedFiles(before, now)
	if strings.Contains(is+was, "same.go") || !strings.Contains(is, "+y") || !strings.Contains(is, "new.go") || !strings.Contains(was, "gone.go") || !strings.Contains(was, "changed.go") {
		t.Errorf("is:\n%s\nwas:\n%s", is, was)
	}
}

func TestUpdate(t *testing.T) {
	if !json.Valid([]byte(updateSchema)) || strings.Count(updateSchema, "previous") != 2 {
		t.Fatalf("schema:\n%s", updateSchema)
	}
	bin := t.TempDir()
	write := func(name, text string) { os.WriteFile(filepath.Join(bin, name), []byte(text), 0o755) }
	write("before", fileDiffOf("a.go", "x", 1))
	write("now", fileDiffOf("a.go", "y", 1))
	write("gh", `#!/bin/sh
case "$*" in
  "pr view"*comments*) echo '{}';;
  "pr view"*) echo '{"title":"T","baseRefName":"main","headRefOid":"new"}';;
  "pr diff"*) cat '`+bin+`/now';;
  *compare/main...old*) cat '`+bin+`/before';;
  *) echo '[]';;
esac`)
	write("reply", `{"type":"result","structured_output":{"overview":"o","summary":"s","verdict":"comment","comments":[{"label":"nitpick","decoration":"non-blocking","subject":"New one","severity":"low","file":"a.go","line":1}],"previous":[{"id":0,"status":"fixed","file":"","line":0},{"id":1,"status":"open","file":"a.go","line":2}]}}`+"\n")
	write("claude", "#!/bin/sh\ncat > '"+bin+"/prompt'\ncat '"+bin+"/reply'\n")
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	d := db.MustOpen(filepath.Join(t.TempDir(), "t.db"))
	defer d.Close()
	r := NewReviewer(Options{Agent: &agent.Claude{}, ClonesRoot: t.TempDir()}, d)
	r.store.put("acme/shop#1", &Review{HeadSHA: "old", Verdict: "request_changes", Comments: []Comment{
		{Subject: "Was fixed", Decoration: "blocking"}, {Subject: "Still there", Decoration: "blocking", PostedURL: "https://x", File: "a.go", Line: 7}}})

	rev, err := r.Update(t.Context(), "acme/shop", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(rev.Comments) != 2 || len(rev.Fixed) != 1 || rev.Fixed[0].Subject != "Was fixed" || rev.Verdict != "request_changes" || rev.HeadSHA != "new" {
		t.Fatalf("review = %+v", rev)
	}
	for _, c := range rev.Comments {
		if c.Subject == "Still there" && (!c.Earlier || c.PostedURL == "" || c.Line != 2 || !c.Inline) {
			t.Errorf("the open finding = %+v", c)
		}
	}
	if r.Stored("acme/shop#1").HeadSHA != "new" {
		t.Error("not stored")
	}

	// Only the base branch was merged in: nothing to ask Claude.
	os.Remove(filepath.Join(bin, "prompt"))
	write("before", fileDiffOf("a.go", "y", 5))
	r.store.put("acme/shop#1", &Review{HeadSHA: "old", Verdict: "approve"})
	if rev, err := r.Update(t.Context(), "acme/shop", 1); err != nil || rev.Verdict != "approve" || rev.HeadSHA != "new" {
		t.Errorf("got %+v, %v", rev, err)
	}
	if _, err := os.Stat(filepath.Join(bin, "prompt")); err == nil {
		t.Error("asked Claude about nothing")
	}
}

func TestLearn(t *testing.T) {
	d := db.MustOpen(filepath.Join(t.TempDir(), "t.db"))
	defer d.Close()
	r := NewReviewer(Options{Learn: true}, d)
	rev := &Review{HeadSHA: "abc", Comments: []Comment{
		{Label: "issue", Decoration: "blocking", Subject: "Kept as is"},
		{Label: "nitpick", Decoration: "non-blocking", Subject: "Left out"},
		{Label: "issue", Decoration: "blocking", Subject: "Reworded"},
	}}
	r.learn("acme/shop#1", rev, map[int]string{0: RenderComment(rev.Comments[0], false), 2: "Say it like this"}, true)
	got := r.options().learned
	if strings.Contains(got, "Kept as is") || !strings.Contains(got, "Left out") || !strings.Contains(got, "posted as: Say it like this") {
		t.Errorf("learned:\n%s", got)
	}
	r.learn("acme/shop#1", rev, map[int]string{1: RenderComment(rev.Comments[1], false)}, false) // posted after all
	if got := r.options().learned; strings.Contains(got, "Left out") {
		t.Errorf("still counts as left out:\n%s", got)
	}
	var many []*Feedback
	for i := range 100 {
		many = append(many, &Feedback{Dropped: true, Subject: fmt.Sprint("n", i), When: time.Unix(int64(i), 0)})
	}
	if got := learned(many); strings.Count(got, "\n- ") != maxFeedback || !strings.Contains(got, "n99") {
		t.Errorf("should be the latest %d:\n%s", maxFeedback, got)
	}
	r.opts.Learn = false
	if r.options().learned != "" {
		t.Error("learns although it's off")
	}
}
