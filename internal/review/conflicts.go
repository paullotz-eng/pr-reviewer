package review

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"pr-reviewer/internal/claude"
	"pr-reviewer/internal/github"
)

// Resolving a PR's merge conflicts: the base branch is merged into the PR's in
// a temporary checkout, Claude decides each conflict, and the app applies that
// and commits it. Nothing leaves this computer until PushMerge.

// conflictsPrompt is the instructions; edit conflicts.md and rebuild.
//
//go:embed conflicts.md
var conflictsPrompt string

const conflictsSchema = `{
  "type": "object",
  "required": ["summary", "conflicts", "edits"],
  "properties": {
    "summary": {"type": "string"},
    "conflicts": {"type": "array", "items": {
      "type": "object",
      "required": ["id", "take", "why", "sure"],
      "properties": {
        "id": {"type": "integer"},
        "take": {"type": "string", "enum": ["merged", "ours", "theirs", "both", "text"]},
        "text": {"type": "string"},
        "why": {"type": "string"},
        "sure": {"type": "boolean"}
      }
    }},
    "edits": {"type": "array", "items": {
      "type": "object",
      "required": ["file", "old", "new", "why"],
      "properties": {
        "file": {"type": "string"},
        "old": {"type": "string"},
        "new": {"type": "string"},
        "why": {"type": "string"}
      }
    }}
  }
}`

// Merge is a merge commit that settles a PR's conflicts. It is in the local
// clone, on no branch, until it is pushed.
type Merge struct {
	Base, Branch string // the PR's branches
	SHA          string
	Summary      string
	Resolved     []Resolution
	Unpushed     int // commits on your local branch that the PR doesn't have

	clone string
}

// Resolution is how one conflict was settled, or a change next to them.
type Resolution struct {
	File string
	Why  string
	Sure bool
}

// ErrMoved is returned when the PR's branch changed since it was merged.
var ErrMoved = errors.New("the PR got new commits meanwhile: nothing was pushed, resolve the conflicts again")

// conflict is one place git couldn't merge.
type conflict struct {
	file               string
	line               int // 0 = the whole file: one side deleted it
	ours, base, theirs string
	merged             string // word-by-word merge of both sides, "" = they clash there too
	deleted            string // the side that deleted the file: "ours", "theirs" or ""
}

// ResolveConflicts merges a PR's base branch into it. The result is committed
// locally, for you to look at; PushMerge publishes it.
func (r *Reviewer) ResolveConflicts(ctx context.Context, repo string, n int) (*Merge, error) {
	return r.merges.do(github.Key(repo, n), func() (*Merge, error) {
		log.Printf("resolving the conflicts of %s ...", github.Key(repo, n))
		return resolveConflicts(ctx, r.opts, repo, n)
	})
}

func resolveConflicts(ctx context.Context, o Options, repo string, n int) (*Merge, error) {
	pr, err := github.Details(ctx, repo, n)
	if err != nil {
		return nil, err
	}
	if pr.IsCrossRepository {
		return nil, errors.New("this PR comes from a fork: resolve its conflicts there")
	}
	clone := findClone(o.ClonesRoot, repo)
	if clone == "" {
		return nil, fmt.Errorf("no local clone of %s in %s: the merge needs one", repo, o.ClonesRoot)
	}
	m := &Merge{Base: pr.BaseRefName, Branch: pr.HeadRefName, clone: clone}
	base, head := "refs/remotes/origin/"+m.Base, "refs/remotes/origin/"+m.Branch
	if err := git(ctx, clone, "fetch", "--no-tags", "--quiet", "origin",
		"+refs/heads/"+m.Base+":"+base, "+refs/heads/"+m.Branch+":"+head); err != nil {
		return nil, err
	}
	if git(ctx, clone, "merge-base", "--is-ancestor", base, head) == nil {
		return nil, fmt.Errorf("the PR has everything from %s already: GitHub may need a moment to notice", m.Base)
	}
	// Fails if you have no local branch, which is fine.
	if out, err := gitOutput(ctx, clone, "rev-list", "--count", head+"..refs/heads/"+m.Branch); err == nil {
		m.Unpushed, _ = strconv.Atoi(strings.TrimSpace(out))
	}

	dir, cleanup, err := checkout(ctx, clone, n, head)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	// diff3 shows Claude what both sides started from. rerere would replay and
	// record resolutions in your clone.
	mergeErr := git(ctx, dir, "-c", "merge.conflictStyle=diff3", "-c", "rerere.enabled=false",
		"merge", "--no-ff", "--no-commit", "--quiet", base)
	conflicts, err := findConflicts(ctx, dir)
	switch {
	case err != nil:
		return nil, err
	case mergeErr != nil && len(conflicts) == 0:
		return nil, mergeErr
	case len(conflicts) == 0:
		m.Summary = "Git merged it without conflicts."
	default:
		if err := settle(ctx, o, dir, pr, base, conflicts, m); err != nil {
			return nil, err
		}
	}
	// The message git itself would write.
	msg := fmt.Sprintf("Merge remote-tracking branch 'origin/%s' into %s", m.Base, m.Branch)
	if err := git(ctx, dir, "commit", "--quiet", "-m", msg); err != nil {
		return nil, err
	}
	sha, err := gitOutput(ctx, dir, "rev-parse", "HEAD")
	m.SHA = strings.TrimSpace(sha)
	return m, err
}

