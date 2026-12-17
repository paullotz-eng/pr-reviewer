package web

import (
	"context"
	"errors"
	"log"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"pr-reviewer/internal/github"
	"pr-reviewer/internal/review"
)

// The My PRs view: your open PRs in the sidebar and, on a PR's page, its
// unresolved review threads with a reply Claude drafts for each.

// mineItem is one of your PRs as shown in the list.
type mineItem struct {
	github.MyPR
	Status     string // self-review status, as in the review list
	StatusKind string
	Merge      *github.MergeStatus // nil = not loaded
}

func (s *Server) handleMine(w http.ResponseWriter, r *http.Request) {
	s.renderPage(w, "mine", nil)
}

func (s *Server) handleMinePRs(w http.ResponseWriter, r *http.Request) {
	prs, err := s.minePRs(r.Context(), r.URL.Query().Get("refresh") != "")
	if err != nil {
		render(w, "error", err.Error())
		return
	}
	merges := s.mergeStatuses(r.Context(), prs)
	items := make([]mineItem, len(prs))
	for i, pr := range prs {
		items[i] = mineItem{MyPR: pr}
		items[i].Status, items[i].StatusKind = s.Reviewer.Status(pr.Key())
		if m, ok := merges[pr.Key()]; ok {
			items[i].Merge = &m
		}
	}
	render(w, "mine-prs", map[string]any{"PRs": items, "Scope": or(s.Repo, s.Org)})
}

