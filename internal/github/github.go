// Package github talks to GitHub through the gh CLI, so it uses your gh login.
package github

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// PR is an open pull request.
type PR struct {
	Repo      string // owner/name
	Number    int
	Title     string
	Author    string
	CreatedAt time.Time
	UpdatedAt time.Time
	URL       string
	IsDraft   bool
	Reviews   *Reviews // nil = not looked up, see AddReviews
}

// Key identifies the PR in maps and the review store.
func (pr PR) Key() string { return Key(pr.Repo, pr.Number) }

// Key identifies a PR in maps and the review store: "owner/name#12".
func Key(repo string, n int) string { return repo + "#" + strconv.Itoa(n) }

// URL is a PR's page on GitHub.
func URL(repo string, n int) string { return fmt.Sprintf("https://github.com/%s/pull/%d", repo, n) }

// gh runs the gh CLI and returns its output. stdin may be nil. The error is a
// Limited while GitHub's rate limit is reached.
func gh(ctx context.Context, stdin []byte, args ...string) ([]byte, error) {
	api := apiOf(args)
	if at := limitedUntil(api); !at.IsZero() {
		return nil, Limited{at}
	}
	cmd := exec.CommandContext(ctx, "gh", args...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if limited := checkLimit(ctx, api, stderr.String()); limited != nil {
			return nil, limited
		}
		command := strings.Join(args[:min(2, len(args))], " ")
		return nil, fmt.Errorf("gh %s: %v: %s%s", command, err, strings.TrimSpace(stderr.String()), reasons(out))
	}
	return out, nil
}

// reasons reads why GitHub refused a request from its response: gh only
// prints "Unprocessable Entity" for some.
func reasons(out []byte) string {
	var res struct{ Errors []json.RawMessage }
	if json.Unmarshal(out, &res) != nil {
		return ""
	}
	var all []string
	for _, raw := range res.Errors {
		var text string
		var detail struct{ Message, Resource, Field, Code string }
		if json.Unmarshal(raw, &text) != nil && json.Unmarshal(raw, &detail) == nil {
			text = cmp.Or(detail.Message, strings.TrimSpace(detail.Resource+" "+detail.Field+" "+detail.Code))
		}
		if text != "" {
			all = append(all, text)
		}
	}
	if all == nil {
		return ""
	}
	return ": " + strings.Join(all, ", ")
}

// CurrentUser returns your GitHub login.
func CurrentUser(ctx context.Context) (string, error) {
	out, err := gh(ctx, nil, "api", "user", "-q", ".login")
	return strings.TrimSpace(string(out)), err
}

// TeamMembers returns the logins of an "org/team-slug" GitHub team.
func TeamMembers(ctx context.Context, team string) (map[string]bool, error) {
	org, slug, ok := strings.Cut(team, "/")
	if !ok {
		return nil, fmt.Errorf("team must be org/slug, got %q", team)
	}
	out, err := gh(ctx, nil, "api", "--paginate",
		fmt.Sprintf("orgs/%s/teams/%s/members", org, slug), "-q", ".[].login")
	if err != nil {
		return nil, err
	}
	members := map[string]bool{}
	for _, login := range strings.Fields(string(out)) {
		members[login] = true
	}
	return members, nil
}

// RepoFile returns a file's raw content from a repo at a ref.
func RepoFile(ctx context.Context, repo, ref, path string) (string, error) {
	out, err := gh(ctx, nil, "api", "-H", "Accept: application/vnd.github.raw",
		fmt.Sprintf("repos/%s/contents/%s?ref=%s", repo, path, ref))
	return string(out), err
}

// truncate shortens s to at most n bytes, marking the cut with "…".
func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}
