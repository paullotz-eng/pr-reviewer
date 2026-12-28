package review

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"pr-reviewer/internal/agent"
	"pr-reviewer/internal/circleci"
	"pr-reviewer/internal/github"
)

// Changes to your own PR that the agent proposes and you send: answers to its
// review threads, and fixes for its failed checks. the agent only reads; its
// edits become a commit when you look at them or send them, with just the
// parts you ticked.

//go:embed threads.md
var threadsPrompt string

//go:embed checks.md
var checksPrompt string

//go:embed edits.md
var editsPrompt string

const editsSchema = `{"type": "array", "items": {
  "type": "object",
  "required": ["file", "old", "new"],
  "properties": {"file": {"type": "string"}, "old": {"type": "string"}, "new": {"type": "string"}}
}}`

const threadsSchema = `{
  "type": "object",
  "required": ["summary", "message", "items"],
  "properties": {
    "summary": {"type": "string"},
    "message": {"type": "string"},
    "items": {"type": "array", "items": {
      "type": "object",
      "required": ["id", "verdict", "why", "reply", "edits"],
      "properties": {
        "id": {"type": "integer"},
        "verdict": {"type": "string", "enum": ["agree", "partly", "disagree"]},
        "why": {"type": "string"},
        "reply": {"type": "string"},
        "edits": ` + editsSchema + `
      }
    }}
  }
}`

const checksSchema = `{
  "type": "object",
  "required": ["summary", "message", "cause", "why", "edits"],
  "properties": {
    "summary": {"type": "string"},
    "message": {"type": "string"},
    "cause": {"type": "string", "enum": ["pr", "base", "flaky", "unknown"]},
    "why": {"type": "string"},
    "edits": ` + editsSchema + `
  }
}`

// Fix is what the agent proposes for a PR.
type Fix struct {
	branch
	Head    string // the commit it is based on
	Summary string
	Message string // of the commit
	Items   []FixItem
	Pushed  string // the pushed commit, "" = none yet

	Cause string // failed checks: pr, base, flaky or unknown
	Rerun []Rerun

	repo string
	n    int
}

// FixItem is the answer to one thread, or the fix of the failed checks.
type FixItem struct {
	Thread  *github.Thread // nil for failed checks
	Title   string         // failed checks: which
	Verdict string         // threads: agree, partly or disagree
	Why     string
	Reply   string
	Edits   []Edit

	ReplyURL string // the posted reply
	Resolved bool
}

// Edit replaces Old, which occurs once in File, or creates File if Old is "".
type Edit struct{ File, Old, New string }

// Rerun is a run on GitHub Actions or a workflow on CircleCI with failed jobs.
type Rerun struct {
	RunID    int64
	Workflow string
}

// AddressThreads has the agent answer the unresolved review threads of a PR.
func (r *Reviewer) AddressThreads(ctx context.Context, repo string, n int) (*Fix, error) {
	return r.fixes.do(github.Key(repo, n)+" threads", func() (*Fix, error) {
		threads, err := github.UnresolvedThreads(ctx, repo, n)
		if err != nil {
			return nil, err
		}
		if len(threads) == 0 {
			return nil, errors.New("there are no unresolved threads")
		}
		log.Printf("addressing %d threads of %s ...", len(threads), github.Key(repo, n))
		return r.propose(ctx, repo, n, threadsPrompt, threadsSchema, func(b *strings.Builder) {
			b.WriteString("\nThe unresolved review threads:\n")
			for i, t := range threads {
				fmt.Fprintf(b, "\n<thread id=\"%d\" at=\"%s:%d\" outdated=\"%v\">\nThe code the reviewer commented on:\n%s\n", i+1, t.Path, t.Line, t.Outdated, firstHunk(t))
				for _, c := range t.Comments {
					fmt.Fprintf(b, "<comment author=%q>\n%s\n</comment>\n", c.Author, strings.TrimSpace(c.Body))
				}
				b.WriteString("</thread>\n")
			}
		}, func(f *Fix, out []byte) error {
			var a struct {
				Items []threadAnswer
			}
			if err := json.Unmarshal(out, &a); err != nil {
				return err
			}
			for i := range threads {
				at := slices.IndexFunc(a.Items, func(x threadAnswer) bool { return x.ID == i+1 })
				if at < 0 {
					return fmt.Errorf("thread %d has no answer", i+1)
				}
				x := a.Items[at]
				f.Items = append(f.Items, FixItem{Thread: &threads[i], Verdict: x.Verdict, Why: x.Why, Reply: strings.TrimSpace(x.Reply), Edits: x.Edits})
			}
			return nil
		})
	})
}

