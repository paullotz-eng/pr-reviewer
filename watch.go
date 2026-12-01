package main

import (
	"context"
	"fmt"
	"log"
	"os/exec"
	"runtime"
	"time"
)

// watcher polls for open PRs and reviews the new ones by team members.
type watcher struct {
	every   time.Duration
	since   time.Time // only PRs opened after this are reviewed automatically
	repo    string
	org     string
	me      string
	members map[string]bool
	review  func(ctx context.Context, repo string, n int) (*Review, error)
	known   func(key string) bool // already reviewed or running
}

// due reports whether a PR should be reviewed automatically.
func (w *watcher) due(pr PR) bool {
	return w.members[pr.Author] &&
		pr.Author != w.me &&
		!pr.IsDraft &&
		pr.CreatedAt.After(w.since) &&
		!w.known(prKey(pr.Repo, pr.Number))
}

func (w *watcher) run(ctx context.Context) {
	for {
		w.poll(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(w.every):
		}
	}
}

func (w *watcher) poll(ctx context.Context) {
	listCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	prs, err := teamPRs(listCtx, w.repo, w.org, w.members)
	cancel()
	if err != nil {
		log.Printf("watch: %v", err)
		return
	}
	// Oldest first, one at a time, so a burst of PRs doesn't start many Claude runs at once.
	for i := len(prs) - 1; i >= 0; i-- {
		if pr := prs[i]; w.due(pr) {
			w.reviewAndNotify(ctx, pr)
		}
	}
}

func (w *watcher) reviewAndNotify(ctx context.Context, pr PR) {
	key := prKey(pr.Repo, pr.Number)
	log.Printf("watch: new PR by @%s, reviewing %s ...", pr.Author, key)
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	rev, err := w.review(ctx, pr.Repo, pr.Number)
	if err != nil {
		log.Printf("watch: %s: %v", key, err)
		return
	}
	notify(
		fmt.Sprintf("%s: %s", key, verdictText(rev.Verdict)),
		fmt.Sprintf("@%s: %s (%d comments)", pr.Author, pr.Title, len(rev.Comments)),
	)
}

// notify shows a desktop notification. Title and body are passed as arguments,
// never spliced into the script, because PR titles are untrusted.
func notify(title, body string) {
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
