package uitest

import (
	"context"
	_ "embed"
	"errors"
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
	Blocked string // why it can't be tested at all ("" = it can)
	Lacks   string // why the checkout can't be tested as it is ("" = it can)
	Branch  int    // the open PR whose branch to check out for the test (0 = the default branch)
}

// PlanPR is one PR that mentions the issue, and whether the checkout has it.
type PlanPR struct {
	github.IssuePR
	Status string // for the developer and the tester, like "merged, in the checkout"
	Has    bool   // the checkout contains it, so its ACs can be tested
}

// Switch reports whether the test starts with a checkout: of Branch, or else of
// the default branch.
func (p *IssuePlan) Switch() bool { return p.Blocked == "" && (p.Branch > 0 || p.Lacks != "") }

// Plan returns what testing an issue covers, and whether the checkout has it.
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
	p.PRs, p.Branch, p.Lacks = checkPRs(prs, p.Base, t.opts.Dir, func(sha string) bool { return t.contains(ctx, sha) })
	if issue.State != "OPEN" {
		p.Blocked = fmt.Sprintf("#%d is closed: a closed issue is regression-tested against the main spec (/ui-regression), not here", n)
	}
	return p, nil
}

// checkPRs says, for each PR, whether the checkout has it. A PR merged into
// the default branch that the checkout lacks rules the test out: everything it
// builds would fail. An open PR does so only if the checkout has none of the
// PRs, so nothing could be tested; else its ACs are reported as missing.
// branch is the open PR to check out, 0 = the default branch.
func checkPRs(prs []github.IssuePR, base, dir string, has func(sha string) bool) (out []PlanPR, branch int, lacks string) {
	found := false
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
			p.Status = "open, not in the checkout"
		default:
			p.Status = "closed without merging"
		}
		if pr.State == "OPEN" && !p.Has {
			branch = max(branch, pr.Number) // of stacked PRs, the last has the others
		}
		found = found || p.Has
		out = append(out, p)
	}
	if len(missing) > 0 {
		return out, branch, fmt.Sprintf("%s doesn't contain %s", dir, strings.Join(missing, ", "))
	}
	if branch > 0 && !found {
		return out, branch, fmt.Sprintf("%s has none of the issue's PRs", dir)
	}
	return out, branch, ""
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

// getCode checks out what the issue's test needs, and returns the plan for it.
func (t *Tester) getCode(ctx context.Context, res *Result, p *IssuePlan) (*IssuePlan, error) {
	if !p.Switch() {
		return p, nil
	}
	repo, n := p.Issue.Repo, p.Issue.Number
	branch := p.Branch
	for {
		if err := t.switchTo(ctx, res, repo, branch, branch == 0); err != nil {
			return nil, err
		}
		p, err := t.Plan(ctx, repo, n)
		if err != nil {
			return nil, err
		}
		if p.Lacks == "" {
			return p, t.settle(ctx)
		}
		if branch == 0 {
			return nil, errors.New(p.Lacks + ", also after checking out the latest " + p.Base)
		}
		// The open PR's branch is older than a merged PR: test without the open one.
		branch = 0
	}
}

// StartIssue tests an issue in the background. If the checkout doesn't have
// the code of its PRs, that is checked out first. The error says what to do before trying again.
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
	if _, err := ping(ctx, t.opts.URL); err != nil {
		return fmt.Errorf("the local stack doesn't answer at %s. Start it, then try again (%v)", t.opts.URL, err)
	}
	return t.start(p.Issue.Key(), p.Head, func(ctx context.Context, res *Result) error {
		res.Title = p.Issue.Title
		p, err := t.getCode(ctx, res, p)
		if err != nil {
			return err
		}
		res.HeadSHA = p.Head
		notes, err := t.notes()
		if err != nil {
			return err
		}
		var dirs []string
		if t.opts.Team != "" {
			dirs = append(dirs, t.opts.Team)
		}
		return t.runAgent(ctx, res, issueSystemPrompt, t.issuePrompt(p, notes, time.Now()), issueSchema, dirs)
	})
}

// MarkCommented records the comment as posted on the issue.
func (t *Tester) MarkCommented(key, body, url string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if r := t.table.Get(key); r != nil && t.running != key {
		r.Posted, r.CommentURL = body, url
		t.table.Put(key, r)
	}
}

// IssueComment is what the comment on an issue says, in parts.
type IssueComment struct {
	Intro   string     `json:"intro"`   // "Tested at `venue` on `commit`, which includes #1, #2." and the setup
	ACs     []ACResult `json:"acs"`     // one row per AC
	Server  string     `json:"server"`  // the server-side checks, one line
	Missing []string   `json:"missing"` // what exactly is missing
	Note    string     `json:"note"`    // differences from the ticket that don't fail an AC
}

// ACResult is one AC's row in the comment.
type ACResult struct {
	AC     string `json:"ac"` // AC-n.m, as the checks label it
	Title  string `json:"title"`
	Result string `json:"result"` // pass | fail | not_run
	Value  string `json:"value"`  // the value that decides it
}

