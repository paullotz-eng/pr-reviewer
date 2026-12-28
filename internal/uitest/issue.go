package uitest

import (
	"context"
	_ "embed"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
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
	t.update(key, func(r *Result) { r.Posted, r.CommentURL = body, url })
}

// Judge records the developer's verdict on a screenshot of an issue's last
// test: "approved", "rejected" (with a note saying what's wrong) or "" to undo.
func (t *Tester) Judge(key, file, verdict, note string) error {
	if verdict != "approved" && verdict != "rejected" && verdict != "" {
		return fmt.Errorf("unknown verdict %q", verdict)
	}
	if verdict != "rejected" {
		note = ""
	}
	found := false
	t.update(key, func(r *Result) {
		for i := range r.Checks {
			for j := range r.Checks[i].Screenshots {
				if sh := &r.Checks[i].Screenshots[j]; sh.File == file {
					sh.Verdict, sh.Note, found = verdict, note, true
				}
			}
		}
	})
	if !found {
		return fmt.Errorf("no screenshot %s in the last test", file)
	}
	return nil
}

// update changes a stored report. It changes a copy, so reports handed out
// by Get, which share their checks with the stored one, don't change under
// their reader.
func (t *Tester) update(key string, change func(r *Result)) {
	t.mu.Lock()
	defer t.mu.Unlock()
	old := t.results[key]
	if old == nil || t.running == key {
		return
	}
	r := *old
	r.Checks = slices.Clone(old.Checks)
	for i := range r.Checks {
		r.Checks[i].Screenshots = slices.Clone(r.Checks[i].Screenshots)
	}
	change(&r)
	t.results[key] = &r
	t.table.Put(key, &r)
}

// IssueComment is what the comment on an issue says, in parts, so the
// developer's verdicts on the screenshots can change its AC rows.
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

// Markdown is the comment for the issue, in the team's /test-me format. The
// developer's verdicts on the screenshots of an AC's checks decide its row:
// one rejected screenshot fails it, and all approved pass it.
func (r *Result) Markdown() string {
	c := r.Comment
	if c == nil {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "## UI test on the local stack, %s\n\n%s\n\n", r.Finished.Format("2006-01-02"), strings.TrimSpace(c.Intro))
	b.WriteString("| AC | Result |\n|---|---|\n")
	checked, shots := 0, 0
	for _, ac := range c.ACs {
		result, value, judged, total := r.judge(ac)
		checked += judged
		shots += total
		mark := map[string]string{"pass": "✅", "fail": "❌"}[result]
		if mark == "" {
			mark = "not run:"
		}
		fmt.Fprintf(&b, "| %s %s | %s %s |\n", ac.AC, cell(ac.Title), mark, cell(value))
	}
	if shots > 0 && checked > 0 {
		fmt.Fprintf(&b, "\nScreenshots checked by hand: %d of %d.\n", checked, shots)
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

// judge is an AC's result and value with the developer's verdicts on the
// screenshots of its checks, and how many of those have a verdict.
func (r *Result) judge(ac ACResult) (result, value string, judged, total int) {
	approved, rejected := 0, []string{}
	for _, ch := range r.Checks {
		if ch.AC != ac.AC {
			continue
		}
		for _, sh := range ch.Screenshots {
			total++
			switch sh.Verdict {
			case "approved":
				approved++
			case "rejected":
				rejected = append(rejected, or(sh.Note, "not as expected in the screenshot"))
			}
		}
	}
	result, value = ac.Result, ac.Value
	switch {
	case len(rejected) > 0:
		result, value = "fail", "checked by hand: "+strings.Join(rejected, "; ")
	case total > 0 && approved == total:
		result, value = "pass", value+" (checked by hand)"
	}
	return result, value, approved + len(rejected), total
}

// Passed reports whether the issue is done: every AC passes, with the
// developer's verdicts, and nothing is missing.
func (r *Result) Passed() bool {
	if r.Comment == nil || len(r.Comment.ACs) == 0 || len(r.Comment.Missing) > 0 {
		return false
	}
	return !slices.ContainsFunc(r.Comment.ACs, func(ac ACResult) bool {
		result, _, _, _ := r.judge(ac)
		return result != "pass"
	})
}

var (
	acID = regexp.MustCompile(`AC-\d+(?:\.\d+)*`)
	// A list item that starts with an AC: "- [ ] **AC-1** ..." or, for an
	// example, "- **AC-1.1 ✅ ...**". Groups: the box's content, the AC.
	acItem = regexp.MustCompile(`(?m)^[ \t]*[-*] (?:\[([ xX])\] )?\**(AC-\d+(?:\.\d+)*)`)
)

// TickACs returns an issue's description with the boxes of the ACs that
// passed ticked. An AC passes by its own row in the comment, or when every
// example listed for it has a passing row; a row that didn't pass keeps it open.
// Nothing is ever unticked.
func (r *Result) TickACs(body string) string {
	if r.Comment == nil {
		return body
	}
	passed := map[string]bool{}
	for _, ac := range r.Comment.ACs {
		result, _, _, _ := r.judge(ac)
		for _, id := range acID.FindAllString(ac.AC, -1) {
			before, seen := passed[id]
			passed[id] = result == "pass" && (before || !seen)
		}
	}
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
