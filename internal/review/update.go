package review

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"regexp"
	"slices"
	"strings"

	"pr-reviewer/internal/agent"
	"pr-reviewer/internal/github"
)

// Reviewing only what is new: after the author pushed, the agent checks which of
// its earlier findings are settled and reviews what changed since.

//go:embed update.md
var updatePrompt string

// updateSchema is a review's, plus what became of the earlier findings.
var updateSchema = strings.NewReplacer(
	`"required": ["overview", "summary", "verdict", "comments"],`, `"required": ["overview", "summary", "verdict", "comments", "previous"],`,
	`"overview": {"type": "string"},`, `"overview": {"type": "string"},
    "previous": {"type": "array", "items": {
      "type": "object",
      "required": ["id", "status", "file", "line"],
      "properties": {
        "id": {"type": "integer"},
        "status": {"type": "string", "enum": ["fixed", "open"]},
        "file": {"type": "string"},
        "line": {"type": "integer"}
      }
    }},`,
).Replace(reviewSchema)

// Update reviews what changed in a PR since its stored review, and stores the
// result in its place.
func (r *Reviewer) Update(ctx context.Context, repo string, n int) (*Review, error) {
	key := github.Key(repo, n)
	return r.runs.do(key, func() (*Review, error) {
		old := r.Stored(key)
		if old == nil {
			return nil, errors.New("there is no review to update")
		}
		log.Printf("reviewing what is new in %s ...", key)
		rev, err := update(ctx, r.options(), repo, n, old)
		if err != nil {
			return nil, err
		}
		r.store.put(key, rev)
		return rev, nil
	})
}

func update(ctx context.Context, o Options, repo string, n int, old *Review) (*Review, error) {
	pr, err := github.Details(ctx, repo, n)
	if err != nil {
		return nil, err
	}
	if pr.HeadRefOid == old.HeadSHA {
		return nil, errors.New("there are no new commits since the review")
	}
	raw, err := github.Diff(ctx, repo, n)
	if err != nil {
		return nil, err
	}
	before, err := github.CompareDiff(ctx, repo, pr.BaseRefName, old.HeadSHA)
	if err != nil {
		return nil, fmt.Errorf("what the PR was at the last review can't be loaded, review everything again instead: %w", err)
	}
	now, skipped := filterDiff(raw)
	before, _ = filterDiff(before)
	_, inDiff := annotateDiff(now)
	diff, was := changedFiles(before, now)

	r := &Review{Overview: old.Overview, Summary: old.Summary, Verdict: old.Verdict}
	open := slices.Clone(old.Comments)
	if diff+was != "" { // else only the base branch was merged in, say
		system, _ := reviewSystemPrompt(ctx, o, repo, pr)
		system += o.learned
		if len(diff) > maxDiff {
			diff = diff[:maxDiff] + "\n... [diff truncated]"
		}
		annotated, _ := annotateDiff(diff)
		var b strings.Builder
		b.WriteString(reviewPrompt(ctx, repo, n, pr, skipped, annotated))
		fmt.Fprintf(&b, "\n\nBefore, at your last review (%.7s), the PR changed these files like this:\n%s", old.HeadSHA, truncate(was, maxDiff/2))
		b.WriteString("\n\nYour earlier findings:\n")
		for i, c := range old.Comments {
			f, _ := json.Marshal(finding{ID: i, Label: c.Label, Severity: c.Severity, Blocking: c.Decoration == "blocking", File: c.File, Line: c.Line, Subject: c.Subject, Discussion: c.Discussion})
			b.WriteString(string(f) + "\n")
		}
		ws := openWorkspace(ctx, o.ClonesRoot, repo, n, pr.HeadRefOid)
		defer ws.close()
		if ws.tools {
			system += codebasePrompt
		}
		out, err := o.Agent.Run(ctx, agent.Request{System: system + updatePrompt, Prompt: b.String(), Schema: updateSchema, Dir: ws.dir, ReadFiles: ws.tools})
		if err != nil {
			return nil, err
		}
		var a struct {
			Review
			Previous []struct {
				ID, Line     int
				Status, File string
			}
		}
		if err := json.Unmarshal(out, &a); err != nil {
			return nil, fmt.Errorf("parse review: %v", err)
		}
		r = &a.Review
		if err := challenge(ctx, o, ws, b.String(), r); err != nil {
			r.Challenge = "challenger failed, findings unchecked: " + truncate(err.Error(), 200)
		}
		for i := range r.Comments {
			r.Comments[i].Body = RenderComment(r.Comments[i], o.PlainCC)
		}
		for i := range r.Rejected {
			r.Rejected[i].Body = RenderComment(r.Rejected[i], o.PlainCC)
		}
		fixed := map[int]bool{} // one the agent forgot stays open
		for _, p := range a.Previous {
			switch {
			case p.ID < 0 || p.ID >= len(open):
			case p.Status == "fixed":
				fixed[p.ID] = true
			case p.File != "":
				open[p.ID].File, open[p.ID].Line = p.File, p.Line
			}
		}
		var still []Comment
		for i, c := range open {
			if fixed[i] {
				r.Fixed = append(r.Fixed, c)
			} else {
				c.Earlier = true
				still = append(still, c)
			}
		}
		open = still
		r.Context = ws.scope + ", only what is new since " + fmt.Sprintf("%.7s", old.HeadSHA)
	}
	r.Comments = append(r.Comments, open...)
	if slices.ContainsFunc(open, func(c Comment) bool { return c.Decoration == "blocking" }) {
		r.Verdict = "request_changes"
	}
	r.HeadSHA, r.Author, r.Skipped = pr.HeadRefOid, pr.Author.Login, skipped
	if r.Conventions == "" {
		r.Conventions = old.Conventions
	}
	if r.Context == "" {
		r.Context = "nothing new in the PR's own changes"
	}
	for i := range r.Comments {
		r.Comments[i].Inline = inDiff[r.Comments[i].File][r.Comments[i].Line]
	}
	sortComments(r.Comments)
	return r, nil
}

var hunkHeader = regexp.MustCompile(`(?m)^(@@ )-\S+ \+\S+( @@)|^index .*$`)

// changedFiles returns the files whose diff differs between two diffs of a
// PR, as they are now and as they were. That lines moved doesn't count.
func changedFiles(before, now string) (is, was string) {
	split := func(diff string) (order []string, files map[string]string) {
		files = map[string]string{}
		name := ""
		for _, l := range strings.SplitAfter(diff, "\n") {
			if m := diffHeaderRe.FindStringSubmatch(strings.TrimRight(l, "\n")); m != nil {
				name = m[1]
				order = append(order, name)
			}
			files[name] += l
		}
		return order, files
	}
	same := func(a, b string) bool {
		return strings.TrimSpace(hunkHeader.ReplaceAllString(a, "$1$2")) == strings.TrimSpace(hunkHeader.ReplaceAllString(b, "$1$2"))
	}
	oldOrder, old := split(before)
	order, files := split(now)
	for _, f := range order {
		if !same(old[f], files[f]) {
			is += files[f]
			was += old[f]
		}
	}
	for _, f := range oldOrder {
		if files[f] == "" { // the PR doesn't change it anymore
			was += old[f]
		}
	}
	return is, was
}
