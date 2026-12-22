// Package web is the app's UI: Go templates rendered on the server and
// swapped into the page by htmx.
package web

import (
	"bytes"
	"context"
	"embed"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"maps"
	"math"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"pr-reviewer/internal/claude"
	"pr-reviewer/internal/github"
	"pr-reviewer/internal/review"
	"pr-reviewer/internal/standup"
	"pr-reviewer/internal/uitest"
)

// This file has the server and its routes; list.go the PR list in the
// sidebar; review.go the review pane; uitest.go the UI test section; mine.go
// your own PRs and their review threads; merge.go what they need to merge;
// standup.go the standup note; test.go the issues ready to test.

var (
	//go:embed templates
	templateFS embed.FS
	//go:embed static
	staticFS embed.FS

	templates = template.Must(template.New("").Funcs(templateFuncs).ParseFS(templateFS, "templates/*.html"))
)

// Server is the web app.
type Server struct {
	Repo     string // list PRs from this repo only ("" = where your review is requested)
	Org      string // the team's org, for searches
	Me       string // your GitHub login
	Limit    int    // how many PRs to list
	Members  map[string]bool
	Usage    *claude.UsageTracker
	Reviewer *review.Reviewer
	Drafter  *review.Drafter // drafts answers to review threads on your PRs
	Standups *standup.Notes
	UITest   *uitest.Tester  // tests PRs and issues on the local stack (nil = off)
	Board    *Board          // the board column of issues ready to test (nil = off)
	Favicon  []byte          // SVG
	Ctx      context.Context // the app's lifetime: Claude jobs run on it, not on the request (nil = never cancelled)

	mu       sync.Mutex
	lists    map[string][]github.PR // PR lists by GitHub search query ("" = the default list)
	mine     []github.MyPR          // your open PRs (nil = not loaded yet)
	approved []github.Approval      // open PRs you approved (nil = not loaded yet)
	merges   map[string]mergeEntry  // merge status of your PRs, by PR key
	issues   []github.Issue         // the issues ready to test (nil = not loaded yet)
}

// job returns a context for a Claude job (review, draft, standup note). It
// outlives the request, so leaving the page doesn't kill the job: opening it
// again joins the running one. Quitting the app still cancels it.
func (s *Server) job(timeout time.Duration) (context.Context, context.CancelFunc) {
	ctx := s.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithTimeout(ctx, timeout)
}

// Handler serves the app on addr, refusing requests from other websites.
func (s *Server) Handler(addr string) http.Handler {
	return guard(addr, s.routes())
}

