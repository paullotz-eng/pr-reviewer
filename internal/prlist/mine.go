package prlist

import (
	"context"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"pr-reviewer/internal/github"
	"pr-reviewer/internal/review"
)

// Mine is your own open PRs, and whether each can merge.
type Mine struct {
	Repo     string // your PRs from this repo only
	Org      string // or else from this org
	Me       string // your GitHub login
	Reviewer *review.Reviewer

	// LoadMerge loads a PR's merge status (nil = github.PRMergeStatus; tests swap it).
	LoadMerge func(ctx context.Context, repo string, n int) (github.MergeStatus, error)

	mu     sync.Mutex
	prs    []github.MyPR         // nil = not loaded yet
	merges map[string]mergeEntry // by PR key
}

// mergeEntry is a PR's merge status, and the PR it was loaded for.
type mergeEntry struct {
	pr     github.MyPR
	status github.MergeStatus
}

// current reports whether the status still holds for pr. Resolving a thread
// doesn't count as an update of the PR.
func (e mergeEntry) current(pr github.MyPR) bool {
	return e.pr.UpdatedAt.Equal(pr.UpdatedAt) && e.pr.Unresolved == pr.Unresolved && e.pr.ReviewDecision == pr.ReviewDecision
}

// MineItem is one of your PRs as shown in the list.
type MineItem struct {
	github.MyPR
	Status     string // self-review status, as in the review list
	StatusKind string
	Merge      *github.MergeStatus // nil = not loaded
	Ready      Readiness
}

// Readiness says whether a PR can merge now, and if not, why.
type Readiness struct {
	OK   bool
	Text string
	Kind string // picks the colour: good, warn, blocking or "" (not known yet, or a draft)
}

// Seed fills the cache, so tests don't call GitHub.
func (l *Mine) Seed(prs []github.MyPR) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.prs = prs
}

// Load returns your open PRs, newest first: from the cache unless refresh is
// set. If a refresh fails, the cached list is kept.
func (l *Mine) Load(ctx context.Context, refresh bool) ([]MineItem, error) {
	prs, err := l.list(ctx, refresh)
	if err != nil {
		return nil, err
	}
	merges := l.mergeStatuses(ctx, prs)
	items := make([]MineItem, len(prs))
	for i, pr := range prs {
		items[i] = MineItem{MyPR: pr}
		items[i].Status, items[i].StatusKind = l.Reviewer.Status(pr.Key())
		if m, ok := merges[pr.Key()]; ok {
			items[i].Merge = &m
		}
		items[i].Ready = Ready(pr, items[i].Merge)
	}
	return items, nil
}

