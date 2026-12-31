package web

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"worklist/internal/github"
	"worklist/internal/prlist"
	"worklist/internal/review"
)

// ref reads the PR or issue in the path, and answers the request if it's none.
func ref(w http.ResponseWriter, r *http.Request) (repo string, n int, key string, ok bool) {
	n, err := strconv.Atoi(r.PathValue("n"))
	if err != nil || n <= 0 {
		http.NotFound(w, r)
		return "", 0, "", false
	}
	repo = r.PathValue("owner") + "/" + r.PathValue("name")
	return repo, n, github.Key(repo, n), true
}

// notes are what a page can say after a redirect.
var notes = map[string]string{
	"submitted": "Your review is on GitHub.",
	"joined":    "It is in the merge queue, or joins it when it can.",
	"left":      "It stays out of the merge queue.",
}

type prData struct {
	PR       github.PR
	Path     string // of its pages: /pr/owner/name/12
	Rev      *review.Review
	Running  bool
	Own      bool // yours: nothing is submitted on it
	Outdated bool
	Print    string // which review the form is about
	Comments []commentData
	Open     int // comments not posted yet
	Event    string
	Summary  string
}

type commentData struct {
	review.Comment
	I      int
	Picked bool
	Text   string // as it will be posted
}

// form is what you ticked and typed, to show again if submitting fails.
type form struct {
	event, summary string
	bodies         map[int]string // of the ticked comments
	all            map[int]string // of every comment, ticked or not
}

func (s *Server) prPage(w http.ResponseWriter, r *http.Request) {
	s.showPR(w, r, http.StatusOK, nil, nil)
}

func (s *Server) showPR(w http.ResponseWriter, r *http.Request, code int, f *form, failed error) {
	repo, n, key, ok := ref(w, r)
	if !ok {
		return
	}
	d := prData{Path: "/pr/" + path(repo, n), Running: s.Reviewer.Running(key)}
	pr, err := s.findPR(r, repo, n)
	if err != nil {
		fail(w, http.StatusBadGateway, err)
		return
	}
	d.PR, d.Own = pr, pr.Author == s.Me
	p := page{Title: shortRef(key), Poll: d.Running, Note: notes[r.URL.Query().Get("done")]}
	if d.Rev = s.Reviewer.Stored(key); d.Rev != nil && !d.Running {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		sha, err := github.HeadSHA(ctx, repo, n)
		cancel()
		d.Outdated = err == nil && sha != d.Rev.HeadSHA
		d.Print = fingerprint(d.Rev)
		d.Event = strings.ToUpper(d.Rev.Verdict)
		if f != nil {
			d.Event, d.Summary = f.event, f.summary
		}
		if !slices.Contains(review.Events, d.Event) {
			d.Event = "COMMENT"
		}
		for i, c := range d.Rev.Comments {
			cd := commentData{Comment: c, I: i, Picked: c.PostedURL == "", Text: c.Body}
			if c.PostedURL == "" {
				d.Open++
				if f != nil {
					_, cd.Picked = f.bodies[i]
					if text, ok := f.all[i]; ok {
						cd.Text = text
					}
				}
			}
			d.Comments = append(d.Comments, cd)
		}
	}
	if failed != nil {
		p.Err = failed.Error()
	} else if !d.Running {
		s.mu.Lock()
		p.Err = s.failed[key]
		s.mu.Unlock()
	}
	p.Data = d
	render(w, code, "pr", p)
}

