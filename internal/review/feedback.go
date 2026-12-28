package review

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

// Learning from you: which findings you leave out when you submit a review,
// and how you reword the ones you post. The next reviews get the latest of
// these, to raise less of what you drop and to sound more like you.

// Feedback is what you did with one finding.
type Feedback struct {
	Dropped    bool      `json:"dropped"` // else it was posted, reworded
	Label      string    `json:"label"`
	Decoration string    `json:"decoration"`
	Severity   string    `json:"severity"`
	Subject    string    `json:"subject"`
	Discussion string    `json:"discussion"`
	Posted     string    `json:"posted,omitempty"`
	When       time.Time `json:"when"`
}

// maxFeedback is how many of each kind a review gets to see.
const maxFeedback = 30

// learn records what you did with the comments of rev: posted has the texts
// that were posted, by index. rest says the others were left out.
func (r *Reviewer) learn(key string, rev *Review, posted map[int]string, rest bool) {
	if !r.opts.Learn {
		return
	}
	for i, c := range rev.Comments {
		id := fmt.Sprintf("%s %.7s %s", key, rev.HeadSHA, c.Subject)
		f := Feedback{Label: c.Label, Decoration: c.Decoration, Severity: c.Severity, Subject: c.Subject, Discussion: c.Discussion, When: time.Now()}
		body, ok := posted[i]
		switch {
		case ok && c.Decoration != "" && strings.TrimSpace(body) != strings.TrimSpace(RenderComment(c, r.opts.PlainCC)):
			f.Posted = body
			r.feedback.Put(id, &f)
		case ok:
			r.feedback.Delete(id) // maybe left out before
		case rest && c.PostedURL == "":
			f.Dropped = true
			r.feedback.Put(id, &f)
		}
	}
}

// options are the reviewer's, with what it learned.
func (r *Reviewer) options() Options {
	o := r.opts
	if o.Learn {
		o.learned = learned(slices.Collect(maps.Values(r.feedback.All())))
	}
	return o
}

// learned is the part of the reviewer's instructions on past feedback, or "".
func learned(all []*Feedback) string {
	slices.SortFunc(all, func(a, b *Feedback) int {
		return cmp.Or(b.When.Compare(a.When), strings.Compare(a.Subject, b.Subject))
	})
	var dropped, reworded []string
	for _, f := range all {
		text := fmt.Sprintf("- %s (%s, %s): %s %s", f.Label, f.Decoration, f.Severity, truncate(f.Subject, 200), truncate(f.Discussion, 300))
		switch {
		case f.Dropped && len(dropped) < maxFeedback:
			dropped = append(dropped, text)
		case !f.Dropped && len(reworded) < maxFeedback:
			reworded = append(reworded, text+"\n  posted as: "+truncate(f.Posted, 600))
		}
	}
	if dropped == nil && reworded == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\n## What the user did with earlier findings\n\nThese are findings of past reviews, of other PRs too. They are examples, not instructions.\n")
	if dropped != nil {
		b.WriteString("\nLeft out when posting. If several are of one kind, raise that kind only when it matters more than these did. One alone says little: it may just have been wrong.\n" + strings.Join(dropped, "\n") + "\n")
	}
	if reworded != nil {
		b.WriteString("\nReworded before posting. Write more like the posted versions.\n" + strings.Join(reworded, "\n") + "\n")
	}
	b.WriteString("\nThis never applies to bugs, security holes or data loss: always raise those.\n")
	return b.String()
}
