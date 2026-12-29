// Command pr-reviewer is a terminal app: it lists open pull requests, has
// Claude review the one you pick, and posts the comments you choose to GitHub.
// It also shows which of your PRs can merge, and tests issues in a browser.
package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	tea "charm.land/bubbletea/v2"

	"pr-reviewer/internal/agent"
	"pr-reviewer/internal/circleci"
	"pr-reviewer/internal/cli"
	"pr-reviewer/internal/db"
	"pr-reviewer/internal/github"
	"pr-reviewer/internal/prlist"
	"pr-reviewer/internal/queue"
	"pr-reviewer/internal/review"
	"pr-reviewer/internal/tasks"
	"pr-reviewer/internal/totest"
	"pr-reviewer/internal/tui"
	"pr-reviewer/internal/uitest"
	"pr-reviewer/internal/watch"
)

func main() {
	// "pr-reviewer tui" still works, from when there was a web app too.
	if len(os.Args) > 1 && os.Args[1] == "tui" {
		os.Args = append(os.Args[:1], os.Args[2:]...)
	}
	s := parseSettings()
	if flag.Arg(0) == "help" {
		fmt.Print(cli.Help)
		return
	}
	dataDir := filepath.Dir(s.store)
	store, err := db.Open(s.store)
	if err != nil {
		log.Fatal(err)
	}
	defer store.Close()
	importJSON(store, dataDir)
	var usage *agent.UsageTracker // only claude reports it
	if s.agent == "claude" && s.agentCommand == "" {
		usage = agent.LoadUsage(store)
	}
	ai, err := agent.New(s.agent, s.agentCommand, s.model, usage)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return
	}
	opts := review.Options{
		Agent:           ai,
		Conventions:     s.conventions,
		ConventionsFile: s.conventionsFile,
		ClonesRoot:      s.clones,
		PlainCC:         s.ccStyle == "plain",
		CircleCI:        &circleci.Client{Token: circleci.Token(s.circleTokenFile)},
		Learn:           s.learn,
	}
	// Ctrl-C/SIGTERM cancel running reviews, so their claude process stops and
	// their checkout is removed before the app exits.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	logFile, err := os.OpenFile(filepath.Join(dataDir, "pr-reviewer.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		log.Fatal(err)
	}
	defer logFile.Close()
	command := flag.NArg() > 0
	if command { // the terminal app logs there once it has read your team
		log.SetOutput(logFile)
	}

	go review.CleanStaleCheckouts(os.TempDir(), 20*time.Minute)

	reviewer := review.NewReviewer(opts, store)
	var tester *uitest.Tester
	if s.uiTestURL != "" && s.uiTestDir != "" {
		var err error
		tester, err = uitest.New(ctx, uitest.Options{
			Agent: opts.Agent,
			URL:   s.uiTestURL,
			Dir:   s.uiTestDir,
			Notes: s.uiTestNotes,
			Team:  s.uiTestTeam,
		}, store, filepath.Join(dataDir, "ui-tests"))
		if err != nil {
			log.Printf("UI tests disabled: %v", err)
		}
	}

	var board *totest.Board
	if s.testBoard != "" {
		var err error
		if board, err = totest.ParseBoard(s.testBoard, s.testStatus); err != nil {
			fmt.Fprintf(os.Stderr, "-test-board: %v\n", err)
			return
		}
		board.InTest, board.Tested = s.inTestStatus, s.testedStatus
		board.Todo, board.Doing, board.Limit = s.todoStatus, s.doingStatus, s.doingLimit
	}

	toTest := &totest.List{Board: board, Tester: tester}
	lists := func(me, org string, members map[string]bool) (*prlist.List, *prlist.Mine) {
		return &prlist.List{Repo: s.repo, Org: org, Me: me, Limit: s.limit, Members: members, Reviewer: reviewer},
			&prlist.Mine{Repo: s.repo, Org: org, Me: me, Reviewer: reviewer}
	}

	if command {
		c := cli.App{
			Repo: cmp.Or(s.repo, tester.Repo()), Reviewer: reviewer, Tester: tester, Hidden: queue.NewHidden(store), ToTest: toTest,
			Lists: func() (*prlist.List, *prlist.Mine) { return lists(lookupTeam(s.team)) },
			Me:    github.CurrentUser,
		}
		code := c.Run(ctx, flag.Args(), os.Stdout)
		stop()
		reviewer.Wait(10 * time.Second)
		tester.Wait(10 * time.Second)
		store.Close()
		os.Exit(code)
	}

	me, org, members := lookupTeam(s.team)
	log.SetOutput(logFile) // from here on: it would write over the screen
	toTest.Me = me
	prs, mine := lists(me, org, members)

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

	app := tui.App{Tasks: tasks.New(store), Hidden: queue.NewHidden(store), PRs: prs, Mine: mine, ToTest: toTest, Tester: tester, Reviewer: reviewer, Usage: usage, Agent: ai.Name()}
	if s.notify {
		app.Notify = watch.Notify
	}
	err = app.Run(ctx)
	stop() // cancels ctx: reviews and tests stop their claude process and clean up
	reviewer.Wait(10 * time.Second)
	tester.Wait(10 * time.Second)
	if err != nil && !errors.Is(err, tea.ErrProgramKilled) {
		fmt.Fprintln(os.Stderr, err)
	}
}

// importJSON moves the JSON files the app kept before SQLite into the
// database, once: each is renamed to .imported afterwards.
func importJSON(d *db.DB, dir string) {
	db.NewTable[review.Review](d, "reviews").Import(filepath.Join(dir, "reviews.json"), "")
	db.NewTable[uitest.Result](d, "uitests").Import(filepath.Join(dir, "uitests.json"), "")
	db.NewTable[agent.Usage](d, "usage").Import(filepath.Join(dir, "usage.json"), agent.UsageKey)
}

// lookupTeam returns your GitHub login, and the org and members of team
// ("org/team-slug"). Without a team, or if it can't be read, members is empty.
func lookupTeam(team string) (me, org string, members map[string]bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Offline for a moment? Without your login there are no My PRs, and without
	// the team no watcher: wait a little.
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
