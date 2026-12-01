package watch

import (
	"testing"
	"time"

	"pr-reviewer/internal/github"
)

func TestWatcherDue(t *testing.T) {
	now := time.Now()
	w := &Watcher{
		Since:   now.Add(-24 * time.Hour),
		Me:      "me",
		Members: map[string]bool{"me": true, "ana": true},
		Known:   func(key string) bool { return key == "o/r#2" },
	}
	cases := []struct {
		name string
		pr   github.PR
		want bool
	}{
		{"new team PR", github.PR{Repo: "o/r", Number: 1, Author: "ana", CreatedAt: now}, true},
		{"already reviewed", github.PR{Repo: "o/r", Number: 2, Author: "ana", CreatedAt: now}, false},
		{"outside team", github.PR{Repo: "o/r", Number: 3, Author: "bob", CreatedAt: now}, false},
		{"my own PR", github.PR{Repo: "o/r", Number: 4, Author: "me", CreatedAt: now}, false},
		{"draft", github.PR{Repo: "o/r", Number: 5, Author: "ana", CreatedAt: now, IsDraft: true}, false},
		{"too old", github.PR{Repo: "o/r", Number: 6, Author: "ana", CreatedAt: now.Add(-48 * time.Hour)}, false},
	}
	for _, c := range cases {
		if got := w.due(c.pr); got != c.want {
			t.Errorf("%s: due = %v, want %v", c.name, got, c.want)
		}
	}
}
