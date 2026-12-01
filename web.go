package main

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"html"
	"html/template"
	"io/fs"
	"log"
	"maps"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The frontend: Go templates rendered on the server, swapped into the page by htmx.
//
//go:embed web
var webFS embed.FS

//go:embed avatar.svg
var avatarSVG []byte

type app struct {
	repo, org, me string
	limit         int
	members       map[string]bool
	plainCC       bool
	usage         *usageTracker
	store         *store
	runs          *runner
	// review runs a review (or waits for the one already running) and stores it.
	review func(ctx context.Context, repo string, n int) (*Review, error)
	tmpl   *template.Template

	mu    sync.Mutex
	lists map[string][]PR // PR lists by GitHub search query ("" = the default list)
}

var templateFuncs = template.FuncMap{
	"ago":        ago,
	"key":        func(pr PR) string { return prKey(pr.Repo, pr.Number) },
	"verdict":    func(v string) string { return strings.ReplaceAll(v, "_", " ") },
	"labelColor": func(label string) string { return or(labelColors[label], "6B7280") },
	"loc": func(c Comment) string {
		if c.File == "" {
			return "general"
		}
		return fmt.Sprintf("%s:%d", c.File, c.Line)
	},
	// A challenge reads "outcome: reason".
	"challengeOutcome": func(s string) string { o, _, _ := strings.Cut(s, ": "); return o },
	"challengeReason":  func(s string) string { _, r, _ := strings.Cut(s, ": "); return r },
	"plural": func(n int, word string) string {
		if n == 1 {
			return "1 " + word
		}
		return fmt.Sprintf("%d %ss", n, word)
	},
	"events": func() []option {
		return []option{{"COMMENT", "Comment"}, {"APPROVE", "Approve"}, {"REQUEST_CHANGES", "Request changes"}}
	},
}

type option struct{ Value, Label string }

// or returns s, or fallback if s is empty.
func or(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}

func ago(t time.Time) string {
	d := time.Since(t)
	for _, u := range []struct {
		d    time.Duration
		unit string
	}{{24 * time.Hour, "d"}, {time.Hour, "h"}, {time.Minute, "m"}} {
		if d >= u.d {
			return fmt.Sprintf("%d%s ago", d/u.d, u.unit)
		}
	}
	return "just now"
}

func (a *app) routes() http.Handler {
	a.tmpl = template.Must(template.New("").Funcs(templateFuncs).ParseFS(webFS, "web/*.html"))
	static, _ := fs.Sub(webFS, "web")
	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))
	mux.HandleFunc("GET /favicon.svg", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/svg+xml")
		w.Write(avatarSVG)
	})
	mux.HandleFunc("GET /{$}", a.index)
	mux.HandleFunc("GET /prs", a.prs)
	mux.HandleFunc("GET /usage", func(w http.ResponseWriter, r *http.Request) {
		a.render(w, "usage", usageViewOf(a.usage.get(), time.Now()))
	})
	mux.HandleFunc("GET /pr/{owner}/{name}/{n}", a.pr)
	mux.HandleFunc("POST /pr/{owner}/{name}/{n}/review", a.runReview)
	mux.HandleFunc("POST /pr/{owner}/{name}/{n}/comment/{i}", a.postComment)
	mux.HandleFunc("POST /pr/{owner}/{name}/{n}/submit", a.submit)
	return mux
}

