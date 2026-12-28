package tui

import (
	"context"
	"errors"
	"fmt"
	"html"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"pr-reviewer/internal/agent"
	"pr-reviewer/internal/db"
	"pr-reviewer/internal/github"
	"pr-reviewer/internal/prlist"
	"pr-reviewer/internal/queue"
	"pr-reviewer/internal/review"
	"pr-reviewer/internal/tasks"
	"pr-reviewer/internal/totest"
	"pr-reviewer/internal/uitest"
)

// TestScreenshots draws the README's screenshots, with made-up data:
//
//	SCREENSHOTS=$PWD/docs go test ./internal/tui -run TestScreenshots
//
// docs/report.png is a browser's picture of the report of demoResult.
//
// Never put data of a real repo in here: this repo is public.
func TestScreenshots(t *testing.T) {
	out := os.Getenv("SCREENSHOTS")
	if out == "" {
		t.Skip("SCREENSHOTS isn't set")
	}
	m := demoModel(t)
	shot := func(name string, height int) {
		t.Helper()
		m.Update(tea.WindowSizeMsg{Width: 112, Height: height})
		if err := os.WriteFile(filepath.Join(out, name+".svg"), []byte(svg(m.View().Content, m.width)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Without running what a key starts: that would call GitHub or Claude.
	keys := func(keys ...string) {
		for _, k := range keys {
			msg := tea.KeyPressMsg{Code: []rune(k)[0], Text: k}
			switch k {
			case "enter":
				msg = tea.KeyPressMsg{Code: tea.KeyEnter}
			case "esc":
				msg = tea.KeyPressMsg{Code: tea.KeyEscape}
			}
			m.Update(msg)
		}
	}

	shot("queue", 24)
	keys("2")
	shot("tasks", 20)
	keys("3")
	shot("to-review", 13)
	keys("enter")
	m.Update(reviewMsg{key: "acme/shop#412", rev: m.Reviewer.Stored("acme/shop#412")})
	keys("S", "x")
	shot("review", 31)
	keys("esc", "esc", "5")
	shot("my-prs", 14)

	keys("j", "enter")
	m.Update(threadsMsg{key: "acme/shop#398"})
	m.Update(mergedMsg{key: "acme/shop#398", res: &review.Merge{
		Branch:  "delivery-slots",
		Summary: "Both sides changed how the checkout computes the delivery price. The merge uses main's new `priceFor()` and keeps your slot surcharge.",
		Resolved: []review.Resolution{
			{File: "src/checkout/price.ts", Why: "Calls main's priceFor() and adds your slot surcharge to its result.", Sure: true},
			{File: "src/checkout/summary.tsx", Why: "Main's new layout, with your delivery slot row.", Sure: true},
			{File: "src/checkout/limits.ts", Why: "Main raised the limit to 20 and you set 12. Took 20, as its commit is newer."},
		}}})
	m.status = ""
	shot("conflicts", 25)

	keys("esc", "4", "enter")
	m.job.planLoading = false
	m.job.plan = &uitest.IssuePlan{Change: "gift-wrapping", PRs: []uitest.PlanPR{
		{IssuePR: github.IssuePR{Number: 405, Title: "feat: offer gift wrapping in the cart"}, Status: "merged, in the checkout", Has: true},
		{IssuePR: github.IssuePR{Number: 409, Title: "feat: print the gift message on the packing slip"}, Status: "merged, in the checkout", Has: true},
	}}
	shot("ui-test", 34)
}

func demoModel(t *testing.T) *model {
	now := time.Now()
	d := db.MustOpen(filepath.Join(t.TempDir(), "demo.db"))
	t.Cleanup(func() { d.Close() })
	pr := func(n int, title, author string, ago time.Duration) github.PR {
		return github.PR{Repo: "acme/shop", Number: n, Title: title, Author: author, CreatedAt: now.Add(-2 * ago), UpdatedAt: now.Add(-ago)}
	}

	rev := &review.Review{
		Overview: "Lets customers pay with a saved card. The checkout lists the cards of the account, and the payment service charges the one that was picked.",
		Summary:  "Solid and well tested, but a double click charges the card twice. That should be fixed before it ships.",
		Verdict:  "request_changes", HeadSHA: "abc", Author: "mira", Context: "diff + codebase, 1 linked issue(s)",
		Challenge: "1 of 2 serious findings confirmed",
		Comments: []review.Comment{
			{Label: "issue", Decoration: "blocking", Subject: "A double click on Pay charges the card twice",
				Discussion: "`pay()` starts a new charge on every call, and the button stays enabled until the answer is there. Disable it while paying, and send an idempotency key.",
				Severity:   "critical", Importance: 9, File: "src/checkout/pay-button.tsx", Line: 48, Inline: true},
			{Label: "suggestion", Decoration: "non-blocking", Subject: "Reuse formatCard() for the last four digits",
				Discussion: "The account page has this helper already, and it also handles 15-digit cards.",
				Severity:   "low", Importance: 4, File: "src/checkout/saved-cards.tsx", Line: 21, Topics: []string{"simplify"}, Inline: true},
			{Label: "question", Decoration: "non-blocking", Subject: "Should expired cards be listed?",
				Severity: "medium", Importance: 5, File: "src/checkout/saved-cards.tsx", Line: 34, Inline: true},
		},
		Rejected: []review.Comment{{Label: "issue", Subject: "Card tokens reach the log", Challenge: "refuted: the logger masks them"}},
	}
	for i, c := range rev.Comments {
		rev.Comments[i].Body = review.RenderComment(c, false)
	}
	reviews := db.NewTable[review.Review](d, "reviews")
	reviews.Put("acme/shop#412", rev)
	reviews.Put("acme/shop#407", &review.Review{Verdict: "approve"})
	reviews.Put("acme/api#96", &review.Review{Verdict: "comment", Comments: []review.Comment{{PostedURL: "x"}}})
	db.NewTable[agent.Usage](d, "usage").Put(agent.UsageKey, &agent.Usage{Windows: map[string]agent.UsageWindow{
		"five_hour": {Utilization: .28, ResetsAt: now.Add(time.Hour).Unix()}, "seven_day": {Utilization: .41, ResetsAt: now.Add(time.Hour).Unix()}}})

	reviewer := review.NewReviewer(review.Options{}, d)
	prs := &prlist.List{Me: "sam", Reviewer: reviewer, Members: map[string]bool{"mira": true, "jonas": true}}
	api := pr(96, "fix: return 409 when a voucher was used already", "lee", 26*time.Hour)
	api.Repo = "acme/api"
	prs.Seed(map[string][]github.PR{"": {
		pr(412, "feat: pay with a saved card", "mira", 12*time.Minute),
		pr(407, "fix: keep the cart when the session expires", "jonas", 3*time.Hour),
		pr(415, "refactor: one address form for checkout and account", "priya", 5*time.Hour), api,
	}}, []github.Approval{})

	owner := github.OwnerGroup{Pattern: "src/checkout/", Owners: []string{"@acme/payments"}, Files: []string{"a", "b", "c"}}
	rule := github.Rule{Source: "ruleset", Approvals: 2, CodeOwners: true, ThreadsResolved: true}
	merges := map[int]github.MergeStatus{
		401: {Rule: rule, Approvals: []string{"mira", "lee"}},
		398: {Rule: rule, Approvals: []string{"jonas"}, Owners: []github.OwnerGroup{owner}},
		410: {Rule: rule, Unresolved: 2, Approvals: []string{"mira", "jonas"}},
	}
	mine := &prlist.Mine{Me: "sam", Reviewer: reviewer, LoadMerge: func(_ context.Context, _ string, n int) (github.MergeStatus, error) {
		return merges[n], nil
	}}
	mine.Seed([]github.MyPR{
		{PR: pr(401, "feat: show the stock level on the product page", "sam", time.Hour), MergeState: "CLEAN", Checks: "SUCCESS"},
		{PR: pr(398, "feat: pick a delivery slot", "sam", 4*time.Hour), MergeState: "DIRTY", Checks: "SUCCESS"},
		{PR: pr(410, "fix: round prices per line item", "sam", 7*time.Hour), MergeState: "BLOCKED", Checks: "PENDING", Unresolved: 2},
	})

	db.NewTable[uitest.Result](d, "uitests").Put("acme/shop#388", demoResult(now, t.TempDir()))
	repo := t.TempDir()
	if out, err := exec.Command("sh", "-c", `git init -q "$1" && git -C "$1" remote add origin git@github.com:acme/shop.git`, "sh", repo).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	tester, err := uitest.New(t.Context(), uitest.Options{URL: "https://shop.acme.test", Dir: repo}, d, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	toTest := &totest.List{Me: "sam", Tester: tester, Board: &totest.Board{Owner: "acme", Number: 12, Status: "Ready for testing", Tested: "Ready for deployment"}}
	toTest.Seed([]github.Issue{{Repo: "acme/shop", Number: 388, Title: "Customers can have an order gift-wrapped", Column: "Ready for testing"}})

	board := tasks.New(d)
	card := func(text string, to tasks.Status) {
		id := board.Add("x")
		if err := errors.Join(board.Edit(id, text, now), board.Move(id, to, 0)); err != nil {
			t.Fatal(err)
		}
	}
	card("Plan the checkout rework\n\nSplit it so that payment can ship first", "todo")
	card("Ask Jonas about the voucher API\ndue: tomorrow", "todo")
	card("Write the release notes\ndue: today", "doing")
	card("Pick a delivery slot, #398\n\nhttps://github.com/acme/shop/pull/398", "doing")
	card("Book the train to the offsite", "done")

	m := newModel(t.Context(), App{Agent: "Claude", Tasks: board, Hidden: queue.NewHidden(d), PRs: prs, Mine: mine, ToTest: toTest, Tester: tester, Reviewer: reviewer, Usage: agent.LoadUsage(d)})
	run(m, m.loadList(false))
	run(m, m.loadMine(false))
	run(m, m.loadBoard(false))
	return m
}

// demoResult is a made-up test of an issue.
func demoResult(now time.Time, output string) *uitest.Result {
	return &uitest.Result{
		Title:   "Customers can have an order gift-wrapped",
		Summary: "Gift wrapping works in the cart and on the order. The gift message has no length limit yet, and the packing slip could not be checked.",
		Started: now.Add(-14 * time.Minute), Finished: now, HeadSHA: "4f1c9ab20", Output: output,
		Checks: []uitest.Check{
			{AC: "AC-1.1", Check: "Gift wrapping adds 3.50 to the cart", Expected: "The total goes from 42.00 to 45.50.", Observed: "The total shows 45.50.", Result: "pass",
				Screenshots: []uitest.Shot{{File: "cart.png", Verify: "Gift wrapping is ticked and the total is 45.50."}}},
			{AC: "AC-1.2", Check: "Unticking it removes the price", Expected: "The total is 42.00 again.", Observed: "The total shows 42.00.", Result: "pass"},
			{AC: "AC-2.1", Check: "A gift message is limited to 200 characters", Expected: "The field stops at 200 characters.", Observed: "It took 260 characters and saved them.", Result: "fail",
				Screenshots: []uitest.Shot{{File: "message.png", Verify: "The counter is over the limit, and Save is still enabled."}}},
			{AC: "AC-2.2", Check: "The message is on the packing slip", Expected: "The slip shows the message.", Observed: "The local stack has no printer service.", Result: "not_run"},
		},
		Comment: &uitest.IssueComment{Intro: "Tested on `4f1c9ab`, which includes #405 and #409.", ACs: []uitest.ACResult{
			{AC: "AC-1.1", Title: "price added", Result: "pass", Value: "45.50"}, {AC: "AC-1.2", Title: "price removed", Result: "pass", Value: "42.00"},
			{AC: "AC-2.1", Title: "message limit", Result: "fail", Value: "260 characters saved"}, {AC: "AC-2.2", Title: "packing slip", Result: "not_run"},
		}, Missing: []string{"the 200 character limit"}},
	}
}

var (
	sgr   = regexp.MustCompile(`\x1b\[([0-9;]*)m`)
	words = regexp.MustCompile(`[!-~]+|[^ -~]`)
)

// svg draws a screen like a dark terminal window. Every word is placed by
// itself, so the columns line up in any monospace font.
func svg(screen string, cols int) string {
	const cw, lh, pad, bar, fg, bg = 8.4, 20.0, 18.0, 34.0, "#d5dae3", "#161a21"
	colors := map[string]string{"31": "#ff7b72", "32": "#6bd68a", "33": "#e5b85c", "34": "#79b8ff", "35": "#c9a2ff", "36": "#66d0d8"}
	lines := strings.Split(screen, "\n")
	w, h := float64(cols)*cw+2*pad, float64(len(lines))*lh+bar+pad
	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %.0f %.0f" width="%.0f" height="%.0f" font-family="ui-monospace, SFMono-Regular, Menlo, Consolas, 'DejaVu Sans Mono', monospace" font-size="14">`+"\n", w, h, w, h)
	fmt.Fprintf(&b, `<rect width="%.0f" height="%.0f" rx="10" fill="%s"/>`+"\n", w, h, bg)
	for i, c := range []string{"#ff5f57", "#febc2e", "#28c840"} {
		fmt.Fprintf(&b, `<circle cx="%d" cy="17" r="5.5" fill="%s"/>`, 20+i*18, c)
	}
	isBold, isFaint, reverse, color := false, false, false, fg
	draw := func(text string, col, row int) {
		x, y := pad+float64(col)*cw, bar+float64(row)*lh
		width := float64(ansi.StringWidth(text)) * cw
		fill := color
		if reverse {
			fmt.Fprintf(&b, `<rect x="%.1f" y="%.1f" width="%.1f" height="%.0f" fill="%s"/>`, x, y, width, lh, color)
			fill = bg
		}
		for _, word := range words.FindAllStringIndex(text, -1) {
			s := text[word[0]:word[1]]
			at := x + float64(ansi.StringWidth(text[:word[0]]))*cw
			attrs := ""
			if isBold {
				attrs += ` font-weight="700"`
			}
			if isFaint {
				attrs += ` opacity=".6"`
			}
			fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" textLength="%.1f" fill="%s"%s>%s</text>`,
				at, y+14.5, float64(ansi.StringWidth(s))*cw, fill, attrs, html.EscapeString(s))
		}
	}
	for row, line := range lines {
		col, at := 0, 0
		for _, m := range append(sgr.FindAllStringSubmatchIndex(line, -1), []int{len(line), len(line), len(line), len(line)}) {
			draw(line[at:m[0]], col, row)
			col += ansi.StringWidth(line[at:m[0]])
			at = m[1]
			if m[0] == len(line) {
				break
			}
			for _, code := range strings.Split(line[m[2]:m[3]], ";") {
				switch code {
				case "", "0":
					isBold, isFaint, reverse, color = false, false, false, fg
				case "1":
					isBold = true
				case "2":
					isFaint = true
				case "7":
					reverse = true
				case "39":
					color = fg
				default:
					if c, ok := colors[code]; ok {
						color = c
					}
				}
			}
		}
		b.WriteString("\n")
	}
	b.WriteString("</svg>\n")
	return b.String()
}
