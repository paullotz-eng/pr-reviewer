package github

import (
	"context"
	"encoding/json"
	"time"
)

// Approval is an open PR you approved.
type Approval struct {
	PR
	At         time.Time // when you submitted the review
	Dismissed  bool      // no longer counts: usually a push dismissed it
	NewCommits bool      // still counts, but the PR was pushed to since
}

// A later comment doesn't undo an approval, so COMMENTED reviews are left out.
const approvedQuery = `query($q: String!, $me: String!) {
  search(query: $q, type: ISSUE, first: 100) {
    nodes { ... on PullRequest {
      number title url isDraft createdAt updatedAt headRefOid
      repository { nameWithOwner }
      author { login }
      reviews(last: 1, author: $me, states: [APPROVED, CHANGES_REQUESTED, DISMISSED]) {
        nodes { state submittedAt commit { oid } }
      }
    } }
  }
}`

// ApprovedPRs returns the open PRs you (me) approved within repo, or else org,
// including those where the review was dismissed since. It looks at the 100
// most recently updated PRs you reviewed.
func ApprovedPRs(ctx context.Context, repo, org, me string) ([]Approval, error) {
	q := "is:pr is:open reviewed-by:@me sort:updated-desc" + scope(repo, org)
	var data json.RawMessage
	if err := graphql(ctx, approvedQuery, map[string]any{"q": q, "me": me}, &data); err != nil {
		return nil, err
	}
	return parseApproved(data)
}

func parseApproved(data []byte) ([]Approval, error) {
	var res struct {
		Search struct {
			Nodes []struct {
				Number     int
				Title      string
				URL        string
				IsDraft    bool
				CreatedAt  time.Time
				UpdatedAt  time.Time
				HeadRefOid string
				Repository struct{ NameWithOwner string }
				Author     struct{ Login string }
				Reviews    struct {
					Nodes []struct {
						State       string
						SubmittedAt time.Time
						Commit      struct{ Oid string }
					}
				}
			}
		}
	}
	if err := json.Unmarshal(data, &res); err != nil {
		return nil, err
	}
	approved := []Approval{}
	for _, n := range res.Search.Nodes {
		if len(n.Reviews.Nodes) == 0 || n.Reviews.Nodes[0].State == "CHANGES_REQUESTED" {
			continue
		}
		r := n.Reviews.Nodes[0]
		dismissed := r.State == "DISMISSED"
		approved = append(approved, Approval{
			PR: PR{
				Repo:      n.Repository.NameWithOwner,
				Number:    n.Number,
				Title:     n.Title,
				Author:    n.Author.Login,
				CreatedAt: n.CreatedAt,
				UpdatedAt: n.UpdatedAt,
				URL:       n.URL,
				IsDraft:   n.IsDraft,
			},
			At:         r.SubmittedAt,
			Dismissed:  dismissed,
			NewCommits: !dismissed && r.Commit.Oid != n.HeadRefOid,
		})
	}
	return approved, nil
}