func (l *Mine) list(ctx context.Context, refresh bool) ([]github.MyPR, error) {
	l.mu.Lock()
	prs, cached := l.prs, l.prs != nil
	l.mu.Unlock()
	if cached && !refresh {
		return slices.Clone(prs), nil
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	fresh, err := github.MyOpenPRs(ctx, l.Repo, l.Org, l.Me)
	switch {
	case err != nil && !cached:
		return nil, err
	case err != nil:
		log.Printf("refreshing my PRs: %v", err)
		return slices.Clone(prs), nil
	}
	if fresh == nil {
		fresh = []github.MyPR{}
	}
	l.mu.Lock()
	l.prs = fresh
	l.mu.Unlock()
	return slices.Clone(fresh), nil
}

// Find returns one of your PRs that was listed before.
func (l *Mine) Find(key string) (github.MyPR, bool) {
	if l == nil {
		return github.MyPR{}, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, pr := range l.prs {
		if pr.Key() == key {
			return pr, true
		}
	}
	return github.MyPR{}, false
}

func (l *Mine) loadMerge(ctx context.Context, repo string, n int) (github.MergeStatus, error) {
	if l.LoadMerge != nil {
		return l.LoadMerge(ctx, repo, n)
	}
	return github.PRMergeStatus(ctx, repo, n)
}

// MergeStatus loads what a PR needs to merge, always fresh.
func (l *Mine) MergeStatus(ctx context.Context, repo string, n int) (github.MergeStatus, error) {
	m, err := l.loadMerge(ctx, repo, n)
	if err != nil {
		return m, err
	}
	if pr, ok := l.Find(github.Key(repo, n)); ok {
		l.store(pr, m)
	}
	return m, nil
}

// mergeStatuses returns the merge status of each PR, loading only those that
// changed since they were last loaded. A PR whose status can't be loaded is
// left out.
func (l *Mine) mergeStatuses(ctx context.Context, prs []github.MyPR) map[string]github.MergeStatus {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out := map[string]github.MergeStatus{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, pr := range prs {
		l.mu.Lock()
		e, ok := l.merges[pr.Key()]
		l.mu.Unlock()
		if ok && e.current(pr) {
			mu.Lock()
			out[pr.Key()] = e.status
			mu.Unlock()
			continue
		}
		wg.Go(func() {
			m, err := l.loadMerge(ctx, pr.Repo, pr.Number)
			if err != nil {
				log.Printf("merge status of %s: %v", pr.Key(), err)
				return
			}
			l.store(pr, m)
			mu.Lock()
			out[pr.Key()] = m
			mu.Unlock()
		})
	}
	wg.Wait()
	return out
}

func (l *Mine) store(pr github.MyPR, m github.MergeStatus) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.merges == nil {
		l.merges = map[string]mergeEntry{}
	}
	l.merges[pr.Key()] = mergeEntry{pr, m}
}

// Ready says whether a PR can merge now. GitHub's own merge state decides: it
// knows the checks, conflicts and every rule. m (nil = not loaded) explains
// what is missing review-wise.
func Ready(pr github.MyPR, m *github.MergeStatus) Readiness {
	var missing []string
	switch {
	case m != nil:
		missing = Needs(*m)
	case pr.ReviewDecision == "REVIEW_REQUIRED":
		missing = []string{"a review"}
	}
	needs := ""
	if len(missing) > 0 {
		needs = "needs " + strings.Join(missing, ", ")
	} else if m == nil && pr.ReviewDecision == "CHANGES_REQUESTED" {
		needs = "changes requested"
	}
	checks := map[string]string{
		"FAILURE": "checks failing", "ERROR": "checks failing",
		"PENDING": "checks running", "EXPECTED": "checks running",
	}[pr.Checks]
	join := func(parts ...string) string {
		return strings.Join(slices.DeleteFunc(parts, func(s string) bool { return s == "" }), " · ")
	}

	switch {
	case pr.IsDraft:
		return Readiness{Text: join("draft", needs)}
	case pr.MergeState == "DIRTY":
		return Readiness{Text: join("merge conflicts", needs), Kind: "blocking"}
	case pr.MergeState == "BEHIND":
		return Readiness{Text: join("behind its base branch, update it", needs, checks), Kind: "warn"}
	case pr.MergeState == "CLEAN", pr.MergeState == "HAS_HOOKS", pr.MergeState == "UNSTABLE":
		if needs != "" { // a rule that only warns, say
			return Readiness{Text: join("GitHub would merge it, but: "+needs, checks), Kind: "warn"}
		}
		if pr.MergeState == "UNSTABLE" {
			if checks == "" {
				checks = "checks not passing"
			}
			checks = "optional " + checks
		} else {
			checks = ""
		}
		return Readiness{OK: true, Text: join("✓ ready to merge", checks), Kind: "good"}
	case pr.MergeState == "BLOCKED":
		text := join(needs, checks)
		if text == "" {
			text = "blocked by a rule this app can't read"
		}
		kind := "warn"
		if checks == "checks failing" || pr.ReviewDecision == "CHANGES_REQUESTED" {
			kind = "blocking"
		}
		return Readiness{Text: text, Kind: kind}
	}
	// GitHub works the state out when asked, so the next refresh has it.
	if needs != "" {
		return Readiness{Text: join(needs, checks), Kind: "warn"}
	}
	if m != nil {
		return Readiness{Text: join("reviews ✓", checks, "GitHub is checking if it can merge")}
	}
	return Readiness{Text: join(checks, "GitHub is checking if it can merge")}
}

// Needs lists, in a few words each, what a PR still needs before it can
// merge: owners to approve (one approval from each), further approvals,
// change requests to settle and threads to resolve.
func Needs(m github.MergeStatus) []string {
	var out []string
	owners := m.StillNeeded()
	for _, o := range owners {
		out = append(out, OwnerName(o))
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

// OwnerName shortens a CODEOWNERS owner: "@acme/web-team" → "web-team".
func OwnerName(o string) string {
	o = strings.TrimPrefix(o, "@")
	if _, team, ok := strings.Cut(o, "/"); ok {
		return team
	}
	return "@" + o
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}