type threadAnswer struct {
	ID                  int
	Verdict, Why, Reply string
	Edits               []Edit
}

func firstHunk(t github.Thread) string {
	if len(t.Comments) == 0 {
		return ""
	}
	return t.Comments[0].DiffHunk
}

// FixChecks has the agent find out why a PR's checks fail, and fix that.
func (r *Reviewer) FixChecks(ctx context.Context, repo string, n int) (*Fix, error) {
	return r.fixes.do(github.Key(repo, n)+" checks", func() (*Fix, error) {
		checks, err := github.FailedChecks(ctx, repo, n)
		if err != nil {
			return nil, err
		}
		if len(checks) == 0 {
			return nil, errors.New("no check of the last commit has failed")
		}
		log.Printf("looking into %d failed checks of %s ...", len(checks), github.Key(repo, n))
		logs, rerun, err := r.failedLogs(ctx, repo, checks)
		if err != nil {
			return nil, err
		}
		var names []string
		for _, c := range checks {
			names = append(names, c.Name)
		}
		return r.propose(ctx, repo, n, checksPrompt, checksSchema, func(b *strings.Builder) {
			b.WriteString("\nThe failed checks:\n" + logs)
		}, func(f *Fix, out []byte) error {
			var a struct {
				Cause, Why string
				Edits      []Edit
			}
			if err := json.Unmarshal(out, &a); err != nil {
				return err
			}
			f.Cause, f.Rerun = a.Cause, rerun
			f.Items = []FixItem{{Title: strings.Join(names, ", "), Why: a.Why, Edits: a.Edits}}
			return nil
		})
	})
}

// maxLog caps the log of one failed job sent to the agent, in bytes.
const maxLog = 60_000

// failedLogs collects why the checks failed, and what can run again. It fails
// if none of them has a log: the agent would only guess.
func (r *Reviewer) failedLogs(ctx context.Context, repo string, checks []github.Check) (string, []Rerun, error) {
	var b strings.Builder
	var rerun []Rerun
	var problems []error
	seen, found := map[string]bool{}, false
	add := func(name, text string) {
		if text = strings.TrimSpace(text); text != "" {
			found = true
			if len(text) > maxLog {
				text = "…" + text[len(text)-maxLog:]
			}
		} else {
			text = "(no log)"
		}
		fmt.Fprintf(&b, "\n<check name=%q>\n%s\n</check>\n", name, text)
	}
	for _, c := range checks {
		workflow := circleci.Workflow(c.URL)
		switch {
		case c.RunID != 0:
			text, err := github.JobLog(ctx, repo, c.JobID)
			if err != nil {
				problems = append(problems, err)
			}
			add(c.Name, c.Output+"\n"+text)
			if id := fmt.Sprint(c.RunID); !seen[id] {
				seen[id] = true
				rerun = append(rerun, Rerun{RunID: c.RunID})
			}
		case workflow != "" && seen[workflow]: // another job of it
		case workflow != "":
			seen[workflow] = true
			jobs, err := r.opts.CircleCI.Failed(ctx, workflow)
			if err != nil {
				problems = append(problems, err)
				fmt.Fprintf(&b, "\n<check name=%q>\n(its log can't be read)\n</check>\n", c.Name)
				continue
			}
			for _, j := range jobs {
				add(j.Name, j.Log)
			}
			rerun = append(rerun, Rerun{Workflow: workflow})
		default:
			add(c.Name, c.Output)
		}
	}
	if !found {
		return "", nil, errors.Join(append([]error{errors.New("there is no log of the failed checks to look at")}, problems...)...)
	}
	return b.String(), rerun, nil
}

