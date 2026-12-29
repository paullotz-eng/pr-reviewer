package uitest

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Checkout puts the code to test into the checkout the local stack runs from:
// PR n's branch, or with latest the newest default branch. It returns what is
// checked out now, and whether it put uncommitted changes in a git stash first.
func (t *Tester) Checkout(ctx context.Context, repo string, n int, latest bool) (now string, stashed bool, err error) {
	if err := t.ready(repo); err != nil {
		return "", false, err
	}
	lock, err := t.lockStack() // no test may be running in another window
	if err != nil {
		return "", false, err
	}
	defer lock.Close()
	return t.checkout(ctx, repo, n, latest)
}

// checkout is Checkout for who holds the lock already.
func (t *Tester) checkout(ctx context.Context, repo string, n int, latest bool) (now string, stashed bool, err error) {
	run := func(name string, args ...string) (string, error) {
		// A stop interrupts downloads, but no local step: those are short, and
		// would leave half a checkout.
		ctx := ctx
		if name == "git" && args[0] != "fetch" {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			ctx = context.WithoutCancel(ctx)
		}
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) } // git then removes its lock files
		cmd.WaitDelay = 10 * time.Second
		cmd.Dir = t.opts.Dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("%s %s: %v: %s", name, args[0], err, strings.TrimSpace(string(out)))
		}
		return strings.TrimSpace(string(out)), nil
	}
	changed, err := run("git", "status", "--porcelain", "--untracked-files=no")
	if err != nil {
		return "", false, err
	}
	if changed != "" {
		if _, err := run("git", "stash", "push", "--quiet", "-m", "pr-reviewer: before a UI test"); err != nil {
			return "", false, err
		}
		stashed = true
	}
	fail := func(err error) (string, bool, error) {
		if stashed {
			err = fmt.Errorf("%w\nThe uncommitted changes in %s are in its git stash", err, t.opts.Dir)
		}
		return "", stashed, err
	}
	if latest {
		base := t.defaultBranch(ctx)
		for _, args := range [][]string{
			{"fetch", "--quiet", "origin", base},
			{"switch", "--quiet", base},
			{"merge", "--quiet", "--ff-only", "origin/" + base},
		} {
			if _, err := run("git", args...); err != nil {
				return fail(err)
			}
		}
	} else if _, err := run("gh", "pr", "checkout", strconv.Itoa(n), "-R", repo); err != nil {
		return fail(err)
	}
	at, err := run("git", "log", "-1", "--format=%h %s")
	if err != nil {
		return fail(err)
	}
	name, err := run("git", "branch", "--show-current")
	if err != nil {
		return fail(err)
	}
	return strings.TrimSpace(name + " " + at), stashed, nil
}

// switchTo is checkout during a test: it says so on the screen and in res.
func (t *Tester) switchTo(ctx context.Context, res *Result, repo string, n int, latest bool) error {
	what := fmt.Sprintf("the branch of #%d", n)
	if latest {
		what = "the latest default branch"
	}
	t.setPhase("Checking out " + what)
	_, stashed, err := t.checkout(ctx, repo, n, latest)
	res.Stashed = res.Stashed || stashed
	return err
}

// How long the stack gets to notice new code, and then has to answer without
// a break. Variables for the tests.
var (
	settleFirst = 30 * time.Second
	settleEvery = 5 * time.Second
	settleTimes = 6
	settleMax   = 10 * time.Minute
)

// settle waits until the stack has rebuilt after a checkout. It can't see the
// build itself, only that the page stops failing.
func (t *Tester) settle(ctx context.Context) error {
	t.setPhase("Waiting for the stack to rebuild")
	ctx, cancel := context.WithTimeout(ctx, settleMax)
	defer cancel()
	wait, good := settleFirst, 0
	var last error
	for good < settleTimes {
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.Canceled) {
				return ctx.Err()
			}
			return fmt.Errorf("the local stack didn't come back within %s after the checkout. The branch may need new packages or migrations (%v)", settleMax, last)
		case <-time.After(wait):
		}
		wait = settleEvery
		if status, err := ping(ctx, t.opts.URL); err != nil {
			good, last = 0, err
		} else if status >= 500 {
			good, last = 0, fmt.Errorf("it answers with status %d", status)
		} else {
			good++
		}
	}
	return nil
}
