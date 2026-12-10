package standup

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"pr-reviewer/internal/github"
)

func TestPreviousWorkday(t *testing.T) {
	day := func(d, h int) time.Time { return time.Date(2026, 12, d, h, 30, 0, 0, time.Local) }
	cases := []struct {
		now  time.Time
		want int // day of December 2026
	}{
		{day(7, 9), 4},    // Monday -> Friday
		{day(8, 0), 7},    // Tuesday, just after midnight -> Monday
		{day(11, 23), 10}, // Friday -> Thursday
		{day(12, 10), 11}, // Saturday -> Friday
		{day(13, 10), 11}, // Sunday -> Friday
		{time.Date(2027, 1, 1, 9, 0, 0, 0, time.Local), 31}, // across the year
	}
	for _, c := range cases {
		got := PreviousWorkday(c.now)
		if got.Day() != c.want || got.Hour() != 0 || got.Minute() != 0 {
			t.Errorf("PreviousWorkday(%s) = %s, want day %d at 00:00", c.now.Format("Mon 2 Jan"), got, c.want)
		}
	}
}

func TestGroup(t *testing.T) {
	since := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	at := func(h int) time.Time { return since.Add(time.Duration(h) * time.Hour) }
	act := func(h int, n int, branch, what, detail string) github.Activity {
		return github.Activity{Time: at(h), Repo: "acme/shop", Number: n, IsPR: n > 0, Branch: branch, Action: what, Detail: detail}
	}
	pr := func(n int, author, branch string) github.MyPR {
		return github.MyPR{PR: github.PR{Repo: "acme/shop", Number: n, Title: fmt.Sprint("PR ", n), Author: author,
			CreatedAt: since.Add(-72 * time.Hour), UpdatedAt: at(20)}, State: "OPEN", HeadRef: branch}
	}

	merged := pr(1, "me", "fix-cart")
	merged.State, merged.MergedAt = "MERGED", at(30) // the events API hasn't caught up yet
	quiet := pr(2, "me", "quiet")                    // changed by others only
	reviewedLate := pr(3, "ann", "search")
	reviewedLate.MyReview, reviewedLate.MyReviewAt = "APPROVED", at(5)
	reviewedBefore := pr(4, "bob", "old")
	reviewedBefore.MyReview, reviewedBefore.MyReviewAt = "COMMENTED", since.Add(-time.Hour)
	reviewedSeen := pr(5, "ann", "seen")
	reviewedSeen.MyReview, reviewedSeen.MyReviewAt = "APPROVED", at(6)

	src := sources{
		events: []github.Activity{
			act(3, 0, "fix-cart", "pushed", ""),
			act(1, 0, "fix-cart", "created branch", ""),
			act(2, 0, "fix-cart", "pushed", ""),
			act(4, 1, "", "commented", "Done"),
			act(4, 1, "", "reviewed", ""), // replying in your own thread is a review too
			act(6, 5, "", "approved", ""),
			act(7, 0, "spike", "pushed", ""),
			act(8, 9, "", "commented", "Can repro"),
		},
		authored: []github.MyPR{merged, quiet},
		reviewed: []github.MyPR{reviewedLate, reviewedBefore, reviewedSeen},
		looked:   map[string]github.Item{"acme/shop#9": {Title: "Cart is empty", State: "OPEN", Author: "cat"}},
	}
	src.events[7].IsPR = false

	var got []string
	for _, it := range group(src, "me", since) {
		var actions []string
		for _, a := range it.Actions {
			actions = append(actions, fmt.Sprintf("%s×%d", a.What, a.Count))
		}
		got = append(got, fmt.Sprintf("%s [%s, %s] %s", it.Name(), it.Kind(), it.State, strings.Join(actions, " ")))
	}
	want := []string{
		"acme/shop#1 [my PR, merged] created branch×1 pushed×2 commented×1 merged×1",
		"acme/shop#2 [my PR, open] updated (by anyone)×1",
		"acme/shop#9 [issue, open] commented×1",
		"acme/shop branch spike [branch, ] pushed×1",
		"acme/shop#5 [PR by @ann, open] approved×1",
		"acme/shop#3 [PR by @ann, open] approved×1",
	}
	if !slices.Equal(got, want) {
		t.Errorf("items:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestMissing(t *testing.T) {
	events := []github.Activity{
		{Repo: "acme/shop", Number: 1},
		{Repo: "acme/shop", Number: 1},
		{Repo: "acme/shop", Number: 2},
		{Repo: "acme/shop", Number: 3, Title: "has one"},
		{Repo: "acme/shop", Branch: "x"},
	}
	found := []github.MyPR{{PR: github.PR{Repo: "acme/shop", Number: 2}}}
	if got := missing(events, found); !slices.Equal(got, []string{"acme/shop#1"}) {
		t.Errorf("missing = %v", got)
	}
}

func TestNoteText(t *testing.T) {
	n := &Note{Yesterday: []string{"#1 Cart - merged", "Reviewed #3"}, Today: []string{"#2 Search - finish"}}
	want := "Yesterday\n- #1 Cart - merged\n- Reviewed #3\n\nToday (guess)\n- #2 Search - finish\n\nBlockers\n- none"
	if got := n.Text(); got != want {
		t.Errorf("Text() =\n%s\nwant:\n%s", got, want)
	}
}

func TestDescribe(t *testing.T) {
	now := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	n := &Note{
		Since: PreviousWorkday(now),
		Activity: []Item{{Repo: "acme/shop", Number: 1, IsPR: true, Mine: true, Title: "Cart", State: "open", Branch: "cart",
			Actions: []Action{{Time: now.Add(-20 * time.Hour), What: "pushed", Count: 3}}}},
		Open: []github.MyPR{{PR: github.PR{Repo: "acme/shop", Number: 2, Title: "Search", CreatedAt: now.Add(-96 * time.Hour), UpdatedAt: now},
			ReviewDecision: "REVIEW_REQUIRED", ReviewRequests: 2}},
	}
	got := describe(n, now)
	for _, want := range []string{
		`## acme/shop#1 "Cart" (my PR, open, branch cart)`,
		"pushed ×3",
		`acme/shop#2 "Search": waiting for review, opened 4 days ago, 2 review requests pending`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("prompt is missing %q:\n%s", want, got)
		}
	}
}

// Notes survive a restart, and "since last standup" is the last one written before today.
func TestNotesStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "standups.json")
	mon := time.Date(2026, 12, 7, 9, 0, 0, 0, time.Local)
	fri := PreviousWorkday(mon)
	s := NewNotes(Options{}, path)
	s.notes[Key(fri)] = &Note{Since: fri, Generated: mon, Yesterday: []string{"x"}}
	s.notes["old"] = &Note{Generated: mon.Add(-40 * 24 * time.Hour)}
	s.save(mon)

	s = NewNotes(Options{}, path)
	if n := s.Get(fri); n == nil || n.Yesterday[0] != "x" {
		t.Fatalf("stored note = %+v", n)
	}
	if len(s.Recent()) != 1 {
		t.Errorf("old notes should be dropped: %d left", len(s.Recent()))
	}
	if got := s.Last(mon.Add(24 * time.Hour)); !got.Equal(mon) {
		t.Errorf("Last = %s", got)
	}
	if got := s.Last(mon); !got.IsZero() {
		t.Errorf("Last before the only note = %s", got)
	}
	if _, err := os.Stat(path); err != nil {
		t.Error(err)
	}
}
