package github

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// What a PR still needs, review-wise, before it can merge: the approvals the
// branch rules ask for, one code owner for each CODEOWNERS line its files
// match, no open change requests and, if the rules say so, no unresolved
// threads. GitHub's own page only says "1 more review", and lists every team
// on a CODEOWNERS line as requested, when any one of them is enough.

// MergeStatus is a PR's review requirements and how far it got.
type MergeStatus struct {
	Base       string // the branch it merges into
	Decision   string // GitHub's reviewDecision: APPROVED, REVIEW_REQUIRED, CHANGES_REQUESTED or ""
	State      string // GitHub's mergeStateStatus: CLEAN, BLOCKED, DIRTY, BEHIND, UNSTABLE, ...
	Rule       Rule
	Approvals  []string // reviewers with write access whose latest review approves
	Changes    []string // ... or requests changes
	Requested  []string // reviewers asked by name, not as code owners, who haven't reviewed yet
	Owners     []OwnerGroup
	Unresolved int
}

// Rule is the pull request rule for the base branch.
type Rule struct {
	Source           string // where it comes from, e.g. `ruleset "master" (evaluate mode)`; "" = none found
	Approvals        int
	CodeOwners       bool
	ThreadsResolved  bool
	DismissStale     bool
	LastPushApproval bool
}

// OwnerGroup is the files that match one CODEOWNERS line. An approval from any
// one of its owners covers all of them.
type OwnerGroup struct {
	Pattern    string
	Owners     []string // as written: "@org/team" or "@user"
	Files      []string
	ApprovedBy string // who approved for it ("" = still needed)
}

// MissingApprovals is how many approvals the rule still asks for.
func (m MergeStatus) MissingApprovals() int { return max(0, m.Rule.Approvals-len(m.Approvals)) }

// MissingOwners is the owner groups nobody approved for yet, if the rule
// requires code owners.
func (m MergeStatus) MissingOwners() []OwnerGroup {
	if !m.Rule.CodeOwners {
		return nil
	}
	var missing []OwnerGroup
	for _, g := range m.Owners {
		if g.ApprovedBy == "" {
			missing = append(missing, g)
		}
	}
	return missing
}

// StillNeeded is a short list of owners that together cover every owner
// group still missing an approval: one approval from each is enough. Picked
// greedily, the owner covering the most missing groups first.
func (m MergeStatus) StillNeeded() []string {
	missing := m.MissingOwners()
	var picked []string
	for len(missing) > 0 {
		count := map[string]int{}
		for _, g := range missing {
			for _, o := range g.Owners {
				count[o]++
			}
		}
		best := ""
		for _, o := range slices.Sorted(maps.Keys(count)) {
			if count[o] > count[best] {
				best = o
			}
		}
		picked = append(picked, best)
		missing = slices.DeleteFunc(missing, func(g OwnerGroup) bool { return slices.Contains(g.Owners, best) })
	}
	return picked
}

// ThreadsBlock reports whether unresolved threads keep the PR from merging.
func (m MergeStatus) ThreadsBlock() bool { return m.Rule.ThreadsResolved && m.Unresolved > 0 }

// ReviewsDone reports whether nothing review-related is missing. Without a
// rule it can read, it goes by GitHub's review decision.
func (m MergeStatus) ReviewsDone() bool {
	if m.Rule.Source == "" && m.Decision == "REVIEW_REQUIRED" {
		return false
	}
	return m.MissingApprovals() == 0 && len(m.MissingOwners()) == 0 && len(m.Changes) == 0 && !m.ThreadsBlock()
}

const mergeQuery = `query($owner: String!, $name: String!, $n: Int!) {
  repository(owner: $owner, name: $name) {
    defaultBranchRef { name }
    pullRequest(number: $n) {
      baseRefName reviewDecision mergeStateStatus
      author { login }
      baseRef { branchProtectionRule {
        pattern requiredApprovingReviewCount requiresCodeOwnerReviews requiresConversationResolution
        dismissesStaleReviews requireLastPushApproval
      } }
      reviewRequests(first: 50) { nodes { asCodeOwner requestedReviewer {
        ... on User { login } ... on Team { slug } ... on Bot { login }
      } } }
      latestOpinionatedReviews(first: 50, writersOnly: true) { nodes {
        state author { login } onBehalfOf(first: 20) { nodes { slug } }
      } }
      reviewThreads(first: 100) { nodes { isResolved } }
    }
  }
}`

