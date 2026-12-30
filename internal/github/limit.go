package github

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// GitHub allows a number of requests an hour, counted apart for its GraphQL,
// REST and search APIs. All tools with your login share them. Once one is used
// up, asking again can't work until it resets, so gh doesn't.

// Limited is the error while GitHub doesn't take requests.
type Limited struct{ Until time.Time }

func (l Limited) Error() string {
	return "GitHub's rate limit is reached: it takes requests again at " + l.Until.Local().Format("15:04")
}

// secondaryPause is how long to wait when GitHub doesn't say: it also limits
// bursts, whatever is left of the hour.
const secondaryPause = 5 * time.Minute

var limits = struct {
	sync.Mutex
	until map[string]time.Time // by API: graphql, core or search
}{until: map[string]time.Time{}}

// LimitedUntil is when GitHub takes GraphQL requests again, zero if it does
// now. Every list needs them.
func LimitedUntil() time.Time { return limitedUntil("graphql") }

func limitedUntil(api string) time.Time {
	limits.Lock()
	defer limits.Unlock()
	if at := limits.until[api]; time.Now().Before(at) {
		return at
	}
	return time.Time{}
}

// apiOf is the API a gh command counts towards.
func apiOf(args []string) string {
	switch {
	case args[0] == "run":
		return "core"
	case args[0] != "api" || args[1] == "graphql":
		return "graphql" // what gh's own commands use
	}
	for _, a := range args {
		if strings.HasPrefix(a, "search/") {
			return "search"
		}
	}
	return "core"
}

// checkLimit returns a Limited if a gh command failed because of a rate limit,
// and has the next ones wait.
func checkLimit(ctx context.Context, api, stderr string) error {
	text := strings.ToLower(stderr)
	// gh project says "unknown owner type" when it can't look up the owner, whatever the reason.
	if !strings.Contains(text, "rate limit") && !strings.Contains(text, "unknown owner type") {
		return nil
	}
	var res struct {
		Resources map[string]struct{ Remaining, Reset int64 }
	}
	// Asking for the limits is free, also when they are used up.
	if out, err := exec.CommandContext(ctx, "gh", "api", "rate_limit").Output(); err == nil {
		json.Unmarshal(out, &res)
	}
	limits.Lock()
	for _, name := range []string{"graphql", "core", "search"} {
		if r, ok := res.Resources[name]; ok && r.Remaining == 0 {
			limits.until[name] = time.Unix(r.Reset, 0)
		}
	}
	if strings.Contains(text, "secondary rate limit") && time.Now().After(limits.until[api]) {
		limits.until[api] = time.Now().Add(secondaryPause)
	}
	limits.Unlock()
	if at := limitedUntil(api); !at.IsZero() {
		return Limited{at}
	}
	return nil
}
