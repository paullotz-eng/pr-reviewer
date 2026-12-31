package web

import (
	"bytes"
	"fmt"
	"net/http"
	"os"
	"slices"
	"time"

	"worklist/internal/prlist"
	"worklist/internal/queue"
	"worklist/internal/totest"
)

// The four tabs. They show what was loaded last, at once, and look again while
// a refresh runs.

// row is a line of any list.
type row struct {
	Href   string
	Title  string
	Why    string // what it needs
	Tone   string // its colour: good, warn, bad, info or ""
	Meta   []string
	Status string // of the agent's review or test
	Kind   string // the status' colour
	ID     string // to hide it, "" = can't
	Hidden string // until when: "tomorrow", "always" or ""
}

type listData struct {
	Rows    []row
	AsOf    string
	Loading bool // nothing to show yet
	Hidden  int  // how many are hidden
	All     bool // they are shown
	Old     int
	Empty   string
}

func (s *Server) list(w http.ResponseWriter, tab, title string, d listData) {
	p := page{Title: title, Tab: tab, Poll: s.refresh(false)}
	d.AsOf, p.Err = s.state()
	if len(d.Rows) == 0 && p.Err != "" { // it may not be empty at all
		d.Empty = ""
	}
	p.Data = d
	render(w, http.StatusOK, "list", p)
}

// reviews, mine and issues are the lists as loaded last, nil if they never were:
// loading them is up to refresh.
func (s *Server) reviews(r *http.Request) []prlist.Item {
	if s.PRs.Loaded().IsZero() {
		return nil
	}
	items, _ := s.PRs.Load(r.Context(), prlist.Filter{}, false)
	return prlist.Filter{Sort: "updated"}.Apply(items)
}

func (s *Server) mine(r *http.Request) []prlist.MineItem {
	if s.Mine.Loaded().IsZero() {
		return nil
	}
	items, _ := s.Mine.Load(r.Context(), false)
	return items
}

func (s *Server) issues(r *http.Request) []totest.Item {
	if !s.board() || s.ToTest.Loaded().IsZero() {
		return nil
	}
	items, _ := s.ToTest.Load(r.Context(), false)
	return items
}

func (s *Server) queue(r *http.Request) ([]queue.Item, int) {
	src := queue.Sources{Mine: s.mine(r), Reviews: s.reviews(r), Issues: s.issues(r)}
	src.Start, src.Busy = s.ToTest.Next()
	return queue.Build(src, time.Now())
}

func (s *Server) queuePage(w http.ResponseWriter, r *http.Request) {
	d := listData{All: r.URL.Query().Has("hidden"), Empty: "Nothing needs you right now.",
		Loading: s.PRs.Loaded().IsZero() || s.Mine.Loaded().IsZero()}
	items, old := s.queue(r)
	d.Old = old
	hidden := s.Hidden.Now(time.Now())
	var away []row
	for _, it := range items {
		l := queueRow(it)
		l.ID, l.Hidden = it.ID(), hidden.Until(it)
		if l.Hidden != "" {
			away = append(away, l)
		} else {
			d.Rows = append(d.Rows, l)
		}
	}
	d.Hidden = len(away)
	if d.All {
		d.Rows = append(d.Rows, away...)
	}
	s.list(w, "/", "Queue", d)
}

func queueRow(it queue.Item) row {
	var l row
	switch {
	case it.Mine != nil:
		l = mineRow(*it.Mine)
		l.Meta = append([]string{"your PR"}, l.Meta...)
	case it.Review != nil:
		l = reviewRow(*it.Review)
	case it.Issue != nil:
		l = issueRow(*it.Issue)
	case it.Start != nil:
		l = row{Href: it.Start.URL, Title: it.Start.Title, Meta: []string{shortRef(it.Start.Key())}}
	}
	l.Why = it.Why
	switch it.Rank {
	case queue.Unblock:
		l.Tone = "good"
	case queue.Broken:
		l.Tone = "bad"
	case queue.TeamNew, queue.TeamAgain, queue.Threads, queue.TeamReviewed, queue.OtherNew:
		l.Tone = "warn"
	case queue.Test, queue.Start:
		l.Tone = "info"
	default:
		l.Tone = ""
	}
	return l
}