// PRMergeStatus loads what a PR needs before it can merge, review-wise.
func PRMergeStatus(ctx context.Context, repo string, n int) (MergeStatus, error) {
	owner, name, _ := strings.Cut(repo, "/")
	var files []string
	var rules []ownerRule
	var filesErr, ownersErr, ruleErr error
	var wg sync.WaitGroup
	defer wg.Wait()
	wg.Go(func() { files, filesErr = prFiles(ctx, repo, n) })
	var data json.RawMessage
	if err := graphql(ctx, mergeQuery, map[string]any{"owner": owner, "name": name, "n": n}, &data); err != nil {
		return MergeStatus{}, err
	}
	m, reviews, defaultBranch, err := parseMergeStatus(data)
	if err != nil {
		return m, err
	}
	wg.Go(func() { rules, ownersErr = codeowners(ctx, repo, m.Base) })
	if m.Rule.Source == "" {
		m.Rule, ruleErr = rulesetRule(ctx, repo, m.Base, defaultBranch)
	}
	wg.Wait()
	if err := cmp.Or(ruleErr, filesErr, ownersErr); err != nil {
		return m, err
	}
	m.Owners = ownerGroups(rules, files, reviews)
	return m, nil
}

// approval is an approving review: who, and the teams it counted for.
type approval struct {
	login string
	teams []string
}

func parseMergeStatus(data []byte) (m MergeStatus, approvals []approval, defaultBranch string, err error) {
	var res struct {
		Repository struct {
			DefaultBranchRef *struct{ Name string }
			PullRequest      struct {
				BaseRefName      string
				ReviewDecision   string
				MergeStateStatus string
				Author           *struct{ Login string }
				BaseRef          *struct {
					BranchProtectionRule *struct {
						Pattern                        string
						RequiredApprovingReviewCount   int
						RequiresCodeOwnerReviews       bool
						RequiresConversationResolution bool
						DismissesStaleReviews          bool
						RequireLastPushApproval        bool
					}
				}
				ReviewRequests struct {
					Nodes []struct {
						AsCodeOwner       bool
						RequestedReviewer struct{ Login, Slug string }
					}
				}
				LatestOpinionatedReviews struct {
					Nodes []struct {
						State      string
						Author     *struct{ Login string }
						OnBehalfOf struct{ Nodes []struct{ Slug string } }
					}
				}
				ReviewThreads struct{ Nodes []struct{ IsResolved bool } }
			}
		}
	}
	if err := json.Unmarshal(data, &res); err != nil {
		return m, nil, "", err
	}
	pr := res.Repository.PullRequest
	if d := res.Repository.DefaultBranchRef; d != nil {
		defaultBranch = d.Name
	}
	m = MergeStatus{Base: pr.BaseRefName, Decision: pr.ReviewDecision, State: pr.MergeStateStatus}
	if pr.BaseRef != nil && pr.BaseRef.BranchProtectionRule != nil {
		p := pr.BaseRef.BranchProtectionRule
		m.Rule = Rule{
			Source:           fmt.Sprintf("branch protection %q", p.Pattern),
			Approvals:        p.RequiredApprovingReviewCount,
			CodeOwners:       p.RequiresCodeOwnerReviews,
			ThreadsResolved:  p.RequiresConversationResolution,
			DismissStale:     p.DismissesStaleReviews,
			LastPushApproval: p.RequireLastPushApproval,
		}
	}
	author := ""
	if pr.Author != nil {
		author = pr.Author.Login
	}
	reviewed := map[string]bool{}
	for _, r := range pr.LatestOpinionatedReviews.Nodes {
		if r.Author == nil || r.Author.Login == author {
			continue
		}
		login := r.Author.Login
		reviewed[strings.ToLower(login)] = true
		switch r.State {
		case "APPROVED":
			a := approval{login: login}
			for _, t := range r.OnBehalfOf.Nodes {
				a.teams = append(a.teams, t.Slug)
			}
			approvals = append(approvals, a)
			m.Approvals = append(m.Approvals, login)
		case "CHANGES_REQUESTED":
			m.Changes = append(m.Changes, login)
		}
	}
	for _, r := range pr.ReviewRequests.Nodes {
		who := r.RequestedReviewer.Login
		if who == "" {
			who = r.RequestedReviewer.Slug
		}
		if !r.AsCodeOwner && who != "" && !reviewed[strings.ToLower(who)] {
			m.Requested = append(m.Requested, who)
		}
	}
	for _, t := range pr.ReviewThreads.Nodes {
		if !t.IsResolved {
			m.Unresolved++
		}
	}
	return m, approvals, defaultBranch, nil
}