func (s *Server) routes() *http.ServeMux {
	static, _ := fs.Sub(staticFS, "static")
	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))
	mux.HandleFunc("GET /favicon.svg", s.handleFavicon)
	mux.HandleFunc("GET /usage", s.handleUsage)

	mux.HandleFunc("GET /{$}", s.handleIndex)
	mux.HandleFunc("GET /prs", s.handlePRs)
	mux.HandleFunc("GET /mine", s.handleMine)
	mux.HandleFunc("GET /mine/prs", s.handleMinePRs)
	mux.HandleFunc("GET /standup", s.handleStandup)
	mux.HandleFunc("POST /standup/note", s.handleStandupNote)
	mux.HandleFunc("GET /test", s.handleTest)
	mux.HandleFunc("GET /test/issues", s.handleTestIssues)

	mux.HandleFunc("GET /pr/{owner}/{name}/{n}", s.handlePR)
	mux.HandleFunc("POST /pr/{owner}/{name}/{n}/review", s.handleReview)
	mux.HandleFunc("POST /pr/{owner}/{name}/{n}/comment/{i}", s.handleComment)
	mux.HandleFunc("POST /pr/{owner}/{name}/{n}/submit", s.handleSubmit)
	mux.HandleFunc("GET /pr/{owner}/{name}/{n}/uitest", s.handleUITest)
	mux.HandleFunc("POST /pr/{owner}/{name}/{n}/uitest", s.handleUITestStart)
	mux.HandleFunc("POST /pr/{owner}/{name}/{n}/uitest/stop", s.handleUITestStop)
	mux.HandleFunc("GET /pr/{owner}/{name}/{n}/uitest/shot/{file}", s.handleUITestShot)
	mux.HandleFunc("GET /pr/{owner}/{name}/{n}/merge", s.handleMerge)
	mux.HandleFunc("GET /pr/{owner}/{name}/{n}/threads", s.handleThreads)
	mux.HandleFunc("POST /pr/{owner}/{name}/{n}/threads/{id}/draft", s.handleThreadDraft)
	mux.HandleFunc("POST /pr/{owner}/{name}/{n}/threads/{id}/reply", s.handleThreadReply)
	mux.HandleFunc("POST /pr/{owner}/{name}/{n}/threads/{id}/resolve", s.handleThreadResolve)

	mux.HandleFunc("GET /issue/{owner}/{name}/{n}", s.handleIssue)
	mux.HandleFunc("GET /issue/{owner}/{name}/{n}/plan", s.handleIssuePlan)
	mux.HandleFunc("GET /issue/{owner}/{name}/{n}/uitest", s.handleUITest)
	mux.HandleFunc("POST /issue/{owner}/{name}/{n}/uitest", s.handleUITestStart)
	mux.HandleFunc("POST /issue/{owner}/{name}/{n}/uitest/stop", s.handleUITestStop)
	mux.HandleFunc("GET /issue/{owner}/{name}/{n}/uitest/shot/{file}", s.handleUITestShot)
	mux.HandleFunc("POST /issue/{owner}/{name}/{n}/comment", s.handleIssueComment)
	mux.HandleFunc("POST /issue/{owner}/{name}/{n}/uitest/shots/{file}", s.handleShotVerdict)
	return mux
}

// guard blocks requests from other websites: DNS rebinding (foreign Host) and
// cross-site POSTs (foreign Origin, or no HX-Request header: a custom header
// forces a CORS preflight, which this server never answers, so plain HTML forms
// on other sites can't post here).
func guard(addr string, h http.Handler) http.Handler {
	_, port, _ := net.SplitHostPort(addr)
	isLocal := func(hostport string) bool {
		host, p, err := net.SplitHostPort(hostport)
		return err == nil && p == port && (host == "127.0.0.1" || host == "localhost" || host == "::1")
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isLocal(r.Host) {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			origin, err := url.Parse(r.Header.Get("Origin"))
			if err != nil || origin.Scheme != "http" || !isLocal(origin.Host) {
				http.Error(w, "forbidden origin", http.StatusForbidden)
				return
			}
			if r.Header.Get("HX-Request") != "true" {
				http.Error(w, "missing HX-Request header", http.StatusForbidden)
				return
			}
		}
		h.ServeHTTP(w, r)
	})
}

