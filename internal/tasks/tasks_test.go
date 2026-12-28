package tasks

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"pr-reviewer/internal/db"
)

func newStore(t *testing.T) *Store {
	d := db.MustOpen(filepath.Join(t.TempDir(), "t.db"))
	t.Cleanup(func() { d.Close() })
	return New(d)
}

func titles(s *Store, status Status) (out string) {
	for _, c := range s.Column(status) {
		out += c.Title
	}
	return out
}

func TestBoard(t *testing.T) {
	s := newStore(t)
	ids := map[string]string{}
	for _, title := range []string{"d", "c", "b", "a"} { // new ones go on top
		ids[title] = s.Add(title)
	}
	move := func(card string, to Status, index int, wantErr, todo, doing, done string) {
		t.Helper()
		err := s.Move(ids[card], to, index)
		if (err == nil) != (wantErr == "") || err != nil && !strings.Contains(err.Error(), wantErr) {
			t.Errorf("err = %v, want %q", err, wantErr)
		}
		if a, b, c := titles(s, "todo"), titles(s, "doing"), titles(s, "done"); a != todo || b != doing || c != done {
			t.Errorf("board is %q %q %q, want %q %q %q", a, b, c, todo, doing, done)
		}
	}
	move("a", "todo", 2, "", "bcad", "", "")
	move("a", "todo", 0, "", "abcd", "", "")
	move("a", "todo", 99, "", "bcda", "", "")
	s.SetLimit(2)
	move("b", "doing", 0, "", "cda", "b", "")
	move("c", "doing", 0, "", "da", "cb", "")
	move("d", "doing", 0, "doing is full (2 of 2)", "da", "cb", "")
	move("b", "doing", 0, "", "da", "bc", "") // reordering a full column is fine
	move("b", "done", 0, "", "da", "c", "b")
	done := s.Column("done")[0].Done
	if done.IsZero() {
		t.Error("a finished card has no date")
	}
	move("b", "done", 0, "", "da", "c", "b")
	if !s.Column("done")[0].Done.Equal(done) {
		t.Error("moving within done changed the date")
	}
	move("b", "todo", 1, "", "dba", "c", "")
	if !s.Column("todo")[1].Done.IsZero() {
		t.Error("a reopened card is still marked as done")
	}
	move("c", "done", 0, "", "dba", "", "c")
	s.ClearDone()
	s.Delete(ids["b"])
	move("b", "doing", 0, "deleted", "da", "", "")

	for n, want := range map[int]int{0: 1, 5: 5, 40: 9} {
		if s.SetLimit(n); s.Limit() != want {
			t.Errorf("limit %d became %d, want %d", n, s.Limit(), want)
		}
	}
}

func TestEdit(t *testing.T) {
	s, now := newStore(t), time.Date(2026, 12, 31, 9, 0, 0, 0, time.Local)
	id := s.Add("Old")
	get := func() Card { return s.Column("todo")[0] }
	check := func(text, wantErr, title, due, notes string) {
		t.Helper()
		err := s.Edit(id, text, now)
		if (err == nil) != (wantErr == "") || err != nil && !strings.Contains(err.Error(), wantErr) {
			t.Errorf("err = %v, want %q", err, wantErr)
		}
		if c := get(); c.Title != title || c.Due != due || c.Notes != notes {
			t.Errorf("got %+v, want %q %q %q", c, title, due, notes)
		}
	}
	check("New\ndue: Tomorrow\n\nline 1\n\ndue: in the notes", "", "New", "2027-01-01", "line 1\n\ndue: in the notes")
	check(get().Text(), "", "New", "2027-01-01", "line 1\n\ndue: in the notes")
	check("New\ndue: 31.12.\nmore", "isn't like", "New", "2027-01-01", "more")
	check(" \n ", "needs a title", "New", "2027-01-01", "more")
	check("Just a title\nand notes", "", "Just a title", "", "and notes")
	check(get().Text(), "", "Just a title", "", "and notes")
}

func TestLinked(t *testing.T) {
	s := newStore(t)
	l := Link{Ref: "a/b#1", URL: "https://x/1"}
	if in, added := s.AddLinked("One", l); in != "todo" || !added {
		t.Errorf("got %s %v", in, added)
	}
	c := s.Column("todo")[0]
	s.Move(c.ID, "doing", 0)
	if in, added := s.AddLinked("One", l); in != "doing" || added {
		t.Errorf("again: got %s %v", in, added)
	}
	s.Edit(c.ID, "Renamed", time.Now())
	if c := s.Column("doing")[0]; c.Link != l || c.Title != "Renamed" {
		t.Errorf("editing changed the link: %+v", c)
	}
	s.Move(c.ID, "done", 0)
	if _, added := s.AddLinked("One", l); !added {
		t.Error("a finished task should not keep you from adding it again")
	}
}