// ownerGroups groups files by the CODEOWNERS line that owns them (the last
// one that matches) and marks the groups an approval covers: one by a user
// owner, or one GitHub counted for an owner team.
func ownerGroups(rules []ownerRule, files []string, approvals []approval) []OwnerGroup {
	var groups []OwnerGroup
	index := map[int]int{} // rule → group
	for _, f := range files {
		match := -1
		for i, r := range slices.Backward(rules) {
			if r.re.MatchString(f) {
				match = i
				break
			}
		}
		if match < 0 || len(rules[match].owners) == 0 {
			continue // no owner: nobody needs to approve it
		}
		g, ok := index[match]
		if !ok {
			g = len(groups)
			index[match] = g
			groups = append(groups, OwnerGroup{Pattern: rules[match].pattern, Owners: rules[match].owners})
		}
		groups[g].Files = append(groups[g].Files, f)
	}
	for i := range groups {
		groups[i].ApprovedBy = approvedBy(groups[i].Owners, approvals)
	}
	return groups
}

func approvedBy(owners []string, approvals []approval) string {
	for _, a := range approvals {
		for _, o := range owners {
			o = strings.TrimPrefix(o, "@")
			if _, team, ok := strings.Cut(o, "/"); ok {
				if slices.ContainsFunc(a.teams, func(t string) bool { return strings.EqualFold(t, team) }) {
					return a.login
				}
			} else if strings.EqualFold(o, a.login) {
				return a.login
			}
		}
	}
	return ""
}

// ownerRule is one line of a CODEOWNERS file.
type ownerRule struct {
	pattern string
	owners  []string
	re      *regexp.Regexp
}

func parseCodeowners(text string) []ownerRule {
	var rules []ownerRule
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if i := strings.Index(line, " #"); i >= 0 {
			line = line[:i]
		}
		fields := strings.Fields(line)
		re, err := codeownersRegexp(fields[0])
		if err != nil {
			continue // GitHub skips lines it can't parse too
		}
		rules = append(rules, ownerRule{pattern: fields[0], owners: fields[1:], re: re})
	}
	return rules
}

// codeownersRegexp turns a CODEOWNERS pattern into a regexp over file paths.
// The syntax is mostly .gitignore's: a pattern with a slash (other than a
// trailing one) is relative to the root, otherwise it matches at any depth;
// a pattern naming a directory covers everything in it. Unlike .gitignore,
// "docs/*" covers only the files directly in docs.
func codeownersRegexp(p string) (*regexp.Regexp, error) {
	dirOnly := strings.HasSuffix(p, "/")
	p = strings.TrimSuffix(p, "/")
	anchored := strings.Contains(p, "/")
	p = strings.TrimPrefix(p, "/")
	var b strings.Builder
	b.WriteString("^")
	if !anchored {
		b.WriteString("(?:.*/)?")
	}
	segs := strings.Split(p, "/")
	for i, s := range segs {
		last := i == len(segs)-1
		if s == "**" {
			if last {
				b.WriteString(".*")
			} else {
				b.WriteString("(?:.*/)?")
			}
			continue
		}
		for j := 0; j < len(s); j++ {
			switch c := s[j]; c {
			case '*':
				b.WriteString("[^/]*")
			case '?':
				b.WriteString("[^/]")
			case '\\':
				if j+1 < len(s) {
					j++
					b.WriteString(regexp.QuoteMeta(s[j : j+1]))
				}
			default:
				b.WriteString(regexp.QuoteMeta(string(c)))
			}
		}
		if !last {
			b.WriteString("/")
		}
	}
	last := segs[len(segs)-1]
	switch {
	case dirOnly:
		b.WriteString("/.*")
	case last != "**" && strings.ContainsAny(last, "*?"):
		// a wildcard in the last part matches only that level
	default:
		b.WriteString("(?:/.*)?")
	}
	b.WriteString("$")
	return regexp.Compile(b.String())
}

// prFiles returns the paths a PR changes.
func prFiles(ctx context.Context, repo string, n int) ([]string, error) {
	out, err := gh(ctx, nil, "api", "--paginate", fmt.Sprintf("repos/%s/pulls/%d/files?per_page=100", repo, n), "-q", ".[].filename")
	if err != nil {
		return nil, err
	}
	return strings.Fields(string(out)), nil
}

// cache keeps what rarely changes (CODEOWNERS, rulesets) for a while.
var cache = struct {
	sync.Mutex
	m map[string]*cached
}{m: map[string]*cached{}}

type cached struct {
	sync.Mutex // held while it loads, so others wait instead of loading it too
	v          any
	at         time.Time
}