// propose asks the agent for a change to a PR. describe adds the problem to the
// prompt, read takes the answer apart. If the edits don't fit the code, the agent
// gets a second try.
func (r *Reviewer) propose(ctx context.Context, repo string, n int, system, schema string,
	describe func(*strings.Builder), read func(*Fix, []byte) error) (*Fix, error) {
	pr, br, err := openBranch(ctx, r.opts, repo, n)
	if err != nil {
		return nil, err
	}
	sha, err := gitOutput(ctx, br.clone, "rev-parse", br.headRef)
	if err != nil {
		return nil, err
	}
	head := strings.TrimSpace(sha)
	dir, cleanup, err := checkout(ctx, br.clone, n, head)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	diff, err := gitOutput(ctx, br.clone, "diff", br.baseRef+"..."+head)
	if err != nil {
		return nil, err
	}
	diff, _ = filterDiff(diff)
	if len(diff) > maxDiff/2 {
		diff = diff[:maxDiff/2] + "\n... [diff truncated: read the files]"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "PR %s#%d by @%s: %q\nBase: %s <- Head: %s\n\nDescription:\n%s\n", repo, n, pr.Author.Login, pr.Title, pr.BaseRefName, pr.HeadRefName, pr.Body)
	describe(&b)
	fmt.Fprintf(&b, "\nThe PR's diff:\n%s", diff)

	prompt := b.String()
	for try := 1; ; try++ {
		out, err := r.opts.Agent.Run(ctx, agent.Request{System: system + editsPrompt, Prompt: prompt, Schema: schema, Dir: dir, ReadFiles: true})
		if err != nil {
			return nil, err
		}
		f := &Fix{branch: br, Head: head, repo: repo, n: n}
		var a struct{ Summary, Message string }
		if err = json.Unmarshal(out, &a); err == nil {
			f.Summary, f.Message = a.Summary, commitMessage(a.Message)
			if err = read(f, out); err == nil && f.HasEdits(f.all()) {
				_, err = f.Commit(ctx, f.all())
			}
		}
		if err == nil {
			return f, nil
		}
		if try == 2 {
			return nil, fmt.Errorf("the agent's answer can't be used: %w", err)
		}
		prompt = b.String() + "\n\nYour last answer couldn't be used: " + err.Error() + ". Read the files again and answer once more.\n" + string(out)
	}
}

// commitMessage makes one line of what the agent wrote.
func commitMessage(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		s = "fix: address review comments"
	}
	return truncate(s, 120)
}

func (f *Fix) all() []int {
	var all []int
	for i := range f.Items {
		all = append(all, i)
	}
	return all
}

// HasEdits reports whether the picked items change code.
func (f *Fix) HasEdits(picked []int) bool {
	return slices.ContainsFunc(picked, func(i int) bool { return len(f.Items[i].Edits) > 0 })
}

// Commit makes a commit of the picked items' edits on top of the PR and
// returns its SHA. It touches no branch and no checkout.
func (f *Fix) Commit(ctx context.Context, picked []int) (string, error) {
	type file struct{ mode, text string }
	files := map[string]*file{}
	var order []string
	for _, i := range picked {
		for _, e := range f.Items[i].Edits {
			fl := files[e.File]
			if fl == nil {
				entry, err := gitOutput(ctx, f.clone, "ls-tree", "-z", f.Head, "--", e.File) // "<mode> <type> <sha>\t<path>"
				if err != nil {
					return "", err
				}
				fl = &file{}
				if entry != "" {
					if fl.mode, _, _ = strings.Cut(entry, " "); fl.mode != "100644" && fl.mode != "100755" {
						return "", fmt.Errorf("%s isn't a normal file", e.File)
					}
					if fl.text, err = gitOutput(ctx, f.clone, "cat-file", "blob", f.Head+":"+e.File); err != nil {
						return "", err
					}
				}
				files[e.File] = fl
				order = append(order, e.File)
			}
			switch {
			case e.Old == "" && fl.mode == "":
				fl.mode, fl.text = "100644", e.New
			case e.Old == "":
				return "", fmt.Errorf("%s exists already", e.File)
			case strings.Count(fl.text, e.Old) != 1:
				return "", fmt.Errorf("a change doesn't fit %s: the text to replace occurs %d times", e.File, strings.Count(fl.text, e.Old))
			default:
				fl.text = strings.Replace(fl.text, e.Old, e.New, 1)
			}
		}
	}

	// An index of its own, so nobody's staged changes are touched.
	tmp, err := os.MkdirTemp("", "pr-reviewer-index-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	run := func(stdin string, args ...string) (string, error) {
		var out bytes.Buffer
		err := runGit(ctx, f.clone, gitIO{env: []string{"GIT_INDEX_FILE=" + filepath.Join(tmp, "index")}, stdin: strings.NewReader(stdin), stdout: &out}, args...)
		return strings.TrimSpace(out.String()), err
	}
	if _, err := run("", "read-tree", f.Head); err != nil {
		return "", err
	}
	for _, name := range order {
		blob, err := run(files[name].text, "hash-object", "-w", "--stdin")
		if err != nil {
			return "", err
		}
		// Git refuses paths that lead out of the repo or into .git.
		if _, err := run("", "update-index", "--add", "--cacheinfo", files[name].mode+","+blob+","+name); err != nil {
			return "", err
		}
	}
	tree, err := run("", "write-tree")
	if err != nil {
		return "", err
	}
	if before, err := run("", "rev-parse", f.Head+"^{tree}"); err != nil || before == tree {
		return "", errors.Join(errors.New("the changes leave the code as it is"), err)
	}
	args := []string{"commit-tree", tree, "-p", f.Head, "-m", f.Message}
	if sign, _ := run("", "config", "--type=bool", "commit.gpgsign"); sign == "true" {
		args = append(args, "-S")
	}
	return run("", args...)
}

