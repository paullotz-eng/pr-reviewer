// Command pr-reviewer is a local web app, and a terminal one with "tui": it lists open pull requests, has
// Claude review the one you pick, and posts the comments you choose to GitHub.
package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	tea "charm.land/bubbletea/v2"

	"pr-reviewer/internal/claude"
	"pr-reviewer/internal/db"
	"pr-reviewer/internal/github"
	"pr-reviewer/internal/prlist"
	"pr-reviewer/internal/review"
	"pr-reviewer/internal/standup"
	"pr-reviewer/internal/tui"
	"pr-reviewer/internal/uitest"
	"pr-reviewer/internal/watch"
	"pr-reviewer/internal/web"
)

// The owl. It also signs posted comments, by URL, so it stays in the repo root.
//
//go:embed avatar.svg
var avatarSVG []byte

func main() {
	// "pr-reviewer tui [flags]" runs in the terminal instead of the browser.
	terminal := len(os.Args) > 1 && os.Args[1] == "tui"
	if terminal {
		os.Args = append(os.Args[:1], os.Args[2:]...)
	}
	s := parseSettings()
	dataDir := filepath.Dir(s.store)
	store, err := db.Open(s.store)
	if err != nil {
		log.Fatal(err)
	}
	defer store.Close()
	importJSON(store, dataDir)
	usage := claude.LoadUsage(store)
	opts := review.Options{
		Claude:          &claude.Client{Model: s.model, Usage: usage},
		Conventions:     s.conventions,
		ConventionsFile: s.conventionsFile,
		ClonesRoot:      s.clones,
		PlainCC:         s.ccStyle == "plain",
	}
	me, org, members := lookupTeam(s.team)

	// Ctrl-C/SIGTERM cancel running reviews, so their claude process stops and
	// their checkout is removed before the app exits.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go review.CleanStaleCheckouts(os.TempDir(), 20*time.Minute)

	reviewer := review.NewReviewer(opts, store)
	prs := &prlist.List{
		Repo:     s.repo,
		Org:      org,
		Me:       me,
		Limit:    s.limit,
		Members:  members,
		Reviewer: reviewer,
	}
	mine := &prlist.Mine{Repo: s.repo, Org: org, Me: me, Reviewer: reviewer}
	if terminal {
		runTUI(ctx, tui.App{PRs: prs, Mine: mine, Reviewer: reviewer, Usage: usage}, filepath.Join(dataDir, "tui.log"))
		return
	}

	go usage.Probe(ctx)
	drafter := review.NewDrafter(opts, store)
	standups := standup.NewNotes(standup.Options{
		Claude: &claude.Client{Model: s.standupModel, Usage: usage},
		Me:     me,
		Repo:   s.repo,
		Org:    org,
	}, store)

	if s.watch > 0 && len(members) > 0 {
		w := &watch.Watcher{
			Every:   s.watch,
			Since:   time.Now().Add(-24 * time.Hour),
			Repo:    s.repo,
			Org:     org,
			Me:      me,
			Members: members,
			Review:  reviewer.Review,
			Known:   reviewer.Known,
		}
		go w.Run(ctx)
		log.Printf("watching for new PRs by %s every %s", s.team, s.watch)
	}

	if s.slackChannels != "" {
		token, err := slackToken(s.slackTokenFile)
		if err != nil {
			log.Printf("Slack watching disabled: no token: %v", err)
		} else {
			channels := strings.Split(strings.ReplaceAll(s.slackChannels, " ", ""), ",")
			sl := &watch.Slack{
				Token:    token,
				Channels: channels,
				Every:    time.Minute,
				Since:    time.Now().Add(-24 * time.Hour),
				Org:      org,
				Me:       me,
				Review:   reviewer.Review,
				Known:    reviewer.Known,
			}
			go sl.Run(ctx)
			log.Printf("watching Slack channels %s for PR links", strings.Join(channels, ", "))
		}
	}

	var tester *uitest.Tester
	if s.uiTestURL != "" && s.uiTestDir != "" {
		var err error
		tester, err = uitest.New(ctx, uitest.Options{
			Claude: opts.Claude,
			URL:    s.uiTestURL,
			Dir:    s.uiTestDir,
			Notes:  s.uiTestNotes,
			Team:   s.uiTestTeam,
		}, store, filepath.Join(dataDir, "ui-tests"))
		if err != nil {
			log.Printf("UI tests disabled: %v", err)
		}
	}

	var board *web.Board
	if s.testBoard != "" {
		var err error
		if board, err = web.ParseBoard(s.testBoard, s.testStatus); err != nil {
			log.Fatalf("-test-board: %v", err)
		}
		board.InTest, board.Tested = s.inTestStatus, s.testedStatus
	}

	server := &web.Server{
		Repo:     s.repo,
		Org:      org,
		Me:       me,
		PRs:      prs,
		Mine:     mine,
		Usage:    usage,
		Reviewer: reviewer,
		Drafter:  drafter,
		Standups: standups,
		UITest:   tester,
		Board:    board,
		Favicon:  avatarSVG,
		Ctx:      ctx,
	}
	serve(ctx, s.addr, server.Handler(s.addr), !s.noOpen)

	log.Print("shutting down, stopping running reviews and UI tests ...")
	reviewer.Wait(10 * time.Second)
	drafter.Wait(10 * time.Second)
	tester.Wait(10 * time.Second)
}

