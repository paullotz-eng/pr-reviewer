package github

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// graphql runs a GraphQL query and decodes its data into out.
func graphql(ctx context.Context, query string, vars map[string]any, out any) error {
	payload, _ := json.Marshal(map[string]any{"query": query, "variables": vars})
	b, err := gh(ctx, payload, "api", "graphql", "--input", "-")
	if err != nil {
		return err
	}
	var res struct {
		Data   json.RawMessage
		Errors []struct{ Message string }
	}
	if err := json.Unmarshal(b, &res); err != nil {
		return err
	}
	if len(res.Errors) > 0 {
		return fmt.Errorf("github graphql: %s", res.Errors[0].Message)
	}
	return json.Unmarshal(res.Data, out)
}

// MyPR is a PR you authored or reviewed, with what the standup and the My PRs
// view need to know about it.
type MyPR struct {
	PR
	State          string    // OPEN, CLOSED or MERGED
	MergedAt       time.Time // zero unless merged
	HeadRef        string    // branch
	ReviewDecision string    // APPROVED, CHANGES_REQUESTED, REVIEW_REQUIRED or ""
	ReviewRequests int       // reviewers still asked for a review
	Threads        int       // review threads
	Unresolved     int       // review threads not resolved yet
	MyReview       string    // your latest review's state (APPROVED, COMMENTED, ...), "" = none
	MyReviewAt     time.Time
	MergeState     string // GitHub's mergeStateStatus: CLEAN, BLOCKED, DIRTY, BEHIND, UNSTABLE, UNKNOWN, ...
	Checks         string // the last commit's checks: SUCCESS, PENDING, FAILURE, ... or "" without any
}

const myPRsQuery = `query($q: String!, $me: String!, $n: Int!) {
  search(query: $q, type: ISSUE, first: $n) {
    nodes { ... on PullRequest {
      number title url isDraft state createdAt updatedAt mergedAt headRefName
      repository { nameWithOwner }
      author { login }
      reviewDecision mergeStateStatus
      commits(last: 1) { nodes { commit { statusCheckRollup { state } } } }
      reviewRequests { totalCount }
      reviewThreads(first: 100) { totalCount nodes { isResolved } }
      myReviews: reviews(last: 1, author: $me) { nodes { state submittedAt } }
    } }
  }
}`

// searchMyPRs runs a PR search (qualifiers like author:@me work) and returns
// up to 50 PRs. me is your login, for MyReview.
func searchMyPRs(ctx context.Context, query, me string) ([]MyPR, error) {
	var data json.RawMessage
	err := graphql(ctx, myPRsQuery, map[string]any{"q": query, "me": me, "n": 50}, &data)
	if err != nil {
		return nil, err
	}
	return parseMyPRs(data)
}

func parseMyPRs(data []byte) ([]MyPR, error) {
	var res struct {
		Search struct {
			Nodes []struct {
				Number           int
				Title            string
				URL              string
				IsDraft          bool
				State            string
				CreatedAt        time.Time
				UpdatedAt        time.Time
				MergedAt         *time.Time
				HeadRefName      string
				Repository       struct{ NameWithOwner string }
				Author           struct{ Login string }
				ReviewDecision   string
				MergeStateStatus string
				Commits          struct {
					Nodes []struct {
						Commit struct{ StatusCheckRollup *struct{ State string } }
					}
				}
				ReviewRequests struct{ TotalCount int }
				ReviewThreads  struct {
					TotalCount int
					Nodes      []struct{ IsResolved bool }
				}
				MyReviews struct {
					Nodes []struct {
						State       string
						SubmittedAt time.Time
					}
				}
			}
		}
	}
	if err := json.Unmarshal(data, &res); err != nil {
		return nil, err
	}
	var prs []MyPR
	for _, n := range res.Search.Nodes {
		if n.Number == 0 { // an issue: the search is ISSUE-typed
			continue
		}
		pr := MyPR{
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
			State:          n.State,
			HeadRef:        n.HeadRefName,
			ReviewDecision: n.ReviewDecision,
			ReviewRequests: n.ReviewRequests.TotalCount,
			Threads:        n.ReviewThreads.TotalCount,
			MergeState:     n.MergeStateStatus,
		}
		if c := n.Commits.Nodes; len(c) > 0 && c[0].Commit.StatusCheckRollup != nil {
			pr.Checks = c[0].Commit.StatusCheckRollup.State
		}
		if n.MergedAt != nil {
			pr.MergedAt = *n.MergedAt
		}
		for _, t := range n.ReviewThreads.Nodes {
			if !t.IsResolved {
				pr.Unresolved++
			}
		}
		if r := n.MyReviews.Nodes; len(r) > 0 {
			pr.MyReview, pr.MyReviewAt = r[0].State, r[0].SubmittedAt
		}
		prs = append(prs, pr)
	}
	return prs, nil
}

// scope is the search qualifier that limits a search to repo, or else org.
func scope(repo, org string) string {
	switch {
	case repo != "":
		return " repo:" + repo
	case org != "":
		return " org:" + org
	}
	return ""
}

// MyOpenPRs returns your open PRs within repo, or else org, newest first.
func MyOpenPRs(ctx context.Context, repo, org, me string) ([]MyPR, error) {
	return searchMyPRs(ctx, "is:pr is:open author:@me sort:created-desc"+scope(repo, org), me)
}