func (a *app) render(w http.ResponseWriter, name string, data any) {
	var buf bytes.Buffer
	if err := a.tmpl.ExecuteTemplate(&buf, name, data); err != nil {
		log.Printf("render %s: %v", name, err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(buf.Bytes())
}

// --- PR list ---

var dateOptions = []struct {
	Days  int
	Value string
	Label string
}{{0, "", "Any time"}, {1, "1", "Last 24h"}, {7, "7", "Last 7 days"}, {30, "30", "Last 30 days"}, {90, "90", "Last 90 days"}}

// listFilter is what the sidebar form asks for.
type listFilter struct {
	Q        string // text filter
	Searched string // GitHub search the list came from ("" = default list)
	Open     string // key of the PR shown in the main pane
	Sort     string // "updated" or "created"
	TeamOnly bool
	Created  int // only PRs created within this many days (0 = any time)
	Updated  int // only PRs updated within this many days (0 = any time)
}

func parseFilter(v url.Values) listFilter {
	f := listFilter{Q: strings.TrimSpace(v.Get("q")), Searched: strings.TrimSpace(v.Get("searched")), Open: v.Get("open"),
		Sort: v.Get("sort"), TeamOnly: v.Get("team") != ""}
	if f.Sort != "created" {
		f.Sort = "updated"
	}
	f.Created, _ = strconv.Atoi(v.Get("created"))
	f.Updated, _ = strconv.Atoi(v.Get("updated"))
	return f
}

// prefs are the filter settings remembered across visits.
func (f listFilter) prefs() string {
	return url.Values{"sort": {f.Sort}, "created": {strconv.Itoa(f.Created)}, "updated": {strconv.Itoa(f.Updated)}}.Encode()
}

// apply returns the matching PRs, sorted, without changing prs.
func (f listFilter) apply(prs []PR, now time.Time) []PR {
	var terms []string
	if f.Q != f.Searched { // else GitHub already matched it
		terms = strings.Fields(strings.ToLower(f.Q))
	}
	within := func(t time.Time, days int) bool { return days == 0 || now.Sub(t) <= time.Duration(days)*24*time.Hour }
	var out []PR
	for _, pr := range prs {
		if f.TeamOnly && !pr.Team && !pr.Mine || !within(pr.CreatedAt, f.Created) || !within(pr.UpdatedAt, f.Updated) {
			continue
		}
		hay := strings.ToLower(fmt.Sprintf("%s %s %s #%d", pr.Title, pr.Author, pr.Repo, pr.Number))
		if !slices.ContainsFunc(terms, func(t string) bool { return !strings.Contains(hay, t) }) {
			out = append(out, pr)
		}
	}
	at := func(pr PR) time.Time {
		if f.Sort == "created" {
			return pr.CreatedAt
		}
		return pr.UpdatedAt
	}
	slices.SortStableFunc(out, func(a, b PR) int { return at(b).Compare(at(a)) })
	return out
}

func (a *app) index(w http.ResponseWriter, r *http.Request) {
	var saved url.Values
	if c, err := r.Cookie("prefs"); err == nil {
		saved, _ = url.ParseQuery(c.Value)
	}
	a.render(w, "index.html", map[string]any{
		"Filter": parseFilter(saved),
		"Dates":  dateOptions,
		"Usage":  usageViewOf(a.usage.get(), time.Now()),
	})
}

func (a *app) prs(w http.ResponseWriter, r *http.Request) {
	f := parseFilter(r.URL.Query())
	http.SetCookie(w, &http.Cookie{Name: "prefs", Value: f.prefs(), Path: "/", MaxAge: 365 * 24 * 3600, SameSite: http.SameSiteLaxMode})
	prs, err := a.list(r.Context(), f.Searched, r.URL.Query().Get("refresh") != "")
	if err != nil {
		a.render(w, "error", err.Error())
		return
	}
	for i := range prs {
		prs[i].Mine = prs[i].Author == a.me
		prs[i].Team = a.members[prs[i].Author]
		key := prKey(prs[i].Repo, prs[i].Number)
		prs[i].Status, prs[i].StatusKind = reviewStatus(a.store.get(key), a.runs.isRunning(key))
	}
	a.render(w, "prs", map[string]any{"PRs": f.apply(prs, time.Now()), "Total": len(prs), "Sort": f.Sort, "Open": f.Open})
}

// list returns a copy of the PRs for a GitHub search, from the cache unless
// refresh is set. Filtering and sorting happen on the copy, so typing in the
// filter box doesn't call GitHub. If a refresh fails, the cached list is kept.
func (a *app) list(ctx context.Context, query string, refresh bool) ([]PR, error) {
	a.mu.Lock()
	prs, ok := a.lists[query]
	a.mu.Unlock()
	if !ok || refresh {
		fresh, err := a.fetch(ctx, query)
		if err != nil && !ok {
			return nil, err
		}
		if err != nil {
			log.Printf("refreshing PRs: %v", err)
		} else {
			prs = fresh
			a.mu.Lock()
			a.lists[query] = fresh
			a.mu.Unlock()
		}
	}
	return slices.Clone(prs), nil
}

func (a *app) fetch(ctx context.Context, query string) ([]PR, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	prs, err := listPRs(ctx, a.repo, a.org, query, a.limit)
	// Team PRs rarely request your review directly (they ask a team, or
	// you already reviewed), so add them to the default list.
	if err == nil && query == "" && len(a.members) > 0 {
		var team []PR
		if team, err = teamPRs(ctx, a.repo, a.org, a.members); err == nil {
			prs = mergePRs(prs, team)
		}
	}
	return prs, err
}

// cachedPR finds a listed PR, for the review header.
func (a *app) cachedPR(repo string, n int) PR {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, prs := range a.lists {
		if i := slices.IndexFunc(prs, func(pr PR) bool { return pr.Repo == repo && pr.Number == n }); i >= 0 {
			return prs[i]
		}
	}
	return PR{Repo: repo, Number: n, Title: prKey(repo, n), URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, n)}
}

// --- Usage ---

type usageView struct {
	Known   bool
	Windows []usageItem
}

type usageItem struct {
	Name, Title, Level string
	Pct, Left          int
}

// Plan usage is only known after a claude call, so it can lag behind.
func usageViewOf(u Usage, now time.Time) usageView {
	names := map[string]string{"five_hour": "5h", "seven_day": "week"}
	v := usageView{Known: len(u.Windows) > 0}
	for _, k := range slices.Sorted(maps.Keys(u.Windows)) {
		w := u.Windows[k]
		it := usageItem{Name: or(names[k], k), Title: "window has reset since last check"}
		if w.ResetsAt > now.Unix() {
			it.Pct = int(math.Round(w.Utilization * 100))
			it.Title = fmt.Sprintf("%d%% used, resets %s", it.Pct, time.Unix(w.ResetsAt, 0).Format("Mon 15:04"))
		}
		it.Left = 100 - it.Pct
		switch {
		case it.Pct >= 90:
			it.Level = "crit"
		case it.Pct >= 70:
			it.Level = "warn"
		}
		v.Windows = append(v.Windows, it)
	}
	return v
}

// --- Review ---

type reviewView struct {
	Base     string // URL of the PR in this app, "/pr/owner/name/n"
	Rev      *Review
	Outdated bool // new commits since the review
	Comments []commentView
	Picked   int
	Event    string
}

type commentView struct {
	Comment
	Index  int
	Base   string
	Picked bool   // ticked for the review
	Edited bool   // Body differs from what the reviewer wrote
	Error  string // posting it failed
}

// prPath reads the PR from a /pr/{owner}/{name}/{n} URL.
func prPath(r *http.Request) (repo string, n int, base string, err error) {
	repo = r.PathValue("owner") + "/" + r.PathValue("name")
	n, err = strconv.Atoi(r.PathValue("n"))
	return repo, n, "/pr/" + repo + "/" + strconv.Itoa(n), err
}

func (a *app) pr(w http.ResponseWriter, r *http.Request) {
	repo, n, base, err := prPath(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	a.render(w, "pr", map[string]any{"PR": a.cachedPR(repo, n), "Base": base, "Force": r.URL.Query().Get("force") != ""})
}

func (a *app) comment(base string, i int, c Comment) commentView {
	return commentView{Comment: c, Index: i, Base: base, Picked: c.PostedURL == "",
		Edited: c.Decoration != "" && c.Body != renderComment(c, a.plainCC)}
}

func (a *app) renderReview(w http.ResponseWriter, base string, rev *Review, outdated bool) {
	v := reviewView{Base: base, Rev: rev, Outdated: outdated, Event: strings.ToUpper(rev.Verdict)}
	for i, c := range rev.Comments {
		cv := a.comment(base, i, c)
		if cv.Picked {
			v.Picked++
		}
		v.Comments = append(v.Comments, cv)
	}
	a.render(w, "review", v)
}

func (a *app) runReview(w http.ResponseWriter, r *http.Request) {
	repo, n, base, err := prPath(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("HX-Trigger", "usage") // a claude call updates the plan usage
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Minute)
	defer cancel()
	sha, err := prHeadSHA(ctx, repo, n)
	rev := a.store.get(prKey(repo, n))
	if err == nil && (rev == nil || r.FormValue("force") != "") {
		rev, err = a.review(ctx, repo, n)
	}
	if err != nil {
		log.Print(err)
		a.render(w, "review-error", err.Error())
		return
	}
	a.renderReview(w, base, rev, rev.HeadSHA != sha)
}

// Post one comment right away.
func (a *app) postComment(w http.ResponseWriter, r *http.Request) {
	repo, n, base, err := prPath(r)
	i, ierr := strconv.Atoi(r.PathValue("i"))
	if err = errors.Join(err, ierr); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	r.ParseForm()
	key := prKey(repo, n)
	rev := a.store.get(key)
	if rev == nil || i < 0 || i >= len(rev.Comments) {
		a.render(w, "review-error", "unknown review or comment, re-run the review")
		return
	}
	c := rev.Comments[i]
	if body, ok := r.PostForm["body-"+strconv.Itoa(i)]; ok {
		c.Body = body[0] // possibly edited
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	cv := a.comment(base, i, c)
	if c.PostedURL, err = postComment(ctx, repo, n, rev.HeadSHA, c); err != nil {
		log.Print(err)
		cv.Error = err.Error()
		cv.Picked = slices.Contains(r.PostForm["pick"], strconv.Itoa(i))
	} else {
		log.Printf("posted comment on %s: %s", key, c.PostedURL)
		a.store.markPosted(key, map[int]string{i: c.Body}, c.PostedURL)
		cv.PostedURL = or(c.PostedURL, fmt.Sprintf("https://github.com/%s/pull/%d", repo, n))
	}
	a.render(w, "comment", cv)
}

// Submit the ticked comments as one GitHub review with a verdict.
func (a *app) submit(w http.ResponseWriter, r *http.Request) {
	repo, n, base, err := prPath(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// Problems are shown next to the button, keeping what was typed.
	fail := func(msg string) {
		w.Header().Set("HX-Retarget", "#submit-status")
		w.Header().Set("HX-Reswap", "innerHTML")
		w.Write([]byte(html.EscapeString(msg)))
	}
	r.ParseForm()
	event, body := r.PostForm.Get("event"), r.PostForm.Get("body")
	if !slices.Contains([]string{"COMMENT", "APPROVE", "REQUEST_CHANGES"}, event) {
		fail(fmt.Sprintf("invalid event %q", event))
		return
	}
	key := prKey(repo, n)
	rev := a.store.get(key)
	if rev == nil {
		fail("unknown review, re-run it")
		return
	}
	var comments []Comment
	bodies := map[int]string{}
	for _, s := range r.PostForm["pick"] {
		i, err := strconv.Atoi(s)
		if err != nil || i < 0 || i >= len(rev.Comments) {
			fail("unknown comment " + s)
			return
		}
		c := rev.Comments[i]
		if b, ok := r.PostForm["body-"+s]; ok {
			c.Body = b[0]
		}
		comments = append(comments, c)
		bodies[i] = c.Body
	}
	if event == "REQUEST_CHANGES" && strings.TrimSpace(body) == "" && len(comments) == 0 {
		fail("Requesting changes needs a summary or at least one comment.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	url, err := submitReview(ctx, repo, n, rev.HeadSHA, event, body, comments)
	if err != nil {
		log.Print(err)
		fail("failed: " + err.Error())
		return
	}
	log.Printf("submitted %s review on %s with %d comments: %s", event, key, len(comments), url)
	a.store.markPosted(key, bodies, url)
	sha, _ := prHeadSHA(ctx, repo, n)
	rev = a.store.get(key)
	a.renderReview(w, base, rev, sha != "" && rev.HeadSHA != sha)
}
