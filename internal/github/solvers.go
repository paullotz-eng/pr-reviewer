package github

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// AddSolvers looks up who solved each issue: the authors of the open and merged
// PRs that close it, or that name it in their title.
func AddSolvers(ctx context.Context, issues []Issue) error {
	for chunk := range slices.Chunk(issues, 25) {
		var b strings.Builder
		b.WriteString("query {\n")
		for i, is := range chunk {
			owner, name, _ := strings.Cut(is.Repo, "/")
			fmt.Fprintf(&b, "i%d: repository(owner: %q, name: %q) { issue(number: %d) { ...s } }\n", i, owner, name, is.Number)
		}
		b.WriteString(`}
fragment p on PullRequest { title state author { login } }
fragment s on Issue {
  closedByPullRequestsReferences(first: 50, includeClosedPrs: true) { nodes { ...p } }
  timelineItems(last: 50, itemTypes: CROSS_REFERENCED_EVENT) { nodes { ... on CrossReferencedEvent { source { ...p } } } }
}`)
		var data json.RawMessage
		if err := graphql(ctx, b.String(), nil, &data); err != nil {
			return err
		}
		if err := parseSolvers(data, chunk); err != nil {
			return err
		}
	}
	return nil
}

func parseSolvers(data []byte, issues []Issue) error {
	type pr struct {
		Title, State string
		Author       *struct{ Login string } // nil = a deleted account
	}
	var res map[string]*struct {
		Issue *struct {
			ClosedByPullRequestsReferences struct{ Nodes []pr }
			TimelineItems                  struct{ Nodes []struct{ Source pr } }
		}
	}
	if err := json.Unmarshal(data, &res); err != nil {
		return err
	}
	for i := range issues {
		r := res[fmt.Sprintf("i%d", i)]
		if r == nil || r.Issue == nil {
			continue
		}
		solvers := []string{} // not nil: looked up
		add := func(p pr) {
			if p.Author != nil && (p.State == "OPEN" || p.State == "MERGED") && !slices.Contains(solvers, p.Author.Login) {
				solvers = append(solvers, p.Author.Login)
			}
		}
		for _, p := range r.Issue.ClosedByPullRequestsReferences.Nodes {
			add(p)
		}
		inTitle := regexp.MustCompile(fmt.Sprintf(`#%d\b`, issues[i].Number))
		for _, n := range r.Issue.TimelineItems.Nodes {
			if inTitle.MatchString(n.Source.Title) { // else it only mentions the issue
				add(n.Source)
			}
		}
		issues[i].Solvers = solvers
	}
	return nil
}
