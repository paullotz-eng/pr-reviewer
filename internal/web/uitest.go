package web

import (
	"errors"
	"log"
	"net/http"
	"slices"
	"strconv"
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

	// Issue tests: the screenshots to check by hand, one at a time, and the
	// comment for the issue with those verdicts.
	Shots    []shotView
	Shot     *shotView // the one shown
	Prev     int
	Next     int
	Reviewed int    // shots with a verdict
	Comment  string // markdown, or what was posted
	MoveTo   string // column posting can move the issue to, "" = none
}

// shotView is a screenshot in the carousel, with the check it belongs to.
type shotView struct {
	uitest.Shot
	Index int
	Check uitest.Check
}

// autoShot asks renderUITest for the first screenshot without a verdict.
const autoShot = -1

// shotViews lists the screenshots of a report in the order of its checks.
func shotViews(res *uitest.Result) []shotView {
	var shots []shotView
	for _, c := range res.Checks {
		for _, sh := range c.Screenshots {
			shots = append(shots, shotView{Shot: sh, Index: len(shots), Check: c})
		}
	}
	return shots
}

// nextShot is the first screenshot without a verdict after from, wrapping
// around, or from itself when all have one (0 when from is autoShot).
func nextShot(shots []shotView, from int) int {
	for i := 1; i <= len(shots); i++ {
		if j := (from + i + len(shots)) % len(shots); shots[j].Verdict == "" {
			return j
		}
	}
	return max(from, 0)
}

// renderUITest renders the section; on an issue's finished test, the
// carousel shows screenshot shot (or autoShot).
func (s *Server) renderUITest(w http.ResponseWriter, pr prRef, startErr error, shot int) {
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
	if res != nil && pr.Issue && !running {
		v.Comment = or(res.Posted, res.Markdown())
		v.Shots = shotViews(res)
		if s.Board != nil {
			v.MoveTo = s.Board.Tested
		}
		if n := len(v.Shots); n > 0 {
			if shot < 0 || shot >= n {
				shot = nextShot(v.Shots, autoShot)
			}
			v.Shot, v.Prev, v.Next = &v.Shots[shot], (shot+n-1)%n, (shot+1)%n
			for _, sh := range v.Shots {
				if sh.Verdict != "" {
					v.Reviewed++
				}
			}
		}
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
		shot, err := strconv.Atoi(r.URL.Query().Get("shot"))
		if err != nil {
			shot = autoShot
		}
		s.renderUITest(w, pr, nil, shot)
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
	s.renderUITest(w, pr, err, autoShot)
}

func (s *Server) handleUITestStop(w http.ResponseWriter, r *http.Request) {
	pr, ok := s.uiTestRef(w, r)
	if !ok {
		return
	}
	s.UITest.Stop(pr.key())
	s.UITest.Wait(10 * time.Second)
	s.renderUITest(w, pr, nil, autoShot)
}

var errNoUITest = errors.New("UI tests are off for this repo")