// settle has Claude decide the conflicts, and applies and stages that in dir.
func settle(ctx context.Context, o Options, dir string, pr *github.PRDetails, base string, conflicts []conflict, m *Merge) error {
	prompt := settlePrompt(ctx, dir, pr, base, conflicts)
	if len(prompt) > maxDiff {
		return fmt.Errorf("%d conflicts are too much text to resolve this way: resolve them by hand", len(conflicts))
	}
	out, err := o.Claude.Run(ctx, claude.Request{
		System: conflictsPrompt, Prompt: prompt, Schema: conflictsSchema, Dir: dir, ReadFiles: true,
	})
	if err != nil {
		return err
	}
	var a answer
	if err := json.Unmarshal(out, &a); err != nil {
		return fmt.Errorf("parse the resolutions: %v", err)
	}
	m.Summary = a.Summary
	m.Resolved, err = a.apply(ctx, dir, conflicts)
	return err
}

func settlePrompt(ctx context.Context, dir string, pr *github.PRDetails, base string, conflicts []conflict) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Merging %s into the branch %s of the PR %q.\n\nThe PR's description:\n%s\n", pr.BaseRefName, pr.HeadRefName, pr.Title, pr.Body)
	file := ""
	for i, c := range conflicts {
		if c.file != file {
			file = c.file
			fmt.Fprintf(&b, "\n# %s\n", file)
			if commits, err := gitOutput(ctx, dir, "log", "--no-merges", "--format=- %s", "-15", "HEAD.."+base, "--", file); err == nil && commits != "" {
				fmt.Fprintf(&b, "\nCommits on %s that touched it:\n%s", pr.BaseRefName, commits)
			}
		}
		if c.deleted != "" {
			changed := map[string]string{"ours": "HEAD..." + base, "theirs": base + "...HEAD"}[c.deleted]
			fmt.Fprintf(&b, "\n## Conflict %d: %q deleted this file (or moved it), the other side changed it (take ours or theirs)\n", i+1, c.deleted)
			if diff, err := gitOutput(ctx, dir, "diff", changed, "--", file); err == nil {
				b.WriteString(diff)
			}
			continue
		}
		fmt.Fprintf(&b, "\n## Conflict %d, at line %d\n", i+1, c.line)
		for _, side := range []struct{ name, text string }{{"ours", c.ours}, {"base", c.base}, {"theirs", c.theirs}, {"merged", c.merged}} {
			if side.name != "merged" || side.text != "" {
				fmt.Fprintf(&b, "<%s>\n%s</%s>\n", side.name, side.text, side.name)
			}
		}
	}
	return b.String()
}

// answer is what Claude decided.
type answer struct {
	Summary   string   `json:"summary"`
	Conflicts []choice `json:"conflicts"`
	Edits     []struct {
		File string `json:"file"`
		Old  string `json:"old"`
		New  string `json:"new"`
		Why  string `json:"why"`
	} `json:"edits"`
}

type choice struct {
	ID   int    `json:"id"`
	Take string `json:"take"`
	Text string `json:"text"`
	Why  string `json:"why"`
	Sure bool   `json:"sure"`
}

