package github

import (
	"context"
	"fmt"
	"strings"
)

// IsPR reports whether number n of repo is a PR rather than an issue.
func IsPR(ctx context.Context, repo string, n int) (bool, error) {
	out, err := gh(ctx, nil, "api", fmt.Sprintf("repos/%s/issues/%d", repo, n), "--jq", `has("pull_request")`)
	return strings.TrimSpace(string(out)) == "true", err
}
