// Package uitest has Claude test a pull request in a real browser, through the
// Playwright MCP, against a local stack that already runs the PR's code.
package uitest

import (
	"context"
	"crypto/tls"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"pr-reviewer/internal/claude"
	"pr-reviewer/internal/github"
)

// Check is one thing tested in the UI.
type Check struct {
	Check    string `json:"check"`
	Expected string `json:"expected"`
	Observed string `json:"observed"`
	Result   string `json:"result"` // pass | fail | not_run
	Details  string `json:"details"`

	// Screenshots of what the PR changed: file names in Result.Output.
	Screenshots []string `json:"screenshots"`
}

// Result is the report of one UI test run.
type Result struct {
	Summary      string   `json:"summary"`
	Checks       []Check  `json:"checks"`
	TestSteps    []string `json:"testSteps"`
	Cleanup      string   `json:"cleanup"`
	Observations string   `json:"observations"`

	Error    string    `json:"error,omitempty"` // the run failed before Claude reported
	HeadSHA  string    `json:"headSha"`
	Started  time.Time `json:"started"`
	Finished time.Time `json:"finished"`
	Output   string    `json:"output"` // where screenshots go
}

// Screenshot returns the path of one of the report's screenshots, or "" if
// name isn't one.
func (r *Result) Screenshot(name string) string {
	for _, c := range r.Checks {
		if slices.Contains(c.Screenshots, name) {
			return filepath.Join(r.Output, filepath.Base(name))
		}
	}
	return ""
}

// Options configure the tester.
type Options struct {
	Claude *claude.Client
	URL    string // the local stack, e.g. https://app-dev.example.local
	Dir    string // the checkout the local stack runs from
	Notes  string // file describing the environment: login, venue, seed data ("" = none)
}

// Tester runs one UI test at a time (there is one stack and one browser) and
// keeps the last report per PR on disk.
type Tester struct {
	opts Options
	repo string // owner/name of Dir's origin: only its PRs can be tested
	ctx  context.Context
	path string // results file

	mu      sync.Mutex
	running string             // github.Key of the running test ("" = none)
	started time.Time          // when it started
	cancel  context.CancelFunc // stops the running test
	done    chan struct{}      // closed when the running test ends
	results map[string]*Result // by github.Key
}

// New returns a tester that keeps reports in the file at path. Cancelling ctx
// stops a running test.
func New(ctx context.Context, opts Options, path string) (*Tester, error) {
	out, err := exec.Command("git", "-C", opts.Dir, "remote", "get-url", "origin").Output()
	if err != nil {
		return nil, fmt.Errorf("ui-test-dir %s: no git origin: %v", opts.Dir, err)
	}
	t := &Tester{opts: opts, repo: repoOf(string(out)), ctx: ctx, path: path, results: map[string]*Result{}}
	if b, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(b, &t.results); err != nil {
			log.Printf("ignoring corrupt %s: %v", path, err)
		}
	}
	return t, nil
}

// repoOf returns owner/name from a git remote URL (ssh or https).
func repoOf(remote string) string {
	u := strings.TrimSuffix(strings.TrimSpace(remote), ".git")
	u = strings.ReplaceAll(u, ":", "/")
	parts := strings.Split(u, "/")
	if len(parts) < 2 {
		return ""
	}
	return parts[len(parts)-2] + "/" + parts[len(parts)-1]
}

// Supports reports whether PRs of repo can be tested on the local stack.
func (t *Tester) Supports(repo string) bool {
	return t != nil && strings.EqualFold(repo, t.repo)
}

// URL is the local stack's address.
func (t *Tester) URL() string { return t.opts.URL }

// Dir is the checkout the local stack runs from.
func (t *Tester) Dir() string { return t.opts.Dir }

// Get returns a PR's last report (or nil), whether it is being tested now, and
// which PR is being tested ("" = none).
func (t *Tester) Get(key string) (res *Result, running bool, busy string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if r := t.results[key]; r != nil {
		c := *r
		res = &c
	}
	return res, t.running == key, t.running
}

