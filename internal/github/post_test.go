package github

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
)

// GitHub rejects a review if one line isn't in the diff: then the comments go
// in its body. Any other refusal says why.
func TestSubmitReviewRejected(t *testing.T) {
	calls := fakeGH(t, `body=$(cat); printf '%s\n' "$body" >> "$0.in"
case "$body" in
  *'"commit_id":"old"'*) echo '{"errors": ["Review This pull request has been updated since you started reviewing."]}'; echo "gh: Unprocessable Entity (HTTP 422)" >&2; exit 1;;
  *'"path"'*) echo '{"message": "Unprocessable Entity", "errors": ["Line could not be resolved"]}'; echo "gh: Unprocessable Entity (HTTP 422)" >&2; exit 1;;
  *REQUEST_CHANGES*) echo '{"errors": [{"message": "Can not request changes on your own pull request"}]}'; echo "gh: Unprocessable Entity (HTTP 422)" >&2; exit 1;;
esac
echo '{"html_url": "https://github.com/x"}'`)
	ctx := context.Background()
	c := []Comment{{File: "a.go", Line: 3, Body: "Rename it", Inline: true}}
	url, err := SubmitReview(ctx, "a/b", 1, "abc", "APPROVE", "", c)
	if err != nil || url != "https://github.com/x" || !c[0].Inline {
		t.Errorf("%q, %v", url, err)
	}
	if n := strings.Count(calls(), "\n"); n != 2 {
		t.Errorf("%d calls, want 2", n)
	}
	in, _ := os.ReadFile(strings.Split(os.Getenv("PATH"), ":")[0] + "/gh.in")
	last := strings.Split(strings.TrimSpace(string(in)), "\n")[1]
	if !strings.Contains(last, "Rename it") || !strings.Contains(last, "a.go:3") || !strings.Contains(last, `"event":"APPROVE"`) {
		t.Errorf("second try: %s", last)
	}
	before := calls()
	if _, err := SubmitReview(ctx, "a/b", 1, "old", "APPROVE", "", c); !errors.Is(err, ErrUpdated) {
		t.Errorf("err = %v", err)
	}
	if calls() != before+strings.Split(before, "\n")[0]+"\n" {
		t.Errorf("an old commit was tried again:\n%s", calls())
	}
	_, err = SubmitReview(ctx, "a/b", 1, "abc", "REQUEST_CHANGES", "no", nil)
	if err == nil || !strings.Contains(err.Error(), "on your own pull request") {
		t.Errorf("err = %v", err)
	}
}
