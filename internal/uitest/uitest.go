// Package uitest has the agent test a pull request, or an issue with the PRs
// that build it, in a real browser, through the Playwright MCP, against a
// local stack that already runs their code.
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
	"syscall"
	"time"

	"pr-reviewer/internal/agent"
	"pr-reviewer/internal/db"
	"pr-reviewer/internal/github"
)

// Check is one thing tested in the UI.
type Check struct {
	Check    string `json:"check"`
	Expected string `json:"expected"`
	Observed string `json:"observed"`
	Result   string `json:"result"` // pass | fail | not_run
	Details  string `json:"details"`
	AC       string `json:"ac,omitempty"` // issue tests: the AC-n.m it checks, or "design"

	// Screenshots of what the PR changed, in Result.Output.
	Screenshots []Shot `json:"screenshots"`
}

// Shot is a screenshot of a check.
type Shot struct {
	File   string `json:"file"`             // file name in Result.Output
	Verify string `json:"verify,omitempty"` // issue tests: what it shows if the check holds
}

// UnmarshalJSON also reads a bare path: PR tests, and reports stored before
// shots had a text, give one.
func (s *Shot) UnmarshalJSON(b []byte) error {
	var path string
	if json.Unmarshal(b, &path) == nil {
		*s = Shot{File: path}
		return nil
	}
	type shot Shot
	return json.Unmarshal(b, (*shot)(s))
}

// Result is the report of one UI test run.
type Result struct {
	Summary      string   `json:"summary"`
	Checks       []Check  `json:"checks"`
	TestSteps    []string `json:"testSteps"`
	Cleanup      string   `json:"cleanup"`
	Observations string   `json:"observations"`

	// Issue tests: the comment for the issue, rendered in the team's format
	// (see Markdown), and once posted, its text and URL.
	Comment    *IssueComment `json:"comment,omitempty"`
	Posted     string        `json:"posted,omitempty"`
	CommentURL string        `json:"commentUrl,omitempty"`

	Stashed bool `json:"stashed,omitempty"` // uncommitted changes went into a git stash before the test

	Title    string    `json:"title,omitempty"` // of the PR or issue
	Error    string    `json:"error,omitempty"` // the run failed before the agent reported
	HeadSHA  string    `json:"headSha"`         // the PR's head, or for an issue the checkout's HEAD
	Started  time.Time `json:"started"`
	Finished time.Time `json:"finished"`
	Output   string    `json:"output"` // where screenshots go
}

// Screenshot returns the path of one of the report's screenshots, or "" if
// name isn't one.
func (r *Result) Screenshot(name string) string {
	for _, c := range r.Checks {
		if slices.ContainsFunc(c.Screenshots, func(s Shot) bool { return s.File == name }) {
			return filepath.Join(r.Output, filepath.Base(name))
		}
	}
	return ""
}

// Options configure the tester.
type Options struct {
	Agent agent.Agent
	URL   string // the local stack, e.g. https://app-dev.example.local
	Dir   string // the checkout the local stack runs from
	Notes string // file describing the environment: login, venue, seed data ("" = none)

	// Team repo with openspec/ and the team's UI testing skills: issue tests
	// read the issue's OpenSpec change and the skills' references there ("" = none).
	Team string
}

// Tester runs one UI test at a time (there is one stack and one browser) and
// keeps the last report per PR or issue in the database.
type Tester struct {
	opts  Options
	repo  string // owner/name of Dir's origin: only its PRs can be tested
	ctx   context.Context
	table *db.Table[Result]
	shots string // directory with a folder of screenshots per PR

	mu      sync.Mutex
	running string             // github.Key of the PR or issue being tested ("" = none)
	started time.Time          // when it started
	phase   string             // what it does now
	cancel  context.CancelFunc // stops the running test
	done    chan struct{}      // closed when the running test ends
	lock    *os.File           // held while a test runs, see lockStack
}

