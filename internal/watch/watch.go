// Package watch reviews pull requests automatically, new ones by team members
// and ones linked in Slack channels, and shows a desktop notification with the
// verdict.
package watch

import (
	"context"
	"fmt"
	"log"
	"os/exec"
	"runtime"
	"time"

	"pr-reviewer/internal/github"
	"pr-reviewer/internal/review"
)

// Watcher polls for open PRs and reviews the new ones by team members.
type Watcher struct {
	Every   time.Duration
	Since   time.Time // only PRs opened after this are reviewed automatically
	Repo    string    // watch this repo, or else the whole org
	Org     string
	Me      string // your login; your own PRs aren't reviewed
	Members map[string]bool
	Review  ReviewFunc
	Known   func(key string) bool // already reviewed or running
}

// due reports whether a PR should be reviewed automatically.
func (w *Watcher) due(pr github.PR) bool {
	return w.Members[pr.Author] &&
		pr.Author != w.Me &&
		!pr.IsDraft &&
		pr.CreatedAt.After(w.Since) &&
		!w.Known(pr.Key())
}

// Run checks for new PRs every w.Every until ctx is cancelled.
func (w *Watcher) Run(ctx context.Context) {
	for {
		w.poll(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(w.Every):
		}
	}
}

func (w *Watcher) poll(ctx context.Context) {
	listCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	prs, err := github.TeamPRs(listCtx, w.Repo, w.Org, w.Members)
	cancel()
	if err != nil {
		log.Printf("watch: %v", err)
		return
	}
	// Oldest first, one at a time, so a burst of PRs doesn't start many Claude runs at once.
	for i := len(prs) - 1; i >= 0; i-- {
		if pr := prs[i]; w.due(pr) {
			reviewAndNotify(ctx, w.Review, pr, "new PR by @"+pr.Author)
		}
	}
}

// ReviewFunc reviews a PR, or waits for the review already running.
type ReviewFunc func(ctx context.Context, repo string, n int) (*review.Review, error)

// reviewAndNotify reviews a PR and shows its verdict in a desktop notification.
// why says how the PR was found, for the log.
func reviewAndNotify(ctx context.Context, reviewPR ReviewFunc, pr github.PR, why string) {
	key := pr.Key()
	log.Printf("watch: %s, reviewing %s ...", why, key)
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	rev, err := reviewPR(ctx, pr.Repo, pr.Number)
	if err != nil {
		log.Printf("watch: %s: %v", key, err)
		return
	}
	notify(
		fmt.Sprintf("%s: %s", key, review.VerdictText(rev.Verdict)),
		fmt.Sprintf("@%s: %s (%d comments)", pr.Author, pr.Title, len(rev.Comments)),
	)
}

// notify shows a desktop notification. Title and body are passed as arguments,
// never spliced into the script, because PR titles are untrusted.
var notify = func(title, body string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("osascript",
			"-e", "on run argv",
			"-e", "display notification (item 2 of argv) with title (item 1 of argv)",
			"-e", "end run",
			title, body)
	case "linux":
		cmd = exec.Command("notify-send", "--", title, body)
	default:
		return
	}
	if err := cmd.Run(); err != nil {
		log.Printf("notify: %v", err)
	}
}
