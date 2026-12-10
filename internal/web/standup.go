package web

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"time"

	"pr-reviewer/internal/standup"
)

// The standup view: a note of what you did since the previous working day,
// written by Claude from your GitHub activity, ready to copy.

const dateLayout = "2006-01-02"

// parseSince reads a range start: a date (from its local midnight) or an
// RFC 3339 time, as "since last standup" sends.
func parseSince(s string) (time.Time, error) {
	if t, err := time.ParseInLocation(dateLayout, s, time.Local); err == nil {
		return t, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.Local(), nil
	}
	return time.Time{}, fmt.Errorf("bad start date %q", s)
}

func (s *Server) handleStandup(w http.ResponseWriter, r *http.Request) {
	now := time.Now()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	s.renderPage(w, "standup", map[string]any{
		"Since":  standup.PreviousWorkday(now).Format(dateLayout),
		"Today":  today.Format(dateLayout),
		"Last":   s.Standups.Last(today),
		"Recent": s.Standups.Recent(),
	})
}

// handleStandupNote returns the stored note for a range start, or writes one.
func (s *Server) handleStandupNote(w http.ResponseWriter, r *http.Request) {
	since, err := parseSince(r.FormValue("since"))
	if err != nil {
		render(w, "standup-error", err.Error())
		return
	}
	if since.After(time.Now()) {
		render(w, "standup-error", "the start date is in the future")
		return
	}
	note := s.Standups.Get(since)
	if note == nil || r.FormValue("force") != "" {
		w.Header().Set("HX-Trigger", "usage")
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
		defer cancel()
		note, err = s.Standups.Generate(ctx, since)
	}
	if err != nil {
		log.Printf("standup: %v", err)
		render(w, "standup-error", err.Error())
		return
	}
	render(w, "standup", note)
}
