package review

import (
	"strings"
	"testing"

	"pr-reviewer/internal/github"

	"pr-reviewer/internal/db"
)

func TestFileDiff(t *testing.T) {
	diff := "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-x\n+y\n" +
		"diff --git a/src/b.go b/src/b.go\n--- a/src/b.go\n+++ b/src/b.go\n@@ -1 +1 @@\n-p\n+q\n"
	if got := fileDiff(diff, "src/b.go"); !strings.HasPrefix(got, "diff --git a/src/b.go") || strings.Contains(got, "a.go b/a.go") || !strings.HasSuffix(got, "+q\n") {
		t.Errorf("fileDiff = %q", got)
	}
	if got := fileDiff(diff, "b.go"); got != "" {
		t.Errorf("a path suffix must not match: %q", got)
	}
}

func TestThreadPrompt(t *testing.T) {
	pr := &github.PRDetails{Title: "Fix cart", BaseRefName: "main", HeadRefName: "fix", HeadRefOid: "abc"}
	pr.Author.Login = "me"
	thread := github.Thread{Path: "a.go", Line: 3, Outdated: true, Comments: []github.ThreadComment{
		{Author: "ann", Body: "Round `total`.", DiffHunk: "@@ -1 +1 @@\n+total"},
		{Author: "me", Body: "Why?"},
	}}
	got := threadPrompt("acme/shop", 7, pr, thread, "diff --git a/a.go b/a.go")
	for _, want := range []string{
		`PR acme/shop#7 by @me: "Fix cart"`,
		"Review thread on a.go:3 (outdated",
		"+total",
		"<comment author=\"ann\">\nRound `total`.\n</comment>\n<comment author=\"me\">",
		"current diff of a.go",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("prompt is missing %q:\n%s", want, got)
		}
	}
}

func TestDrafterStore(t *testing.T) {
	store := db.MustOpen(t.TempDir() + "/test.db")
	d := NewDrafter(Options{}, store)
	d.update("T1", func(*Draft) *Draft { return &Draft{Verdict: "agree", Reply: "draft"} })
	d.MarkReplied("T1", "edited", "https://example.test/r1")
	d.MarkResolved("T2")

	d = NewDrafter(Options{}, store)
	if got := d.Stored("T1"); got == nil || got.Verdict != "agree" || got.Reply != "edited" || got.ReplyURL == "" {
		t.Errorf("T1 = %+v", got)
	}
	if got := d.Stored("T2"); got == nil || !got.Resolved || got.Verdict != "" {
		t.Errorf("T2 = %+v", got)
	}
}
