// Package cli is the app for agents and scripts: the same data and actions as
// the terminal UI, as commands that print JSON.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"worklist/internal/github"
	"worklist/internal/prlist"
	"worklist/internal/queue"
	"worklist/internal/review"
	"worklist/internal/totest"
	"worklist/internal/uitest"
)

// Help lists the commands.
const Help = `Commands for agents and scripts. They print JSON; without a command the app opens.
REF is a number in the default repo, owner/name#12 or a GitHub link.

  queue                 what needs you next, most urgent first
  reviews | mine | issues
                        the PRs to review, your own PRs, the issues to test
         -hidden        only what is hidden
  hide ID               leave a queue item out until tomorrow, or until there is another reason
         -always        until you show it again, whatever the reason
  unhide ID | -all      show one again, or everything

  review REF            the stored review of a PR
         -run | -new    have the agent write a new one, or review only new commits
  submit REF            submit a stored review on GitHub
         -event comment|approve|request_changes, -comments all|none|0,2, -summary TEXT

  test REF              UI-test an issue or PR and wait for the result (up to an hour);
                        checks out its code first, uncommitted changes go into the git stash
  report REF            the last UI test: checks, comment, and the HTML report's path
  status                the UI test that runs now, in any window
  stop                  stop it
  post REF              post the test's comment on the issue and tick the ACs that passed
         -file PATH     post this text instead, -move also moves the issue on

  merge-queue join|leave REF
                        add one of your PRs to the merge queue, or take it out

submit, post and merge-queue change GitHub: they only show what they would do,
until you add -yes.

  serve                 the app for your phone, on -serve-addr; shows a QR code that logs in
`

// App is what the commands work on.
type App struct {
	Repo     string // for a REF that is only a number
	Reviewer *review.Reviewer
	Tester   *uitest.Tester // nil = UI tests are off
	Hidden   *queue.Hidden
	ToTest   *totest.List

	// Lists returns the PRs to review and your own. It asks GitHub who you and
	// your team are, so only commands that need it call it.
	Lists func() (*prlist.List, *prlist.Mine)
	Me    func(ctx context.Context) (string, error)
}

// Run runs a command and returns the exit code. Errors are JSON on out too.
func (a App) Run(ctx context.Context, args []string, out io.Writer) int {
	res, err := a.run(ctx, args)
	code := 0
	if err != nil {
		code = 1
		failed := map[string]any{"error": err.Error()}
		if res != nil { // what there is anyway
			failed["result"] = res
		}
		res = failed
	}
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(res); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return code
}

// line is a PR or issue in a list.
type line struct {
	ID       string    `json:"id,omitempty"` // for hide
	Ref      string    `json:"ref"`
	Kind     string    `json:"kind"` // review, mine or issue
	Title    string    `json:"title"`
	URL      string    `json:"url"`
	Why      string    `json:"why,omitempty"`         // it is in the queue, or what a PR of yours still needs
	Hidden   string    `json:"hiddenUntil,omitempty"` // tomorrow or always
	Author   string    `json:"author,omitempty"`
	Team     bool      `json:"team,omitempty"`
	Draft    bool      `json:"draft,omitempty"`
	Approved bool      `json:"approvedByMe,omitempty"`
	Column   string    `json:"column,omitempty"`
	Solved   bool      `json:"solvedByMe,omitempty"` // so someone else should test it
	Status   string    `json:"status,omitempty"`     // of the agent's review or test
	Updated  time.Time `json:"updated,omitzero"`
}

func reviewLine(i prlist.Item) line {
	return line{Ref: i.Key(), Kind: "review", Title: i.Title, URL: i.URL, Author: i.Author, Team: i.Team, Draft: i.IsDraft,
		Approved: i.Approval != nil && !i.Approval.Dismissed, Status: i.Status, Updated: i.UpdatedAt}
}

func mineLine(i prlist.MineItem) line {
	return line{Ref: i.Key(), Kind: "mine", Title: i.Title, URL: i.URL, Why: i.Ready.Text, Draft: i.IsDraft, Status: i.Status, Updated: i.UpdatedAt}
}

func issueLine(i totest.Item) line {
	return line{Ref: i.Key(), Kind: "issue", Title: i.Title, URL: i.URL, Column: i.Column, Solved: i.Mine, Status: i.Status}
}

