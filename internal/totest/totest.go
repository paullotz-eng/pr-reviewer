// Package totest is the issues ready to test on the team's project board:
// listing them, and posting a UI test's comment, which ticks the issue's ACs
// and moves it on.
package totest

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"worklist/internal/db"
	"worklist/internal/github"
	"worklist/internal/uitest"
)

// Board is a column of a GitHub project board, like acme's project 12,
// Status "Ready for testing".
type Board struct {
	Owner  string
	Number int
	Status string
	InTest string // column whose issues are listed too if assigned to you, "" = none
	Tested string // column to move an issue to when its test is posted, "" = don't

	Todo  string // column of the issues to start next, "" = don't list them
	Doing string // column of the issues being worked on
	Limit int    // how many issues may be in Doing at once, 0 = no limit
}

// next returns the issues you can start, yours first, and how many you are
// working on already. There are none while Doing is full. An issue in Doing
// that nobody is assigned to, such as an epic, takes no room.
func (b *Board) next(issues []github.Issue, me string) (start []github.Issue, busy int) {
	doing := 0
	var free []github.Issue
	for _, is := range issues {
		mine := assigned(is, me)
		switch {
		case strings.EqualFold(is.Column, b.Doing):
			if len(is.Assignees) > 0 {
				doing++
			}
			if mine {
				busy++
			}
		case !strings.EqualFold(is.Column, b.Todo):
		case mine:
			start = append(start, is)
		case len(is.Assignees) == 0:
			free = append(free, is)
		}
	}
	if b.Limit > 0 && doing >= b.Limit {
		return nil, busy
	}
	return append(start, free...), busy
}

func assigned(is github.Issue, me string) bool {
	return me != "" && slices.ContainsFunc(is.Assignees, func(a string) bool { return strings.EqualFold(a, me) })
}

// ParseBoard reads "owner/number", like "acme/12".
func ParseBoard(s, status string) (*Board, error) {
	owner, num, ok := strings.Cut(s, "/")
	n, err := strconv.Atoi(num)
	if !ok || err != nil || owner == "" {
		return nil, fmt.Errorf("want a board as owner/number, like acme/12, got %q", s)
	}
	if status == "" {
		return nil, errors.New("the board needs the Status column to list, like Ready for testing")
	}
	return &Board{Owner: owner, Number: n, Status: status}, nil
}

// toTest keeps the issues ready to test, and those in test that are assigned
// to me: starting a test moves an issue on, but its tester isn't done with it.
func (b *Board) toTest(issues []github.Issue, me string) []github.Issue {
	kept := []github.Issue{} // never nil: nil means not loaded yet
	for _, is := range issues {
		inTest := b.InTest != "" && strings.EqualFold(is.Column, b.InTest)
		if strings.EqualFold(is.Column, b.Status) || inTest && assigned(is, me) {
			kept = append(kept, is)
		}
	}
	return kept
}

// Item is an issue in the list, with its last UI test.
type Item struct {
	github.Issue
	Status, StatusKind string
	Mine               bool // you solved it, so someone else should test it
}

// List loads the board's issues and caches them.
type List struct {
	Board  *Board // nil = off
	Me     string // your GitHub login
	Tester *uitest.Tester

	mu     sync.Mutex
	issues []github.Issue // nil = not loaded yet
	start  []github.Issue // what you can start
	busy   int            // how many issues you are working on
	loaded time.Time      // when the board was last loaded from GitHub
	saved  *db.Table[savedBoard]
}

// savedBoard is the board's issues as saved, to show at the next start.
type savedBoard struct {
	At            time.Time
	Issues, Start []github.Issue
	Busy          int
}

// savedKey names the board with its settings: with others, the issues differ.
func (l *List) savedKey() string { return fmt.Sprintf("board %s %+v", l.Me, *l.Board) }

// Restore fills the cache with the issues saved in d, if there are any, and
// saves them there from now on.
func (l *List) Restore(d *db.DB) bool {
	if l.Board == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.saved = db.NewTable[savedBoard](d, "lists")
	s := l.saved.Get(l.savedKey())
	if s == nil {
		return false
	}
	l.issues, l.start, l.busy, l.loaded = s.Issues, s.Start, s.Busy, s.At
	return true
}

// Loaded is when the board was last loaded from GitHub, zero = not yet.
func (l *List) Loaded() time.Time {
	if l == nil {
		return time.Time{}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.loaded
}

// Seed fills the cache, so tests don't call GitHub.
func (l *List) Seed(issues []github.Issue) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.issues = issues
}

// Next returns the issues you can start, as of the last Load, and how many you
// are working on already.
func (l *List) Next() (start []github.Issue, busy int) {
	if l == nil {
		return nil, 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.start), l.busy
}

// SeedNext fills what Next returns, so tests don't call GitHub.
func (l *List) SeedNext(start []github.Issue, busy int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.start, l.busy = start, busy
}

// Load returns the issues to test: from the cache unless refresh is set. If a
// refresh fails, the cached list is kept.
func (l *List) Load(ctx context.Context, refresh bool) ([]Item, error) {
	if l == nil || l.Board == nil {
		return nil, errors.New("Set test-board and test-status in the config to list the issues ready to test.")
	}
	issues, err := l.list(ctx, refresh)
	if err != nil {
		if strings.Contains(err.Error(), "read:project") {
			err = fmt.Errorf("gh can't read project boards yet. Run `gh auth refresh -s read:project`, then refresh. (%w)", err)
		}
		return nil, err
	}
	items := make([]Item, len(issues))
	for i, is := range issues {
		items[i] = Item{Issue: is}
		items[i].Mine = l.Me != "" && slices.ContainsFunc(is.Solvers, func(s string) bool { return strings.EqualFold(s, l.Me) })
		items[i].Status, items[i].StatusKind = Status(l.Tester, is.Key())
	}
	return items, nil
}

