package github

import (
	"context"
	"encoding/json"
	"errors"
)

// ErrNoQueue is returned for a PR whose base branch has no merge queue: this
// app never merges a PR by itself.
var ErrNoQueue = errors.New("its base branch has no merge queue, and this app never merges directly: merge it on GitHub")

// JoinQueue adds a PR to the merge queue: now if it can merge, or else by
// itself as soon as it can. It fails if the PR isn't at the commit in pr.
func JoinQueue(ctx context.Context, pr MyPR) error {
	if !pr.HasQueue {
		return ErrNoQueue // auto-merge would merge it directly
	}
	mutation := `mutation($id: ID!, $sha: GitObjectID!) {
  enqueuePullRequest(input: {pullRequestId: $id, expectedHeadOid: $sha}) { clientMutationId }
}`
	if !pr.CanMerge() {
		mutation = `mutation($id: ID!, $sha: GitObjectID!) {
  enablePullRequestAutoMerge(input: {pullRequestId: $id, expectedHeadOid: $sha}) { clientMutationId }
}`
	}
	var data json.RawMessage
	return graphql(ctx, mutation, map[string]any{"id": pr.ID, "sha": pr.HeadSHA}, &data)
}

// LeaveQueue takes a PR out of the merge queue, or keeps it from joining.
func LeaveQueue(ctx context.Context, pr MyPR) error {
	mutation := `mutation($id: ID!) { disablePullRequestAutoMerge(input: {pullRequestId: $id}) { clientMutationId } }`
	if pr.InQueue {
		mutation = `mutation($id: ID!) { dequeuePullRequest(input: {id: $id}) { clientMutationId } }`
	}
	var data json.RawMessage
	return graphql(ctx, mutation, map[string]any{"id": pr.ID}, &data)
}
