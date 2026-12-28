package prlist

import (
	"slices"
	"strings"
)

// News is what happened to one of your PRs that is worth a notification.
func News(old, now MineItem) []string {
	var out []string
	if now.Ready.OK && !old.Ready.OK {
		out = append(out, "ready to merge")
	}
	if old.InQueue && !now.InQueue {
		out = append(out, "left the merge queue without being merged")
	}
	failing := func(p MineItem) bool { return p.Checks == "FAILURE" || p.Checks == "ERROR" }
	if failing(now) && !failing(old) {
		out = append(out, "checks failed")
	}
	if old.Merge != nil && now.Merge != nil {
		added := func(a, b []string) []string {
			return slices.DeleteFunc(slices.Clone(b), func(s string) bool { return slices.Contains(a, s) })
		}
		if who := added(old.Merge.Approvals, now.Merge.Approvals); len(who) > 0 {
			out = append(out, "approved by @"+strings.Join(who, ", @"))
		}
		if who := added(old.Merge.Changes, now.Merge.Changes); len(who) > 0 {
			out = append(out, "changes requested by @"+strings.Join(who, ", @"))
		}
	}
	if n := now.Unresolved - old.Unresolved; n > 0 {
		out = append(out, plural(n, "new review thread"))
	}
	return out
}