// apply writes the resolutions into the merge in dir and stages them. It
// fails if a conflict is left, rather than committing half a merge.
func (a answer) apply(ctx context.Context, dir string, conflicts []conflict) ([]Resolution, error) {
	root, err := os.OpenRoot(dir) // no path or symlink leads out of it
	if err != nil {
		return nil, err
	}
	defer root.Close()

	var done []Resolution
	texts := map[string][]string{} // by file: what replaces its conflicts, in order
	for i, c := range conflicts {
		at := slices.IndexFunc(a.Conflicts, func(x choice) bool { return x.ID == i+1 })
		if at < 0 {
			return nil, fmt.Errorf("Claude left a conflict in %s open", c.file)
		}
		r := a.Conflicts[at]
		done = append(done, Resolution{c.file, r.Why, r.Sure})
		if c.deleted != "" {
			if r.Take != "ours" && r.Take != "theirs" {
				return nil, fmt.Errorf("Claude gave no usable answer for %s, which one side deleted", c.file)
			}
			if r.Take == c.deleted {
				err = git(ctx, dir, "rm", "--quiet", "--force", "--", c.file)
			} else if err = git(ctx, dir, "checkout", "--quiet", "--"+r.Take, "--", c.file); err == nil {
				err = git(ctx, dir, "add", "--", c.file)
			}
			if err != nil {
				return nil, err
			}
			continue
		}
		text, ok := c.pick(r.Take, r.Text)
		if !ok || hasMarkers(text) {
			return nil, fmt.Errorf("Claude gave no usable answer for the conflict in %s:%d", c.file, c.line)
		}
		texts[c.file] = append(texts[c.file], text)
	}
	for file, with := range texts {
		b, err := root.ReadFile(file)
		if err != nil {
			return nil, err
		}
		if err := write(ctx, root, dir, file, replaceConflicts(string(b), with)); err != nil {
			return nil, err
		}
	}
	for _, e := range a.Edits {
		// Only files of the repo: not .git, and nothing new.
		if err := git(ctx, dir, "ls-files", "--error-unmatch", "--", e.File); err != nil {
			return nil, fmt.Errorf("Claude wants to change %s, which isn't in the merge", e.File)
		}
		b, err := root.ReadFile(e.File)
		if err != nil {
			return nil, err
		}
		if e.Old == "" || strings.Count(string(b), e.Old) != 1 {
			return nil, fmt.Errorf("a change Claude wants in %s doesn't fit the file: try again", e.File)
		}
		if err := write(ctx, root, dir, e.File, strings.Replace(string(b), e.Old, e.New, 1)); err != nil {
			return nil, err
		}
		done = append(done, Resolution{e.File, "also changed: " + e.Why, true})
	}
	return done, nil
}

func write(ctx context.Context, root *os.Root, dir, file, text string) error {
	// Truncates the file, so it keeps its mode.
	if err := root.WriteFile(file, []byte(text), 0o644); err != nil {
		return err
	}
	return git(ctx, dir, "add", "--", file)
}

// pick returns the text for a resolution.
func (c conflict) pick(take, text string) (string, bool) {
	switch take {
	case "ours":
		return c.ours, true
	case "theirs":
		return c.theirs, true
	case "both":
		return c.ours + c.theirs, true
	case "merged":
		return c.merged, c.merged != ""
	case "text":
		if text != "" && !strings.HasSuffix(text, "\n") {
			text += "\n"
		}
		if strings.Contains(c.ours+c.theirs, "\r\n") {
			text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\n", "\r\n")
		}
		return text, true
	}
	return "", false
}

// findConflicts lists what git couldn't merge in dir.
func findConflicts(ctx context.Context, dir string) ([]conflict, error) {
	out, err := gitOutput(ctx, dir, "ls-files", "--unmerged", "-z")
	if err != nil {
		return nil, err
	}
	var files []string
	stages := map[string]string{} // "123" = in base, ours and theirs
	for _, entry := range strings.Split(strings.TrimSuffix(out, "\x00"), "\x00") {
		info, file, ok := strings.Cut(entry, "\t") // "<mode> <sha> <stage>\t<path>"
		if !ok {
			continue
		}
		if stages[file] == "" {
			files = append(files, file)
		}
		stages[file] += info[len(info)-1:]
	}
	var conflicts []conflict
	for _, file := range files {
		switch stages[file] {
		case "13":
			conflicts = append(conflicts, conflict{file: file, deleted: "ours"})
			continue
		case "12":
			conflicts = append(conflicts, conflict{file: file, deleted: "theirs"})
			continue
		}
		var found []conflict
		path := filepath.Join(dir, file)
		if fi, err := os.Lstat(path); err == nil && fi.Mode().IsRegular() {
			b, err := os.ReadFile(path)
			if err != nil {
				return nil, err
			}
			found = parseConflicts(string(b))
		}
		if found == nil || !strings.HasSuffix(stages[file], "23") {
			return nil, fmt.Errorf("%s can't be merged as text (binary, or renamed on both sides): resolve this one by hand", file)
		}
		for _, c := range found {
			c.file = file
			c.merged = mergeWords(ctx, c)
			conflicts = append(conflicts, c)
		}
	}
	return conflicts, nil
}