// Started returns when the running test started.
func (t *Tester) Started() time.Time {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.started
}

// Start checks that the local stack runs the PR's code, then tests it in the
// background. The error says what to do before trying again.
func (t *Tester) Start(ctx context.Context, repo string, n int) error {
	key := github.Key(repo, n)
	if !t.Supports(repo) {
		return fmt.Errorf("the local stack runs %s, not %s", t.repo, repo)
	}
	t.mu.Lock()
	busy := t.running
	t.mu.Unlock()
	if busy != "" {
		return fmt.Errorf("%s is being tested, wait for it or stop it", busy)
	}

	sha, err := github.HeadSHA(ctx, repo, n)
	if err != nil {
		return err
	}
	if exec.CommandContext(ctx, "git", "-C", t.opts.Dir, "merge-base", "--is-ancestor", sha, "HEAD").Run() != nil {
		return fmt.Errorf("%s doesn't contain the PR's head commit %.7s. Run `gh pr checkout %d` there, let the stack rebuild, then try again", t.opts.Dir, sha, n)
	}
	if err := ping(ctx, t.opts.URL); err != nil {
		return fmt.Errorf("the local stack doesn't answer at %s. Start it, then try again (%v)", t.opts.URL, err)
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	if t.running != "" {
		return fmt.Errorf("%s is being tested, wait for it or stop it", t.running)
	}
	runCtx, cancel := context.WithTimeout(t.ctx, 45*time.Minute)
	t.running, t.cancel, t.done, t.started = key, cancel, make(chan struct{}), time.Now()
	go t.run(runCtx, repo, n, sha)
	return nil
}

// Stop stops the test of a PR, if it is running.
func (t *Tester) Stop(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.running == key {
		t.cancel()
	}
}

// Wait blocks until no test is running, or the timeout passes.
func (t *Tester) Wait(timeout time.Duration) {
	if t == nil {
		return
	}
	t.mu.Lock()
	done := t.done
	t.mu.Unlock()
	if done == nil {
		return
	}
	select {
	case <-done:
	case <-time.After(timeout):
	}
}

func (t *Tester) run(ctx context.Context, repo string, n int, sha string) {
	key := github.Key(repo, n)
	log.Printf("UI testing %s on %s ...", key, t.opts.URL)
	res := &Result{HeadSHA: sha, Started: time.Now()}
	res.Output = filepath.Join(filepath.Dir(t.path), "ui-tests", strings.ReplaceAll(key, "/", "-"))

	err := t.test(ctx, repo, n, res)
	if errors.Is(ctx.Err(), context.Canceled) {
		err = errors.New("stopped")
	}
	if err != nil {
		res.Error = err.Error()
	}
	res.Finished = time.Now()
	log.Printf("UI tested %s in %s: %s", key, res.Finished.Sub(res.Started).Round(time.Second), or(res.Error, res.Summary))

	t.mu.Lock()
	defer t.mu.Unlock()
	t.results[key] = res
	t.save()
	t.cancel()
	close(t.done)
	t.running, t.cancel = "", nil
}

// test has Claude run the test; it fills in res.
func (t *Tester) test(ctx context.Context, repo string, n int, res *Result) error {
	os.RemoveAll(res.Output) // the last run's screenshots
	if err := os.MkdirAll(res.Output, 0o700); err != nil {
		return err
	}
	pr, err := github.Details(ctx, repo, n)
	if err != nil {
		return err
	}
	notes := ""
	if t.opts.Notes != "" {
		b, err := os.ReadFile(t.opts.Notes)
		if err != nil {
			return err
		}
		notes = string(b)
	}

	// Claude and the MCP server run in the output dir, outside the checkout:
	// npx there could fail the repo's Node version check, and screenshots land
	// next to the report. Claude reads the checkout through --add-dir.
	mcp, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{
		"playwright": map[string]any{
			"command": "npx",
			// Playwright's own Chromium ("Google Chrome for Testing"), not your Chrome,
			// so a window manager can keep it apart from your browser.
			"args": []string{"-y", "@playwright/mcp@latest", "--browser", "chromium", "--isolated", "--ignore-https-errors", "--output-dir", res.Output},
		},
	}})
	out, err := t.opts.Claude.Run(ctx, claude.Request{
		System:     systemPrompt,
		Prompt:     t.prompt(ctx, repo, n, pr, notes),
		Schema:     schema,
		Dir:        res.Output,
		ReadFiles:  true,
		AddDirs:    []string{t.opts.Dir},
		MCPConfig:  string(mcp),
		AllowTools: []string{"mcp__playwright"},
	})
	if err != nil {
		return err
	}
	if err := json.Unmarshal(out, res); err != nil {
		return err
	}
	keepScreenshots(res)
	return nil
}

