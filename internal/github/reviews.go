package github

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// Reviews is what others did on a PR so far.
type Reviews struct {
	Count    int  // people who reviewed it: no bots, and not its author
	Approved bool // it has all the approvals it needs
}

// AddReviews looks up the reviews of prs and sets them.
func AddReviews(ctx context.Context, prs []PR) error {
	for chunk := range slices.Chunk(prs, 50) {
		var data json.RawMessage
		if err := graphql(ctx, reviewsQuery(chunk), nil, &data); err != nil {
			return err
		}
		if err := parseReviews(data, chunk); err != nil {
			return err
		}
	}
	return nil
}

// reviewsQuery asks for each PR under its index: p0, p1, ...
func reviewsQuery(prs []PR) string {
	var b strings.Builder
	b.WriteString("query {\n")
	for i, pr := range prs {
		owner, name, _ := strings.Cut(pr.Repo, "/")
		fmt.Fprintf(&b, "p%d: repository(owner: %q, name: %q) { pullRequest(number: %d) { ...r } }\n", i, owner, name, pr.Number)
	}
	b.WriteString("}\nfragment r on PullRequest { reviewDecision reviews(last: 50) { nodes { state author { __typename login } } } }")
	return b.String()
}

func parseReviews(data []byte, prs []PR) error {
	var res map[string]*struct {
		PullRequest *struct {
			ReviewDecision string
			Reviews        struct {
				Nodes []struct {
					State  string
					Author *struct { // nil = a deleted account
						Type  string `json:"__typename"`
						Login string
					}
				}
			}
		}
	}
	if err := json.Unmarshal(data, &res); err != nil {
		return err
	}
	for i := range prs {
		r := res[fmt.Sprintf("p%d", i)]
		if r == nil || r.PullRequest == nil {
			continue
		}
		people := map[string]bool{}
		for _, n := range r.PullRequest.Reviews.Nodes {
			// PENDING is your own review that you didn't submit yet.
			if a := n.Author; a != nil && a.Type != "Bot" && a.Login != prs[i].Author && n.State != "PENDING" {
				people[a.Login] = true
			}
		}
		prs[i].Reviews = &Reviews{Count: len(people), Approved: r.PullRequest.ReviewDecision == "APPROVED"}
	}
	return nil
}
