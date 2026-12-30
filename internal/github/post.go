package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
)

// Comment is a review comment to post.
type Comment struct {
	File   string // "" for a general comment
	Line   int
	Body   string
	Inline bool // File:Line is in the diff, so GitHub accepts it on the line
}

// signature closes what this tool posts to GitHub, so readers can tell where it
// came from: each single comment, or once per review (on its body, not on every
// inline comment).
const signature = `<sub><a href="https://github.com/paullotz-eng/worklist">` +
	`<img src="https://raw.githubusercontent.com/paullotz-eng/worklist/main/avatar.svg" ` +
	`width="16" height="16" align="absmiddle" alt="worklist"></a></sub>`

func sign(body string) string { return body + "\n\n" + signature }

// PostComment posts a single comment: inline when the line is in the diff,
// otherwise (or if GitHub rejects it) as a regular PR comment. It returns the
// comment's URL.
func PostComment(ctx context.Context, repo string, n int, commitID string, c Comment) (string, error) {
	if c.Inline && commitID != "" {
		payload, _ := json.Marshal(map[string]any{
			"body":      sign(c.Body),
			"commit_id": commitID,
			"path":      c.File,
			"line":      c.Line,
			"side":      "RIGHT",
		})
		out, err := gh(ctx, payload, "api", "-X", "POST",
			fmt.Sprintf("repos/%s/pulls/%d/comments", repo, n), "--input", "-")
		if err == nil {
			return htmlURL(out), nil
		}
	}
	body := sign(withLocation(c))
	out, err := gh(ctx, []byte(body), "pr", "comment", strconv.Itoa(n), "-R", repo, "--body-file", "-")
	return strings.TrimSpace(string(out)), err
}

// ErrUpdated is GitHub refusing a review of an older commit.
var ErrUpdated = errors.New("the PR has new commits since this review. Review only those first (n, or review -new), then submit")

// SubmitReview posts one GitHub review with all comments: inline ones on their
// lines, the rest appended to the review body, as are all if GitHub rejects
// the lines. event is APPROVE, COMMENT or
// REQUEST_CHANGES. It returns the review's URL.
func SubmitReview(
	ctx context.Context, repo string, n int, commitID, event, body string, comments []Comment,
) (string, error) {
	type inlineComment struct {
		Path string `json:"path"`
		Line int    `json:"line"`
		Side string `json:"side"`
		Body string `json:"body"`
	}
	inline := []inlineComment{}
	parts := []string{}
	if strings.TrimSpace(body) != "" {
		parts = append(parts, strings.TrimSpace(body))
	}
	for _, c := range comments {
		if c.Inline {
			inline = append(inline, inlineComment{Path: c.File, Line: c.Line, Side: "RIGHT", Body: c.Body})
		} else {
			parts = append(parts, withLocation(c))
		}
	}

	payload, _ := json.Marshal(map[string]any{
		"commit_id": commitID,
		"event":     event,
		"body":      sign(strings.Join(parts, "\n\n---\n\n")),
		"comments":  inline,
	})
	out, err := gh(ctx, payload, "api", "-X", "POST",
		fmt.Sprintf("repos/%s/pulls/%d/reviews", repo, n), "--input", "-")
	if err != nil && strings.Contains(err.Error(), "updated since you started reviewing") {
		return "", ErrUpdated
	}
	if err != nil && len(inline) > 0 && strings.Contains(err.Error(), "HTTP 422") {
		// A 422 posted nothing, so this can't post anything twice.
		log.Printf("submitting the review of %s without comments on lines: %v", Key(repo, n), err)
		general := slices.Clone(comments)
		for i := range general {
			general[i].Inline = false
		}
		return SubmitReview(ctx, repo, n, commitID, event, body, general)
	}
	if err != nil {
		return "", err
	}
	return htmlURL(out), nil
}

// withLocation appends the location to a comment that can't be posted inline.
// It goes at the end so the comment still starts with its Conventional
// Comments prefix.
func withLocation(c Comment) string {
	if c.File == "" {
		return c.Body
	}
	return fmt.Sprintf("%s\n\n`%s:%d`", c.Body, c.File, c.Line)
}

// htmlURL reads the html_url of a GitHub API response.
func htmlURL(out []byte) string {
	var res struct {
		HTMLURL string `json:"html_url"`
	}
	json.Unmarshal(out, &res)
	return res.HTMLURL
}
