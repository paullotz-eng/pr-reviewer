package web

import (
	"cmp"
	"context"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"pr-reviewer/internal/github"
)

// Merge requirements of your own PRs: which approvals and code owners are
// still missing, on the PR's page and as a short tag in the My PRs list.

// loadMergeStatus loads a PR's merge status from GitHub (swapped in tests).
var loadMergeStatus = github.PRMergeStatus

// mergeEntry is a PR's merge status as of the PR's last update on GitHub.
type mergeEntry struct {
	updated time.Time
	status  github.MergeStatus
}

// mergeStatuses returns the merge status of each PR, loading only those
// updated since they were last loaded. A PR whose status can't be loaded is
// left out.
func (s *Server) mergeStatuses(ctx context.Context, prs []github.MyPR) map[string]github.MergeStatus {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out := map[string]github.MergeStatus{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, pr := range prs {
		s.mu.Lock()
		e, ok := s.merges[pr.Key()]
		s.mu.Unlock()
		if ok && e.updated.Equal(pr.UpdatedAt) {
			out[pr.Key()] = e.status
			continue
		}
		wg.Go(func() {
			m, err := loadMergeStatus(ctx, pr.Repo, pr.Number)
			if err != nil {
				log.Printf("merge status of %s: %v", pr.Key(), err)
				return
			}
			s.storeMerge(pr.Key(), pr.UpdatedAt, m)
			mu.Lock()
			out[pr.Key()] = m
			mu.Unlock()
		})
	}
	wg.Wait()
	return out
}

func (s *Server) storeMerge(key string, updated time.Time, m github.MergeStatus) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.merges == nil {
		s.merges = map[string]mergeEntry{}
	}
	s.merges[key] = mergeEntry{updated, m}
}

// handleMerge shows a PR's merge requirements, always loaded fresh.
func (s *Server) handleMerge(w http.ResponseWriter, r *http.Request) {
	pr, err := parsePRRef(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	m, err := loadMergeStatus(ctx, pr.Repo, pr.Number)
	v := map[string]any{"Base": pr.path(), "URL": pr.githubURL(), "M": m, "Error": ""}
	if err != nil {
		log.Print(err)
		v["Error"] = err.Error()
	} else {
		s.mu.Lock()
		i := slices.IndexFunc(s.mine, func(p github.MyPR) bool { return p.Key() == pr.key() })
		var updated time.Time
		if i >= 0 {
			updated = s.mine[i].UpdatedAt
		}
		s.mu.Unlock()
		if !updated.IsZero() {
			s.storeMerge(pr.key(), updated, m)
		}
	}
	render(w, "merge", v)
}

// needs lists, in a few words each, what a PR still needs before it can
// merge: owners to approve (one approval from each), further approvals,
// change requests to settle and threads to resolve.
func needs(m github.MergeStatus) []string {
	var out []string
	owners := m.StillNeeded()
	for _, o := range owners {
		out = append(out, ownerName(o))
	}
	// Each owner's approval also counts towards the number of approvals.
	if n := m.MissingApprovals() - len(owners); n > 0 {
		if len(owners) > 0 {
			out = append(out, plural(n, "more approval"))
		} else {
			out = append(out, plural(n, "approval"))
		}
	}
	for _, who := range m.Changes {
		out = append(out, "changes requested by @"+who)
	}
	if m.Rule.Source == "" && m.Decision == "REVIEW_REQUIRED" {
		out = append(out, "a review") // by rules this app can't read
	}
	if m.ThreadsBlock() {
		out = append(out, plural(m.Unresolved, "unresolved thread"))
	}
	return out
}

// ownerName shortens a CODEOWNERS owner: "@acme/web-team" → "web-team".
func ownerName(o string) string {
	o = strings.TrimPrefix(o, "@")
	if _, team, ok := strings.Cut(o, "/"); ok {
		return team
	}
	return "@" + o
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
