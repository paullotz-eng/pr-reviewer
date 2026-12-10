// Package standup has Claude write your daily standup note from what you did
// on GitHub since the previous working day.
package standup

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"pr-reviewer/internal/claude"
	"pr-reviewer/internal/github"
)

// Note is a standup note, and the activity it was written from.
type Note struct {
	Since     time.Time `json:"since"`
	Generated time.Time `json:"generated"`

	Yesterday []string `json:"yesterday"`
	Today     []string `json:"today"` // a guess from your open PRs
	Blockers  []string `json:"blockers"`

	Activity []Item        `json:"activity"`
	Open     []github.MyPR `json:"open"`
	Warnings []string      `json:"warnings,omitempty"` // activity that may be missing
}

// Text is the note as it is pasted into the standup channel.
func (n *Note) Text() string {
	var b strings.Builder
	section := func(title string, lines []string) {
		fmt.Fprintf(&b, "%s\n", title)
		if len(lines) == 0 {
			b.WriteString("- none\n")
		}
		for _, l := range lines {
			fmt.Fprintf(&b, "- %s\n", l)
		}
	}
	section("Yesterday", n.Yesterday)
	b.WriteString("\n")
	section("Today (guess)", n.Today)
	b.WriteString("\n")
	section("Blockers", n.Blockers)
	return strings.TrimSpace(b.String())
}

// Options configure where activity is read from and who writes the note.
type Options struct {
	Claude *claude.Client
	Me     string // your GitHub login
	Repo   string // only this repo's activity ("" = Org's)
	Org    string // only this org's activity ("" = all)
}

// Notes writes standup notes and keeps them on disk, by the start of the
// range they cover, so reopening one is instant.
type Notes struct {
	opts Options
	path string
	gen  sync.Mutex // one note at a time

	mu    sync.Mutex
	notes map[string]*Note // by Key(since)
}

// keep is how long notes are kept on disk.
const keep = 30 * 24 * time.Hour

// NewNotes returns notes kept in the file at path.
func NewNotes(opts Options, path string) *Notes {
	s := &Notes{opts: opts, path: path, notes: map[string]*Note{}}
	if b, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(b, &s.notes); err != nil {
			log.Printf("ignoring corrupt %s: %v", path, err)
		}
	}
	return s
}

// Key identifies the note covering activity since a time.
func Key(since time.Time) string { return since.Local().Format("2006-01-02T15:04") }

// Get returns the stored note for a range start, or nil.
func (s *Notes) Get(since time.Time) *Note {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.notes[Key(since)]
}

// Recent returns the stored notes, newest range first.
func (s *Notes) Recent() []*Note {
	s.mu.Lock()
	defer s.mu.Unlock()
	var notes []*Note
	for _, n := range s.notes {
		notes = append(notes, n)
	}
	slices.SortFunc(notes, func(a, b *Note) int { return b.Since.Compare(a.Since) })
	return notes
}

// Last returns when the last note before t was written (zero if none): the
// start of a "since last standup" range.
func (s *Notes) Last(before time.Time) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	var last time.Time
	for _, n := range s.notes {
		if n.Generated.Before(before) && n.Generated.After(last) {
			last = n.Generated
		}
	}
	return last
}

// Generate collects your activity since a time, has Claude write the note, and
// stores it.
func (s *Notes) Generate(ctx context.Context, since time.Time) (*Note, error) {
	s.gen.Lock()
	defer s.gen.Unlock()
	if s.opts.Me == "" {
		return nil, fmt.Errorf("your GitHub login is unknown: is gh logged in?")
	}
	now := time.Now()
	n := &Note{Since: since, Generated: now}

	src, warnings, err := s.collect(ctx, since)
	if err != nil {
		return nil, err
	}
	n.Warnings = warnings
	n.Activity = group(src, s.opts.Me, since)
	n.Open, err = github.MyOpenPRs(ctx, s.opts.Repo, s.opts.Org, s.opts.Me)
	if err != nil {
		return nil, err
	}

	if len(n.Activity) > 0 || len(n.Open) > 0 {
		out, err := s.opts.Claude.Run(ctx, claude.Request{
			System: systemPrompt,
			Prompt: describe(n, now),
			Schema: schema,
			Dir:    os.TempDir(),
		})
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(out, n); err != nil {
			return nil, fmt.Errorf("parse standup: %v", err)
		}
	}
	log.Printf("standup since %s: %d items, %d open PRs", Key(since), len(n.Activity), len(n.Open))

	s.mu.Lock()
	defer s.mu.Unlock()
	s.notes[Key(since)] = n
	s.save(now)
	return n, nil
}

// collect reads your events and PR searches. Problems that only cost some
// detail become warnings.
func (s *Notes) collect(ctx context.Context, since time.Time) (src sources, warnings []string, err error) {
	o := s.opts
	events, complete, err := github.MyEvents(ctx, o.Me, since)
	if err != nil {
		return src, nil, err
	}
	if !complete {
		warnings = append(warnings, "GitHub keeps only your last 300 events, so older activity in this range is missing.")
	}
	if time.Since(since) > 90*24*time.Hour {
		warnings = append(warnings, "GitHub keeps events for 90 days only, so older activity is missing.")
	}
	for _, a := range events {
		if github.InScope(a.Repo, o.Repo, o.Org) {
			src.events = append(src.events, a)
		}
	}

	src.authored, src.reviewed, err = github.MyRecentPRs(ctx, o.Repo, o.Org, o.Me, since)
	if err != nil {
		return src, nil, err
	}
	src.looked, err = github.Lookup(ctx, missing(src.events, src.authored, src.reviewed))
	if err != nil {
		warnings = append(warnings, "Some PR and issue titles could not be loaded: "+err.Error())
	}
	return src, warnings, nil
}

// save writes the notes to disk, dropping old ones. The caller holds s.mu.
func (s *Notes) save(now time.Time) {
	for key, n := range s.notes {
		if now.Sub(n.Generated) > keep {
			delete(s.notes, key)
		}
	}
	b, _ := json.Marshal(s.notes)
	err := os.MkdirAll(filepath.Dir(s.path), 0o700)
	if err == nil {
		err = os.WriteFile(s.path, b, 0o600)
	}
	if err != nil {
		log.Printf("saving standups: %v", err)
	}
}

// systemPrompt is the standup writer's instructions; edit prompt.md and rebuild.
//
//go:embed prompt.md
var systemPrompt string

const schema = `{
  "type": "object",
  "required": ["yesterday", "today", "blockers"],
  "properties": {
    "yesterday": {"type": "array", "items": {"type": "string"}},
    "today": {"type": "array", "items": {"type": "string"}},
    "blockers": {"type": "array", "items": {"type": "string"}}
  }
}`
