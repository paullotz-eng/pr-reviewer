package github

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ListPRs returns open PRs, newest first. Without a query: the repo's PRs, or
// PRs where your review is requested. With a query: a GitHub search within the
// repo or org.
func ListPRs(ctx context.Context, repo, org, query string, limit int) ([]PR, error) {
	if query != "" {
		// The search API takes the query as typed. `gh search prs` would quote
		// any word after a colon, so "Improvement #69597: Bulk invoice" broke.
		q := "is:pr is:open " + query
		switch {
		case repo != "":
			q += " repo:" + repo
		case org != "":
			q += " org:" + org
		}
		return searchPRs(ctx, q, limit)
	}
	args := []string{
		"search", "prs",
		"--state=open", "--sort=created", "--order=desc",
		"--limit", strconv.Itoa(limit),
		"--json", "number,title,author,createdAt,updatedAt,url,isDraft,repository",
	}
	if repo != "" {
		args = append(args, "--repo", repo)
	} else {
		args = append(args, "--review-requested=@me")
	}
	out, err := gh(ctx, nil, args...)
	if err != nil {
		return nil, err
	}

	var raw []struct {
		Number     int       `json:"number"`
		Title      string    `json:"title"`
		CreatedAt  time.Time `json:"createdAt"`
		UpdatedAt  time.Time `json:"updatedAt"`
		URL        string    `json:"url"`
		IsDraft    bool      `json:"isDraft"`
		Author     struct{ Login string }
		Repository struct{ NameWithOwner string }
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, err
	}
	prs := make([]PR, len(raw))
	for i, r := range raw {
		prs[i] = PR{
			Repo:      r.Repository.NameWithOwner,
			Number:    r.Number,
			Title:     r.Title,
			Author:    r.Author.Login,
			CreatedAt: r.CreatedAt,
			UpdatedAt: r.UpdatedAt,
			URL:       r.URL,
			IsDraft:   r.IsDraft,
		}
	}
	return prs, nil
}

// TeamPRs returns open, non-draft PRs by members, within repo or else org.
// It uses the search API directly: there, repeated author: qualifiers are ORed,
// which `gh search prs` does not support. Queries are capped at 256 characters,
// so large teams are split over several searches.
func TeamPRs(ctx context.Context, repo, org string, members map[string]bool) ([]PR, error) {
	const maxQuery = 256
	base := "is:pr is:open draft:false org:" + org
	if repo != "" {
		base = "is:pr is:open draft:false repo:" + repo
	}

	logins := slices.Sorted(maps.Keys(members))
	var prs []PR
	for len(logins) > 0 {
		q := base
		for len(logins) > 0 && len(q)+len(" author:")+len(logins[0]) <= maxQuery {
			q += " author:" + logins[0]
			logins = logins[1:]
		}
		if q == base { // a single login that doesn't fit; skip it
			logins = logins[1:]
			continue
		}
		found, err := searchPRs(ctx, q, 100)
		if err != nil {
			return nil, err
		}
		prs = append(prs, found...)
	}
	return prs, nil
}

// searchPRs runs one search API query, newest first, returning at most limit
// PRs (the API caps a page at 100).
func searchPRs(ctx context.Context, query string, limit int) ([]PR, error) {
	out, err := gh(ctx, nil, "api", "-X", "GET", "search/issues",
		"-f", "q="+query, "-f", "sort=created", "-f", "order=desc",
		"-f", "per_page="+strconv.Itoa(min(limit, 100)))
	if err != nil {
		return nil, err
	}
	var res struct {
		Items []struct {
			Number        int       `json:"number"`
			Title         string    `json:"title"`
			CreatedAt     time.Time `json:"created_at"`
			UpdatedAt     time.Time `json:"updated_at"`
			HTMLURL       string    `json:"html_url"`
			Draft         bool      `json:"draft"`
			RepositoryURL string    `json:"repository_url"`
			User          struct{ Login string }
		}
	}
	if err := json.Unmarshal(out, &res); err != nil {
		return nil, err
	}
	prs := make([]PR, len(res.Items))
	for i, it := range res.Items {
		_, repo, _ := strings.Cut(it.RepositoryURL, "/repos/")
		prs[i] = PR{
			Repo:      repo,
			Number:    it.Number,
			Title:     it.Title,
			Author:    it.User.Login,
			CreatedAt: it.CreatedAt,
			UpdatedAt: it.UpdatedAt,
			URL:       it.HTMLURL,
			IsDraft:   it.Draft,
		}
	}
	return prs, nil
}

// MergePRs combines PR lists without duplicates, newest first.
func MergePRs(lists ...[]PR) []PR {
	seen := map[string]bool{}
	var all []PR
	for _, list := range lists {
		for _, pr := range list {
			if !seen[pr.Key()] {
				seen[pr.Key()] = true
				all = append(all, pr)
			}
		}
	}
	slices.SortStableFunc(all, func(a, b PR) int { return b.CreatedAt.Compare(a.CreatedAt) })
	return all
}
