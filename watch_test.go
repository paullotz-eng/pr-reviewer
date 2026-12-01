package main

import (
	"testing"
	"time"
)

func TestWatcherDue(t *testing.T) {
	now := time.Now()
	w := &watcher{since: now.Add(-24 * time.Hour), me: "me", members: map[string]bool{"me": true, "ana": true},
		known: func(key string) bool { return key == "o/r#2" }}
	cases := []struct {
		name string
		pr   PR
		want bool
	}{
		{"new team PR", PR{Repo: "o/r", Number: 1, Author: "ana", CreatedAt: now}, true},
		{"already reviewed", PR{Repo: "o/r", Number: 2, Author: "ana", CreatedAt: now}, false},
		{"outside team", PR{Repo: "o/r", Number: 3, Author: "bob", CreatedAt: now}, false},
		{"my own PR", PR{Repo: "o/r", Number: 4, Author: "me", CreatedAt: now}, false},
		{"draft", PR{Repo: "o/r", Number: 5, Author: "ana", CreatedAt: now, IsDraft: true}, false},
		{"too old", PR{Repo: "o/r", Number: 6, Author: "ana", CreatedAt: now.Add(-48 * time.Hour)}, false},
	}
	for _, c := range cases {
		if got := w.due(c.pr); got != c.want {
			t.Errorf("%s: due = %v, want %v", c.name, got, c.want)
		}
	}
}
