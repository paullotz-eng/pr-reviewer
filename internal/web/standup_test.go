package web

import (
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"pr-reviewer/internal/standup"

	"pr-reviewer/internal/db"
)

func TestStandupPage(t *testing.T) {
	s := newTestServer(t)
	contains(t, "standup page", get(t, s, "GET", "/standup", nil),
		`href="/standup" aria-current="page"`, `type="date" name="since"`, "Previous working day", `hx-post="/standup/note"`)

	since := time.Date(2026, 12, 4, 0, 0, 0, 0, time.Local)
	note := &standup.Note{
		Since: since, Generated: time.Now(), Yesterday: []string{"#1 <b>Cart</b> - merged"},
		Activity: []standup.Item{{Repo: "acme/shop", Number: 1, IsPR: true, Mine: true, Title: "Cart", State: "merged",
			URL: "https://github.com/acme/shop/pull/1", Actions: []standup.Action{{Time: since, What: "pushed", Count: 3}}}},
		Warnings: []string{"some activity is missing"},
	}
	notes, _ := json.Marshal(map[string]*standup.Note{standup.Key(since): note})
	path := filepath.Join(t.TempDir(), "standups.json")
	os.WriteFile(path, notes, 0o600)
	d := db.MustOpen(filepath.Join(t.TempDir(), "test.db"))
	db.NewTable[standup.Note](d, "standups").Import(path, "")
	s.Standups = standup.NewNotes(standup.Options{}, d)
	contains(t, "stored note", get(t, s, "POST", "/standup/note", url.Values{"since": {"2026-12-04"}}),
		"Yesterday\n- #1 &lt;b&gt;Cart&lt;/b&gt; - merged\n\nToday (guess)\n- none", "acme/shop#1", "pushed ×3", "my PR · merged",
		"some activity is missing", "Regenerate", "Copy", "1 item, 0 open PRs")

	contains(t, "bad date", get(t, s, "POST", "/standup/note", url.Values{"since": {"yesterday"}}), "bad start date")
	contains(t, "future", get(t, s, "POST", "/standup/note", url.Values{"since": {"2999-01-01"}}), "in the future")
}

func TestParseSince(t *testing.T) {
	d, err := parseSince("2026-12-04")
	if err != nil || d.Hour() != 0 || d.Day() != 4 || d.Location() != time.Local {
		t.Errorf("date: %s, %v", d, err)
	}
	ts, err := parseSince("2026-12-04T09:15:00+01:00")
	if err != nil || !ts.Equal(time.Date(2026, 12, 4, 8, 15, 0, 0, time.UTC)) {
		t.Errorf("time: %s, %v", ts, err)
	}
}
