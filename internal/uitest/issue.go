package uitest

import (
	"context"
	_ "embed"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"pr-reviewer/internal/github"
)

// Testing an issue: every acceptance criterion of an issue on the team's
// board, against the PRs that build it, the team's /test-me workflow run
// without questions. The report ends in a comment for the issue, which the
// developer reads and posts.

// IssuePlan is what testing an issue covers, and whether it can start.
type IssuePlan struct {
	Issue   *github.Issue
	PRs     []PlanPR
	Change  string // the issue's OpenSpec change folder ("" = none found)
	Head    string // the checkout's HEAD commit
	Base    string // the repo's default branch, like master
	Blocked string // what to do before the test can start ("" = it can)
}

// PlanPR is one PR that mentions the issue, and whether the checkout has it.
type PlanPR struct {
	github.IssuePR
	Status string // for the developer and the tester, like "merged, in the checkout"
	Has    bool   // the checkout contains it, so its ACs can be tested
}

// Plan returns what testing an issue covers. Blocked says why it can't start
// yet: a closed issue, or merged PRs the checkout doesn't have.
func (t *Tester) Plan(ctx context.Context, repo string, n int) (*IssuePlan, error) {
	if !t.Supports(repo) {
		return nil, fmt.Errorf("the local stack runs %s, not %s", t.repo, repo)
	}
	issue, err := github.ViewIssue(ctx, repo, n)
	if err != nil {
		return nil, err
	}
	prs, err := github.IssuePRs(ctx, repo, n)
	if err != nil {
		return nil, err
	}
	head, _ := exec.CommandContext(ctx, "git", "-C", t.opts.Dir, "rev-parse", "HEAD").Output()
	p := &IssuePlan{
		Issue:  issue,
		Change: findChange(t.opts.Team, n),
		Head:   strings.TrimSpace(string(head)),
		Base:   t.defaultBranch(ctx),
	}
	p.PRs, p.Blocked = checkPRs(prs, p.Base, t.opts.Dir, func(sha string) bool { return t.contains(ctx, sha) })
	if issue.State != "OPEN" {
		p.Blocked = fmt.Sprintf("#%d is closed: a closed issue is regression-tested against the main spec (/ui-regression), not here", n)
	}
	return p, nil
}

// checkPRs says, for each PR, whether the checkout has it. A PR merged into
// the default branch that the checkout lacks blocks the test: everything it
// builds would fail. An open PR doesn't: its ACs are reported as missing.
func checkPRs(prs []github.IssuePR, base, dir string, has func(sha string) bool) ([]PlanPR, string) {
	var out []PlanPR
	var missing []string
	for _, pr := range prs {
		p := PlanPR{IssuePR: pr}
		switch {
		case pr.State == "MERGED" && pr.BaseRefName != base:
			// A stacked PR reaches the default branch in the squash merge of
			// the PR it was stacked on, so its own merge commit never does.
			p.Has, p.Status = true, fmt.Sprintf("merged into %s, reaches %s with that PR", pr.BaseRefName, base)
		case pr.State == "MERGED" && has(pr.MergeSHA()):
			p.Has, p.Status = true, "merged, in the checkout"
		case pr.State == "MERGED":
			p.Status = "merged, not in the checkout yet"
			missing = append(missing, fmt.Sprintf("#%d", pr.Number))
		case pr.State == "OPEN" && has(pr.HeadRefOid):
			p.Has, p.Status = true, "open, its branch is checked out"
		case pr.State == "OPEN":
			p.Status = "open, not in the checkout: what it builds counts as missing"
		default:
			p.Status = "closed without merging"
		}
		out = append(out, p)
	}
	if len(missing) > 0 {
		return out, fmt.Sprintf("%s doesn't contain %s yet. Check out and pull %s there, let the stack rebuild, then try again",
			dir, strings.Join(missing, ", "), base)
	}
	return out, ""
}

// defaultBranch is the branch origin's HEAD points at, like master.
func (t *Tester) defaultBranch(ctx context.Context) string {
	out, err := exec.CommandContext(ctx, "git", "-C", t.opts.Dir, "rev-parse", "--abbrev-ref", "origin/HEAD").Output()
	if b, ok := strings.CutPrefix(strings.TrimSpace(string(out)), "origin/"); err == nil && ok {
		return b
	}
	return "master"
}