// findPR takes the PR from the lists, or asks GitHub.
func (s *Server) findPR(r *http.Request, repo string, n int) (github.PR, error) {
	key := github.Key(repo, n)
	for _, pr := range s.reviews(r) {
		if pr.Key() == key {
			return pr.PR, nil
		}
	}
	for _, pr := range s.mine(r) {
		if pr.Key() == key {
			return pr.PR, nil
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	pr, _, err := github.View(ctx, repo, n)
	return pr, err
}

// fingerprint tells reviews of a PR apart by what they found: comments are
// submitted by their index, which means something else in another review.
func fingerprint(rev *review.Review) string {
	h := sha256.New()
	fmt.Fprintf(h, "%q", rev.HeadSHA)
	for _, c := range rev.Comments {
		fmt.Fprintf(h, "%q %d %q %q", c.File, c.Line, c.Subject, c.Discussion)
	}
	return fmt.Sprintf("%x", h.Sum(nil)[:8])
}

// runReview starts a review in the background; the page looks until it's done.
func (s *Server) runReview(w http.ResponseWriter, r *http.Request) {
	repo, n, key, ok := ref(w, r)
	if !ok {
		return
	}
	run := s.Reviewer.Review
	if r.PostFormValue("only") == "new" {
		run = s.Reviewer.Update
	}
	s.setFailed(key, nil)
	go func() {
		ctx, cancel := s.job(15 * time.Minute)
		defer cancel()
		_, err := run(ctx, repo, n)
		if err != nil {
			log.Printf("web: reviewing %s: %v", key, err)
		}
		s.setFailed(key, err)
	}()
	for range 50 { // so the page finds it running
		if s.Reviewer.Running(key) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	http.Redirect(w, r, "/pr/"+path(repo, n), http.StatusSeeOther)
}

func (s *Server) setFailed(key string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failed == nil {
		s.failed = map[string]string{}
	}
	delete(s.failed, key)
	if err != nil {
		s.failed[key] = "The review failed: " + err.Error()
	}
}

func (s *Server) submit(w http.ResponseWriter, r *http.Request) {
	repo, n, key, ok := ref(w, r)
	if !ok {
		return
	}
	s.posting.Lock()
	defer s.posting.Unlock()
	if err := r.ParseForm(); err != nil {
		fail(w, http.StatusBadRequest, err)
		return
	}
	rev := s.Reviewer.Stored(key)
	switch {
	case rev == nil:
		fail(w, http.StatusConflict, errors.New("This PR has no review to submit."))
		return
	case s.Me == "" || rev.Author == s.Me:
		fail(w, http.StatusForbidden, errors.New("This is your own PR, or GitHub didn't say who you are: nothing was submitted."))
		return
	case s.Reviewer.Running(key) || r.PostForm.Get("print") != fingerprint(rev):
		fail(w, http.StatusConflict, errors.New("There is a newer review of this PR. Nothing was submitted: go back and read that one first."))
		return
	}
	f := &form{event: r.PostForm.Get("event"), summary: strings.TrimSpace(r.PostForm.Get("summary")),
		bodies: map[int]string{}, all: map[int]string{}}
	for i, c := range rev.Comments {
		at := strconv.Itoa(i)
		if c.PostedURL != "" || !r.PostForm.Has("body"+at) {
			continue
		}
		text := strings.TrimSpace(strings.ReplaceAll(r.PostForm.Get("body"+at), "\r\n", "\n"))
		f.all[i] = text
		if r.PostForm.Has("pick" + at) {
			f.bodies[i] = text
		}
	}
	for _, text := range f.bodies {
		if text == "" {
			s.showPR(w, r, http.StatusBadRequest, f, errors.New("A ticked comment is empty: untick it or write something."))
			return
		}
	}
	ctx, cancel := s.job(time.Minute)
	defer cancel()
	if _, err := s.Reviewer.Submit(ctx, repo, n, f.event, f.summary, f.bodies); err != nil {
		if errors.Is(err, github.ErrUpdated) {
			err = errors.New("Nothing was submitted: the PR has new commits since this review. Review only those first.")
		}
		s.showPR(w, r, http.StatusBadGateway, f, err)
		return
	}
	s.refresh(true)
	http.Redirect(w, r, "/pr/"+path(repo, n)+"?done=submitted", http.StatusSeeOther)
}

func (s *Server) diffPage(w http.ResponseWriter, r *http.Request) {
	repo, n, key, ok := ref(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	text, err := github.Diff(ctx, repo, n)
	if err != nil {
		fail(w, http.StatusBadGateway, err)
		return
	}
	line, _ := strconv.Atoi(r.URL.Query().Get("line"))
	render(w, http.StatusOK, "diff", page{Title: shortRef(key), Data: map[string]any{
		"Back": "/pr/" + path(repo, n), "Files": parseDiff(text, r.URL.Query().Get("file"), line),
	}})
}

// minePR finds one of your PRs, and answers the request if it isn't there.
func (s *Server) minePR(w http.ResponseWriter, r *http.Request, key string) (prlist.MineItem, bool) {
	items := s.mine(r)
	i := slices.IndexFunc(items, func(pr prlist.MineItem) bool { return pr.Key() == key })
	if i < 0 {
		fail(w, http.StatusNotFound, errors.New("This isn't one of your open PRs, or not anymore."))
		return prlist.MineItem{}, false
	}
	return items[i], true
}

func (s *Server) minePRPage(w http.ResponseWriter, r *http.Request) {
	s.showMine(w, r, http.StatusOK, nil)
}

func (s *Server) showMine(w http.ResponseWriter, r *http.Request, code int, failed error) {
	repo, n, key, ok := ref(w, r)
	if !ok {
		return
	}
	pr, ok := s.minePR(w, r, key)
	if !ok {
		return
	}
	p := page{Title: shortRef(key), Note: notes[r.URL.Query().Get("done")], Poll: s.refresh(false)}
	var threads []github.Thread
	if pr.Unresolved > 0 {
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		var err error
		if threads, err = github.UnresolvedThreads(ctx, repo, n); err != nil {
			p.Err = "The threads couldn't be loaded: " + err.Error()
		}
	}
	if failed != nil {
		p.Err = failed.Error()
	}
	p.Data = map[string]any{"PR": pr, "Path": "/mine/" + path(repo, n), "Review": "/pr/" + path(repo, n), "Tone": tone(pr.Ready.Kind),
		"Threads": threads, "In": pr.InQueue || pr.AutoJoin, "CanJoin": pr.HasQueue && !pr.IsDraft && pr.MergeState != "DIRTY"}
	render(w, code, "mine", p)
}

func (s *Server) mergeQueue(w http.ResponseWriter, r *http.Request) {
	repo, n, key, ok := ref(w, r)
	if !ok {
		return
	}
	pr, ok := s.minePR(w, r, key)
	if !ok {
		return
	}
	do, done := github.LeaveQueue, "left"
	if r.PostFormValue("do") == "join" {
		do, done = github.JoinQueue, "joined"
	} else if r.PostFormValue("do") != "leave" {
		fail(w, http.StatusBadRequest, errors.New("Join or leave the merge queue?"))
		return
	}
	ctx, cancel := s.job(30 * time.Second)
	defer cancel()
	if err := do(ctx, pr.MyPR); err != nil {
		s.showMine(w, r, http.StatusBadGateway, fmt.Errorf("The merge queue: %w", err))
		return
	}
	s.refresh(true)
	http.Redirect(w, r, "/mine/"+path(repo, n)+"?done="+done, http.StatusSeeOther)
}
