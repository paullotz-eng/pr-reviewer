// Package web is the app on your phone: a small server with pages made for a
// phone screen, installable as a PWA. It shows the same lists, reviews and
// test reports as the terminal UI, and can review and submit from there.
package web

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"net/http"
	"os"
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

// This file has the server, the login and the refreshing; lists.go the four
// tabs; pr.go a PR's review and diff, and one of your own PRs; text.go helpers
// for the templates.

var (
	//go:embed templates
	templateFS embed.FS
	//go:embed static
	staticFS embed.FS

	templates = template.Must(template.New("").Funcs(funcs).ParseFS(templateFS, "templates/*.html"))
)

// Server is the web app. Everything but the login needs Code.
type Server struct {
	Code     string // what you log in with
	Ctx      context.Context
	Me       string // your GitHub login
	PRs      *prlist.List
	Mine     *prlist.Mine
	ToTest   *totest.List
	Tester   *uitest.Tester // nil = UI tests are off
	Reviewer *review.Reviewer
	Hidden   *queue.Hidden

	posting sync.Mutex // one submit at a time, so a double tap can't post twice

	mu         sync.Mutex
	refreshing bool
	tried      time.Time         // when the last refresh started
	errs       map[string]error  // of the last refresh, by list
	failed     map[string]string // why the last review of a PR failed, by PR key
}

// LoadCode returns the login code kept in path, and makes one the first time.
func LoadCode(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err == nil {
		if code := strings.TrimSpace(string(b)); code != "" {
			return code, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	code := rand.Text()
	return code, os.WriteFile(path, []byte(code+"\n"), 0o600)
}

// Handler serves the app.
func (s *Server) Handler() http.Handler {
	app := http.NewServeMux()
	app.HandleFunc("GET /{$}", s.queuePage)
	app.HandleFunc("GET /reviews", s.reviewsPage)
	app.HandleFunc("GET /test", s.testPage)
	app.HandleFunc("GET /mine", s.minePage)
	app.HandleFunc("POST /refresh", s.refreshNow)
	app.HandleFunc("POST /hide", s.hide)
	app.HandleFunc("GET /pr/{owner}/{name}/{n}", s.prPage)
	app.HandleFunc("GET /pr/{owner}/{name}/{n}/diff", s.diffPage)
	app.HandleFunc("POST /pr/{owner}/{name}/{n}/review", s.runReview)
	app.HandleFunc("POST /pr/{owner}/{name}/{n}/submit", s.submit)
	app.HandleFunc("GET /mine/{owner}/{name}/{n}", s.minePRPage)
	app.HandleFunc("POST /mine/{owner}/{name}/{n}/merge-queue", s.mergeQueue)
	app.HandleFunc("GET /report/{owner}/{name}/{n}", s.reportPage)

	static, _ := fs.Sub(staticFS, "static")
	files := http.FileServerFS(static)
	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.StripPrefix("/static/", files))
	mux.Handle("GET /sw.js", files) // at the root, else it only covers /static/
	mux.HandleFunc("GET /login", func(w http.ResponseWriter, _ *http.Request) { render(w, http.StatusOK, "login", nil) })
	mux.HandleFunc("POST /login", s.login)
	mux.Handle("/", s.loggedIn(app))
	return headers(http.NewCrossOriginProtection().Handler(mux))
}

func headers(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		w.Header().Set("Content-Security-Policy", "default-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("Cache-Control", "no-store") // private code stays out of the phone's cache
		if strings.HasPrefix(r.URL.Path, "/static/") {
			w.Header().Set("Cache-Control", "no-cache")
		}
		h.ServeHTTP(w, r)
	})
}

const cookie = "worklist"

func (s *Server) valid(code string) bool {
	return s.Code != "" && subtle.ConstantTimeCompare([]byte(code), []byte(s.Code)) == 1
}

