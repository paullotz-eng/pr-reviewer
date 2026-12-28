package web

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"pr-reviewer/internal/github"
	"pr-reviewer/internal/uitest"
)

// The To test view: the issues in the team board's ready-to-test column, and
// yours that are in test, in the sidebar and, on an issue's page, its PRs and a UI test of every
// acceptance criterion on the local stack, ending in a comment for the issue.

// Board is a column of a GitHub project board, like eversport's project 165,
// Status "Ready for testing".
type Board struct {
	Owner  string
	Number int
	Status string
	InTest string // column whose issues are listed too if assigned to you, "" = none
	Tested string // column to move an issue to when its test is posted, "" = don't
}

// ParseBoard reads "owner/number", like "eversport/165".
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

// testItem is an issue in the list, with its last UI test.
type testItem struct {
	github.Issue
	Status, StatusKind string
}

func (s *Server) handleTest(w http.ResponseWriter, r *http.Request) {
	data := map[string]any{"Board": s.Board}
	s.renderPage(w, "test", data)
}

func (s *Server) handleTestIssues(w http.ResponseWriter, r *http.Request) {
	if s.Board == nil {
		render(w, "error", "Set test-board and test-status in the config to list the issues ready to test.")
		return
	}
	issues, err := s.boardIssues(r.Context(), r.URL.Query().Get("refresh") != "")
	if err != nil {
		msg := err.Error()
		if strings.Contains(msg, "read:project") {
			msg = "gh can't read project boards yet. Run `gh auth refresh -s read:project`, then refresh. (" + msg + ")"
		}
		render(w, "error", msg)
		return
	}
	items := make([]testItem, len(issues))
	for i, is := range issues {
		items[i] = testItem{Issue: is}
		items[i].Status, items[i].StatusKind = s.testStatus(is.Key())
	}
	render(w, "test-issues", map[string]any{"Issues": items, "Board": s.Board})
}

// testStatus summarises an issue's last UI test for the list, like the
// review status of a PR.
func (s *Server) testStatus(key string) (text, kind string) {
	if s.UITest == nil {
		return "", ""
	}
	res, running, _ := s.UITest.Get(key)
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
	counts := map[string]int{}
	for _, c := range res.Checks {
		counts[c.Result]++
	}
	switch {
	case counts["fail"] > 0:
		return fmt.Sprintf("%d failed", counts["fail"]), "blocking"
	case counts["not_run"] > 0:
		return fmt.Sprintf("%d not run", counts["not_run"]), "comments"
	}
	return "all passed", "clean"
}

