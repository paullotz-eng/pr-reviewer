package review

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"pr-reviewer/internal/claude"
	"pr-reviewer/internal/github"
)

// Addressing review comments on your own PR: for an unresolved thread, Claude
// judges the comment, proposes a change as a diff and drafts a reply. Nothing
// is applied to any working tree; the reply is posted only when you click.

// Draft is Claude's answer to one review thread.
type Draft struct {
	Verdict    string `json:"verdict"` // agree | partly | disagree
	Assessment string `json:"assessment"`
	Diff       string `json:"diff"` // unified diff against the PR head ("" = no code change)
	Reply      string `json:"reply"`

	LastComment string `json:"lastComment"` // the newest comment it answers, to spot newer ones
	HeadSHA     string `json:"headSha"`
	Context     string `json:"context"` // what Claude could see: the diff only, or the codebase too
	ReplyURL    string `json:"replyUrl,omitempty"`
	Resolved    bool   `json:"resolved,omitempty"`
}

// Drafter drafts thread replies, one at a time per thread, and keeps them on disk.
type Drafter struct {
	opts Options
	path string
	runs *runner[*Draft]

	mu     sync.Mutex
	drafts map[string]*Draft // by thread ID
}

// NewDrafter returns a drafter that keeps drafts in the file at path.
func NewDrafter(opts Options, path string) *Drafter {
	d := &Drafter{opts: opts, path: path, runs: newRunner[*Draft](), drafts: map[string]*Draft{}}
	if b, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(b, &d.drafts); err != nil {
			log.Printf("ignoring corrupt %s: %v", path, err)
		}
	}
	return d
}

// Draft has Claude draft an answer to a thread of a PR (or waits for the one
// already running) and stores it.
func (d *Drafter) Draft(ctx context.Context, repo string, n int, t github.Thread) (*Draft, error) {
	return d.runs.do(t.ID, func() (*Draft, error) {
		log.Printf("drafting a reply on %s %s:%d ...", github.Key(repo, n), t.Path, t.Line)
		draft, err := draftReply(ctx, d.opts, repo, n, t)
		if err != nil {
			return nil, err
		}
		d.update(t.ID, func(*Draft) *Draft { return draft })
		return d.Stored(t.ID), nil
	})
}

// Stored returns a copy of a thread's stored draft, or nil.
func (d *Drafter) Stored(threadID string) *Draft {
	d.mu.Lock()
	defer d.mu.Unlock()
	if dr := d.drafts[threadID]; dr != nil {
		c := *dr
		return &c
	}
	return nil
}

// Running reports whether a thread's draft is being written now.
func (d *Drafter) Running(threadID string) bool { return d.runs.isRunning(threadID) }

// Wait blocks until no draft is being written, or the timeout passes.
func (d *Drafter) Wait(timeout time.Duration) { d.runs.wait(timeout) }

// MarkReplied records the reply as posted, with the (possibly edited) text.
func (d *Drafter) MarkReplied(threadID, body, url string) {
	d.update(threadID, func(dr *Draft) *Draft { dr.Reply, dr.ReplyURL = body, url; return dr })
}

// MarkResolved records that the thread was resolved.
func (d *Drafter) MarkResolved(threadID string) {
	d.update(threadID, func(dr *Draft) *Draft { dr.Resolved = true; return dr })
}

// update changes a thread's draft (a new one if there is none) and saves.
func (d *Drafter) update(threadID string, change func(*Draft) *Draft) {
	d.mu.Lock()
	defer d.mu.Unlock()
	dr := d.drafts[threadID]
	if dr == nil {
		dr = &Draft{}
	}
	d.drafts[threadID] = change(dr)
	b, _ := json.Marshal(d.drafts)
	err := os.MkdirAll(filepath.Dir(d.path), 0o700)
	if err == nil {
		err = os.WriteFile(d.path, b, 0o600)
	}
	if err != nil {
		log.Printf("saving drafts: %v", err)
	}
}

