package totest

import (
	"testing"

	"pr-reviewer/internal/github"
)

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

func TestParseBoard(t *testing.T) {
	if b, err := ParseBoard("acme/12", "Ready"); err != nil || b.Owner != "acme" || b.Number != 12 {
		t.Errorf("got %+v, %v", b, err)
	}
	for _, bad := range [][2]string{{"acme", "Ready"}, {"/12", "Ready"}, {"acme/x", "Ready"}, {"acme/12", ""}} {
		if _, err := ParseBoard(bad[0], bad[1]); err == nil {
			t.Errorf("ParseBoard(%q, %q) should fail", bad[0], bad[1])
		}
	}
}