// boardIssues returns the issues in the board's column, from the cache
// unless refresh is set. If a refresh fails, the cached list is kept.
func (s *Server) boardIssues(ctx context.Context, refresh bool) ([]github.Issue, error) {
	s.mu.Lock()
	issues, cached := s.issues, s.issues != nil
	s.mu.Unlock()
	if cached && !refresh {
		return slices.Clone(issues), nil
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	columns := []string{s.Board.Status}
	if s.Board.InTest != "" {
		columns = append(columns, s.Board.InTest)
	}
	fresh, err := github.BoardIssues(ctx, s.Board.Owner, s.Board.Number, columns...)
	switch {
	case err != nil && !cached:
		return nil, err
	case err != nil:
		log.Printf("refreshing the board: %v", err)
		return slices.Clone(issues), nil
	}
	fresh = s.Board.toTest(fresh, s.Me)
	s.mu.Lock()
	s.issues = fresh
	s.mu.Unlock()
	return slices.Clone(fresh), nil
}

// toTest keeps the issues ready to test, and those in test that are assigned
// to me: starting a test moves an issue on, but its tester isn't done with it.
func (b *Board) toTest(issues []github.Issue, me string) []github.Issue {
	kept := []github.Issue{} // never nil: nil means not loaded yet
	for _, is := range issues {
		mine := slices.ContainsFunc(is.Assignees, func(a string) bool { return strings.EqualFold(a, me) })
		if strings.EqualFold(is.Column, b.Status) || mine {
			kept = append(kept, is)
		}
	}
	return kept
}

// cachedIssue finds a listed issue, for the page header.
func (s *Server) cachedIssue(ref prRef) github.Issue {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, is := range s.issues {
		if is.Repo == ref.Repo && is.Number == ref.Number {
			return is
		}
	}
	return github.Issue{Repo: ref.Repo, Number: ref.Number, Title: ref.key(), URL: github.IssueURL(ref.Repo, ref.Number)}
}

// handleIssue shows an issue's page: its header, then the plan and the UI
// test, loaded on their own.
func (s *Server) handleIssue(w http.ResponseWriter, r *http.Request) {
	ref, err := parseIssueRef(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if r.Header.Get("HX-Request") != "true" {
		s.renderPage(w, "test", map[string]any{"Board": s.Board, "Open": r.URL.RequestURI()})
		return
	}
	issue := s.cachedIssue(ref)
	if issue.Title == ref.key() { // not listed, e.g. opened from a link
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		if is, err := github.ViewIssue(ctx, ref.Repo, ref.Number); err == nil {
			issue = *is
		}
		cancel()
	}
	render(w, "issue", map[string]any{
		"Issue":  issue,
		"Base":   ref.path(),
		"UITest": s.UITest.Supports(ref.Repo),
		"Dir":    s.UITest.Dir(),
	})
}

// handleIssuePlan shows what a test of the issue covers: its PRs, whether
// the checkout has them, and its OpenSpec change.
func (s *Server) handleIssuePlan(w http.ResponseWriter, r *http.Request) {
	ref, ok := s.uiTestRef(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	plan, err := s.UITest.Plan(ctx, ref.Repo, ref.Number)
	if err != nil {
		log.Printf("plan of %s: %v", ref.key(), err)
		render(w, "issue-plan", map[string]any{"Base": ref.path(), "Error": err.Error()})
		return
	}
	render(w, "issue-plan", map[string]any{"Base": ref.path(), "Plan": plan, "Dir": s.UITest.Dir()})
}

// handleIssueComment posts the (possibly edited) comment of the last test
// on the issue, ticks the ACs that passed in its description, then moves the
// issue on if the form asks for it.
func (s *Server) handleIssueComment(w http.ResponseWriter, r *http.Request) {
	ref, ok := s.uiTestRef(w, r)
	if !ok {
		return
	}
	res, running, _ := s.UITest.Get(ref.key())
	body := strings.TrimSpace(r.FormValue("comment"))
	var err error
	switch {
	case res == nil || running || res.Comment == nil:
		err = errors.New("there is no finished test to comment with")
	case res.CommentURL != "":
		err = errors.New("the comment is posted already")
	case body == "":
		err = errors.New("the comment is empty")
	}
	if err == nil {
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		var url string
		url, err = github.CommentIssue(ctx, ref.Repo, ref.Number, body)
		if err == nil {
			log.Printf("commented the UI test on %s: %s", ref.key(), url)
			s.UITest.MarkCommented(ref.key(), body, url)
			err = tickACs(r.Context(), ref, res)
			if r.FormValue("move") != "" && s.Board != nil && s.Board.Tested != "" {
				err = errors.Join(err, s.moveTested(r.Context(), ref))
				w.Header().Set("HX-Trigger", "board")
			}
		}
	}
	if err != nil {
		log.Printf("comment on %s: %v", ref.key(), err)
	}
	s.renderUITest(w, ref, err, autoShot)
}

// tickACs ticks the ACs that passed in the issue's description, as it is now.
func tickACs(ctx context.Context, ref prRef, res *uitest.Result) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	issue, err := github.ViewIssue(ctx, ref.Repo, ref.Number)
	if err == nil {
		body := res.TickACs(issue.Body)
		if body == issue.Body {
			return nil
		}
		err = github.EditIssueBody(ctx, ref.Repo, ref.Number, body)
	}
	if err != nil {
		return fmt.Errorf("the comment is posted, but the ACs in the description couldn't be ticked: tick them on GitHub. (%w)", err)
	}
	return nil
}

// moveTested moves an issue to the board's column for tested issues and
// takes it off the list.
func (s *Server) moveTested(ctx context.Context, ref prRef) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	b := s.Board
	if err := github.MoveIssue(ctx, b.Owner, b.Number, ref.Repo, ref.Number, b.Tested); err != nil {
		hint := ""
		if strings.Contains(err.Error(), "scope") {
			hint = " Run `gh auth refresh -s project` once, so gh can change boards."
		}
		return fmt.Errorf("the comment is posted, but the issue couldn't be moved to %s: move it on the board.%s (%w)", b.Tested, hint, err)
	}
	log.Printf("moved %s to %s", ref.key(), b.Tested)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.issues != nil { // a new slice: the old one may be in use
		kept := []github.Issue{}
		for _, is := range s.issues {
			if is.Key() != ref.key() {
				kept = append(kept, is)
			}
		}
		s.issues = kept
	}
	return nil
}

// handleShotVerdict records your verdict on a screenshot of an issue's
// test, then shows the next one you haven't checked.
func (s *Server) handleShotVerdict(w http.ResponseWriter, r *http.Request) {
	ref, ok := s.uiTestRef(w, r)
	if !ok {
		return
	}
	file := r.PathValue("file")
	err := s.UITest.Judge(ref.key(), file, r.FormValue("verdict"), strings.TrimSpace(r.FormValue("note")))
	shot := autoShot
	if res, _, _ := s.UITest.Get(ref.key()); res != nil {
		shots := shotViews(res)
		if i := slices.IndexFunc(shots, func(sh shotView) bool { return sh.File == file }); i >= 0 {
			shot = i
			if err == nil && r.FormValue("verdict") != "" {
				shot = nextShot(shots, i)
			}
		}
	}
	s.renderUITest(w, ref, err, shot)
}

func parseIssueRef(r *http.Request) (prRef, error) {
	ref, err := parsePRRef(r)
	ref.Issue = true
	return ref, err
}