// addressPrompt is the instructions for answering a review thread; edit
// address.md and rebuild.
//
//go:embed address.md
var addressPrompt string

const addressCodebase = `

## Codebase access

The current directory is a checkout of the PR head. Use Read, Grep and Glob to check the comment against the code: callers, types, tests and existing helpers. Base the diff on the file contents you read, so its context lines match. About 20 tool calls at most.`

const draftSchema = `{
  "type": "object",
  "required": ["verdict", "assessment", "diff", "reply"],
  "properties": {
    "verdict": {"type": "string", "enum": ["agree", "partly", "disagree"]},
    "assessment": {"type": "string"},
    "diff": {"type": "string"},
    "reply": {"type": "string"}
  }
}`

// maxFileDiff caps the diff of the commented file sent to Claude, in bytes.
const maxFileDiff = 60_000

func draftReply(ctx context.Context, o Options, repo string, n int, t github.Thread) (*Draft, error) {
	if len(t.Comments) == 0 {
		return nil, fmt.Errorf("thread %s has no comments", t.ID)
	}
	pr, err := github.Details(ctx, repo, n)
	if err != nil {
		return nil, err
	}
	raw, err := github.Diff(ctx, repo, n)
	if err != nil {
		return nil, err
	}
	file := fileDiff(raw, t.Path)
	if len(file) > maxFileDiff {
		file = file[:maxFileDiff] + "\n... [diff truncated]"
	}

	ws := openWorkspace(ctx, o.ClonesRoot, repo, n, pr.HeadRefOid)
	defer ws.close()
	system := addressPrompt
	if ws.tools {
		system += addressCodebase
	}
	out, err := o.Claude.Run(ctx, claude.Request{
		System:    system,
		Prompt:    threadPrompt(repo, n, pr, t, file),
		Schema:    draftSchema,
		Dir:       ws.dir,
		ReadFiles: ws.tools,
	})
	if err != nil {
		return nil, err
	}
	var d Draft
	if err := json.Unmarshal(out, &d); err != nil {
		return nil, fmt.Errorf("parse draft: %v", err)
	}
	d.LastComment, d.HeadSHA, d.Context = t.Comments[len(t.Comments)-1].ID, pr.HeadRefOid, ws.scope
	return &d, nil
}

// threadPrompt describes the PR and the thread to answer.
func threadPrompt(repo string, n int, pr *github.PRDetails, t github.Thread, fileDiff string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "PR %s#%d by @%s: %q\n", repo, n, pr.Author.Login, pr.Title)
	fmt.Fprintf(&b, "Base: %s <- Head: %s (%s)\n\n", pr.BaseRefName, pr.HeadRefName, pr.HeadRefOid)
	fmt.Fprintf(&b, "Description:\n<description>\n%s\n</description>\n\n", pr.Body)

	fmt.Fprintf(&b, "Review thread on %s:%d", t.Path, t.Line)
	if t.Outdated {
		b.WriteString(" (outdated: the code changed after the comment)")
	}
	fmt.Fprintf(&b, "\n\nDiff hunk the reviewer commented on:\n```diff\n%s\n```\n\nComments, oldest first:\n", t.Comments[0].DiffHunk)
	for _, c := range t.Comments {
		fmt.Fprintf(&b, "<comment author=%q>\n%s\n</comment>\n", c.Author, strings.TrimSpace(c.Body))
	}
	if fileDiff != "" {
		fmt.Fprintf(&b, "\nThe PR's current diff of %s:\n```diff\n%s\n```\n", t.Path, fileDiff)
	}
	return b.String()
}

// fileDiff returns the part of a unified diff that changes path, or "".
func fileDiff(diff, path string) string {
	var b strings.Builder
	in := false
	for _, l := range strings.SplitAfter(diff, "\n") {
		if m := diffHeaderRe.FindStringSubmatch(strings.TrimRight(l, "\n")); m != nil {
			in = m[1] == path
		}
		if in {
			b.WriteString(l)
		}
	}
	return b.String()
}