// findChange returns the OpenSpec change whose proposal links issue n, active
// changes before archived ones, or "".
func findChange(team string, n int) string {
	if team == "" {
		return ""
	}
	link := regexp.MustCompile(fmt.Sprintf(`/issues/%d\b`, n))
	for _, pattern := range []string{"openspec/changes/*/proposal.md", "openspec/changes/archive/*/proposal.md"} {
		matches, _ := filepath.Glob(filepath.Join(team, pattern))
		for _, m := range matches {
			if b, err := os.ReadFile(m); err == nil && link.Match(b) {
				return filepath.Dir(m)
			}
		}
	}
	return ""
}

// StartIssue checks that the issue can be tested on the local stack, then
// tests it in the background. The error says what to do before trying again.
func (t *Tester) StartIssue(ctx context.Context, repo string, n int) error {
	if err := t.ready(repo); err != nil {
		return err
	}
	p, err := t.Plan(ctx, repo, n)
	if err != nil {
		return err
	}
	if p.Blocked != "" {
		return fmt.Errorf("%s", p.Blocked)
	}
	if err := ping(ctx, t.opts.URL); err != nil {
		return fmt.Errorf("the local stack doesn't answer at %s. Start it, then try again (%v)", t.opts.URL, err)
	}
	return t.start(p.Issue.Key(), p.Head, func(ctx context.Context, res *Result) error {
		notes, err := t.notes()
		if err != nil {
			return err
		}
		var dirs []string
		if t.opts.Team != "" {
			dirs = append(dirs, t.opts.Team)
		}
		return t.runClaude(ctx, res, issueSystemPrompt, t.issuePrompt(p, notes, time.Now()), issueSchema, dirs)
	})
}

// MarkCommented records the comment as posted on the issue.
func (t *Tester) MarkCommented(key, body, url string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if r := t.results[key]; r != nil {
		r.Comment, r.CommentURL = body, url
		t.table.Put(key, r)
	}
}

func (t *Tester) issuePrompt(p *IssuePlan, notes string, now time.Time) string {
	var b strings.Builder
	is := p.Issue
	fmt.Fprintf(&b, "Test issue %s#%d: %q\nToday: %s\n\n", is.Repo, is.Number, is.Title, now.Format("2006-01-02"))
	fmt.Fprintf(&b, "Issue:\n<issue>\n%s\n</issue>\n\n", is.Body)
	fmt.Fprintf(&b, "Local stack: %s\nCheckout it runs from (read the code here): %s, at commit %s (default branch %s)\n\n",
		t.opts.URL, t.opts.Dir, p.Head, p.Base)

	b.WriteString("PRs that mention the issue:\n")
	for _, pr := range p.PRs {
		fmt.Fprintf(&b, "- #%d %q: %s\n", pr.Number, pr.Title, pr.Status)
	}
	if len(p.PRs) == 0 {
		b.WriteString("- none\n")
	}
	b.WriteString("\n")

	if p.Change != "" {
		fmt.Fprintf(&b, "OpenSpec change: %s (read proposal.md, specs/**/spec.md, tasks.md, and design.md if there)\n\n", p.Change)
	} else {
		b.WriteString("OpenSpec change: none found, take the checks from the issue's acceptance criteria.\n\n")
	}
	if refs := t.references(); len(refs) > 0 {
		fmt.Fprintf(&b, "The team's UI testing references, written for a run with a developer at hand (your instructions say what doesn't apply here). Read them before the run:\n- %s\n\n",
			strings.Join(refs, "\n- "))
	}
	if notes != "" {
		fmt.Fprintf(&b, "Environment notes:\n<notes>\n%s\n</notes>\n", notes)
	}
	return b.String()
}

// references returns the team's UI testing reference files that exist.
func (t *Tester) references() []string {
	if t.opts.Team == "" {
		return nil
	}
	var refs []string
	for _, name := range []string{"environments.md", "environments.yaml", "environments.local.yaml", "playwright.md"} {
		path := filepath.Join(t.opts.Team, ".claude", "skills", "ui-testing", name)
		if _, err := os.Stat(path); err == nil {
			refs = append(refs, path)
		}
	}
	return refs
}

// issueSystemPrompt is the issue tester's instructions; edit issue.md and rebuild.
//
//go:embed issue.md
var issueSystemPrompt string

// issueSchema is the PR report's schema, with the AC of each check and the
// comment for the issue.
var issueSchema = strings.NewReplacer(
	`"required": ["summary", "checks",`, `"required": ["summary", "comment", "checks",`,
	`"summary": {"type": "string"},`, `"summary": {"type": "string"}, "comment": {"type": "string"},`,
	`"required": ["check", "expected",`, `"required": ["ac", "check", "expected",`,
	`"check": {"type": "string"},`, `"ac": {"type": "string"}, "check": {"type": "string"},`,
).Replace(schema)