func (l *List) list(ctx context.Context, refresh bool) ([]github.Issue, error) {
	l.mu.Lock()
	issues, cached := l.issues, l.issues != nil
	l.mu.Unlock()
	if cached && !refresh {
		return slices.Clone(issues), nil
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	columns := []string{l.Board.Status}
	for _, c := range []string{l.Board.InTest, l.Board.Todo, l.Board.Doing} {
		if c != "" {
			columns = append(columns, c)
		}
	}
	fresh, err := github.BoardIssues(ctx, l.Board.Owner, l.Board.Number, columns...)
	switch {
	case err != nil && !cached:
		return nil, err
	case err != nil:
		log.Printf("refreshing the board: %v", err)
		return slices.Clone(issues), nil
	}
	if l.Board.Todo != "" {
		l.SeedNext(l.Board.next(fresh, l.Me))
	}
	fresh = l.Board.toTest(fresh, l.Me)
	if err := github.AddSolvers(ctx, fresh); err != nil { // the list is still useful without
		log.Printf("looking up who solved the issues: %v", err)
		for i, is := range fresh {
			if at := slices.IndexFunc(issues, func(old github.Issue) bool { return old.Key() == is.Key() }); at >= 0 {
				fresh[i].Solvers = issues[at].Solvers
			}
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.issues, l.loaded = fresh, time.Now()
	if l.saved != nil {
		l.saved.Put(l.savedKey(), &savedBoard{l.loaded, l.issues, l.start, l.busy})
	}
	return slices.Clone(fresh), nil
}

// MoveTo is the column posting can move an issue to, "" = none.
func (l *List) MoveTo() string {
	if l == nil || l.Board == nil {
		return ""
	}
	return l.Board.Tested
}

// Status summarises the last UI test of a PR or issue for a list: text, and a
// kind that picks its colour. Both are empty when it wasn't tested.
func Status(t *uitest.Tester, key string) (text, kind string) {
	if t == nil {
		return "", ""
	}
	res, running, _ := t.Get(key)
	switch {
	case running:
		return "testing…", "running"
	case res == nil:
		return "", ""
	case res.CommentURL != "":
		return "✓ commented", "posted"
	case res.Error != "":
		return "test failed to run", "blocking"
	}
	counts := res.Counts()
	switch {
	case counts["fail"] > 0:
		return fmt.Sprintf("%d failed", counts["fail"]), "blocking"
	case counts["not_run"] > 0:
		return fmt.Sprintf("%d not run", counts["not_run"]), "comments"
	}
	return "all passed", "clean"
}

// Post posts the comment of an issue's last test, ticks the ACs it says
// passed in the issue's description and, with move, moves the issue on. With a
// URL and an error, the comment is out but something after it failed.
func (l *List) Post(ctx context.Context, repo string, n int, comment string, move bool) (url string, err error) {
	key := github.Key(repo, n)
	res, running, _ := l.Tester.Get(key)
	comment = strings.TrimSpace(comment)
	switch {
	case res == nil || running || res.Comment == nil:
		return "", errors.New("there is no finished test to comment with")
	case res.CommentURL != "":
		return "", errors.New("the comment is posted already")
	case comment == "":
		return "", errors.New("the comment is empty")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if url, err = github.CommentIssue(ctx, repo, n, comment); err != nil {
		return "", err
	}
	log.Printf("commented the UI test on %s: %s", key, url)
	l.Tester.MarkCommented(key, comment, url)

	err = tickACs(ctx, repo, n, comment)
	if move && l.MoveTo() != "" {
		err = errors.Join(err, l.move(ctx, repo, n))
	}
	return url, err
}

// tickACs ticks the ACs that passed in the issue's description, as it is now.
func tickACs(ctx context.Context, repo string, n int, comment string) error {
	issue, err := github.ViewIssue(ctx, repo, n)
	if err == nil {
		body := uitest.TickACs(issue.Body, comment)
		if body == issue.Body {
			return nil
		}
		err = github.EditIssueBody(ctx, repo, n, body)
	}
	if err != nil {
		return fmt.Errorf("the comment is posted, but the ACs in the description couldn't be ticked: tick them on GitHub. (%w)", err)
	}
	return nil
}

// move moves an issue to the board's column for tested issues and takes it
// off the list.
func (l *List) move(ctx context.Context, repo string, n int) error {
	b, key := l.Board, github.Key(repo, n)
	if err := github.MoveIssue(ctx, b.Owner, b.Number, repo, n, b.Tested); err != nil {
		hint := ""
		if strings.Contains(err.Error(), "scope") {
			hint = " Run `gh auth refresh -s project` once, so gh can change boards."
		}
		return fmt.Errorf("the comment is posted, but the issue couldn't be moved to %s: move it on the board.%s (%w)", b.Tested, hint, err)
	}
	log.Printf("moved %s to %s", key, b.Tested)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.issues != nil { // a new slice: the old one may be in use
		kept := []github.Issue{}
		for _, is := range l.issues {
			if is.Key() != key {
				kept = append(kept, is)
			}
		}
		l.issues = kept
	}
	return nil
}