// runTUI runs the app in the terminal, with the log in a file: it would write
// over the screen. It doesn't watch for new PRs, so running it next to the web
// app doesn't review them twice.
func runTUI(ctx context.Context, app tui.App, logPath string) {
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		log.Fatal(err)
	}
	defer f.Close()
	log.SetOutput(f)
	ctx, stop := context.WithCancel(ctx)
	err = app.Run(ctx)
	stop() // running reviews stop their claude process and remove their checkout
	app.Reviewer.Wait(10 * time.Second)
	if err != nil && !errors.Is(err, tea.ErrProgramKilled) {
		fmt.Fprintln(os.Stderr, err)
	}
}

// importJSON moves the JSON files the app kept before SQLite into the
// database, once: each is renamed to .imported afterwards.
func importJSON(d *db.DB, dir string) {
	db.NewTable[review.Review](d, "reviews").Import(filepath.Join(dir, "reviews.json"), "")
	db.NewTable[review.Draft](d, "drafts").Import(filepath.Join(dir, "drafts.json"), "")
	db.NewTable[standup.Note](d, "standups").Import(filepath.Join(dir, "standups.json"), "")
	db.NewTable[uitest.Result](d, "uitests").Import(filepath.Join(dir, "uitests.json"), "")
	db.NewTable[claude.Usage](d, "usage").Import(filepath.Join(dir, "usage.json"), claude.UsageKey)
}

// lookupTeam returns your GitHub login, and the org and members of team
// ("org/team-slug"). Without a team, or if it can't be read, members is empty.
func lookupTeam(team string) (me, org string, members map[string]bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	// launchd starts us at login, often before the network is up: wait for it,
	// or the login stays unknown (no standups) and the team empty (no watcher).
	me, err := github.CurrentUser(ctx)
	for err != nil && ctx.Err() == nil {
		log.Printf("%v (retrying)", err)
		select {
		case <-ctx.Done():
		case <-time.After(10 * time.Second):
			me, err = github.CurrentUser(ctx)
		}
	}
	if err != nil {
		log.Print(err)
	}
	if team == "" {
		return me, "", map[string]bool{}
	}
	org, _, _ = strings.Cut(team, "/")
	members, err = github.TeamMembers(ctx, team)
	if err != nil {
		log.Printf("team tagging disabled: %v", err)
		return me, org, map[string]bool{}
	}
	log.Printf("team %s: %d members", team, len(members))
	return me, org, members
}

// serve runs the web app on addr until ctx is cancelled.
func serve(ctx context.Context, addr string, h http.Handler, open bool) {
	url := "http://" + addr
	log.Printf("PR reviewer running at %s", url)
	if open {
		go openBrowser(url)
	}

	srv := &http.Server{
		Addr:        addr,
		Handler:     h,
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		srv.Shutdown(shutdownCtx)
	}()
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

func openBrowser(url string) {
	time.Sleep(300 * time.Millisecond) // let the server start listening
	cmd := "xdg-open"
	if runtime.GOOS == "darwin" {
		cmd = "open"
	}
	if err := exec.Command(cmd, url).Start(); err != nil {
		fmt.Println("open", url, "in your browser")
	}
}
