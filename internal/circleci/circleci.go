// Package circleci reads why a CircleCI workflow failed, and runs its failed
// jobs again.
package circleci

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// ErrNoToken is returned when no API token is set up.
var ErrNoToken = errors.New("CircleCI's logs need an API token: create one at app.circleci.com/settings/user/tokens and put it in ~/.config/pr-reviewer/circleci-token")

// Client talks to CircleCI.
type Client struct {
	Token string
	Host  string // "" = https://circleci.com; tests set it
}

// Token finds an API token: $CIRCLE_TOKEN, else the one in file, else the one
// of the circleci CLI. "" = none.
func Token(file string) string {
	if t := os.Getenv("CIRCLE_TOKEN"); t != "" {
		return t
	}
	if b, err := os.ReadFile(file); err == nil {
		return strings.TrimSpace(string(b))
	}
	home, _ := os.UserHomeDir()
	b, _ := os.ReadFile(filepath.Join(home, ".circleci", "cli.yml"))
	if m := regexp.MustCompile(`(?m)^token:\s*["']?([^\s"']+)`).FindSubmatch(b); m != nil {
		return string(m[1])
	}
	return ""
}

var workflowURL = regexp.MustCompile(`^https://(?:app\.)?circleci\.com/.*?workflows?/([0-9a-f]{8}-[0-9a-f-]{27})`)

// Workflow returns the workflow a check's URL points at, or "".
func Workflow(url string) string {
	if m := workflowURL.FindStringSubmatch(url); m != nil {
		return m[1]
	}
	return ""
}

// Job is a failed job.
type Job struct {
	Name string
	Log  string // its failed tests and the output of its failed steps
}

// action is a step of a job, on one of its machines.
type action struct {
	Name      string `json:"name"`
	Status    string `json:"status"`
	Failed    *bool  `json:"failed"` // null for a step that timed out
	OutputURL string `json:"output_url"`
}

func (a action) broke() bool {
	return a.Failed != nil && *a.Failed || slices.Contains([]string{"failed", "timedout", "infrastructure_fail"}, a.Status)
}

// maxStep caps the log of one step: the end says why it failed.
const maxStep = 40_000

// Failed returns the failed jobs of a workflow.
func (c *Client) Failed(ctx context.Context, workflow string) ([]Job, error) {
	var jobs struct {
		Items []struct {
			Name        string `json:"name"`
			Status      string `json:"status"`
			Number      int    `json:"job_number"`
			ProjectSlug string `json:"project_slug"` // like gh/acme/shop
		} `json:"items"`
	}
	if err := c.call(ctx, "GET", "/api/v2/workflow/"+workflow+"/job", nil, &jobs); err != nil {
		return nil, err
	}
	var failed []Job
	for _, j := range jobs.Items {
		if j.Status != "failed" && j.Status != "timedout" && j.Status != "infrastructure_fail" || j.Number == 0 {
			continue
		}
		var b strings.Builder
		var tests struct {
			Items []struct{ Name, File, Message, Result string } `json:"items"`
		}
		if c.call(ctx, "GET", fmt.Sprintf("/api/v2/project/%s/%d/tests", j.ProjectSlug, j.Number), nil, &tests) == nil {
			for _, t := range tests.Items {
				if t.Result == "failure" || t.Result == "error" {
					fmt.Fprintf(&b, "Failed test: %s (%s)\n%s\n\n", t.Name, t.File, tail(t.Message, 4000))
				}
			}
		}
		// Only the old API has the output of the steps.
		var job struct {
			Steps []struct {
				Actions []action `json:"actions"`
			} `json:"steps"`
		}
		slug := strings.Replace(j.ProjectSlug, "gh/", "github/", 1)
		if err := c.call(ctx, "GET", fmt.Sprintf("/api/v1.1/project/%s/%d", slug, j.Number), nil, &job); err != nil {
			return nil, err
		}
		var bad, all []action
		for _, s := range job.Steps {
			for _, a := range s.Actions {
				all = append(all, a)
				if a.broke() {
					bad = append(bad, a)
				}
			}
		}
		if bad == nil && len(all) > 0 { // it ended somewhere: show where
			bad = all[len(all)-1:]
		}
		for _, a := range bad {
			out, err := c.output(ctx, a.OutputURL)
			if err != nil {
				out = "(no output: " + err.Error() + ")"
			}
			fmt.Fprintf(&b, "Step %q ended as %s:\n%s\n\n", a.Name, a.Status, tail(out, maxStep))
		}
		failed = append(failed, Job{j.Name, b.String()})
	}
	return failed, nil
}

// Rerun runs the failed jobs of a workflow again.
func (c *Client) Rerun(ctx context.Context, workflow string) error {
	return c.call(ctx, "POST", "/api/v2/workflow/"+workflow+"/rerun", map[string]any{"from_failed": true}, nil)
}

func (c *Client) call(ctx context.Context, method, path string, body, out any) error {
	if c == nil || c.Token == "" {
		return ErrNoToken
	}
	host := c.Host
	if host == "" {
		host = "https://circleci.com"
	}
	var payload io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		payload = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, host+path, payload)
	if err != nil {
		return err
	}
	req.Header.Set("Circle-Token", c.Token)
	req.Header.Set("Content-Type", "application/json")
	b, err := do(req)
	if err != nil || out == nil {
		return err
	}
	return json.Unmarshal(b, out)
}

// output downloads a step's output. The address is on a storage host and
// signed: the token isn't sent there.
func (c *Client) output(ctx context.Context, url string) (string, error) {
	if url == "" {
		return "", errors.New("none")
	}
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return "", err
	}
	b, err := do(req)
	if err != nil {
		return "", err
	}
	var parts []struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(b, &parts); err != nil {
		return "", err
	}
	var s strings.Builder
	for _, p := range parts {
		s.WriteString(p.Message)
	}
	return s.String(), nil
}

var client = &http.Client{Timeout: 30 * time.Second}

func do(req *http.Request) ([]byte, error) {
	res, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("circleci: %w", err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 50<<20))
	switch {
	case err != nil:
		return nil, fmt.Errorf("circleci: %w", err)
	case res.StatusCode == http.StatusUnauthorized:
		return nil, errors.New("circleci: the API token isn't accepted, create a new one")
	case res.StatusCode >= 300:
		return nil, fmt.Errorf("circleci: %s %s", res.Status, tail(string(b), 200))
	}
	return b, nil
}

// tail returns the last n bytes of s, marking the cut.
func tail(s string, n int) string {
	if len(s) > n {
		return "…" + s[len(s)-n:]
	}
	return s
}
