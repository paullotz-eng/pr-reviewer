package github

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// PRDetails is what a review needs to know about a PR.
type PRDetails struct {
	Title       string `json:"title"`
	Body        string `json:"body"`
	BaseRefName string `json:"baseRefName"`
	HeadRefName string `json:"headRefName"`
	HeadRefOid  string `json:"headRefOid"`
	// IsCrossRepository: the PR comes from a fork.
	IsCrossRepository bool `json:"isCrossRepository"`
	Files             []struct {
		Path string `json:"path"`
	} `json:"files"`
	Author struct {
		Login string `json:"login"`
	} `json:"author"`
	ClosingIssuesReferences []struct {
		URL string `json:"url"`
	} `json:"closingIssuesReferences"`
}

// Details returns what a review needs to know about a PR.
func Details(ctx context.Context, repo string, n int) (*PRDetails, error) {
	out, err := gh(ctx, nil, "pr", "view", strconv.Itoa(n), "-R", repo,
		"--json", "title,body,author,baseRefName,headRefName,headRefOid,isCrossRepository,files,closingIssuesReferences")
	if err != nil {
		return nil, err
	}
	var d PRDetails
	return &d, json.Unmarshal(out, &d)
}

// Diff returns a PR's unified diff.
func Diff(ctx context.Context, repo string, n int) (string, error) {
	out, err := gh(ctx, nil, "pr", "diff", strconv.Itoa(n), "-R", repo)
	return string(out), err
}

// HeadSHA returns the commit a PR currently points at.
func HeadSHA(ctx context.Context, repo string, n int) (string, error) {
	out, err := gh(ctx, nil, "pr", "view", strconv.Itoa(n), "-R", repo,
		"--json", "headRefOid", "-q", ".headRefOid")
	return strings.TrimSpace(string(out)), err
}

// LinkedIssues returns the title and body of the issues the PR closes (at most
// 3), so the reviewer can check the PR against their acceptance criteria.
func LinkedIssues(ctx context.Context, d *PRDetails) string {
	const maxIssues = 3
	var b strings.Builder
	for i, ref := range d.ClosingIssuesReferences {
		if i == maxIssues {
			break
		}
		out, err := gh(ctx, nil, "issue", "view", ref.URL, "--json", "title,body")
		if err != nil {
			fmt.Fprintf(&b, "- %s (could not load)\n", ref.URL)
			continue
		}
		var issue struct{ Title, Body string }
		json.Unmarshal(out, &issue)
		body := truncate(strings.TrimSpace(issue.Body), 4000)
		fmt.Fprintf(&b, "### %s\n%s\n\n%s\n\n", issue.Title, ref.URL, body)
	}
	return b.String()
}

// Discussion returns the existing comments and reviews on a PR as a compact
// list, so the reviewer doesn't repeat what others already said.
func Discussion(ctx context.Context, repo string, n int) (string, error) {
	var b strings.Builder
	add := func(who, where, body string) {
		body = strings.TrimSpace(body)
		if body == "" || b.Len() > 15_000 {
			return
		}
		oneLine := strings.ReplaceAll(body, "\n", " ")
		fmt.Fprintf(&b, "- @%s%s: %s\n", who, where, truncate(oneLine, 400))
	}

	out, err := gh(ctx, nil, "pr", "view", strconv.Itoa(n), "-R", repo, "--json", "comments,reviews")
	if err != nil {
		return "", err
	}
	var conversation struct {
		Comments []struct {
			Author struct{ Login string }
			Body   string
		}
		Reviews []struct {
			Author struct{ Login string }
			State  string
			Body   string
		}
	}
	if err := json.Unmarshal(out, &conversation); err != nil {
		return "", err
	}
	for _, r := range conversation.Reviews {
		add(r.Author.Login, " ("+strings.ToLower(r.State)+")", r.Body)
	}
	for _, c := range conversation.Comments {
		add(c.Author.Login, "", c.Body)
	}

	out, err = gh(ctx, nil, "api", "--paginate", fmt.Sprintf("repos/%s/pulls/%d/comments", repo, n))
	if err != nil {
		return "", err
	}
	var inline []struct {
		User         struct{ Login string }
		Path         string
		OriginalLine int `json:"original_line"`
		Body         string
	}
	if err := json.Unmarshal(out, &inline); err != nil {
		return "", err
	}
	for _, c := range inline {
		add(c.User.Login, fmt.Sprintf(" on %s:%d", c.Path, c.OriginalLine), c.Body)
	}
	return b.String(), nil
}

// View returns one PR and whether it is still open (not merged or closed).
func View(ctx context.Context, repo string, n int) (PR, bool, error) {
	out, err := gh(ctx, nil, "pr", "view", strconv.Itoa(n), "-R", repo,
		"--json", "title,author,state,isDraft,createdAt,updatedAt,url")
	if err != nil {
		return PR{}, false, err
	}
	var r struct {
		Title     string    `json:"title"`
		State     string    `json:"state"`
		IsDraft   bool      `json:"isDraft"`
		CreatedAt time.Time `json:"createdAt"`
		UpdatedAt time.Time `json:"updatedAt"`
		URL       string    `json:"url"`
		Author    struct{ Login string }
	}
	if err := json.Unmarshal(out, &r); err != nil {
		return PR{}, false, err
	}
	return PR{
		Repo: repo, Number: n, Title: r.Title, Author: r.Author.Login,
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, URL: r.URL, IsDraft: r.IsDraft,
	}, r.State == "OPEN", nil
}