func reviewRow(pr prlist.Item) row {
	l := row{Href: "/pr/" + path(pr.Repo, pr.Number), Title: pr.Title, Status: pr.Status, Kind: pr.StatusKind,
		Meta: []string{"@" + pr.Author, shortRef(pr.Key()), ago(pr.UpdatedAt)}}
	switch a := pr.Approval; {
	case pr.IsDraft:
		l.Why = "draft"
	case a != nil && a.Dismissed:
		l.Why, l.Tone = "your approval was dismissed", "warn"
	case a != nil && a.NewCommits:
		l.Why = "new commits since you approved"
	case a != nil:
		l.Why, l.Tone = "you approved it", "good"
	}
	return l
}

func mineRow(pr prlist.MineItem) row {
	return row{Href: "/mine/" + path(pr.Repo, pr.Number), Title: pr.Title, Why: pr.Ready.Text, Tone: tone(pr.Ready.Kind),
		Meta: []string{shortRef(pr.Key()), ago(pr.UpdatedAt)}}
}

func issueRow(is totest.Item) row {
	l := row{Href: is.URL, Title: is.Title, Status: is.Status, Kind: is.StatusKind, Meta: []string{shortRef(is.Key())}}
	if is.Status != "" && is.StatusKind != "running" {
		l.Href = "/report/" + path(is.Repo, is.Number)
	}
	if is.Column != "" {
		l.Meta = append(l.Meta, is.Column)
	}
	if is.Mine {
		l.Why = "you solved it"
	}
	return l
}

func path(repo string, n int) string { return fmt.Sprintf("%s/%d", repo, n) }

func rows[T any](items []T, to func(T) row) []row {
	var out []row
	for _, i := range items {
		out = append(out, to(i))
	}
	return out
}

func (s *Server) reviewsPage(w http.ResponseWriter, r *http.Request) {
	s.list(w, "/reviews", "To review", listData{Rows: rows(s.reviews(r), reviewRow), Loading: s.PRs.Loaded().IsZero(),
		Empty: "No open PRs to review."})
}

func (s *Server) minePage(w http.ResponseWriter, r *http.Request) {
	s.list(w, "/mine", "My PRs", listData{Rows: rows(s.mine(r), mineRow), Loading: s.Mine.Loaded().IsZero(),
		Empty: "You have no open PRs."})
}

func (s *Server) testPage(w http.ResponseWriter, r *http.Request) {
	d := listData{Rows: rows(s.issues(r), issueRow), Empty: "Nothing to test."}
	if s.board() {
		d.Loading = s.ToTest.Loaded().IsZero()
	} else {
		d.Empty = "Set test-board and test-status in the config to list the issues to test."
	}
	s.list(w, "/test", "To test", d)
}

// hide hides a queue item or shows it again.
func (s *Server) hide(w http.ResponseWriter, r *http.Request) {
	items, _ := s.queue(r)
	i := slices.IndexFunc(items, func(i queue.Item) bool { return i.ID() == r.PostFormValue("id") })
	if i < 0 { // done meanwhile
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	to := "/"
	switch r.PostFormValue("until") {
	case "tomorrow":
		s.Hidden.Hide(items[i], time.Now())
	case "always":
		s.Hidden.HideAlways(items[i])
	default:
		s.Hidden.Show(items[i])
		to = "/?hidden"
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// reportPage is the HTML report of the last UI test, which has everything in
// one file.
func (s *Server) reportPage(w http.ResponseWriter, r *http.Request) {
	_, _, key, ok := ref(w, r)
	if !ok {
		return
	}
	file, err := s.Tester.Report(key)
	if err != nil {
		fail(w, http.StatusNotFound, err)
		return
	}
	w.Header().Set("Content-Security-Policy", "default-src 'none'; img-src data:; style-src 'unsafe-inline'; frame-ancestors 'none'")
	b, err := os.ReadFile(file)
	if err != nil {
		fail(w, http.StatusInternalServerError, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// An installed app has no back button of its own.
	w.Write(bytes.Replace(b, []byte("<body>"), []byte(`<body><p><a href="/test">‹ Back</a></p>`), 1))
}
