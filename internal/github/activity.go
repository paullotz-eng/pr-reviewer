package github

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Activity is one thing you did on GitHub, read from your events.
type Activity struct {
	Time   time.Time `json:"time"`
	Repo   string    `json:"repo"`
	Number int       `json:"number,omitempty"` // PR or issue; 0 for a branch
	IsPR   bool      `json:"isPr,omitempty"`
	Title  string    `json:"title,omitempty"` // events carry it for issues only
	Branch string    `json:"branch,omitempty"`
	Action string    `json:"action"`           // opened, merged, pushed, approved, commented, ...
	Detail string    `json:"detail,omitempty"` // a comment's first line
	URL    string    `json:"url,omitempty"`
}

// The events API returns at most 300 events, of the last 90 days, 100 per page.
const (
	eventsPerPage = 100
	eventsPages   = 3
)

// MyEvents returns what login did since a time, newest first. complete is
// false when older events within the range were beyond the API's 300-event cap.
func MyEvents(ctx context.Context, login string, since time.Time) (acts []Activity, complete bool, err error) {
	for page := 1; page <= eventsPages; page++ {
		out, err := gh(ctx, nil, "api",
			fmt.Sprintf("users/%s/events?per_page=%d&page=%d", login, eventsPerPage, page))
		if err != nil {
			return nil, false, err
		}
		found, n, oldest, err := parseEvents(out)
		if err != nil {
			return nil, false, err
		}
		for _, a := range found {
			if !a.Time.Before(since) {
				acts = append(acts, a)
			}
		}
		if n < eventsPerPage || oldest.Before(since) {
			return acts, true, nil
		}
	}
	return acts, false, nil
}

