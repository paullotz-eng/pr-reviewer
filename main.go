package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

func main() {
	home, _ := os.UserHomeDir()
	cacheDir, _ := os.UserCacheDir()
	addr := flag.String("addr", "127.0.0.1:7777", "listen address")
	repo := flag.String("repo", "", "owner/name to list PRs from (default: PRs where your review is requested)")
	limit := flag.Int("limit", 30, "number of PRs to list")
	model := flag.String("model", "", "claude model to review with (default: claude CLI default)")
	team := flag.String("team", "", "org/team-slug whose PRs get a team tag and are reviewed automatically")
	clonesRoot := flag.String("clones", filepath.Join(home, "Code"), "directory with local clones; a matching clone gives the reviewer codebase access")
	conventions := flag.String("conventions", "", "path, inside the PR's repo, of a frontend conventions doc to check frontend PRs against")
	conventionsFile := flag.String("conventions-file", "", "local conventions doc, used if the PR's repo has none at -conventions")
	storePath := flag.String("store", filepath.Join(cacheDir, "pr-reviewer", "reviews.json"), "file that keeps reviews across restarts")
	noOpen := flag.Bool("no-open", false, "don't open the browser")
	ccStyle := flag.String("cc-style", "badge", `comment prefix like the Pullpo Conventional Comments extension: "badge" (its default) or "plain"`)
	watch := flag.Duration("watch", 10*time.Minute, "how often to check for new PRs by -team members and review them automatically (0 disables)")
	cfg := configPath()
	if err := loadConfig(flag.CommandLine, cfg); err != nil {
		log.Fatal(err)
	}
	flag.Parse()
	if *ccStyle != "badge" && *ccStyle != "plain" {
		log.Fatalf("-cc-style must be badge or plain, got %q", *ccStyle)
	}
	opts := Options{Model: *model, Conventions: *conventions, ConventionsFile: *conventionsFile, ClonesRoot: *clonesRoot, PlainCC: *ccStyle == "plain"}
	opts.Usage = loadUsage(filepath.Join(filepath.Dir(*storePath), "usage.json"))

	startCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	me, err := currentUser(startCtx)
	if err != nil {
		log.Print(err)
	}
	members, org := map[string]bool{}, ""
	if *team != "" {
		org, _, _ = strings.Cut(*team, "/")
		if members, err = teamMembers(startCtx, *team); err != nil {
			log.Printf("team tagging disabled: %v", err)
		} else {
			log.Printf("team %s: %d members", *team, len(members))
		}
	}
	cancel()

	// Ctrl-C/SIGTERM cancel running reviews, so their claude process stops and
	// their checkout is removed before the app exits.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go cleanStaleCheckouts(os.TempDir(), 20*time.Minute)
	go opts.Usage.probe(ctx)

	st := loadStore(*storePath)
	runs := &runner{running: map[string]*call{}}
	// reviewPR runs a review (or waits for the one already running) and stores it.
	reviewPR := func(ctx context.Context, repo string, n int) (*Review, error) {
		key := prKey(repo, n)
		return runs.do(key, func() (*Review, error) {
			log.Printf("reviewing %s ...", key)
			start := time.Now()
			rev, err := runReview(ctx, opts, repo, n)
			if err != nil {
				return nil, err
			}
			log.Printf("reviewed %s in %s (%s): %d comments", key, time.Since(start).Round(time.Second), rev.Context, len(rev.Comments))
			st.put(key, rev)
			return st.get(key), nil
		})
	}

	if *watch > 0 && len(members) > 0 {
		w := &watcher{every: *watch, since: time.Now().Add(-24 * time.Hour), repo: *repo, org: org, me: me, members: members,
			review: reviewPR,
			known:  func(key string) bool { return st.get(key) != nil || runs.isRunning(key) }}
		go w.run(ctx)
		log.Printf("watching for new PRs by %s every %s", *team, *watch)
	}

	a := &app{repo: *repo, org: org, me: me, limit: *limit, members: members, plainCC: opts.PlainCC,
		usage: opts.Usage, store: st, runs: runs, review: reviewPR, lists: map[string][]PR{}}

	u := "http://" + *addr
	log.Printf("PR reviewer running at %s", u)
	if !*noOpen {
		go openBrowser(u)
	}
	srv := &http.Server{Addr: *addr, Handler: guard(*addr, a.routes()), BaseContext: func(net.Listener) context.Context { return ctx }}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		srv.Shutdown(sctx)
	}()
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
	log.Print("shutting down, stopping running reviews ...")
	runs.wait(10 * time.Second)
}

