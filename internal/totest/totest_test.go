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
		{Number: 5, Column: "In Progress", Assignees: []string{"me"}},
	}, "me")
	if len(got) != 2 || got[0].Number != 1 || got[1].Number != 2 {
		t.Errorf("got %+v", got)
	}
	if b.toTest(nil, "me") == nil {
		t.Error("an empty board should count as loaded")
	}
}

func TestBoardNext(t *testing.T) {
	b := &Board{Todo: "To do", Doing: "In Progress", Limit: 2}
	issues := []github.Issue{
		{Number: 1, Column: "To do"},
		{Number: 2, Column: "To do", Assignees: []string{"ana"}},
		{Number: 3, Column: "To do", Assignees: []string{"Me"}},
		{Number: 4, Column: "In Progress", Assignees: []string{"me"}},
		{Number: 5, Column: "In Progress"}, // an epic
		{Number: 6, Column: "Ready for testing"},
	}
	start, busy := b.next(issues, "me")
	if len(start) != 2 || start[0].Number != 3 || start[1].Number != 1 || busy != 1 {
		t.Errorf("got %+v, busy %d", start, busy)
	}
	full := append(issues, github.Issue{Number: 7, Column: "In Progress", Assignees: []string{"ana"}})
	if start, busy = b.next(full, "me"); start != nil || busy != 1 {
		t.Errorf("full: got %+v, busy %d", start, busy)
	}
	b.Limit = 0
	if start, _ = b.next(full, "me"); len(start) != 2 {
		t.Errorf("no limit: got %+v", start)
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