// Diff is the command that shows the picked items' changes in git's pager.
func (f *Fix) Diff(ctx context.Context, picked []int) (*exec.Cmd, error) {
	sha, err := f.Commit(ctx, picked)
	if err != nil {
		return nil, err
	}
	return f.show(sha), nil
}

// Send pushes the picked items' changes, then posts their replies (by item)
// and, if resolve is set, resolves those threads. It returns f with what was
// done, also when a later step failed, so sending again goes on from there.
func (r *Reviewer) Send(ctx context.Context, fix *Fix, picked []int, replies map[int]string, resolve bool) (*Fix, error) {
	f := *fix
	f.Items = slices.Clone(fix.Items)
	if f.Cause == "" { // threads
		if err := f.unanswered(ctx, picked); err != nil {
			return &f, err
		}
	}
	if f.Pushed == "" && f.HasEdits(picked) {
		sha, err := f.Commit(ctx, picked)
		if err != nil {
			return &f, err
		}
		if err := f.push(ctx, sha); err != nil {
			return &f, err
		}
		f.Pushed = sha
		log.Printf("pushed %.7s to %s of %s", sha, f.Branch, github.Key(f.repo, f.n))
	}
	for _, i := range picked {
		it := &f.Items[i]
		if it.Thread == nil {
			continue
		}
		if body := strings.TrimSpace(replies[i]); body != "" && it.ReplyURL == "" {
			url, err := github.ReplyToThread(ctx, it.Thread.ID, body)
			if err != nil {
				return &f, err
			}
			it.Reply, it.ReplyURL = body, or(url, github.URL(f.repo, f.n))
		}
		if resolve && !it.Resolved {
			if err := github.ResolveThread(ctx, it.Thread.ID); err != nil {
				return &f, err
			}
			it.Resolved = true
		}
	}
	return &f, nil
}

// unanswered fails if a picked thread changed since the agent read it.
func (f *Fix) unanswered(ctx context.Context, picked []int) error {
	now, err := github.UnresolvedThreads(ctx, f.repo, f.n)
	if err != nil {
		return err
	}
	for _, i := range picked {
		it := f.Items[i]
		if it.ReplyURL != "" {
			continue
		}
		at := slices.IndexFunc(now, func(t github.Thread) bool { return t.ID == it.Thread.ID })
		if at < 0 || len(now[at].Comments) != len(it.Thread.Comments) {
			return fmt.Errorf("the thread on %s:%d was resolved or got a new comment meanwhile: nothing more was sent. Untick it, or start again", it.Thread.Path, it.Thread.Line)
		}
	}
	return nil
}

// RerunChecks runs the failed jobs again.
func (r *Reviewer) RerunChecks(ctx context.Context, f *Fix) error {
	for _, run := range f.Rerun {
		var err error
		if run.Workflow != "" {
			err = r.opts.CircleCI.Rerun(ctx, run.Workflow)
		} else {
			err = github.RerunFailed(ctx, f.repo, run.RunID)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func or(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