func (a App) run(ctx context.Context, args []string) (any, error) {
	name := args[0]
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	yes := new(bool)
	want := 0 // arguments besides flags
	var do func(arg []string) (any, error)
	needsYes := func() { yes = fs.Bool("yes", false, "") }

	switch name {
	case "queue":
		onlyHidden := fs.Bool("hidden", false, "")
		do = func([]string) (any, error) { return a.queue(ctx, *onlyHidden) }
	case "reviews":
		do = func([]string) (any, error) {
			prs, _ := a.Lists()
			items, err := prs.Load(ctx, prlist.Filter{}, true)
			return lines(items, reviewLine), err
		}
	case "mine":
		do = func([]string) (any, error) {
			_, mine := a.Lists()
			items, err := mine.Load(ctx, true)
			return lines(items, mineLine), err
		}
	case "issues":
		do = func([]string) (any, error) {
			items, err := a.issues(ctx)
			return lines(items, issueLine), err
		}
	case "hide":
		want = 1
		forever := fs.Bool("always", false, "")
		do = func(arg []string) (any, error) {
			item, err := a.queueItem(ctx, arg[0])
			if err != nil {
				return nil, err
			}
			if *forever {
				a.Hidden.HideAlways(item)
			} else {
				a.Hidden.Hide(item, time.Now())
			}
			return map[string]any{"hidden": arg[0], "until": a.Hidden.Now(time.Now()).Until(item)}, nil
		}
	case "unhide":
		if slices.Contains(args, "-all") || slices.Contains(args, "--all") {
			fs.Bool("all", false, "")
			do = func([]string) (any, error) {
				a.Hidden.Clear()
				return map[string]any{"shown": "all"}, nil
			}
			break
		}
		want = 1
		do = func(arg []string) (any, error) {
			item, err := a.queueItem(ctx, arg[0])
			if err != nil {
				return nil, err
			}
			a.Hidden.Show(item)
			return map[string]any{"shown": arg[0]}, nil
		}
	case "review":
		want = 1
		again, onlyNew := fs.Bool("run", false, ""), fs.Bool("new", false, "")
		do = func(arg []string) (any, error) { return a.review(ctx, arg[0], *again, *onlyNew) }
	case "submit":
		want = 1
		event, comments, summary := fs.String("event", "", ""), fs.String("comments", "all", ""), fs.String("summary", "", "")
		needsYes()
		do = func(arg []string) (any, error) { return a.submit(ctx, arg[0], *event, *comments, *summary, *yes) }
	case "test":
		want = 1
		do = func(arg []string) (any, error) { return a.test(ctx, arg[0]) }
	case "report":
		want = 1
		do = func(arg []string) (any, error) {
			repo, n, err := a.ref(arg[0])
			if err != nil {
				return nil, err
			}
			return a.report(github.Key(repo, n))
		}
	case "status":
		do = func([]string) (any, error) { return a.status(), nil }
	case "stop":
		do = func([]string) (any, error) {
			key := a.Tester.Running()
			if key == "" {
				return nil, errors.New("no UI test is running")
			}
			return map[string]any{"stopping": key}, a.Tester.Stop(key)
		}
	case "post":
		want = 1
		file, move := fs.String("file", "", ""), fs.Bool("move", false, "")
		needsYes()
		do = func(arg []string) (any, error) { return a.post(ctx, arg[0], *file, *move, *yes) }
	case "merge-queue":
		want = 2
		needsYes()
		do = func(arg []string) (any, error) { return a.mergeQueue(ctx, arg[0], arg[1], *yes) }
	default:
		return nil, fmt.Errorf("unknown command %q: worklist help lists them", name)
	}

	var arg []string
	for rest := args[1:]; ; { // flags may also come after the arguments
		if err := fs.Parse(rest); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if rest = fs.Args(); len(rest) == 0 {
			break
		}
		arg, rest = append(arg, rest[0]), rest[1:]
		if len(rest) == 0 {
			break
		}
	}
	if len(arg) != want {
		return nil, fmt.Errorf("%s takes %d argument(s), got %d: worklist help", name, want, len(arg))
	}
	return do(arg)
}

func lines[T any](items []T, to func(T) line) []line {
	out := []line{} // [] in JSON, not null
	for _, i := range items {
		out = append(out, to(i))
	}
	return out
}

var refRE = regexp.MustCompile(`^(?:https://github\.com/([^/\s]+/[^/\s]+)/(?:pull|issues)/(\d+)(?:[/?#].*)?|([^/\s]+/[^/\s#]+)#(\d+)|#?(\d+))$`)

// ref reads a REF.
func (a App) ref(s string) (repo string, n int, err error) {
	m := refRE.FindStringSubmatch(s)
	if m == nil {
		return "", 0, fmt.Errorf("%q is no PR or issue: want 12, owner/name#12 or a GitHub link", s)
	}
	repo = m[1] + m[3]
	if repo == "" {
		repo = a.Repo
	}
	if repo == "" {
		return "", 0, fmt.Errorf("which repo is %s in? Use owner/name#12", s)
	}
	n, err = strconv.Atoi(m[2] + m[4] + m[5])
	return repo, n, err
}

