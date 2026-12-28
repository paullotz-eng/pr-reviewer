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

func TestHabits(t *testing.T) {
	s := newStore(t)
	id := s.AddHabit("Read")
	s.AddHabit("Run")
	now := time.Date(2026, 3, 30, 0, 30, 0, 0, time.Local) // around a clock change
	for _, d := range []string{"2026-03-28", "2026-03-29", "2026-03-26"} {
		s.ToggleHabit(id, d)
	}
	h := s.Habits()
	if len(h) != 2 || h[0].Name != "Read" || h[0].Streak(now) != 2 || h[1].Streak(now) != 0 {
		t.Errorf("habits: %+v", h)
	}
	s.ToggleHabit(id, "2026-03-30")
	if n := s.Habits()[0].Streak(now); n != 3 {
		t.Errorf("streak = %d, want 3", n)
	}
	if n := s.Habits()[0].Streak(now.AddDate(0, 0, 2)); n != 0 {
		t.Errorf("after a missed day: %d, want 0", n)
	}
	s.ToggleHabit(id, "2026-03-29")
	s.RenameHabit(id, "Read a book")
	if h := s.Habits()[0]; h.Streak(now) != 1 || h.Name != "Read a book" {
		t.Errorf("habit: %+v", h)
	}
	s.DeleteHabit(id)
	if err := s.ToggleHabit(id, "2026-03-29"); err == nil || len(s.Habits()) != 1 {
		t.Errorf("err = %v", err)
	}
}
