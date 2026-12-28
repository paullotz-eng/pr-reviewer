package review

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"pr-reviewer/internal/github"
)

// branch is a PR's branch in your local clone, for changes that you look at
// before they are pushed.
type branch struct {
	Base, Branch string // the PR's branches
	Unpushed     int    // commits on your local branch that the PR doesn't have

	clone, baseRef, headRef string
}

// openBranch fetches a PR's branches into the local clone.
func openBranch(ctx context.Context, o Options, repo string, n int) (*github.PRDetails, branch, error) {
	pr, err := github.Details(ctx, repo, n)
	if err != nil {
		return nil, branch{}, err
	}
	if pr.IsCrossRepository {
		return nil, branch{}, errors.New("this PR comes from a fork: change it there")
	}
	b := branch{Base: pr.BaseRefName, Branch: pr.HeadRefName, clone: findClone(o.ClonesRoot, repo)}
	if b.clone == "" {
		return nil, b, fmt.Errorf("no local clone of %s in %s: this needs one", repo, o.ClonesRoot)
	}
	b.baseRef, b.headRef = "refs/remotes/origin/"+b.Base, "refs/remotes/origin/"+b.Branch
	if err := git(ctx, b.clone, "fetch", "--no-tags", "--quiet", "origin",
		"+refs/heads/"+b.Base+":"+b.baseRef, "+refs/heads/"+b.Branch+":"+b.headRef); err != nil {
		return nil, b, err
	}
	// Fails if you have no local branch, which is fine.
	if out, err := gitOutput(ctx, b.clone, "rev-list", "--count", b.headRef+"..refs/heads/"+b.Branch); err == nil {
		b.Unpushed, _ = strconv.Atoi(strings.TrimSpace(out))
	}
	return pr, b, nil
}

// push publishes a commit on the PR's branch. It never overwrites commits:
// git refuses the push if the branch got new ones.
func (b branch) push(ctx context.Context, sha string) error {
	err := git(ctx, b.clone, "push", "--quiet", "origin", sha+":refs/heads/"+b.Branch)
	if err != nil && (strings.Contains(err.Error(), "fetch first") || strings.Contains(err.Error(), "non-fast-forward")) {
		return ErrMoved
	}
	return err
}

// show is the command that shows a commit in git's pager.
func (b branch) show(sha string, args ...string) *exec.Cmd {
	cmd := exec.Command("git", append([]string{"-C", b.clone, "show", "--format=%s%n"}, append(args, sha)...)...)
	cmd.Env = append(os.Environ(), "LESS=-R") // without git's -F, which closes a short diff at once
	return cmd
}
