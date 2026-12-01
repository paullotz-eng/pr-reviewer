package main

import (
	"context"
	"log"
	"sync"
	"time"
)

// reviewer runs reviews and keeps their results.
type reviewer struct {
	opts  Options
	store *store
	runs  *runner
}

// review runs a review of a PR (or waits for the one already running) and
// stores it.
func (r *reviewer) review(ctx context.Context, repo string, n int) (*Review, error) {
	key := prKey(repo, n)
	return r.runs.do(key, func() (*Review, error) {
		log.Printf("reviewing %s ...", key)
		start := time.Now()
		rev, err := runReview(ctx, r.opts, repo, n)
		if err != nil {
			return nil, err
		}
		took := time.Since(start).Round(time.Second)
		log.Printf("reviewed %s in %s (%s): %d comments", key, took, rev.Context, len(rev.Comments))
		r.store.put(key, rev)
		return r.store.get(key), nil
	})
}

// known reports whether a PR was reviewed already or is being reviewed now.
func (r *reviewer) known(key string) bool {
	return r.store.get(key) != nil || r.runs.isRunning(key)
}

// runner makes sure a PR is reviewed only once at a time: a second request for
// the same PR waits for the running review instead of starting another.
type runner struct {
	mu      sync.Mutex
	running map[string]*call // by prKey
}

type call struct {
	done chan struct{}
	rev  *Review
	err  error
}

func newRunner() *runner { return &runner{running: map[string]*call{}} }

func (r *runner) do(key string, fn func() (*Review, error)) (*Review, error) {
	r.mu.Lock()
	if c, ok := r.running[key]; ok {
		r.mu.Unlock()
		<-c.done
		return c.rev, c.err
	}
	c := &call{done: make(chan struct{})}
	r.running[key] = c
	r.mu.Unlock()

	c.rev, c.err = fn()

	r.mu.Lock()
	delete(r.running, key)
	r.mu.Unlock()
	close(c.done)
	return c.rev, c.err
}

func (r *runner) isRunning(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.running[key] != nil
}

// wait blocks until no review is running, or the timeout passes.
func (r *runner) wait(timeout time.Duration) {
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