// New returns a tester that keeps reports in d, and their screenshots in
// folders under shots. Cancelling ctx stops a running test.
func New(ctx context.Context, opts Options, d *db.DB, shots string) (*Tester, error) {
	out, err := exec.Command("git", "-C", opts.Dir, "remote", "get-url", "origin").Output()
	if err != nil {
		return nil, fmt.Errorf("ui-test-dir %s: no git origin: %v", opts.Dir, err)
	}
	table := db.NewTable[Result](d, "uitests")
	return &Tester{opts: opts, repo: repoOf(string(out)), ctx: ctx, table: table, shots: shots}, nil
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

// Dir is the checkout the local stack runs from ("" when UI tests are off).
func (t *Tester) Dir() string {
	if t == nil {
		return ""
	}
	return t.opts.Dir
}

// Get returns a PR's last report (or nil), whether it is being tested now, and
// which PR is being tested ("" = none).
func (t *Tester) Get(key string) (res *Result, running bool, busy string) {
	busy = t.state().Key
	running = busy == key
	// From the database every time: the app may be open in two windows.
	return t.table.Get(key), running, busy
}

// Running returns the key of the PR or issue being tested ("" = none), here or
// in another process.
func (t *Tester) Running() string {
	if t == nil {
		return ""
	}
	return t.state().Key
}

// RunsHere reports whether this process runs a test, so quitting would stop it.
func (t *Tester) RunsHere() bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.running != ""
}

// Repo is the owner/name whose PRs and issues can be tested.
func (t *Tester) Repo() string {
	if t == nil {
		return ""
	}
	return t.repo
}

