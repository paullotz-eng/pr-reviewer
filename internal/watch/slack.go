package watch

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"pr-reviewer/internal/github"
)

// Slack polls Slack channels for messages that link a pull request, and
// reviews the linked PRs that are open, not yours and not reviewed yet.
// Replies inside threads aren't read, only messages in the channel itself.
type Slack struct {
	Token    string   // a Slack token with channels:history (and groups:history for private channels)
	Channels []string // channel IDs, like C0123ABCD
	Every    time.Duration
	Since    time.Time // messages posted before this are ignored
	Org      string    // only PRs in this GitHub org are reviewed ("" = any)
	Me       string    // your login; your own PRs aren't reviewed
	Review   ReviewFunc
	Known    func(key string) bool // already reviewed or running

	api    string                                                                 // Slack API base URL; tests point it at a fake
	view   func(ctx context.Context, repo string, n int) (github.PR, bool, error) // github.View; tests replace it
	oldest map[string]string                                                      // per channel, ts of the newest message seen
}

// Run checks the channels every s.Every until ctx is cancelled.
func (s *Slack) Run(ctx context.Context) {
	for {
		for _, ch := range s.Channels {
			s.poll(ctx, ch)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(s.Every):
		}
	}
}

func (s *Slack) poll(ctx context.Context, channel string) {
	if s.oldest == nil {
		s.oldest = map[string]string{}
	}
	oldest := s.oldest[channel]
	if oldest == "" {
		oldest = strconv.FormatInt(s.Since.Unix(), 10) + ".000000"
	}
	msgs, err := s.history(ctx, channel, oldest)
	if err != nil {
		log.Printf("slack: %s: %v", channel, err)
		return
	}
	// Slack returns the newest first: review in the order they were posted.
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if m.TS > oldest {
			oldest = m.TS
		}
		for _, link := range prLinks(m) {
			if ctx.Err() != nil {
				return
			}
			s.check(ctx, link)
		}
	}
	s.oldest[channel] = oldest
}

// check reviews a linked PR if it is due.
func (s *Slack) check(ctx context.Context, link prLink) {
	if s.Org != "" && !strings.EqualFold(link.owner(), s.Org) {
		return
	}
	if s.Known(github.Key(link.repo, link.n)) {
		return
	}
	view := s.view
	if view == nil {
		view = github.View
	}
	viewCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	pr, open, err := view(viewCtx, link.repo, link.n)
	cancel()
	if err != nil {
		log.Printf("slack: %v", err)
		return
	}
	if !open || pr.Author == s.Me {
		return
	}
	reviewAndNotify(ctx, s.Review, pr, "PR by @"+pr.Author+" linked in Slack")
}

// message is the part of a Slack message the watcher reads.
type message struct {
	TS          string       `json:"ts"`
	Text        string       `json:"text"`
	Attachments []attachment `json:"attachments"`
}

// attachment is a link preview, or a block of text a bot such as the GitHub
// app posts.
type attachment struct {
	FromURL   string `json:"from_url"` // set on link previews
	Pretext   string `json:"pretext"`
	Title     string `json:"title"`
	TitleLink string `json:"title_link"`
	Text      string `json:"text"`
}

// history returns the channel's messages posted after oldest, newest first.
func (s *Slack) history(ctx context.Context, channel, oldest string) ([]message, error) {
	api := s.api
	if api == "" {
		api = "https://slack.com/api"
	}
	q := url.Values{"channel": {channel}, "oldest": {oldest}, "limit": {"200"}}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", api+"/conversations.history?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+s.Token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		// 429 (rate limited) included: the next poll tries again.
		return nil, fmt.Errorf("conversations.history: %s", resp.Status)
	}
	var r struct {
		OK       bool      `json:"ok"`
		Error    string    `json:"error"`
		Messages []message `json:"messages"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return nil, err
	}
	if !r.OK {
		return nil, fmt.Errorf("conversations.history: %s", r.Error)
	}
	return r.Messages, nil
}

// prLinkRe matches a PR URL, also with /files and the like after the number.
var prLinkRe = regexp.MustCompile(`https://github\.com/([A-Za-z0-9-]+/[A-Za-z0-9._-]+)/pull/(\d+)`)

type prLink struct {
	repo string
	n    int
}

func (l prLink) owner() string { o, _, _ := strings.Cut(l.repo, "/"); return o }

// prLinks returns the PRs a message links, in order, each once. Link previews
// are skipped: their link is in the text already, and the PR description they
// show may link other PRs that nobody asked to review.
func prLinks(m message) []prLink {
	texts := []string{m.Text}
	for _, a := range m.Attachments {
		if a.FromURL == "" {
			texts = append(texts, a.Pretext, a.Title, a.TitleLink, a.Text)
		}
	}
	var links []prLink
	for _, t := range texts {
		for _, sub := range prLinkRe.FindAllStringSubmatch(t, -1) {
			n, _ := strconv.Atoi(sub[2])
			if l := (prLink{sub[1], n}); !slices.Contains(links, l) {
				links = append(links, l)
			}
		}
	}
	return links
}