// minePRs returns your open PRs, from the cache unless refresh is set. If a
// refresh fails, the cached list is kept.
func (s *Server) minePRs(ctx context.Context, refresh bool) ([]github.MyPR, error) {
	s.mu.Lock()
	prs, cached := s.mine, s.mine != nil
	s.mu.Unlock()
	if cached && !refresh {
		return slices.Clone(prs), nil
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	fresh, err := github.MyOpenPRs(ctx, s.Repo, s.Org, s.Me)
	switch {
	case err != nil && !cached:
		return nil, err
	case err != nil:
		log.Printf("refreshing my PRs: %v", err)
		return slices.Clone(prs), nil
	}
	if fresh == nil {
		fresh = []github.MyPR{}
	}
	s.mu.Lock()
	s.mine = fresh
	s.mu.Unlock()
	return slices.Clone(fresh), nil
}

// own reports whether a PR is yours. GitHub lets you only comment on your own
// PR, never approve it or request changes.
func (s *Server) own(pr prRef, rev *review.Review) bool {
	if s.Me == "" {
		return false
	}
	if rev != nil && rev.Author != "" {
		return rev.Author == s.Me
	}
	return s.cachedPR(pr).Author == s.Me
}

// threadView is one unresolved review thread, with Claude's draft answer.
type threadView struct {
	github.Thread
	Base    string // the PR's URL in this app
	Draft   *review.Draft
	Stale   bool // someone else commented after the draft
	Running bool
	Error   string
}

func (s *Server) newThreadView(pr prRef, t github.Thread) threadView {
	v := threadView{Thread: t, Base: pr.path(), Draft: s.Drafter.Stored(t.ID), Running: s.Drafter.Running(t.ID)}
	if v.Draft != nil && v.Draft.Verdict == "" {
		v.Draft = nil // only posted or resolved, never drafted
	}
	if v.Draft != nil {
		v.Stale = s.newComments(t, v.Draft.LastComment)
	}
	return v
}

// newComments reports whether others commented in a thread after the comment
// with ID last (true if it is gone).
func (s *Server) newComments(t github.Thread, last string) bool {
	i := slices.IndexFunc(t.Comments, func(c github.ThreadComment) bool { return c.ID == last })
	if i < 0 {
		return true
	}
	return slices.ContainsFunc(t.Comments[i+1:], func(c github.ThreadComment) bool { return c.Author != s.Me })
}

func (s *Server) handleThreads(w http.ResponseWriter, r *http.Request) {
	pr, err := parsePRRef(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	threads, err := github.UnresolvedThreads(ctx, pr.Repo, pr.Number)
	v := map[string]any{"Base": pr.path(), "Threads": []threadView{}, "Error": ""}
	if err != nil {
		log.Print(err)
		v["Error"] = err.Error()
	}
	var views []threadView
	for _, t := range threads {
		views = append(views, s.newThreadView(pr, t))
	}
	v["Threads"] = views
	render(w, "threads", v)
}

// threadIDRe matches a GraphQL node ID, like PRRT_kwDOBIt70c7CNYux.
var threadIDRe = regexp.MustCompile(`^[A-Za-z0-9_=-]+$`)

var errThreadGone = errors.New("this thread is resolved or gone: refresh the threads")

// thread loads an unresolved thread of the PR in a /threads/{id}/... request.
func (s *Server) thread(ctx context.Context, r *http.Request) (prRef, github.Thread, error) {
	pr, err := parsePRRef(r)
	if err != nil {
		return pr, github.Thread{}, err
	}
	id := r.PathValue("id")
	if !threadIDRe.MatchString(id) {
		return pr, github.Thread{}, errors.New("bad thread ID")
	}
	threads, err := github.UnresolvedThreads(ctx, pr.Repo, pr.Number)
	if err != nil {
		return pr, github.Thread{ID: id}, err
	}
	for _, t := range threads {
		if t.ID == id {
			return pr, t, nil
		}
	}
	return pr, github.Thread{ID: id}, errThreadGone
}

// renderThread renders a thread's card, or just the error when the thread
// couldn't be loaded.
func (s *Server) renderThread(w http.ResponseWriter, pr prRef, t github.Thread, err error) {
	if len(t.Comments) == 0 {
		msg := "unknown thread"
		if err != nil {
			msg = err.Error()
		}
		render(w, "thread-gone", msg)
		return
	}
	v := s.newThreadView(pr, t)
	if err != nil {
		log.Print(err)
		v.Error = err.Error()
	}
	render(w, "thread", v)
}

// handleThreadDraft returns the stored draft for a thread, or has Claude
// write one. With force, or new comments since the draft, it drafts again.
func (s *Server) handleThreadDraft(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("HX-Trigger", "usage")
	ctx, cancel := s.job(15 * time.Minute)
	defer cancel()
	pr, t, err := s.thread(ctx, r)
	if err == nil {
		v := s.newThreadView(pr, t)
		if v.Draft == nil || v.Stale || r.FormValue("force") != "" {
			_, err = s.Drafter.Draft(ctx, pr.Repo, pr.Number, t)
		}
	}
	s.renderThread(w, pr, t, err)
}

// handleThreadReply posts the (possibly edited) reply in the thread.
func (s *Server) handleThreadReply(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	pr, t, err := s.thread(ctx, r)
	body := strings.TrimSpace(r.FormValue("reply"))
	if err == nil && body == "" {
		err = errors.New("the reply is empty")
	}
	if err == nil {
		var url string
		url, err = github.ReplyToThread(ctx, t.ID, body)
		if err == nil {
			log.Printf("replied on %s %s:%d: %s", pr.key(), t.Path, t.Line, url)
			s.Drafter.MarkReplied(t.ID, body, url)
			t.Comments = append(t.Comments, github.ThreadComment{Author: s.Me, Body: body, CreatedAt: time.Now(), URL: url})
		}
	}
	s.renderThread(w, pr, t, err)
}

// handleThreadResolve resolves the thread on GitHub.
func (s *Server) handleThreadResolve(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	pr, t, err := s.thread(ctx, r)
	if err == nil {
		err = github.ResolveThread(ctx, t.ID)
	}
	if err != nil {
		s.renderThread(w, pr, t, err)
		return
	}
	log.Printf("resolved a thread on %s %s:%d", pr.key(), t.Path, t.Line)
	s.Drafter.MarkResolved(t.ID)
	render(w, "thread-resolved", t)
}