func (a App) issues(ctx context.Context) ([]totest.Item, error) {
	me, err := a.Me(ctx)
	if err != nil {
		return nil, err
	}
	a.ToTest.Me = me
	return a.ToTest.Load(ctx, true)
}

func (a App) queueItems(ctx context.Context) ([]queue.Item, error) {
	var reviews []prlist.Item
	var own []prlist.MineItem
	var issues []totest.Item
	var err1, err2, err3 error
	var wg sync.WaitGroup
	if a.ToTest.Board != nil {
		wg.Go(func() { issues, err3 = a.issues(ctx) })
	}
	prs, mine := a.Lists()
	wg.Go(func() { reviews, err1 = prs.Load(ctx, prlist.Filter{}, true) })
	own, err2 = mine.Load(ctx, true)
	wg.Wait()
	start, busy := a.ToTest.Next()
	items, _ := queue.Build(queue.Sources{Mine: own, Reviews: reviews, Issues: issues, Start: start, Busy: busy}, time.Now())
	return items, errors.Join(err1, err2, err3)
}

func (a App) queueItem(ctx context.Context, id string) (queue.Item, error) {
	items, err := a.queueItems(ctx)
	if i := slices.IndexFunc(items, func(i queue.Item) bool { return i.ID() == id }); i >= 0 {
		return items[i], nil
	}
	return queue.Item{}, errors.Join(fmt.Errorf("no queue item has the id %q: queue lists them, queue -hidden the hidden ones", id), err)
}

func (a App) queue(ctx context.Context, onlyHidden bool) (any, error) {
	items, err := a.queueItems(ctx)
	hidden := a.Hidden.Now(time.Now())
	out := []line{}
	for _, i := range items {
		until := hidden.Until(i)
		if (until != "") != onlyHidden {
			continue
		}
		var l line
		switch {
		case i.Mine != nil:
			l = mineLine(*i.Mine)
		case i.Review != nil:
			l = reviewLine(*i.Review)
		case i.Issue != nil:
			l = issueLine(*i.Issue)
		case i.Start != nil:
			l = issueLine(totest.Item{Issue: *i.Start})
		}
		l.ID, l.Why, l.Hidden = i.ID(), i.Why, until
		out = append(out, l)
	}
	return out, err
}

func (a App) review(ctx context.Context, ref string, again, onlyNew bool) (any, error) {
	repo, n, err := a.ref(ref)
	if err != nil {
		return nil, err
	}
	key := github.Key(repo, n)
	rev := a.Reviewer.Stored(key)
	switch {
	case onlyNew && rev != nil:
		rev, err = a.Reviewer.Update(ctx, repo, n)
	case again || onlyNew:
		rev, err = a.Reviewer.Review(ctx, repo, n)
	case rev == nil:
		return nil, fmt.Errorf("%s has no review yet: -run writes one", key)
	}
	if err != nil {
		return nil, err
	}
	sha, err := github.HeadSHA(ctx, repo, n)
	return map[string]any{"ref": key, "outdated": err == nil && sha != rev.HeadSHA, "review": rev}, nil
}

func (a App) submit(ctx context.Context, ref, event, comments, summary string, yes bool) (any, error) {
	repo, n, err := a.ref(ref)
	if err != nil {
		return nil, err
	}
	key := github.Key(repo, n)
	rev := a.Reviewer.Stored(key)
	if rev == nil {
		return nil, fmt.Errorf("%s has no review yet: review -run writes one", key)
	}
	event = strings.ToUpper(event)
	if !slices.Contains(review.Events, event) {
		return nil, errors.New("-event must be comment, approve or request_changes")
	}
	bodies := map[int]string{}
	switch comments {
	case "none":
	case "all":
		for i, c := range rev.Comments {
			if c.PostedURL == "" {
				bodies[i] = c.Body
			}
		}
	default:
		for s := range strings.SplitSeq(comments, ",") {
			i, err := strconv.Atoi(strings.TrimSpace(s))
			if err != nil || i < 0 || i >= len(rev.Comments) {
				return nil, fmt.Errorf("-comments: the review has no comment %q, they count from 0", s)
			}
			if rev.Comments[i].PostedURL != "" {
				return nil, fmt.Errorf("comment %d is posted already", i)
			}
			bodies[i] = rev.Comments[i].Body
		}
	}
	me, err := a.Me(ctx)
	if err != nil {
		return nil, err
	}
	if rev.Author == me {
		return nil, errors.New("this is your own PR: nothing is posted on it")
	}
	if !yes {
		sha, err := github.HeadSHA(ctx, repo, n)
		return dryRun(map[string]any{"submit": key, "event": event, "summary": summary, "comments": bodies,
			"outdated": err == nil && sha != rev.HeadSHA}), nil
	}
	url, err := a.Reviewer.Submit(ctx, repo, n, event, summary, bodies)
	return map[string]any{"url": url}, err
}