// lockStack makes sure one test uses the local stack at a time, also when the
// app is open in two windows: it holds a lock on a file, which the
// system releases if the app dies. It returns nil if a test runs elsewhere.
func (t *Tester) lockStack() (*os.File, error) {
	if err := os.MkdirAll(t.shots, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(t.shots, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, errors.New("a test runs in another pr-reviewer window or command, wait for it or stop it")
	}
	return f, nil
}

// Started returns when the running test started.
func (t *Tester) Started() time.Time { return t.state().Started }

// Phase is what the running test does now.
func (t *Tester) Phase() string { return t.state().Phase }

func (t *Tester) setPhase(phase string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.phase = phase
	if t.running != "" {
		t.share()
	}
}

// Start tests a PR in the background. If the checkout doesn't have its code,
// that is checked out first. The error says what to do before trying again.
func (t *Tester) Start(ctx context.Context, repo string, n int) error {
	if err := t.ready(repo); err != nil {
		return err
	}
	sha, err := github.HeadSHA(ctx, repo, n)
	if err != nil {
		return err
	}
	if _, err := ping(ctx, t.opts.URL); err != nil {
		return fmt.Errorf("the local stack doesn't answer at %s. Start it, then try again (%v)", t.opts.URL, err)
	}
	return t.start(github.Key(repo, n), sha, func(ctx context.Context, res *Result) error {
		if !t.contains(ctx, sha) {
			if err := t.switchTo(ctx, res, repo, n, false); err != nil {
				return err
			}
			if !t.contains(ctx, sha) {
				return fmt.Errorf("%s doesn't contain the PR's head commit %.7s after checking it out", t.opts.Dir, sha)
			}
			if err := t.settle(ctx); err != nil {
				return err
			}
		}
		return t.testPR(ctx, repo, n, res)
	})
}

// ready fails when PRs or issues of repo can't be tested now.
func (t *Tester) ready(repo string) error {
	if !t.Supports(repo) {
		return fmt.Errorf("the local stack runs %s, not %s", t.repo, repo)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.running != "" {
		return fmt.Errorf("%s is being tested, wait for it or stop it", t.running)
	}
	return nil
}

// contains reports whether the checkout's HEAD contains a commit.
func (t *Tester) contains(ctx context.Context, sha string) bool {
	return sha != "" && exec.CommandContext(ctx, "git", "-C", t.opts.Dir, "merge-base", "--is-ancestor", sha, "HEAD").Run() == nil
}

// start runs test in the background, as the one running test.
func (t *Tester) start(key, sha string, test func(ctx context.Context, res *Result) error) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.running != "" {
		return fmt.Errorf("%s is being tested, wait for it or stop it", t.running)
	}
	lock, err := t.lockStack()
	if err != nil {
		return err
	}
	t.lock = lock
	runCtx, cancel := context.WithTimeout(t.ctx, maxTest)
	t.running, t.cancel, t.done, t.started = key, cancel, make(chan struct{}), time.Now()
	t.phase = "Getting ready"
	os.Remove(t.stopPath()) // meant for an earlier test
	t.share()
	go t.watchStop(runCtx, key, cancel)
	go t.run(runCtx, key, sha, test)
	return nil
}

// Stop stops the test of a PR or issue if it is running, also in another
// process: that one notices within a second.
func (t *Tester) Stop(key string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.running == key {
		t.cancel()
		return nil
	}
	if s := t.elsewhere(); s != nil && s.Key == key {
		return os.WriteFile(t.stopPath(), []byte(key), 0o600)
	}
	return nil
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

func (t *Tester) run(ctx context.Context, key, sha string, test func(ctx context.Context, res *Result) error) {
	log.Printf("UI testing %s on %s ...", key, t.opts.URL)
	res := &Result{HeadSHA: sha, Started: time.Now()}
	res.Output = filepath.Join(t.shots, strings.ReplaceAll(key, "/", "-"))

	err := test(ctx, res)
	if errors.Is(ctx.Err(), context.Canceled) {
		err = errors.New("stopped")
	}
	if err != nil {
		res.Error = err.Error()
	}
	res.Finished = time.Now()
	log.Printf("UI tested %s in %s: %s", key, res.Finished.Sub(res.Started).Round(time.Second), or(res.Error, res.Summary))

	res.writeFinished(key)
	t.mu.Lock()
	defer t.mu.Unlock()
	t.table.Put(key, res)
	os.Remove(t.statePath())
	t.lock.Close() // releases it
	t.cancel()
	close(t.done)
	t.running, t.cancel = "", nil
}

// testPR has the agent test a PR; it fills in res.
func (t *Tester) testPR(ctx context.Context, repo string, n int, res *Result) error {
	pr, err := github.Details(ctx, repo, n)
	if err != nil {
		return err
	}
	res.Title = pr.Title
	notes, err := t.notes()
	if err != nil {
		return err
	}
	return t.runAgent(ctx, res, systemPrompt, t.prompt(ctx, repo, n, pr, notes), schema, nil)
}

// notes returns the environment notes file, or "".
func (t *Tester) notes() (string, error) {
	if t.opts.Notes == "" {
		return "", nil
	}
	b, err := os.ReadFile(t.opts.Notes)
	return string(b), err
}

// maxTest is how long a test may take.
const maxTest = time.Hour

// playwrightMCP is the npm package of the MCP server that drives the browser.
const playwrightMCP = "@playwright/mcp@latest"

// installBrowser downloads the Chromium build that the current Playwright MCP
// needs, if it's missing. Each release can need a newer one, and the MCP has no
// tool for the agent to install it.
func installBrowser(ctx context.Context, dir string) error {
	// --no-remove keeps the builds other projects use.
	cmd := exec.CommandContext(ctx, "npx", "-y", playwrightMCP, "install-browser", "chromium", "--no-shell", "--no-remove", "--no-progress")
	cmd.Dir = dir
	cmd.WaitDelay = 5 * time.Second // npx's children can keep the output open after a stop
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("installing the Playwright browser: %w\n%s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// runAgent has the agent run a test with the Playwright MCP and reads its
// report into res. the agent can read the checkout, and the dirs in addDirs.
func (t *Tester) runAgent(ctx context.Context, res *Result, system, prompt, schema string, addDirs []string) error {
	os.RemoveAll(res.Output) // the last run's screenshots
	if err := os.MkdirAll(res.Output, 0o700); err != nil {
		return err
	}

	if err := installBrowser(ctx, res.Output); err != nil {
		return err
	}

	// the agent and the MCP server run in the output dir, outside the checkout:
	// npx there could fail the repo's Node version check, and screenshots land
	// next to the report. the agent reads the checkout through --add-dir.
	mcp, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{
		"playwright": map[string]any{
			"command": "npx",
			// Playwright's own Chromium ("Google Chrome for Testing"), not your Chrome,
			// so a window manager can keep it apart from your browser.
			"args": []string{"-y", playwrightMCP, "--browser", "chromium", "--isolated", "--ignore-https-errors", "--output-dir", res.Output},
		},
	}})
	t.setPhase("Testing on the local stack")
	out, err := t.opts.Agent.Run(ctx, agent.Request{
		System:     system,
		Prompt:     prompt,
		Schema:     schema,
		Dir:        res.Output,
		ReadFiles:  true,
		AddDirs:    append([]string{t.opts.Dir}, addDirs...),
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

// keepScreenshots turns the screenshot paths the agent reported into file names
// in res.Output, dropping any that aren't there.
func keepScreenshots(res *Result) {
	for i := range res.Checks {
		var kept []Shot
		for _, shot := range res.Checks[i].Screenshots {
			shot.File = filepath.Base(shot.File)
			if fi, err := os.Stat(filepath.Join(res.Output, shot.File)); err == nil && fi.Mode().IsRegular() {
				kept = append(kept, shot)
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

// ping checks that the local stack answers, and returns the HTTP status. It
// usually has a self-signed certificate.
func ping(ctx context.Context, url string) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, err
	}
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	resp.Body.Close()
	return resp.StatusCode, nil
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