// render writes a template. It renders to a buffer first, so a template error
// doesn't leave half a page.
func render(w http.ResponseWriter, name string, data any) {
	var buf bytes.Buffer
	if err := templates.ExecuteTemplate(&buf, name, data); err != nil {
		log.Printf("render %s: %v", name, err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(buf.Bytes())
}

// renderPage renders the whole page for a view: "review" (PRs to review),
// "mine", "standup" or "test".
func (s *Server) renderPage(w http.ResponseWriter, view string, data map[string]any) {
	page := map[string]any{"View": view, "Usage": newUsageView(s.Usage.Get(), time.Now())}
	maps.Copy(page, data)
	render(w, "index.html", page)
}

var templateFuncs = template.FuncMap{
	"ago":        ago,
	"verdict":    review.VerdictText,
	"labelColor": review.LabelColor,
	"location": func(c review.Comment) string {
		if c.File == "" {
			return "general"
		}
		return fmt.Sprintf("%s:%d", c.File, c.Line)
	},
	// A challenge reads "outcome: reason".
	"challengeOutcome":  func(s string) string { outcome, _, _ := strings.Cut(s, ": "); return outcome },
	"challengeReason":   func(s string) string { _, reason, _ := strings.Cut(s, ": "); return reason },
	"short":             func(sha string) string { return sha[:min(7, len(sha))] },
	"diffLines":         diffLines,
	"openState":         func(pr github.MyPR) string { return standup.OpenState(pr, time.Now()) },
	"plural":            plural,
	"join":              strings.Join,
	"needs":             needs,
	"repoName":          func(repo string) string { _, name, _ := strings.Cut(repo, "/"); return name },
	"ownerName":         ownerName,
	"ownerGroupsByNeed": ownerGroupsByNeed,
	"mergeState":        mergeState,
	"approvalsText":     approvalsText,
	"inc":               func(i int) int { return i + 1 },
}

// plural is "1 thread", "2 threads".
func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

// option is a choice in a <select>.
type option struct{ Value, Label string }

// diffLine is a line of a unified diff; Kind ("add", "del", "hunk", "file" or
// "") picks its colour.
type diffLine struct{ Kind, Text string }

func diffLines(diff string) []diffLine {
	var lines []diffLine
	for _, l := range strings.Split(strings.TrimRight(diff, "\n"), "\n") {
		kind := ""
		switch {
		case strings.HasPrefix(l, "+++"), strings.HasPrefix(l, "---"), strings.HasPrefix(l, "diff --git"):
			kind = "file"
		case strings.HasPrefix(l, "@@"):
			kind = "hunk"
		case strings.HasPrefix(l, "+"):
			kind = "add"
		case strings.HasPrefix(l, "-"):
			kind = "del"
		}
		lines = append(lines, diffLine{kind, l})
	}
	return lines
}

// or returns s, or fallback if s is empty.
func or(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}

// ago says how long ago t was, like "5m ago".
func ago(t time.Time) string {
	d := time.Since(t)
	switch {
	case d >= 24*time.Hour:
		return fmt.Sprintf("%dd ago", d/(24*time.Hour))
	case d >= time.Hour:
		return fmt.Sprintf("%dh ago", d/time.Hour)
	case d >= time.Minute:
		return fmt.Sprintf("%dm ago", d/time.Minute)
	}
	return "just now"
}

func (s *Server) handleFavicon(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/svg+xml")
	w.Write(s.Favicon)
}

func (s *Server) handleUsage(w http.ResponseWriter, r *http.Request) {
	render(w, "usage", newUsageView(s.Usage.Get(), time.Now()))
}

// usageView is the plan usage bar in the sidebar. Usage is only known after a
// claude call, so it can lag behind.
type usageView struct {
	Known   bool
	Windows []usageWindowView
}

type usageWindowView struct {
	Name  string // "5h" or "week"
	Title string // tooltip
	Level string // "", "warn" or "crit", for the bar colour
	Pct   int    // used
	Left  int
}

func newUsageView(u claude.Usage, now time.Time) usageView {
	names := map[string]string{"five_hour": "5h", "seven_day": "week"}
	v := usageView{Known: len(u.Windows) > 0}
	for _, key := range slices.Sorted(maps.Keys(u.Windows)) {
		w := u.Windows[key]
		wv := usageWindowView{Name: or(names[key], key), Title: "window has reset since last check"}
		if w.ResetsAt > now.Unix() {
			wv.Pct = int(math.Round(w.Utilization * 100))
			resets := time.Unix(w.ResetsAt, 0).Format("Mon 15:04")
			wv.Title = fmt.Sprintf("%d%% used, resets %s", wv.Pct, resets)
		}
		wv.Left = 100 - wv.Pct
		switch {
		case wv.Pct >= 90:
			wv.Level = "crit"
		case wv.Pct >= 70:
			wv.Level = "warn"
		}
		v.Windows = append(v.Windows, wv)
	}
	return v
}
