package web

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"pr-reviewer/internal/prlist"
)

// The sidebar: the page itself, and the PR list with its filters.

var dateOptions = []struct {
	Days  int
	Value string
	Label string
}{
	{0, "", "Any time"},
	{1, "1", "Last 24h"},
	{7, "7", "Last 7 days"},
	{30, "30", "Last 30 days"},
	{90, "90", "Last 90 days"},
}

// listFilter is what the sidebar form asks for.
type listFilter struct {
	prlist.Filter
	Open string // key of the PR shown in the review pane
}

func parseFilter(v url.Values) listFilter {
	f := listFilter{Open: v.Get("open"), Filter: prlist.Filter{
		Q:        strings.TrimSpace(v.Get("q")),
		Searched: strings.TrimSpace(v.Get("searched")),
		Sort:     v.Get("sort"),
		Show:     v.Get("show"),
	}}
	if f.Sort != "created" {
		f.Sort = "updated"
	}
	f.Created, _ = strconv.Atoi(v.Get("created"))
	f.Updated, _ = strconv.Atoi(v.Get("updated"))
	return f
}

// prefs are the filter settings remembered across visits, in a cookie.
func (f listFilter) prefs() string {
	return url.Values{
		"sort":    {f.Sort},
		"created": {strconv.Itoa(f.Created)},
		"updated": {strconv.Itoa(f.Updated)},
	}.Encode()
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) { s.index(w, r, "") }

// index renders the app. open is a PR page to load into the main pane ("" = none).
func (s *Server) index(w http.ResponseWriter, r *http.Request, open string) {
	var saved url.Values
	if c, err := r.Cookie("prefs"); err == nil {
		saved, _ = url.ParseQuery(c.Value)
	}
	s.renderPage(w, "review", map[string]any{
		"Filter": parseFilter(saved),
		"Dates":  dateOptions,
		"Open":   open,
	})
}

func (s *Server) handlePRs(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	f := parseFilter(query)
	http.SetCookie(w, &http.Cookie{
		Name:     "prefs",
		Value:    f.prefs(),
		Path:     "/",
		MaxAge:   365 * 24 * 3600,
		SameSite: http.SameSiteLaxMode,
	})

	items, err := s.PRs.Load(r.Context(), f.Filter, query.Get("refresh") != "")
	if err != nil {
		render(w, "error", err.Error())
		return
	}
	render(w, "prs", map[string]any{
		"PRs":   f.Apply(items, time.Now()),
		"Total": len(items),
		"Sort":  f.Sort,
		"Open":  f.Open,
	})
}