// guard blocks requests from other websites: DNS rebinding (foreign Host) and
// cross-site POSTs (foreign Origin, or no HX-Request header: a custom header
// forces a CORS preflight, which this server never answers, so plain HTML forms
// on other sites can't post here).
func guard(addr string, h http.Handler) http.Handler {
	_, port, _ := net.SplitHostPort(addr)
	local := func(hostport string) bool {
		host, p, err := net.SplitHostPort(hostport)
		return err == nil && p == port && (host == "127.0.0.1" || host == "localhost" || host == "::1")
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !local(r.Host) {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			o, err := url.Parse(r.Header.Get("Origin"))
			if err != nil || o.Scheme != "http" || !local(o.Host) {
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

// store keeps the latest review per PR and persists it to disk.
type store struct {
	mu      sync.Mutex
	path    string
	reviews map[string]*Review // "repo#n" -> latest review
}

func loadStore(path string) *store {
	s := &store{path: path, reviews: map[string]*Review{}}
	if b, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(b, &s.reviews); err != nil {
			log.Printf("ignoring corrupt %s: %v", path, err)
		}
	}
	return s
}

// get returns a copy, so callers can read it without holding the lock.
func (s *store) get(key string) *Review {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.reviews[key]
	if r == nil {
		return nil
	}
	c := *r
	c.Comments = slices.Clone(r.Comments)
	return &c
}

func (s *store) put(key string, r *Review) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reviews[key] = r
	s.save()
}

// markPosted records the posted (possibly edited) bodies and where they went.
func (s *store) markPosted(key string, bodies map[int]string, url string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.reviews[key]
	if r == nil {
		return
	}
	for i, body := range bodies {
		if i >= 0 && i < len(r.Comments) {
			r.Comments[i].Body, r.Comments[i].PostedURL = body, url
		}
	}
	s.save()
}

func (s *store) save() {
	b, _ := json.Marshal(s.reviews)
	err := os.MkdirAll(filepath.Dir(s.path), 0o700)
	if err == nil {
		err = os.WriteFile(s.path, b, 0o600)
	}
	if err != nil {
		log.Printf("saving reviews: %v", err)
	}
}

// configPath is $XDG_CONFIG_HOME/pr-reviewer/config, or ~/.config/pr-reviewer/config.
func configPath() string {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "pr-reviewer", "config")
}

// loadConfig sets flag defaults from "name = value" lines (# starts a comment),
// so team-specific settings stay out of the code. Command-line flags still win.
func loadConfig(fs *flag.FlagSet, path string) error {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for i, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, value, ok := strings.Cut(line, "=")
		if !ok {
			return fmt.Errorf("%s:%d: want name = value", path, i+1)
		}
		if err := fs.Set(strings.TrimSpace(name), strings.TrimSpace(value)); err != nil {
			return fmt.Errorf("%s:%d: %v", path, i+1, err)
		}
	}
	log.Printf("config: %s", path)
	return nil
}

func openBrowser(url string) {
	time.Sleep(300 * time.Millisecond)
	cmd := "xdg-open"
	if runtime.GOOS == "darwin" {
		cmd = "open"
	}
	if err := exec.Command(cmd, url).Start(); err != nil {
		fmt.Println("open", url, "in your browser")
	}
}
