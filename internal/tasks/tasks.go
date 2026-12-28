// Package tasks keeps your own tasks, on a kanban board with a limit on what
// you do at once, and your habits. Every change reads the database first, so
// two open apps don't undo each other's changes.
package tasks

import (
	"cmp"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"pr-reviewer/internal/db"
)

// Status is a column of the board.
type Status string

// Statuses are the columns, in order.
var Statuses = []Status{"todo", "doing", "done"}

// Card is a task.
type Card struct {
	ID       string    `json:"id"`
	Title    string    `json:"title"`
	Notes    string    `json:"notes,omitempty"`
	Due      string    `json:"due,omitempty"` // a Day
	Status   Status    `json:"status"`
	Position int       `json:"position"` // in its column, lowest on top
	Created  time.Time `json:"created"`
	Done     time.Time `json:"done,omitzero"` // when it was finished
}

// Habit is something to do every day.
type Habit struct {
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	Days    []string  `json:"days"` // each Day it was done
	Created time.Time `json:"created"`
}

type settings struct {
	Limit int `json:"limit"` // cards in doing
}

// The limit on the cards in doing.
const (
	defaultLimit = 3
	maxLimit     = 9
)

var errGone = errors.New("it was deleted meanwhile")

// Store is the board and the habits.
type Store struct {
	cards    *db.Table[Card]
	habits   *db.Table[Habit]
	settings *db.Table[settings]
}

// New returns the tasks and habits stored in d.
func New(d *db.DB) *Store {
	return &Store{db.NewTable[Card](d, "tasks"), db.NewTable[Habit](d, "habits"), db.NewTable[settings](d, "settings")}
}

// Column returns the cards of a column, top first.
func (s *Store) Column(status Status) []Card {
	var cards []Card
	for _, c := range s.cards.All() {
		if c.Status == status {
			cards = append(cards, *c)
		}
	}
	slices.SortFunc(cards, func(a, b Card) int {
		return cmp.Or(cmp.Compare(a.Position, b.Position), b.Created.Compare(a.Created), cmp.Compare(a.ID, b.ID))
	})
	return cards
}

// Limit is how many cards may be in doing.
func (s *Store) Limit() int {
	if v := s.settings.Get("tasks"); v != nil {
		return max(1, min(v.Limit, maxLimit))
	}
	return defaultLimit
}

// SetLimit changes the limit. Cards over it stay in doing.
func (s *Store) SetLimit(n int) { s.settings.Put("tasks", &settings{max(1, min(n, maxLimit))}) }

// Add puts a new card on top of the first column and returns its ID.
func (s *Store) Add(title string) string {
	c := Card{ID: rand.Text(), Title: title, Status: Statuses[0], Created: time.Now()}
	if col := s.Column(c.Status); len(col) > 0 {
		c.Position = col[0].Position - 1
	}
	s.cards.Put(c.ID, &c)
	return c.ID
}

// Move puts a card at index in a column (counted without the card).
func (s *Store) Move(id string, to Status, index int) error {
	c := s.cards.Get(id)
	if c == nil {
		return errGone
	}
	col := slices.DeleteFunc(s.Column(to), func(o Card) bool { return o.ID == id })
	if limit := s.Limit(); to == "doing" && c.Status != to && len(col) >= limit {
		return fmt.Errorf("doing is full (%d of %d): finish something first", len(col), limit)
	}
	if to != "done" {
		c.Done = time.Time{}
	} else if c.Status != to {
		c.Done = time.Now()
	}
	c.Status = to
	col = slices.Insert(col, max(0, min(index, len(col))), *c)
	for i, o := range col {
		if o.Position != i || o.ID == id {
			o.Position = i
			s.cards.Put(o.ID, &o)
		}
	}
	return nil
}

// Delete removes a card.
func (s *Store) Delete(id string) { s.cards.Delete(id) }

// ClearDone removes the finished cards.
func (s *Store) ClearDone() {
	for _, c := range s.Column("done") {
		s.cards.Delete(c.ID)
	}
}

// Text is the card as you edit it: the title, the due date, then the notes.
func (c Card) Text() string {
	return strings.TrimSpace(fmt.Sprintf("%s\ndue: %s\n\n%s", c.Title, c.Due, c.Notes))
}

// Edit takes over an edited Text. If only the date can't be read, the rest is
// saved and the old date stays.
func (s *Store) Edit(id, text string, now time.Time) error {
	c := s.cards.Get(id)
	if c == nil {
		return errGone
	}
	title, rest, _ := strings.Cut(strings.TrimSpace(text), "\n")
	if title = strings.TrimSpace(title); title == "" {
		return errors.New("a task needs a title on the first line: nothing was changed")
	}
	c.Title = title
	var bad error
	due := ""
	if line, after, _ := strings.Cut(rest, "\n"); strings.HasPrefix(strings.ToLower(line), "due:") {
		rest = after
		due, bad = parseDue(line[len("due:"):], now)
	}
	if bad == nil {
		c.Due = due
	}
	c.Notes = strings.TrimSpace(rest)
	s.cards.Put(id, c)
	return bad
}

func parseDue(s string, now time.Time) (string, error) {
	switch s = strings.ToLower(strings.TrimSpace(s)); s {
	case "":
		return "", nil
	case "today":
		return Day(now), nil
	case "tomorrow":
		return Day(now.AddDate(0, 0, 1)), nil
	}
	if _, err := time.Parse(time.DateOnly, s); err != nil {
		return "", fmt.Errorf("the due date %q isn't like 2026-12-31, today or tomorrow: the old one was kept", s)
	}
	return s, nil
}

// Habits returns the habits, oldest first.
func (s *Store) Habits() []Habit {
	var habits []Habit
	for _, h := range s.habits.All() {
		habits = append(habits, *h)
	}
	slices.SortFunc(habits, func(a, b Habit) int { return cmp.Or(a.Created.Compare(b.Created), cmp.Compare(a.ID, b.ID)) })
	return habits
}

// AddHabit returns the ID of the new habit.
func (s *Store) AddHabit(name string) string {
	h := Habit{ID: rand.Text(), Name: name, Created: time.Now()}
	s.habits.Put(h.ID, &h)
	return h.ID
}

// RenameHabit gives a habit another name.
func (s *Store) RenameHabit(id, name string) error {
	h := s.habits.Get(id)
	if h == nil {
		return errGone
	}
	h.Name = name
	s.habits.Put(id, h)
	return nil
}

// ToggleHabit ticks a day off, or takes the tick back.
func (s *Store) ToggleHabit(id, day string) error {
	h := s.habits.Get(id)
	if h == nil {
		return errGone
	}
	if i := slices.Index(h.Days, day); i >= 0 {
		h.Days = slices.Delete(h.Days, i, i+1)
	} else {
		h.Days = append(h.Days, day)
	}
	s.habits.Put(id, h)
	return nil
}

// DeleteHabit removes a habit and its history.
func (s *Store) DeleteHabit(id string) { s.habits.Delete(id) }

// Streak is how many days in a row it was done, up to now. A day that isn't
// over yet doesn't break it.
func (h Habit) Streak(now time.Time) int {
	n, day := 0, now
	if !slices.Contains(h.Days, Day(now)) {
		day = now.AddDate(0, 0, -1)
	}
	for ; slices.Contains(h.Days, Day(day)); day = day.AddDate(0, 0, -1) {
		n++
	}
	return n
}

// Day is a calendar day, like 2026-12-31.
func Day(t time.Time) string { return t.Format(time.DateOnly) }
