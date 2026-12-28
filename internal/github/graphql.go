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

// MyPR is one of your PRs, with what the My PRs view needs to know about it.
type MyPR struct {
	PR
	ReviewDecision string // APPROVED, CHANGES_REQUESTED, REVIEW_REQUIRED or ""
	Unresolved     int    // review threads not resolved yet
	MergeState     string // GitHub's mergeStateStatus: CLEAN, BLOCKED, DIRTY, BEHIND, UNSTABLE, UNKNOWN, ...
	Checks         string // the last commit's checks: SUCCESS, PENDING, FAILURE, ... or "" without any

	ID       string // GraphQL node ID
	HeadSHA  string
	HasQueue bool // its base branch has a merge queue
	InQueue  bool
	Position int  // in the queue, from 1
	AutoJoin bool // joins the queue by itself once it can merge
}

// CanMerge reports whether GitHub would take the PR now.
func (pr MyPR) CanMerge() bool {
	return !pr.IsDraft && (pr.MergeState == "CLEAN" || pr.MergeState == "HAS_HOOKS" || pr.MergeState == "UNSTABLE")
}

const myPRsQuery = `query($q: String!, $n: Int!) {
  search(query: $q, type: ISSUE, first: $n) {
    nodes { ... on PullRequest {
      number title url isDraft createdAt updatedAt
      repository { nameWithOwner }
      author { login }
      reviewDecision mergeStateStatus
      id headRefOid isMergeQueueEnabled isInMergeQueue mergeQueueEntry { position } autoMergeRequest { enabledAt }
      commits(last: 1) { nodes { commit { statusCheckRollup { state } } } }
      reviewThreads(first: 100) { nodes { isResolved } }
    } }
  }
}`

// searchMyPRs runs a PR search (qualifiers like author:@me work) and returns
// up to 50 PRs.
func searchMyPRs(ctx context.Context, query string) ([]MyPR, error) {
	var data json.RawMessage
	err := graphql(ctx, myPRsQuery, map[string]any{"q": query, "n": 50}, &data)
	if err != nil {
		return nil, err
	}
	return parseMyPRs(data)
}

func parseMyPRs(data []byte) ([]MyPR, error) {
	var res struct {
		Search struct {
			Nodes []struct {
				Number              int
				Title               string
				URL                 string
				IsDraft             bool
				CreatedAt           time.Time
				UpdatedAt           time.Time
				Repository          struct{ NameWithOwner string }
				Author              struct{ Login string }
				ReviewDecision      string
				MergeStateStatus    string
				ID, HeadRefOid      string
				IsMergeQueueEnabled bool
				IsInMergeQueue      bool
				MergeQueueEntry     *struct{ Position int }
				AutoMergeRequest    *struct{ EnabledAt time.Time }
				Commits             struct {
					Nodes []struct {
						Commit struct{ StatusCheckRollup *struct{ State string } }
					}
				}
				ReviewThreads struct {
					Nodes []struct{ IsResolved bool }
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
			ReviewDecision: n.ReviewDecision,
			MergeState:     n.MergeStateStatus,
			ID:             n.ID, HeadSHA: n.HeadRefOid,
			HasQueue: n.IsMergeQueueEnabled, InQueue: n.IsInMergeQueue, AutoJoin: n.AutoMergeRequest != nil,
		}
		if n.MergeQueueEntry != nil {
			pr.Position = n.MergeQueueEntry.Position
		}
		if c := n.Commits.Nodes; len(c) > 0 && c[0].Commit.StatusCheckRollup != nil {
			pr.Checks = c[0].Commit.StatusCheckRollup.State
		}
		for _, t := range n.ReviewThreads.Nodes {
			if !t.IsResolved {
				pr.Unresolved++
			}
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
func MyOpenPRs(ctx context.Context, repo, org string) ([]MyPR, error) {
	return searchMyPRs(ctx, "is:pr is:open author:@me sort:created-desc"+scope(repo, org))
}