func cachedValue[T any](key string, load func() (T, error)) (T, error) {
	cache.Lock()
	c := cache.m[key]
	if c == nil {
		c = &cached{}
		cache.m[key] = c
	}
	cache.Unlock()
	c.Lock()
	defer c.Unlock()
	if !c.at.IsZero() && time.Since(c.at) < 30*time.Minute {
		return c.v.(T), nil
	}
	v, err := load()
	if err == nil {
		c.v, c.at = v, time.Now()
	}
	return v, err
}

// codeowners returns the CODEOWNERS rules on a branch (none if there's no file).
func codeowners(ctx context.Context, repo, ref string) ([]ownerRule, error) {
	return cachedValue("codeowners "+repo+"@"+ref, func() ([]ownerRule, error) {
		for _, p := range []string{".github/CODEOWNERS", "CODEOWNERS", "docs/CODEOWNERS"} {
			text, err := RepoFile(ctx, repo, ref, p)
			if err == nil {
				return parseCodeowners(text), nil
			}
			if !strings.Contains(err.Error(), "404") {
				return nil, err
			}
		}
		return nil, nil
	})
}

// ruleset is a repository ruleset, as the API returns it.
type ruleset struct {
	Name        string
	Enforcement string // active, evaluate or disabled
	Conditions  struct {
		RefName struct{ Include, Exclude []string } `json:"ref_name"`
	}
	Rules []rulesetEntry
}

type rulesetEntry struct {
	Type       string // pull_request is the one that matters here
	Parameters struct {
		RequiredApprovingReviewCount   int  `json:"required_approving_review_count"`
		RequireCodeOwnerReview         bool `json:"require_code_owner_review"`
		RequiredReviewThreadResolution bool `json:"required_review_thread_resolution"`
		DismissStaleReviewsOnPush      bool `json:"dismiss_stale_reviews_on_push"`
		RequireLastPushApproval        bool `json:"require_last_push_approval"`
	}
}

// rulesetRule returns the strictest pull request rule of the rulesets that
// target branch. Rulesets in evaluate mode count too: then the real rule is
// usually a branch protection only admins can read, which they mirror.
func rulesetRule(ctx context.Context, repo, branch, defaultBranch string) (Rule, error) {
	sets, err := cachedValue("rulesets "+repo, func() ([]ruleset, error) {
		out, err := gh(ctx, nil, "api", fmt.Sprintf("repos/%s/rulesets?includes_parents=true", repo), "-q", ".[].id")
		if err != nil {
			return nil, err
		}
		ids := strings.Fields(string(out))
		sets, errs := make([]ruleset, len(ids)), make([]error, len(ids))
		var wg sync.WaitGroup
		for i, id := range ids {
			wg.Go(func() {
				b, err := gh(ctx, nil, "api", fmt.Sprintf("repos/%s/rulesets/%s", repo, id))
				if err == nil {
					err = json.Unmarshal(b, &sets[i])
				}
				errs[i] = err
			})
		}
		wg.Wait()
		return sets, errors.Join(errs...)
	})
	if err != nil {
		return Rule{}, err
	}
	return pickRule(sets, branch, defaultBranch), nil
}

func pickRule(sets []ruleset, branch, defaultBranch string) Rule {
	var r Rule
	for _, s := range sets {
		if s.Enforcement == "disabled" || !targets(s.Conditions.RefName.Include, s.Conditions.RefName.Exclude, branch, defaultBranch) {
			continue
		}
		for _, rule := range s.Rules {
			if rule.Type != "pull_request" {
				continue
			}
			p := rule.Parameters
			source := fmt.Sprintf("ruleset %q", s.Name)
			if s.Enforcement == "evaluate" {
				source += " (evaluate mode)"
			}
			if r.Source == "" || p.RequiredApprovingReviewCount > r.Approvals {
				r.Source, r.Approvals = source, p.RequiredApprovingReviewCount
			}
			r.CodeOwners = r.CodeOwners || p.RequireCodeOwnerReview
			r.ThreadsResolved = r.ThreadsResolved || p.RequiredReviewThreadResolution
			r.DismissStale = r.DismissStale || p.DismissStaleReviewsOnPush
			r.LastPushApproval = r.LastPushApproval || p.RequireLastPushApproval
		}
	}
	return r
}

// targets reports whether a ruleset's ref conditions match branch.
func targets(include, exclude []string, branch, defaultBranch string) bool {
	match := func(patterns []string) bool {
		return slices.ContainsFunc(patterns, func(p string) bool {
			switch p {
			case "~ALL":
				return true
			case "~DEFAULT_BRANCH":
				return branch == defaultBranch
			}
			ok, _ := path.Match(strings.TrimPrefix(p, "refs/heads/"), branch)
			return ok
		})
	}
	return match(include) && !match(exclude)
}