func (s *Server) loggedIn(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie(cookie); err != nil || !s.valid(c.Value) {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		h.ServeHTTP(w, r)
	})
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	code := strings.ToUpper(strings.TrimSpace(r.PostFormValue("code")))
	if !s.valid(code) {
		log.Print("web: login with a wrong code")
		render(w, http.StatusUnauthorized, "login", "That code is wrong.")
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: cookie, Value: code, Path: "/", MaxAge: 180 * 24 * 60 * 60, HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https",
	})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// page is what every page shows around its content.
type page struct {
	Title string
	Tab   string // the tab it is, "" = a page inside one
	Poll  bool   // something is loading: look again soon
	Note  string // done
	Err   string // failed
	Data  any
}

func render(w http.ResponseWriter, code int, name string, data any) {
	var b bytes.Buffer // so an error doesn't leave half a page
	if err := templates.ExecuteTemplate(&b, name, data); err != nil {
		log.Printf("web: %s: %v", name, err)
		http.Error(w, "This page is broken, see worklist.log.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	w.Write(b.Bytes())
}

func fail(w http.ResponseWriter, code int, err error) {
	render(w, code, "error", page{Title: "Something went wrong", Err: err.Error()})
}

// job is a context for work that goes on when the phone is locked. Stopping the
// server cancels it.
func (s *Server) job(timeout time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(cmp.Or[context.Context](s.Ctx, context.Background()), timeout)
}

// fresh is how old the lists can be before looking at one refreshes them.
// Nothing is refreshed while nobody looks.
const fresh = time.Minute

// refresh refreshes the lists in the background if they are old, or if now is
// set, and says whether that is running.
func (s *Server) refresh(now bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refreshing {
		return true
	}
	if !now && time.Since(s.tried) < fresh || !github.LimitedUntil().IsZero() {
		return false
	}
	s.refreshing, s.tried = true, time.Now()
	go func() {
		ctx, cancel := s.job(90 * time.Second)
		defer cancel()
		var reviews, mine, issues error
		var wg sync.WaitGroup
		wg.Go(func() { _, reviews = s.PRs.Load(ctx, prlist.Filter{}, true) })
		wg.Go(func() { _, mine = s.Mine.Load(ctx, true) })
		if s.board() {
			wg.Go(func() { _, issues = s.ToTest.Load(ctx, true) })
		}
		wg.Wait()
		s.mu.Lock()
		defer s.mu.Unlock()
		s.refreshing = false
		s.errs = map[string]error{"To review": reviews, "My PRs": mine, "To test": issues}
	}()
	return true
}

func (s *Server) board() bool { return s.ToTest != nil && s.ToTest.Board != nil }

func (s *Server) refreshNow(w http.ResponseWriter, r *http.Request) {
	s.refresh(true)
	to := r.PostFormValue("tab")
	if to != "/reviews" && to != "/test" && to != "/mine" {
		to = "/"
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// state is how current the lists are, for their header: when they were loaded
// if that is a while ago, and what couldn't be loaded.
func (s *Server) state() (asOf, problem string) {
	oldest := time.Now()
	loaded := []time.Time{s.PRs.Loaded(), s.Mine.Loaded()}
	if s.board() {
		loaded = append(loaded, s.ToTest.Loaded())
	}
	for _, t := range loaded {
		if !t.IsZero() && t.Before(oldest) {
			oldest = t
		}
	}
	if time.Since(oldest) > 5*time.Minute {
		asOf = "as of " + ago(oldest)
	}
	var out []string
	if until := github.LimitedUntil(); !until.IsZero() {
		out = append(out, "GitHub's rate limit is used up until "+until.Local().Format("15:04")+".")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, name := range []string{"To review", "My PRs", "To test"} {
		if err := s.errs[name]; err != nil {
			out = append(out, fmt.Sprintf("%s couldn't be loaded: %v", name, err))
		}
	}
	return asOf, strings.Join(out, " ")
}
