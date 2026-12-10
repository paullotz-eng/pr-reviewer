package github

import (
	"context"
	"encoding/json"
	"strings"
	"time"
)

// Thread is a review thread on a PR: inline comments on one line, and the
// replies to them.
type Thread struct {
	ID       string // GraphQL node ID, for replying and resolving
	Path     string
	Line     int // on the PR head; the original line if the thread is outdated
	Outdated bool
	Resolved bool
	Comments []ThreadComment
}

// ThreadComment is one comment of a review thread.
type ThreadComment struct {
	ID        string
	Author    string
	Body      string
	CreatedAt time.Time
	URL       string
	DiffHunk  string // the diff around the line, as the reviewer saw it
}

const threadsQuery = `query($owner: String!, $name: String!, $n: Int!) {
  repository(owner: $owner, name: $name) { pullRequest(number: $n) {
    reviewThreads(first: 100) { nodes {
      id isResolved isOutdated path line originalLine
      comments(first: 50) { nodes { id author { login } body createdAt url diffHunk } }
    } }
  } }
}`

// UnresolvedThreads returns a PR's review threads that are not resolved yet.
func UnresolvedThreads(ctx context.Context, repo string, n int) ([]Thread, error) {
	owner, name, _ := strings.Cut(repo, "/")
	var data json.RawMessage
	if err := graphql(ctx, threadsQuery, map[string]any{"owner": owner, "name": name, "n": n}, &data); err != nil {
		return nil, err
	}
	threads, err := parseThreads(data)
	if err != nil {
		return nil, err
	}
	var open []Thread
	for _, t := range threads {
		if !t.Resolved {
			open = append(open, t)
		}
	}
	return open, nil
}

func parseThreads(data []byte) ([]Thread, error) {
	var res struct {
		Repository struct {
			PullRequest struct {
				ReviewThreads struct {
					Nodes []struct {
						ID           string
						IsResolved   bool
						IsOutdated   bool
						Path         string
						Line         *int
						OriginalLine *int
						Comments     struct {
							Nodes []struct {
								ID        string
								Author    *struct{ Login string } // nil for a deleted account
								Body      string
								CreatedAt time.Time
								URL       string
								DiffHunk  string
							}
						}
					}
				}
			}
		}
	}
	if err := json.Unmarshal(data, &res); err != nil {
		return nil, err
	}
	var threads []Thread
	for _, n := range res.Repository.PullRequest.ReviewThreads.Nodes {
		t := Thread{ID: n.ID, Path: n.Path, Outdated: n.IsOutdated, Resolved: n.IsResolved}
		switch {
		case n.Line != nil:
			t.Line = *n.Line
		case n.OriginalLine != nil:
			t.Line = *n.OriginalLine
		}
		for _, c := range n.Comments.Nodes {
			author := "ghost"
			if c.Author != nil {
				author = c.Author.Login
			}
			t.Comments = append(t.Comments, ThreadComment{
				ID:        c.ID,
				Author:    author,
				Body:      c.Body,
				CreatedAt: c.CreatedAt,
				URL:       c.URL,
				DiffHunk:  c.DiffHunk,
			})
		}
		threads = append(threads, t)
	}
	return threads, nil
}

// ReplyToThread posts a reply in a review thread and returns its URL.
func ReplyToThread(ctx context.Context, threadID, body string) (string, error) {
	var data struct {
		AddPullRequestReviewThreadReply struct {
			Comment struct{ URL string }
		}
	}
	err := graphql(ctx, `mutation($id: ID!, $body: String!) {
  addPullRequestReviewThreadReply(input: {pullRequestReviewThreadId: $id, body: $body}) { comment { url } }
}`, map[string]any{"id": threadID, "body": sign(body)}, &data)
	return data.AddPullRequestReviewThreadReply.Comment.URL, err
}

// ResolveThread marks a review thread as resolved.
func ResolveThread(ctx context.Context, threadID string) error {
	var data json.RawMessage
	return graphql(ctx, `mutation($id: ID!) {
  resolveReviewThread(input: {threadId: $id}) { thread { isResolved } }
}`, map[string]any{"id": threadID}, &data)
}