func dryRun(would map[string]any) any {
	return map[string]any{"done": false, "would": would, "next": "add -yes to do it"}
}

func (a App) test(ctx context.Context, ref string) (any, error) {
	repo, n, err := a.ref(ref)
	if err != nil {
		return nil, err
	}
	if !a.Tester.Supports(repo) {
		return nil, fmt.Errorf("UI tests are off for %s: see ui-test-url and ui-test-dir in the config", repo)
	}
	isPR, err := github.IsPR(ctx, repo, n)
	if err != nil {
		return nil, err
	}
	start := a.Tester.StartIssue
	if isPR {
		start = a.Tester.Start
	}
	if err := start(ctx, repo, n); err != nil {
		return nil, err
	}
	a.Tester.Wait(65 * time.Minute) // a test stops itself after an hour
	return a.report(github.Key(repo, n))
}

// report is the last test; an error if it broke off.
func (a App) report(key string) (any, error) {
	if a.Tester == nil {
		return nil, errors.New("UI tests are off: see ui-test-url and ui-test-dir in the config")
	}
	res, running, _ := a.Tester.Get(key)
	if res == nil {
		return nil, fmt.Errorf("%s has no finished test", key)
	}
	path, err := a.Tester.Report(key)
	if err == nil && res.Error != "" {
		err = fmt.Errorf("the test broke off: %s", res.Error)
	}
	return map[string]any{"ref": key, "testingAgain": running, "counts": res.Counts(), "summary": res.Summary,
		"comment": res.Markdown(), "htmlReport": path, "result": res}, err
}

func (a App) status() any {
	key := a.Tester.Running()
	if key == "" {
		return map[string]any{"testing": nil}
	}
	return map[string]any{"testing": key, "phase": a.Tester.Phase(), "started": a.Tester.Started()}
}

func (a App) post(ctx context.Context, ref, file string, move, yes bool) (any, error) {
	repo, n, err := a.ref(ref)
	if err != nil {
		return nil, err
	}
	if a.Tester == nil {
		return nil, errors.New("UI tests are off: see ui-test-url and ui-test-dir in the config")
	}
	key := github.Key(repo, n)
	res, running, _ := a.Tester.Get(key)
	switch {
	case res == nil || running || res.Comment == nil:
		return nil, errors.New("there is no finished test of an issue to comment with")
	case res.CommentURL != "":
		return nil, fmt.Errorf("the comment is posted already: %s", res.CommentURL)
	case move && a.ToTest.MoveTo() == "":
		return nil, errors.New("-move needs tested-status in the config")
	}
	comment := res.Markdown()
	if file != "" {
		b, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		comment = string(b)
	}
	if !yes {
		would := map[string]any{"commentOn": key, "comment": comment}
		if move {
			would["moveTo"] = a.ToTest.MoveTo()
		}
		return dryRun(would), nil
	}
	url, err := a.ToTest.Post(ctx, repo, n, comment, move)
	return map[string]any{"url": url}, err
}

func (a App) mergeQueue(ctx context.Context, what, ref string, yes bool) (any, error) {
	if what != "join" && what != "leave" {
		return nil, errors.New("merge-queue takes join or leave, then the PR")
	}
	repo, n, err := a.ref(ref)
	if err != nil {
		return nil, err
	}
	key := github.Key(repo, n)
	_, mine := a.Lists()
	items, err := mine.Load(ctx, true)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(items, func(i prlist.MineItem) bool { return i.Key() == key })
	if i < 0 {
		return nil, fmt.Errorf("%s isn't one of your open PRs", key)
	}
	pr := items[i]
	in := pr.InQueue || pr.AutoJoin
	switch {
	case what == "join" && in, what == "leave" && !in:
		return nil, fmt.Errorf("nothing to do: %s", pr.Ready.Text)
	case what == "join" && !pr.HasQueue:
		return nil, github.ErrNoQueue
	case what == "join" && pr.IsDraft:
		return nil, errors.New("it is a draft: mark it as ready for review first")
	case what == "join" && pr.MergeState == "DIRTY":
		return nil, errors.New("it has merge conflicts")
	}
	if !yes {
		return dryRun(map[string]any{"mergeQueue": what, "ref": key, "state": pr.Ready.Text, "onlyOnceItCanMerge": what == "join" && !pr.CanMerge()}), nil
	}
	do := github.LeaveQueue
	if what == "join" {
		do = github.JoinQueue
	}
	if err := do(ctx, pr.MyPR); err != nil {
		return nil, err
	}
	return map[string]any{"mergeQueue": what, "ref": key}, nil
}