// Markdown is the comment for the issue, in the team's /test-me format.
func (r *Result) Markdown() string {
	c := r.Comment
	if c == nil {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "## UI test on the local stack, %s\n\n%s\n\n", r.Finished.Format("2006-01-02"), strings.TrimSpace(c.Intro))
	b.WriteString("| AC | Result |\n|---|---|\n")
	for _, ac := range c.ACs {
		mark := map[string]string{"pass": "✅", "fail": "❌"}[ac.Result]
		if mark == "" {
			mark = "not run:"
		}
		fmt.Fprintf(&b, "| %s %s | %s %s |\n", ac.AC, cell(ac.Title), mark, cell(ac.Value))
	}
	if s := strings.TrimSpace(c.Server); s != "" {
		fmt.Fprintf(&b, "\n%s\n", s)
	}
	if len(c.Missing) > 0 {
		b.WriteString("\n### Missing\n\n")
		for i, m := range c.Missing {
			fmt.Fprintf(&b, "%d. %s\n", i+1, strings.TrimSpace(m))
		}
	}
	if s := strings.TrimSpace(c.Note); s != "" {
		fmt.Fprintf(&b, "\n### Note\n\n%s\n", s)
	}
	return b.String()
}

// acRows reads the AC table of a comment: whether each AC in it passed. An
// AC with several rows passes if all of them do.
func acRows(comment string) map[string]bool {
	passed := map[string]bool{}
	for _, m := range acRow.FindAllStringSubmatch(strings.ReplaceAll(comment, `\|`, " "), -1) {
		for _, id := range acID.FindAllString(m[1], -1) {
			before, seen := passed[id]
			passed[id] = strings.HasPrefix(m[2], "✅") && (before || !seen)
		}
	}
	return passed
}

// Passed reports whether a comment says the issue is done: every AC passed
// and nothing is missing. It reads the text, so your edits count.
func Passed(comment string) bool {
	rows := acRows(comment)
	for _, ok := range rows {
		if !ok {
			return false
		}
	}
	return len(rows) > 0 && !strings.Contains(comment, "### Missing")
}

var (
	acID = regexp.MustCompile(`AC-\d+(?:\.\d+)*`)
	// A row of the comment's table. Groups: the AC (or a few), the result.
	acRow = regexp.MustCompile(`(?m)^\|\s*(AC-\d+(?:\.\d+)*(?:\s*(?:,|/|&|and)\s*AC-\d+(?:\.\d+)*)*)[^|\n]*\|\s*([^|\n]*)\|`)
	// A list item that starts with an AC: "- [ ] **AC-1** ..." or, for an
	// example, "- **AC-1.1 ✅ ...**". Groups: the box's content, the AC.
	acItem = regexp.MustCompile(`(?m)^[ \t]*[-*] (?:\[([ xX])\] )?\**(AC-\d+(?:\.\d+)*)`)
)

// TickACs returns an issue's description with the boxes of the ACs ticked
// that passed according to the comment. An AC passes by its own row, or when
// every example listed for it has a passing row; a row that didn't pass keeps
// it open. Nothing is ever unticked.
func TickACs(body, comment string) string {
	passed := acRows(comment)
	items := acItem.FindAllStringSubmatchIndex(body, -1)
	done := func(id string) bool {
		for other, ok := range passed {
			if !ok && (other == id || strings.HasPrefix(other, id+".")) {
				return false
			}
		}
		if passed[id] {
			return true
		}
		examples := 0
		for _, m := range items {
			if ex := body[m[4]:m[5]]; strings.HasPrefix(ex, id+".") {
				if !passed[ex] {
					return false
				}
				examples++
			}
		}
		return examples > 0
	}
	b := []byte(body)
	for _, m := range items {
		if m[2] >= 0 && b[m[2]] == ' ' && done(body[m[4]:m[5]]) {
			b[m[2]] = 'x'
		}
	}
	return string(b)
}

// cell keeps text on one line of a markdown table.
func cell(s string) string {
	return strings.NewReplacer("|", "\\|", "\n", " ").Replace(strings.TrimSpace(s))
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

// issueSchema is the PR report's schema, with the AC of each check, a text
// per screenshot saying what to look for, and the comment in parts.
const issueSchema = `{
  "type": "object",
  "required": ["summary", "checks", "testSteps", "cleanup", "observations", "comment"],
  "properties": {
    "summary": {"type": "string"},
    "checks": {"type": "array", "items": {
      "type": "object",
      "required": ["ac", "check", "expected", "observed", "result", "details", "screenshots"],
      "properties": {
        "ac": {"type": "string"},
        "check": {"type": "string"},
        "expected": {"type": "string"},
        "observed": {"type": "string"},
        "result": {"type": "string", "enum": ["pass", "fail", "not_run"]},
        "details": {"type": "string"},
        "screenshots": {"type": "array", "items": {
          "type": "object",
          "required": ["file", "verify"],
          "properties": {"file": {"type": "string"}, "verify": {"type": "string"}}
        }}
      }
    }},
    "testSteps": {"type": "array", "items": {"type": "string"}},
    "cleanup": {"type": "string"},
    "observations": {"type": "string"},
    "comment": {
      "type": "object",
      "required": ["intro", "acs", "server", "missing", "note"],
      "properties": {
        "intro": {"type": "string"},
        "acs": {"type": "array", "items": {
          "type": "object",
          "required": ["ac", "title", "result", "value"],
          "properties": {
            "ac": {"type": "string"},
            "title": {"type": "string"},
            "result": {"type": "string", "enum": ["pass", "fail", "not_run"]},
            "value": {"type": "string"}
          }
        }},
        "server": {"type": "string"},
        "missing": {"type": "array", "items": {"type": "string"}},
        "note": {"type": "string"}
      }
    }
  }
}`
