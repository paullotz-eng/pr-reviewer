package review

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"

	"worklist/internal/github"
)

// Events are the verdicts a GitHub review can have.
var Events = []string{"COMMENT", "APPROVE", "REQUEST_CHANGES"}

// PostComment posts one comment of a stored review with the given text, and
// returns its URL.
func (r *Reviewer) PostComment(ctx context.Context, repo string, n, i int, body string) (string, error) {
	key := github.Key(repo, n)
	rev := r.Stored(key)
	if rev == nil || i < 0 || i >= len(rev.Comments) {
		return "", errors.New("unknown review or comment, re-run the review")
	}
	c := rev.Comments[i]
	c.Body = body
	url, err := github.PostComment(ctx, repo, n, rev.HeadSHA, c.GitHub())
	if err != nil {
		return "", err
	}
	if url == "" {
		url = github.URL(repo, n)
	}
	log.Printf("posted comment on %s: %s", key, url)
	r.learn(key, rev, map[int]string{i: body}, false)
	r.MarkPosted(key, map[int]string{i: body}, url)
	return url, nil
}

// Submit posts comments of a stored review, given as their text by index, as
// one GitHub review with a verdict (one of Events) and a summary. It returns
// the review's URL.
func (r *Reviewer) Submit(ctx context.Context, repo string, n int, event, summary string, bodies map[int]string) (string, error) {
	if !slices.Contains(Events, event) {
		return "", fmt.Errorf("invalid event %q", event)
	}
	key := github.Key(repo, n)
	rev := r.Stored(key)
	if rev == nil {
		return "", errors.New("unknown review, re-run it")
	}
	var comments []github.Comment
	for _, i := range slices.Sorted(maps.Keys(bodies)) {
		if i < 0 || i >= len(rev.Comments) {
			return "", fmt.Errorf("unknown comment %d", i)
		}
		c := rev.Comments[i]
		c.Body = bodies[i]
		comments = append(comments, c.GitHub())
	}
	if event == "REQUEST_CHANGES" && strings.TrimSpace(summary) == "" && len(comments) == 0 {
		return "", errors.New("Requesting changes needs a summary or at least one comment.")
	}
	url, err := github.SubmitReview(ctx, repo, n, rev.HeadSHA, event, summary, comments)
	if err != nil {
		return "", fmt.Errorf("nothing was submitted: %w", err)
	}
	log.Printf("submitted %s review on %s with %d comments: %s", event, key, len(comments), url)
	r.learn(key, rev, bodies, true)
	r.MarkPosted(key, bodies, url)
	return url, nil
}