// keepScreenshots turns the screenshot paths Claude reported into file names
// in res.Output, dropping any that aren't there.
func keepScreenshots(res *Result) {
	for i := range res.Checks {
		var kept []string
		for _, path := range res.Checks[i].Screenshots {
			name := filepath.Base(path)
			if fi, err := os.Stat(filepath.Join(res.Output, name)); err == nil && fi.Mode().IsRegular() {
				kept = append(kept, name)
			}
		}
		res.Checks[i].Screenshots = kept
	}
}

func (t *Tester) prompt(ctx context.Context, repo string, n int, pr *github.PRDetails, notes string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Test PR %s#%d by @%s: %q\n", repo, n, pr.Author.Login, pr.Title)
	fmt.Fprintf(&b, "Head commit: %s (branch %s, into %s)\n\n", pr.HeadRefOid, pr.HeadRefName, pr.BaseRefName)
	fmt.Fprintf(&b, "Local stack: %s\nCheckout it runs from (read the code here): %s\n\n", t.opts.URL, t.opts.Dir)
	if notes != "" {
		fmt.Fprintf(&b, "Environment notes:\n<notes>\n%s\n</notes>\n\n", notes)
	}
	fmt.Fprintf(&b, "Description:\n<description>\n%s\n</description>\n\n", pr.Body)
	if issues := github.LinkedIssues(ctx, pr); issues != "" {
		fmt.Fprintf(&b, "Linked issues this PR closes. Take the checks from their acceptance criteria:\n<issues>\n%s</issues>\n\n", issues)
	}
	b.WriteString("Changed files:\n")
	for _, f := range pr.Files {
		fmt.Fprintf(&b, "- %s\n", f.Path)
	}
	return b.String()
}

// save writes the reports to disk. The caller holds t.mu.
func (t *Tester) save() {
	b, _ := json.Marshal(t.results)
	err := os.MkdirAll(filepath.Dir(t.path), 0o700)
	if err == nil {
		err = os.WriteFile(t.path, b, 0o600)
	}
	if err != nil {
		log.Printf("saving UI tests: %v", err)
	}
}

// ping checks that the local stack answers. It usually has a self-signed
// certificate, and any HTTP response counts.
func ping(ctx context.Context, url string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

func or(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}

// systemPrompt is the tester's instructions; edit prompt.md and rebuild.
//
//go:embed prompt.md
var systemPrompt string

const schema = `{
  "type": "object",
  "required": ["summary", "checks", "testSteps", "cleanup", "observations"],
  "properties": {
    "summary": {"type": "string"},
    "checks": {"type": "array", "items": {
      "type": "object",
      "required": ["check", "expected", "observed", "result", "details", "screenshots"],
      "properties": {
        "check": {"type": "string"},
        "expected": {"type": "string"},
        "observed": {"type": "string"},
        "result": {"type": "string", "enum": ["pass", "fail", "not_run"]},
        "details": {"type": "string"},
        "screenshots": {"type": "array", "items": {"type": "string"}}
      }
    }},
    "testSteps": {"type": "array", "items": {"type": "string"}},
    "cleanup": {"type": "string"},
    "observations": {"type": "string"}
  }
}`
