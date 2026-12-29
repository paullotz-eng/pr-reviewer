package github

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Issue is an issue to test.
type Issue struct {
	Repo      string // owner/name
	Number    int
	Title     string
	Body      string
	State     string // OPEN or CLOSED
	URL       string
	Assignees []string
	Column    string   // its Status on the project board, "" if not read from one
	Solvers   []string // who wrote its PRs, nil = not looked up, see AddSolvers
}

// Key identifies the issue: "owner/name#12". Issues and PRs share their
// numbers, so it never clashes with a PR's key.
func (i Issue) Key() string { return Key(i.Repo, i.Number) }

// IssueURL is an issue's page on GitHub.
func IssueURL(repo string, n int) string {
	return "https://github.com/" + repo + "/issues/" + strconv.Itoa(n)
}

// ViewIssue returns an issue with its body.
func ViewIssue(ctx context.Context, repo string, n int) (*Issue, error) {
	out, err := gh(ctx, nil, "issue", "view", strconv.Itoa(n), "-R", repo,
		"--json", "title,body,state,url,assignees")
	if err != nil {
		return nil, err
	}
	var r struct {
		Title, Body, State, URL string
		Assignees               []struct{ Login string }
	}
	if err := json.Unmarshal(out, &r); err != nil {
		return nil, err
	}
	is := &Issue{Repo: repo, Number: n, Title: r.Title, Body: r.Body, State: r.State, URL: r.URL}
	for _, a := range r.Assignees {
		is.Assignees = append(is.Assignees, a.Login)
	}
	return is, nil
}

// BoardIssues returns the open issues in some Status columns of a GitHub
// project board, such as "Ready for testing". Reading a board needs the gh token
// to have the read:project scope.
func BoardIssues(ctx context.Context, owner string, project int, columns ...string) ([]Issue, error) {
	out, err := gh(ctx, nil, "project", "item-list", strconv.Itoa(project), "--owner", owner,
		"--query", `is:issue is:open status:"`+strings.Join(columns, `","`)+`"`, "--limit", "300", "--format", "json")
	if err != nil {
		return nil, err
	}
	return parseBoardItems(out, columns)
}

func parseBoardItems(out []byte, columns []string) ([]Issue, error) {
	var r struct {
		Items []struct {
			Status    string   `json:"status"`
			Assignees []string `json:"assignees"`
			Content   struct {
				Type       string `json:"type"`
				Number     int    `json:"number"`
				Title      string `json:"title"`
				URL        string `json:"url"`
				Repository string `json:"repository"` // owner/name
			} `json:"content"`
		} `json:"items"`
	}
	if err := json.Unmarshal(out, &r); err != nil {
		return nil, err
	}
	var issues []Issue
	for _, it := range r.Items {
		// The query already filters; this keeps a filter GitHub ignored from listing the whole board.
		if it.Content.Type != "Issue" || !slices.ContainsFunc(columns, func(c string) bool { return strings.EqualFold(it.Status, c) }) {
			continue
		}
		issues = append(issues, Issue{
			Repo: it.Content.Repository, Number: it.Content.Number, Title: it.Content.Title,
			URL: it.Content.URL, State: "OPEN", Assignees: it.Assignees, Column: it.Status,
		})
	}
	return issues, nil
}

// IssuePR is a pull request that mentions an issue.
type IssuePR struct {
	Number      int    `json:"number"`
	Title       string `json:"title"`
	State       string `json:"state"` // OPEN, MERGED or CLOSED
	BaseRefName string `json:"baseRefName"`
	HeadRefOid  string `json:"headRefOid"`
	URL         string `json:"url"`
	Body        string `json:"body"`
	MergeCommit *struct {
		Oid string `json:"oid"`
	} `json:"mergeCommit"`
}

// MergeSHA is the PR's merge commit, or "".
func (p IssuePR) MergeSHA() string {
	if p.MergeCommit == nil {
		return ""
	}
	return p.MergeCommit.Oid
}

// IssuePRs returns the PRs whose title or description references an issue
// (#n, or a link to it), oldest first.
func IssuePRs(ctx context.Context, repo string, n int) ([]IssuePR, error) {
	// The search also matches PRs that only mention the number elsewhere,
	// such as in a commit: those are dropped.
	out, err := gh(ctx, nil, "pr", "list", "-R", repo, "--search", strconv.Itoa(n), "--state", "all",
		"--limit", "50", "--json", "number,title,body,state,baseRefName,headRefOid,url,mergeCommit")
	if err != nil {
		return nil, err
	}
	var found []IssuePR
	if err := json.Unmarshal(out, &found); err != nil {
		return nil, err
	}
	ref := regexp.MustCompile(fmt.Sprintf(`(#|/issues/)%d\b`, n))
	var prs []IssuePR
	for i := len(found) - 1; i >= 0; i-- {
		if pr := found[i]; ref.MatchString(pr.Title) || ref.MatchString(pr.Body) {
			pr.Body = ""
			prs = append(prs, pr)
		}
	}
	return prs, nil
}

// EditIssueBody replaces an issue's description.
func EditIssueBody(ctx context.Context, repo string, n int, body string) error {
	_, err := gh(ctx, []byte(body), "issue", "edit", strconv.Itoa(n), "-R", repo, "--body-file", "-")
	return err
}

// MoveIssue sets an issue's Status on a project board. It needs the gh token to
// have the project scope: read:project only reads.
func MoveIssue(ctx context.Context, owner string, project int, repo string, n int, column string) error {
	_, err := gh(ctx, nil, "project", "item-edit", strconv.Itoa(project), "--owner", owner,
		"--url", IssueURL(repo, n), "--field", "Status", "--value", column)
	return err
}

// CommentIssue posts a comment on an issue and returns its URL.
func CommentIssue(ctx context.Context, repo string, n int, body string) (string, error) {
	out, err := gh(ctx, []byte(sign(body)), "issue", "comment", strconv.Itoa(n), "-R", repo, "--body-file", "-")
	return strings.TrimSpace(string(out)), err
}
