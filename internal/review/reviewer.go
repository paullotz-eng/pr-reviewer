package review

import (
	"context"
	"fmt"
	"log"
	"slices"
	"sync"
	"time"

	"pr-reviewer/internal/db"
	"pr-reviewer/internal/github"
)

// Reviewer runs reviews, one at a time per PR, and keeps their results on disk.
// It also prepares changes to your own PRs, see conflicts.go and fix.go.
type Reviewer struct {
	opts     Options
	store    *store
	runs     *runner[*Review]
	merges   *runner[*Merge]
	fixes    *runner[*Fix]
	feedback *db.Table[Feedback]
}

// NewReviewer returns a reviewer that keeps reviews in d.
func NewReviewer(opts Options, d *db.DB) *Reviewer {
	return &Reviewer{opts: opts, store: loadStore(d), runs: newRunner[*Review](), merges: newRunner[*Merge](),
		fixes: newRunner[*Fix](), feedback: db.NewTable[Feedback](d, "feedback")}
}

// Review runs a review of a PR (or waits for the one already running) and
// stores it.
func (r *Reviewer) Review(ctx context.Context, repo string, n int) (*Review, error) {
	key := github.Key(repo, n)
	return r.runs.do(key, func() (*Review, error) {
		log.Printf("reviewing %s ...", key)
		start := time.Now()
		rev, err := Run(ctx, r.options(), repo, n)
		if err != nil {
			return nil, err
		}
		took := time.Since(start).Round(time.Second)
		log.Printf("reviewed %s in %s (%s): %d comments", key, took, rev.Context, len(rev.Comments))
		r.store.put(key, rev)
		return rev, nil
	})
}

// Stored returns a copy of a PR's stored review, or nil.
func (r *Reviewer) Stored(key string) *Review { return r.store.get(key) }

// Running reports whether a PR is being reviewed now.
func (r *Reviewer) Running(key string) bool { return r.runs.isRunning(key) }

// Known reports whether a PR was reviewed already or is being reviewed now.
func (r *Reviewer) Known(key string) bool { return r.Stored(key) != nil || r.Running(key) }

// MarkPosted records the posted (possibly edited) bodies, by comment index,
// and where they went.
func (r *Reviewer) MarkPosted(key string, bodies map[int]string, url string) {
	r.store.markPosted(key, bodies, url)
}

// Edited reports whether a comment's text differs from what the reviewer wrote.
func (r *Reviewer) Edited(c Comment) bool {
	// Reviews stored before the Pullpo format have no decoration and show Body as is.
	return c.Decoration != "" && c.Body != RenderComment(c, r.opts.PlainCC)
}

// Status summarises a PR's review for the list: text, and a kind that picks
// its colour (running, blocking, comments, clean, posted). Both are empty when
// the PR wasn't reviewed.
func (r *Reviewer) Status(key string) (text, kind string) {
	return status(r.Stored(key), r.Running(key))
}

// Wait blocks until no review, merge or fix is running, or the timeout passes.
func (r *Reviewer) Wait(timeout time.Duration) {
	r.runs.wait(timeout)
	r.merges.wait(timeout)
	r.fixes.wait(timeout)
}

func status(rev *Review, running bool) (text, kind string) {
	switch {
	case running:
		return "reviewing…", "running"
	case rev == nil:
		return "", ""
	case slices.ContainsFunc(rev.Comments, func(c Comment) bool { return c.PostedURL != "" }):
		return "✓ posted", "posted"
	}

	blocking := 0
	for _, c := range rev.Comments {
		if c.Decoration == "blocking" {
			blocking++
		}
	}
	switch n := len(rev.Comments); {
	case blocking > 0:
		return fmt.Sprintf("%d blocking", blocking), "blocking"
	case n == 0:
		return "looks good", "clean"
	case n == 1:
		return "1 comment", "comments"
	default:
		return fmt.Sprintf("%d comments", n), "comments"
	}
}

// runner makes sure a job runs only once at a time per key: a second request
// for the same PR (or thread) waits for the running job instead of starting another.
type runner[T any] struct {
	mu      sync.Mutex
	running map[string]*call[T]
}

type call[T any] struct {
	done chan struct{}
	res  T
	err  error
}

func newRunner[T any]() *runner[T] { return &runner[T]{running: map[string]*call[T]{}} }

func (r *runner[T]) do(key string, fn func() (T, error)) (T, error) {
	r.mu.Lock()
	if c, ok := r.running[key]; ok {
		r.mu.Unlock()
		<-c.done
		return c.res, c.err
	}
	c := &call[T]{done: make(chan struct{})}
	r.running[key] = c
	r.mu.Unlock()

	c.res, c.err = fn()

	r.mu.Lock()
	delete(r.running, key)
	r.mu.Unlock()
	close(c.done)
	return c.res, c.err
}

func (r *runner[T]) isRunning(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.running[key] != nil
}

// wait blocks until no review is running, or the timeout passes.
func (r *runner[T]) wait(timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		r.mu.Lock()
		idle := len(r.running) == 0
		r.mu.Unlock()
		if idle {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}