// parseEvents turns one page of the events API into activities. It also
// returns how many events the page had and the oldest one's time, for paging.
// Events like labelling or assigning are left out.
func parseEvents(b []byte) (acts []Activity, n int, oldest time.Time, err error) {
	var events []struct {
		Type      string    `json:"type"`
		CreatedAt time.Time `json:"created_at"`
		Repo      struct{ Name string }
		Payload   struct {
			Action      string `json:"action"`
			Ref         string `json:"ref"`
			RefType     string `json:"ref_type"`
			Number      int    `json:"number"`
			PullRequest struct {
				Number int  `json:"number"`
				Merged bool `json:"merged"`
			} `json:"pull_request"`
			Review struct {
				State   string `json:"state"`
				HTMLURL string `json:"html_url"`
			} `json:"review"`
			Issue struct {
				Number      int       `json:"number"`
				Title       string    `json:"title"`
				HTMLURL     string    `json:"html_url"`
				PullRequest *struct{} `json:"pull_request"` // set on a PR's conversation
			} `json:"issue"`
			Comment struct {
				Body    string `json:"body"`
				HTMLURL string `json:"html_url"`
			} `json:"comment"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(b, &events); err != nil {
		return nil, 0, time.Time{}, fmt.Errorf("parse events: %v", err)
	}

	for _, e := range events {
		if oldest.IsZero() || e.CreatedAt.Before(oldest) {
			oldest = e.CreatedAt
		}
		p := e.Payload
		a := Activity{Time: e.CreatedAt, Repo: e.Repo.Name}
		pr := func(n int) {
			a.Number, a.IsPR, a.URL = n, true, URL(a.Repo, n)
		}
		switch e.Type {
		case "PushEvent":
			a.Branch = strings.TrimPrefix(p.Ref, "refs/heads/")
			a.Action, a.URL = "pushed", fmt.Sprintf("https://github.com/%s/tree/%s", a.Repo, a.Branch)
		case "CreateEvent":
			if p.RefType != "branch" {
				continue
			}
			a.Branch, a.Action = p.Ref, "created branch"
		case "PullRequestEvent":
			pr(p.PullRequest.Number)
			switch {
			case p.Action == "merged", p.Action == "closed" && p.PullRequest.Merged:
				a.Action = "merged"
			case p.Action == "opened", p.Action == "closed", p.Action == "reopened":
				a.Action = p.Action
			case p.Action == "ready_for_review":
				a.Action = "marked ready for review"
			default:
				continue
			}
		case "PullRequestReviewEvent":
			if p.Action != "created" {
				continue
			}
			pr(p.PullRequest.Number)
			a.Action = map[string]string{
				"approved":          "approved",
				"changes_requested": "requested changes",
			}[p.Review.State]
			if a.Action == "" {
				a.Action = "reviewed"
			}
			a.URL = p.Review.HTMLURL
		case "PullRequestReviewCommentEvent":
			pr(p.PullRequest.Number)
			a.Action, a.Detail, a.URL = "commented", firstLine(p.Comment.Body), p.Comment.HTMLURL
		case "IssueCommentEvent":
			a.Number, a.Title, a.IsPR = p.Issue.Number, p.Issue.Title, p.Issue.PullRequest != nil
			a.Action, a.Detail, a.URL = "commented", firstLine(p.Comment.Body), p.Comment.HTMLURL
		case "IssuesEvent":
			if p.Action != "opened" && p.Action != "closed" && p.Action != "reopened" {
				continue
			}
			a.Number, a.Title, a.Action, a.URL = p.Issue.Number, p.Issue.Title, p.Action, p.Issue.HTMLURL
		default:
			continue
		}
		acts = append(acts, a)
	}
	return acts, len(events), oldest, nil
}

// badgeRe matches a markdown image, optionally linked: [![alt](img)](link).
var badgeRe = regexp.MustCompile(`\[?!\[([^\]]*)\]\([^)]*\)(?:\]\([^)]*\))?`)

// firstLine returns the gist of a comment: its first non-empty line, shortened.
// A Conventional Comments badge becomes its alt text, and the subject on the
// next line is added to it.
func firstLine(body string) string {
	var parts []string
	for _, line := range strings.Split(body, "\n") {
		text := strings.TrimSpace(strings.TrimLeft(badgeRe.ReplaceAllString(line, "$1"), "#> "))
		if text == "" {
			continue
		}
		parts = append(parts, text)
		onlyBadge := strings.TrimSpace(badgeRe.ReplaceAllString(line, "")) == ""
		if !onlyBadge || len(parts) == 2 {
			break
		}
	}
	return truncate(strings.Join(parts, ": "), 140)
}

// MyRecentPRs returns the PRs you authored, and those you reviewed, that were
// updated since a time, within repo or else org.
func MyRecentPRs(ctx context.Context, repo, org, me string, since time.Time) (authored, reviewed []MyPR, err error) {
	q := " updated:>=" + since.UTC().Format("2006-01-02T15:04:05Z") + " sort:updated-desc" + scope(repo, org)
	authored, err = searchMyPRs(ctx, "is:pr author:@me"+q, me)
	if err != nil {
		return nil, nil, err
	}
	reviewed, err = searchMyPRs(ctx, "is:pr reviewed-by:@me"+q, me)
	return authored, reviewed, err
}

// Item is what Lookup finds out about a PR or an issue.
type Item struct {
	IsPR    bool
	Title   string
	URL     string
	State   string // OPEN, CLOSED or MERGED
	IsDraft bool
	Author  string
	HeadRef string // PRs only
}

// Lookup returns the PRs and issues for keys ("owner/name#12"), by key. Keys
// that can't be found are left out.
func Lookup(ctx context.Context, keys []string) (map[string]Item, error) {
	const perQuery = 40
	items := map[string]Item{}
	for len(keys) > 0 {
		chunk := keys[:min(perQuery, len(keys))]
		keys = keys[len(chunk):]

		var params, fields []string
		vars := map[string]any{}
		for i, key := range chunk {
			repo, num, _ := strings.Cut(key, "#")
			owner, name, _ := strings.Cut(repo, "/")
			n, _ := strconv.Atoi(num)
			vars[fmt.Sprint("o", i)], vars[fmt.Sprint("r", i)], vars[fmt.Sprint("n", i)] = owner, name, n
			params = append(params, fmt.Sprintf("$o%d: String!, $r%d: String!, $n%d: Int!", i, i, i))
			fields = append(fields, fmt.Sprintf("i%d: repository(owner: $o%d, name: $r%d) { issueOrPullRequest(number: $n%d) { ...item } }", i, i, i, i))
		}
		query := "query(" + strings.Join(params, ", ") + ") {\n" + strings.Join(fields, "\n") + "\n}\n" +
			`fragment item on IssueOrPullRequest {
  __typename
  ... on PullRequest { title url state isDraft headRefName author { login } }
  ... on Issue { title url state author { login } }
}`
		var data map[string]*struct {
			IssueOrPullRequest *struct {
				Typename    string `json:"__typename"`
				Title       string
				URL         string
				State       string
				IsDraft     bool
				HeadRefName string
				Author      struct{ Login string }
			}
		}
		if err := graphql(ctx, query, vars, &data); err != nil {
			return nil, err
		}
		for i, key := range chunk {
			r := data[fmt.Sprint("i", i)]
			if r == nil || r.IssueOrPullRequest == nil {
				continue
			}
			it := r.IssueOrPullRequest
			items[key] = Item{
				IsPR:    it.Typename == "PullRequest",
				Title:   it.Title,
				URL:     it.URL,
				State:   it.State,
				IsDraft: it.IsDraft,
				Author:  it.Author.Login,
				HeadRef: it.HeadRefName,
			}
		}
	}
	return items, nil
}

// InScope reports whether a repo is within repo, or else org (both empty = any).
func InScope(name, repo, org string) bool {
	switch {
	case repo != "":
		return strings.EqualFold(name, repo)
	case org != "":
		return strings.HasPrefix(strings.ToLower(name), strings.ToLower(org)+"/")
	}
	return true
}
