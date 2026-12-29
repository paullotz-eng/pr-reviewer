package uitest

import (
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
)

// Checkout puts the code to test into the checkout the local stack runs from:
// PR n's branch, or with latest the newest default branch. It returns what is
// checked out now. It never touches uncommitted work: with any, it fails.
func (t *Tester) Checkout(ctx context.Context, repo string, n int, latest bool) (string, error) {
	if err := t.ready(repo); err != nil {
		return "", err
	}
	lock, err := t.lockStack() // no test may be running in another window
	if err != nil {
		return "", err
	}
	defer lock.Close()
	run := func(name string, args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Dir = t.opts.Dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("%s %s: %v: %s", name, args[0], err, strings.TrimSpace(string(out)))
		}
		return strings.TrimSpace(string(out)), nil
	}
	changed, err := run("git", "status", "--porcelain", "--untracked-files=no")
	if err != nil {
		return "", err
	}
	if changed != "" {
		return "", fmt.Errorf("%s has uncommitted changes, so nothing was checked out. Commit, stash or discard them first:\n%s", t.opts.Dir, changed)
	}
	if latest {
		base := t.defaultBranch(ctx)
		for _, args := range [][]string{
			{"fetch", "--quiet", "origin", base},
			{"switch", "--quiet", base},
			{"merge", "--quiet", "--ff-only", "origin/" + base},
		} {
			if _, err := run("git", args...); err != nil {
				return "", err
			}
		}
	} else if _, err := run("gh", "pr", "checkout", strconv.Itoa(n), "-R", repo); err != nil {
		return "", err
	}
	at, err := run("git", "log", "-1", "--format=%h %s")
	if err != nil {
		return "", err
	}
	name, err := run("git", "branch", "--show-current")
	return strings.TrimSpace(name + " " + at), err
}
