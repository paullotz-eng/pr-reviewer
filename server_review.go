package main

import (
	"context"
	"fmt"
	"html"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The review pane: run or load a review, then post its comments.

// prRef identifies the PR of a /pr/{owner}/{name}/{n}/... request.
type prRef struct {
	Repo   string // owner/name
	Number int
}

func parsePRRef(r *http.Request) (prRef, error) {
	n, err := strconv.Atoi(r.PathValue("n"))
	if err != nil {
		return prRef{}, fmt.Errorf("bad PR number %q", r.PathValue("n"))
	}
	return prRef{Repo: r.PathValue("owner") + "/" + r.PathValue("name"), Number: n}, nil
}

func (p prRef) key() string { return prKey(p.Repo, p.Number) }

// path is the PR's URL in this app.
func (p prRef) path() string { return fmt.Sprintf("/pr/%s/%d", p.Repo, p.Number) }

func (p prRef) githubURL() string {
	return fmt.Sprintf("https://github.com/%s/pull/%d", p.Repo, p.Number)
}

// reviewView is the review pane: one form, so the ticked comments and their
// (possibly edited) bodies are submitted together.
type reviewView struct {
	Base     string // the PR's URL in this app
	Rev      *Review
	Outdated bool // new commits were pushed after the review
	Comments []commentView
	Picked   int    // how many comments are ticked
	Event    string // preselected review event, from the verdict
}

type commentView struct {
	Comment
	Index  int    // in Review.Comments
	Base   string // the PR's URL in this app
	Picked bool   // ticked for the review
	Edited bool   // Body differs from what the reviewer wrote
	Error  string // posting it failed
}

func newCommentView(pr prRef, i int, c Comment, plainCC bool) commentView {
	return commentView{
		Comment: c,
		Index:   i,
		Base:    pr.path(),
		Picked:  c.PostedURL == "",
		// Reviews stored before the Pullpo format have no decoration and show Body as is.
		Edited: c.Decoration != "" && c.Body != renderComment(c, plainCC),
	}
}

func (a *app) renderReview(w http.ResponseWriter, pr prRef, rev *Review, outdated bool) {
	v := reviewView{
		Base:     pr.path(),
		Rev:      rev,
		Outdated: outdated,
		Event:    strings.ToUpper(rev.Verdict),
	}
	for i, c := range rev.Comments {
		cv := newCommentView(pr, i, c, a.reviewer.opts.PlainCC)
		if cv.Picked {
			v.Picked++
		}
		v.Comments = append(v.Comments, cv)
	}
	render(w, "review", v)
}

// cachedPR finds a listed PR, for the review header.
func (a *app) cachedPR(ref prRef) PR {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, prs := range a.lists {
		for _, pr := range prs {
			if pr.Repo == ref.Repo && pr.Number == ref.Number {
				return pr
			}
		}
	}
	return PR{Repo: ref.Repo, Number: ref.Number, Title: ref.key(), URL: ref.githubURL()}
}

// handlePR shows a PR's header and a placeholder that starts the review as
// soon as it loads. With ?force=1, the review is run again.
func (a *app) handlePR(w http.ResponseWriter, r *http.Request) {
	pr, err := parsePRRef(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	render(w, "pr", map[string]any{
		"PR":    a.cachedPR(pr),
		"Base":  pr.path(),
		"Force": r.URL.Query().Get("force") != "",
	})
}

// handleReview returns the stored review of a PR, or runs one.
func (a *app) handleReview(w http.ResponseWriter, r *http.Request) {
	pr, err := parsePRRef(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("HX-Trigger", "usage") // a claude call updates the plan usage

	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Minute)
	defer cancel()
	sha, err := prHeadSHA(ctx, pr.Repo, pr.Number)
	rev := a.reviewer.store.get(pr.key())
	if err == nil && (rev == nil || r.FormValue("force") != "") {
		rev, err = a.reviewer.review(ctx, pr.Repo, pr.Number)
	}
	if err != nil {
		log.Print(err)
		render(w, "review-error", err.Error())
		return
	}
	a.renderReview(w, pr, rev, rev.HeadSHA != sha)
}

// handleComment posts one comment right away and returns its card.
func (a *app) handleComment(w http.ResponseWriter, r *http.Request) {
	pr, err := parsePRRef(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	i, err := strconv.Atoi(r.PathValue("i"))
	if err != nil {
		http.Error(w, "bad comment index", http.StatusBadRequest)
		return
	}
	r.ParseForm()

	rev := a.reviewer.store.get(pr.key())
	if rev == nil || i < 0 || i >= len(rev.Comments) {
		render(w, "review-error", "unknown review or comment, re-run the review")
		return
	}
	c := rev.Comments[i]
	if body, ok := r.PostForm["body-"+strconv.Itoa(i)]; ok {
		c.Body = body[0] // possibly edited
	}

	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	url, err := postComment(ctx, pr.Repo, pr.Number, rev.HeadSHA, c)

	card := newCommentView(pr, i, c, a.reviewer.opts.PlainCC)
	if err != nil {
		log.Print(err)
		card.Error = err.Error()
		card.Picked = slices.Contains(r.PostForm["pick"], strconv.Itoa(i))
	} else {
		log.Printf("posted comment on %s: %s", pr.key(), url)
		a.reviewer.store.markPosted(pr.key(), map[int]string{i: c.Body}, url)
		card.PostedURL = or(url, pr.githubURL())
	}
	render(w, "comment", card)
}

// handleSubmit posts the ticked comments as one GitHub review with a verdict,
// and returns the updated review.
func (a *app) handleSubmit(w http.ResponseWriter, r *http.Request) {
	pr, err := parsePRRef(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// Problems are shown next to the submit button, keeping what was typed.
	fail := func(msg string) {
		w.Header().Set("HX-Retarget", "#submit-status")
		w.Header().Set("HX-Reswap", "innerHTML")
		w.Write([]byte(html.EscapeString(msg)))
	}
	r.ParseForm()

	event, body := r.PostForm.Get("event"), r.PostForm.Get("body")
	if !slices.Contains([]string{"COMMENT", "APPROVE", "REQUEST_CHANGES"}, event) {
		fail(fmt.Sprintf("invalid event %q", event))
		return
	}
	rev := a.reviewer.store.get(pr.key())
	if rev == nil {
		fail("unknown review, re-run it")
		return
	}

	var comments []Comment
	bodies := map[int]string{} // by comment index
	for _, picked := range r.PostForm["pick"] {
		i, err := strconv.Atoi(picked)
		if err != nil || i < 0 || i >= len(rev.Comments) {
			fail("unknown comment " + picked)
			return
		}
		c := rev.Comments[i]
		if edited, ok := r.PostForm["body-"+picked]; ok {
			c.Body = edited[0]
		}
		comments = append(comments, c)
		bodies[i] = c.Body
	}
	if event == "REQUEST_CHANGES" && strings.TrimSpace(body) == "" && len(comments) == 0 {
		fail("Requesting changes needs a summary or at least one comment.")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	url, err := submitReview(ctx, pr.Repo, pr.Number, rev.HeadSHA, event, body, comments)
	if err != nil {
		log.Print(err)
		fail("failed: " + err.Error())
		return
	}
	log.Printf("submitted %s review on %s with %d comments: %s", event, pr.key(), len(comments), url)
	a.reviewer.store.markPosted(pr.key(), bodies, url)

	sha, _ := prHeadSHA(ctx, pr.Repo, pr.Number)
	rev = a.reviewer.store.get(pr.key())
	a.renderReview(w, pr, rev, sha != "" && rev.HeadSHA != sha)
}
