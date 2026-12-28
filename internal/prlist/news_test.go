package prlist

import (
	"slices"
	"testing"

	"pr-reviewer/internal/github"
)

func TestNews(t *testing.T) {
	item := func(change func(*MineItem)) MineItem {
		i := MineItem{MyPR: github.MyPR{Checks: "PENDING"}, Merge: &github.MergeStatus{Approvals: []string{"ann"}}}
		change(&i)
		return i
	}
	same := item(func(*MineItem) {})
	for _, c := range []struct {
		name     string
		old, now MineItem
		want     []string
	}{
		{"nothing", same, same, nil},
		{"ready", same, item(func(i *MineItem) { i.Ready.OK = true }), []string{"ready to merge"}},
		{"red", same, item(func(i *MineItem) { i.Checks = "FAILURE" }), []string{"checks failed"}},
		{"out of the queue", item(func(i *MineItem) { i.InQueue = true }), same, []string{"left the merge queue without being merged"}},
		{"reviews", same, item(func(i *MineItem) {
			i.Merge = &github.MergeStatus{Approvals: []string{"ann", "bob"}, Changes: []string{"cy"}}
			i.Unresolved = 2
		}), []string{"approved by @bob", "changes requested by @cy", "2 new review threads"}},
		{"status not loaded", item(func(i *MineItem) { i.Merge = nil }), same, nil},
	} {
		if got := News(c.old, c.now); !slices.Equal(got, c.want) {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}
