package web

import (
	"errors"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"

	"pr-reviewer/internal/uitest"
)

// The UI test section above the review, or on an issue's page: test the PR or
// issue in a browser on the local stack. A test runs in the background; the
// section polls while it runs.

type uiTestView struct {
	Issue   bool   // an issue's test, which ends in a comment for the issue
	Base    string // the PR's (or issue's) URL in this app
	URL     string // the local stack
	Dir     string // the checkout it runs from
	Result  *uitest.Result
	Running bool
	Busy    string // the PR being tested, if it's another one
	Error   string // starting failed
	Elapsed string // how long the running test has run
	Counts  map[string]int
	Checks  []uitest.Check // failed first, then not run, then passed
}

func (s *Server) renderUITest(w http.ResponseWriter, pr prRef, startErr error) {
	res, running, busy := s.UITest.Get(pr.key())
	v := uiTestView{
		Issue:   pr.Issue,
		Base:    pr.path(),
		URL:     s.UITest.URL(),
		Dir:     s.UITest.Dir(),
		Result:  res,
		Running: running,
		Counts:  map[string]int{},
	}
	if busy != pr.key() {
		v.Busy = busy
	}
	if startErr != nil {
		v.Error = startErr.Error()
	}
	if running {
		v.Elapsed = time.Since(s.UITest.Started()).Round(time.Second).String()
	}
	if res != nil {
		for _, c := range res.Checks {
			v.Counts[c.Result]++
		}
		order := map[string]int{"fail": 0, "not_run": 1, "pass": 2}
		v.Checks = slices.Clone(res.Checks)
		slices.SortStableFunc(v.Checks, func(a, b uitest.Check) int { return order[a.Result] - order[b.Result] })
	}
	render(w, "uitest", v)
}

// uiTestRef parses the PR or issue of a UI test request; it fails when its
// repo isn't the one the local stack runs.
func (s *Server) uiTestRef(w http.ResponseWriter, r *http.Request) (prRef, bool) {
	pr, err := parsePRRef(r)
	pr.Issue = strings.HasPrefix(r.URL.Path, "/issue/")
	if err == nil && !s.UITest.Supports(pr.Repo) {
		err = errNoUITest
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return prRef{}, false
	}
	return pr, true
}

func (s *Server) handleUITest(w http.ResponseWriter, r *http.Request) {
	if pr, ok := s.uiTestRef(w, r); ok {
		s.renderUITest(w, pr, nil)
	}
}

// handleUITestShot serves a screenshot of a PR's last UI test.
func (s *Server) handleUITestShot(w http.ResponseWriter, r *http.Request) {
	pr, ok := s.uiTestRef(w, r)
	if !ok {
		return
	}
	res, _, _ := s.UITest.Get(pr.key())
	path := ""
	if res != nil {
		path = res.Screenshot(r.PathValue("file"))
	}
	if path == "" {
		http.NotFound(w, r)
		return
	}
	http.ServeFile(w, r, path)
}

func (s *Server) handleUITestStart(w http.ResponseWriter, r *http.Request) {
	pr, ok := s.uiTestRef(w, r)
	if !ok {
		return
	}
	start := s.UITest.Start
	if pr.Issue {
		start = s.UITest.StartIssue
	}
	err := start(r.Context(), pr.Repo, pr.Number)
	if err != nil {
		log.Printf("UI test of %s: %v", pr.key(), err)
	}
	s.renderUITest(w, pr, err)
}

func (s *Server) handleUITestStop(w http.ResponseWriter, r *http.Request) {
	pr, ok := s.uiTestRef(w, r)
	if !ok {
		return
	}
	s.UITest.Stop(pr.key())
	s.UITest.Wait(10 * time.Second)
	s.renderUITest(w, pr, nil)
}

var errNoUITest = errors.New("UI tests are off for this repo")