// eachPart walks through a file with conflict markers: text gets the lines
// outside of conflicts, found each complete conflict.
func eachPart(s string, text func(string), found func(conflict)) {
	var c conflict
	var side *string // the part of c we are in, nil = outside
	raw := ""        // the conflict so far, with its markers
	for i, line := range strings.SplitAfter(s, "\n") {
		bare := strings.TrimRight(line, "\r\n")
		if side == nil && !strings.HasPrefix(line, "<<<<<<< ") {
			text(line)
			continue
		}
		raw += line
		switch {
		case side == nil:
			c = conflict{line: i + 1}
			side, raw = &c.ours, line
		case side == &c.ours && (bare == "|||||||" || strings.HasPrefix(line, "||||||| ")):
			side = &c.base
		case side == &c.base && bare == "=======":
			side = &c.theirs
		case side == &c.theirs && strings.HasPrefix(line, ">>>>>>> "):
			found(c)
			side = nil
		default:
			*side += line
		}
	}
	if side != nil { // not a conflict after all
		text(raw)
	}
}

func parseConflicts(s string) (found []conflict) {
	eachPart(s, func(string) {}, func(c conflict) { found = append(found, c) })
	return found
}

func replaceConflicts(s string, with []string) string {
	var b strings.Builder
	eachPart(s, func(t string) { b.WriteString(t) }, func(conflict) {
		b.WriteString(with[0])
		with = with[1:]
	})
	return b.String()
}

func hasMarkers(s string) bool {
	return slices.ContainsFunc(strings.Split(s, "\n"), func(l string) bool {
		return strings.HasPrefix(l, "<<<<<<< ") || strings.HasPrefix(l, "||||||| ") || strings.HasPrefix(l, ">>>>>>> ")
	})
}

var words = regexp.MustCompile(`\S+|\s`)

// mergeWords merges a conflict again, by words instead of lines. That settles
// changes to different parts of one long line, as generated files have.
func mergeWords(ctx context.Context, c conflict) string {
	if c.base == "" || c.ours == "" || c.theirs == "" {
		return ""
	}
	dir, err := os.MkdirTemp("", "pr-reviewer-words-")
	if err != nil {
		return ""
	}
	defer os.RemoveAll(dir)
	// One word per line, quoted: a newline is a word too.
	for name, text := range map[string]string{"ours": c.ours, "base": c.base, "theirs": c.theirs} {
		var b strings.Builder
		for _, w := range words.FindAllString(text, -1) {
			b.WriteString(strconv.Quote(w) + "\n")
		}
		if os.WriteFile(filepath.Join(dir, name), []byte(b.String()), 0o600) != nil {
			return ""
		}
	}
	out, err := gitOutput(ctx, dir, "merge-file", "-p", "ours", "base", "theirs")
	if err != nil { // the words clash too
		return ""
	}
	var b strings.Builder
	for line := range strings.Lines(out) {
		w, err := strconv.Unquote(strings.TrimSuffix(line, "\n"))
		if err != nil {
			return ""
		}
		b.WriteString(w)
	}
	return b.String()
}

// Diff is the command that shows, in git's pager, how the conflicts were
// resolved: the merge compared to what git could do by itself.
func (m *Merge) Diff() *exec.Cmd {
	cmd := exec.Command("git", "-C", m.clone, "show", "--remerge-diff", "--format=%s%n", m.SHA)
	cmd.Env = append(os.Environ(), "LESS=-R") // without git's -F, which closes a short diff at once
	return cmd
}

// PushMerge pushes the merge to the PR's branch. It never overwrites commits:
// git refuses the push if the branch got new ones.
func (r *Reviewer) PushMerge(ctx context.Context, m *Merge) error {
	err := git(ctx, m.clone, "push", "--quiet", "origin", m.SHA+":refs/heads/"+m.Branch)
	if err != nil && (strings.Contains(err.Error(), "fetch first") || strings.Contains(err.Error(), "non-fast-forward")) {
		return ErrMoved
	}
	return err
}

// gitOutput runs git like git does and returns what it prints.
func gitOutput(ctx context.Context, dir string, args ...string) (string, error) {
	var out bytes.Buffer
	err := runGit(ctx, dir, &out, args...)
	return out.String(), err
}
