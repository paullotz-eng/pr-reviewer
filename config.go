package main

import (
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"worklist/internal/cli"
)

// settings are the command-line flags; see -h. Any of them can also be set in
// the config file.
type settings struct {
	repo            string
	limit           int
	model           string
	agent           string
	agentCommand    string
	team            string
	clones          string
	conventions     string
	conventionsFile string
	store           string
	ccStyle         string
	watch           time.Duration
	uiTestURL       string
	uiTestDir       string
	uiTestNotes     string
	uiTestTeam      string
	testBoard       string
	testStatus      string
	inTestStatus    string
	testedStatus    string
	todoStatus      string
	doingStatus     string
	doingLimit      int
	slackChannels   string
	slackTokenFile  string
	circleTokenFile string
	learn           bool
	notify          bool
	serveAddr       string
}

func parseSettings() settings {
	home, _ := os.UserHomeDir()
	cacheDir, _ := os.UserCacheDir()

	var s settings
	flag.StringVar(&s.repo, "repo", "",
		"owner/name to list PRs from (default: PRs where your review is requested)")
	flag.IntVar(&s.limit, "limit", 30,
		"number of PRs to list")
	flag.StringVar(&s.model, "model", "",
		"model the agent uses (default: the agent's own default)")
	flag.StringVar(&s.agent, "agent", "claude",
		"the coding agent that does the work: claude, pi or codex")
	flag.StringVar(&s.agentCommand, "agent-command", "",
		"use this shell command as the agent instead: it gets the prompt on stdin and prints the answer. Give it read-only tools")
	flag.StringVar(&s.team, "team", "",
		"org/team-slug whose PRs get a team tag and are reviewed automatically")
	flag.StringVar(&s.clones, "clones", filepath.Join(home, "Code"),
		"directory with local clones; a matching clone gives the reviewer codebase access")
	flag.StringVar(&s.conventions, "conventions", "",
		"path, inside the PR's repo, of a frontend conventions doc to check frontend PRs against")
	flag.StringVar(&s.conventionsFile, "conventions-file", "",
		"local conventions doc, used if the PR's repo has none at -conventions")
	flag.StringVar(&s.store, "store", filepath.Join(cacheDir, "worklist", "worklist.db"),
		"SQLite database that keeps reviews, UI test reports and plan usage across restarts")
	flag.StringVar(&s.ccStyle, "cc-style", "badge",
		`comment prefix like the Pullpo Conventional Comments extension: "badge" (its default) or "plain"`)
	flag.DurationVar(&s.watch, "watch", 0,
		"how often to check for new PRs by -team members and review them automatically, like 10m (0 = off)")
	flag.StringVar(&s.uiTestURL, "ui-test-url", "",
		"URL of your local stack; with -ui-test-dir, the agent can test issues and PRs there with Playwright")
	flag.StringVar(&s.uiTestDir, "ui-test-dir", "",
		"checkout the local stack runs from; only PRs of its repo can be tested, once checked out there")
	flag.StringVar(&s.uiTestNotes, "ui-test-notes", "",
		"file describing the local stack for the UI tester: login, venue, seed data")

	flag.StringVar(&s.uiTestTeam, "ui-test-team", "",
		"team repo with openspec/ and the ui-testing skill: issue tests read the issue's OpenSpec change and the skill's references there")
	flag.StringVar(&s.testBoard, "test-board", "",
		`GitHub project board as owner/number, like acme/12: its -test-status column is listed under "To test"`)
	flag.StringVar(&s.testStatus, "test-status", "",
		`the board's Status column of issues to test, like "Ready for testing"`)
	flag.StringVar(&s.inTestStatus, "in-test-status", "",
		`the board's Status column of issues being tested, like "In Test": those assigned to you stay listed under "To test"`)
	flag.StringVar(&s.testedStatus, "tested-status", "",
		`the board's Status column to move an issue to when you post its passed test, like "Ready for deployment"`)
	flag.StringVar(&s.todoStatus, "todo-status", "",
		`the board's Status column of issues to start next, like "To do": those free or yours are in the queue`)
	flag.StringVar(&s.doingStatus, "in-progress-status", "",
		`the board's Status column of issues being worked on, like "In Progress"`)
	flag.IntVar(&s.doingLimit, "in-progress-limit", 0,
		"how many assigned issues may be in -in-progress-status before the queue offers none to start, 0 = no limit")
	flag.StringVar(&s.slackChannels, "slack-channels", "",
		"comma-separated Slack channel IDs (like C0123ABCD) to watch for PR links; linked PRs are reviewed automatically")
	flag.StringVar(&s.slackTokenFile, "slack-token-file", filepath.Join(filepath.Dir(configPath()), "slack-token"),
		"file with the Slack token for -slack-channels; $SLACK_TOKEN wins. Keep it out of the config file")

	flag.StringVar(&s.circleTokenFile, "circleci-token-file", filepath.Join(filepath.Dir(configPath()), "circleci-token"),
		"file with a CircleCI API token, to read why checks failed; $CIRCLE_TOKEN wins, and the circleci CLI's token works too")
	flag.BoolVar(&s.learn, "learn", true,
		"let reviews learn from the findings you leave out or reword")
	flag.BoolVar(&s.notify, "notify", true,
		"show a desktop notification when one of your PRs can merge, gets a review or fails its checks")

	flag.StringVar(&s.serveAddr, "serve-addr", ":7788",
		"address that the serve command listens on. The default takes connections from your network; 127.0.0.1:7788 only from this computer")

	if err := loadConfig(flag.CommandLine, configPath()); err != nil {
		log.Fatal(err)
	}
	flag.Usage = func() {
		fmt.Fprintf(flag.CommandLine.Output(), "Usage: worklist [flags] [command]\n\n%s\nFlags:\n", cli.Help)
		flag.PrintDefaults()
	}
	flag.Parse()
	if s.ccStyle != "badge" && s.ccStyle != "plain" {
		log.Fatalf("-cc-style must be badge or plain, got %q", s.ccStyle)
	}
	return s
}

// slackToken returns $SLACK_TOKEN, or else the token in path.
func slackToken(path string) (string, error) {
	if t := os.Getenv("SLACK_TOKEN"); t != "" {
		return t, nil
	}
	b, err := os.ReadFile(path)
	return strings.TrimSpace(string(b)), err
}

// configPath is $XDG_CONFIG_HOME/worklist/config, or ~/.config/worklist/config.
func configPath() string {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "worklist", "config")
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
		if fs.Lookup(strings.TrimSpace(name)) == nil {
			return fmt.Errorf("%s:%d: unknown setting %q: check the spelling, or this worklist is older than your config: rebuild it with `go install .`",
				path, i+1, strings.TrimSpace(name))
		}
		if err := fs.Set(strings.TrimSpace(name), strings.TrimSpace(value)); err != nil {
			return fmt.Errorf("%s:%d: %v", path, i+1, err)
		}
	}
	return nil
}
