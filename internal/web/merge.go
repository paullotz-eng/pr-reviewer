package web

import (
	"cmp"
	"context"
	"fmt"
	"log"
	"net/http"
	"slices"
	"time"

	"pr-reviewer/internal/github"
)

// Merge requirements of your own PRs: which approvals and code owners are
// still missing, on the PR's page and as a short tag in the My PRs list.

// handleMerge shows a PR's merge requirements, always loaded fresh.
func (s *Server) handleMerge(w http.ResponseWriter, r *http.Request) {
	pr, err := parsePRRef(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	m, err := s.Mine.MergeStatus(ctx, pr.Repo, pr.Number)
	v := map[string]any{"Base": pr.path(), "URL": pr.githubURL(), "M": m, "Error": ""}
	if err != nil {
		log.Print(err)
		v["Error"] = err.Error()
	}
	render(w, "merge", v)
}

// ownerGroupsByNeed puts the groups still missing an approval first.
func ownerGroupsByNeed(m github.MergeStatus) []github.OwnerGroup {
	groups := slices.Clone(m.Owners)
	done := func(g github.OwnerGroup) int {
		if g.ApprovedBy != "" {
			return 1
		}
		return 0
	}
	slices.SortStableFunc(groups, func(a, b github.OwnerGroup) int { return cmp.Compare(done(a), done(b)) })
	return groups
}

// mergeState explains GitHub's mergeStateStatus, or "" when there's nothing to say.
func mergeState(state string) string {
	return map[string]string{
		"DIRTY":     "has merge conflicts",
		"BEHIND":    "is behind its base branch",
		"UNSTABLE":  "has failing checks",
		"BLOCKED":   "is blocked",
		"CLEAN":     "can be merged",
		"HAS_HOOKS": "can be merged",
		"DRAFT":     "is a draft",
	}[state]
}

func approvalsText(m github.MergeStatus) string {
	if m.Rule.Approvals == 0 {
		return plural(len(m.Approvals), "approval")
	}
	return fmt.Sprintf("%d of %d approvals", len(m.Approvals), m.Rule.Approvals)
}
