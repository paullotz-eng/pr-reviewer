package watch

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"pr-reviewer/internal/github"
	"pr-reviewer/internal/review"
)

func TestPRLinks(t *testing.T) {
	m := message{
		Text: "please review <https://github.com/acme/shop/pull/12|Add cart> and " +
			"<https://github.com/acme/shop/pull/12/files> and https://github.com/acme/web.app/pull/3",
	}
	m.Attachments = append(m.Attachments,
		attachment{FromURL: "https://github.com/acme/shop/pull/12", Text: "follow-up of https://github.com/acme/shop/pull/9"},
		attachment{TitleLink: "https://github.com/acme/api/pull/7"},
	)
	got := prLinks(m)
	want := []prLink{{"acme/shop", 12}, {"acme/web.app", 3}, {"acme/api", 7}}
	if !slices.Equal(got, want) {
		t.Errorf("prLinks = %v, want %v", got, want)
	}
}

func TestSlackPoll(t *testing.T) {
	var gotAuth, gotOldest string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotOldest = r.Header.Get("Authorization"), r.URL.Query().Get("oldest")
		w.Write([]byte(`{"ok": true, "messages": [
			{"ts": "1700000300.000100", "text": "<https:\/\/github.com\/acme\/shop\/pull\/5>"},
			{"ts": "1700000200.000100", "text": "mine https://github.com/acme/shop/pull/4, merged https://github.com/acme/shop/pull/3"},
			{"ts": "1700000100.000100", "text": "other org https://github.com/evil/x/pull/1, reviewed https://github.com/acme/shop/pull/2, new https://github.com/acme/shop/pull/1"}
		]}`))
	}))
	defer api.Close()

	var reviewed []string
	s := &Slack{
		Token: "xoxp-test",
		Since: time.Unix(1700000000, 0),
		Org:   "acme",
		Me:    "me",
		Known: func(key string) bool { return key == "acme/shop#2" },
		Review: func(ctx context.Context, repo string, n int) (*review.Review, error) {
			reviewed = append(reviewed, github.Key(repo, n))
			return &review.Review{}, nil
		},
		api: api.URL,
		view: func(ctx context.Context, repo string, n int) (github.PR, bool, error) {
			author := map[int]string{4: "me"}[n]
			return github.PR{Repo: repo, Number: n, Author: author}, n != 3, nil
		},
	}
	notifyOff(t)
	s.poll(context.Background(), "C1")

	if gotAuth != "Bearer xoxp-test" || gotOldest != "1700000000.000000" {
		t.Errorf("request: auth %q, oldest %q", gotAuth, gotOldest)
	}
	if want := []string{"acme/shop#1", "acme/shop#5"}; !slices.Equal(reviewed, want) {
		t.Errorf("reviewed %v, want %v", reviewed, want)
	}
	if got := s.oldest["C1"]; got != "1700000300.000100" {
		t.Errorf("oldest = %q, want the newest message's ts", got)
	}
}

func TestSlackPollError(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"ok": false, "error": "not_in_channel"}`))
	}))
	defer api.Close()
	s := &Slack{Since: time.Unix(1700000000, 0), api: api.URL}
	s.poll(context.Background(), "C1")
	if s.oldest["C1"] != "" {
		t.Errorf("oldest moved on after an error: %q", s.oldest["C1"])
	}
}

// notifyOff stops tests from showing desktop notifications.
func notifyOff(t *testing.T) {
	old := notify
	notify = func(title, body string) {}
	t.Cleanup(func() { notify = old })
}
