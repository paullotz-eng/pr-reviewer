package claude

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"sync"
	"time"

	"pr-reviewer/internal/db"
)

// UsageWindow is one Claude plan limit window, as reported by the claude CLI.
type UsageWindow struct {
	Utilization float64 `json:"utilization"` // 0..1 of the window's quota used
	ResetsAt    int64   `json:"resetsAt"`    // unix seconds
	Status      string  `json:"status"`
}

// Usage is the latest plan usage seen, keyed by window ("five_hour", "seven_day").
type Usage struct {
	Windows map[string]UsageWindow `json:"windows"`
	Updated time.Time              `json:"updated"`
}

// UsageTracker keeps the latest plan usage that claude reported, persisted so
// it is known again after a restart.
type UsageTracker struct {
	mu    sync.Mutex
	table *db.Table[Usage]
	usage Usage
}

// UsageKey is the usage table's only row.
const UsageKey = "latest"

// LoadUsage returns a tracker that persists to d, with the usage saved there.
func LoadUsage(d *db.DB) *UsageTracker {
	t := &UsageTracker{table: db.NewTable[Usage](d, "usage")}
	if u := t.table.All()[UsageKey]; u != nil {
		t.usage = *u
	}
	return t
}

// Get returns the latest plan usage seen.
func (t *UsageTracker) Get() Usage {
	if t == nil {
		return Usage{}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.usage
}

// Probe makes one tiny claude call so plan usage is known before the first review.
func (t *UsageTracker) Probe(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	c := &Client{Model: "haiku", Usage: t}
	_, err := c.Run(ctx, Request{
		System: "Reply with ok.",
		Prompt: "ok",
		Schema: `{"type":"object","required":["ok"],"properties":{"ok":{"type":"string"}}}`,
		Dir:    os.TempDir(),
	})
	if err != nil {
		log.Printf("usage probe: %v", err)
	}
}

// record reads the rate_limit_event lines of claude's stream-json output.
func (t *UsageTracker) record(lines [][]byte) {
	if t == nil {
		return
	}
	var latest map[string]UsageWindow
	for _, line := range lines {
		var event struct {
			Type string `json:"type"`
			Info struct {
				Windows map[string]UsageWindow `json:"unifiedWindows"`
			} `json:"rate_limit_info"`
		}
		if json.Unmarshal(line, &event) == nil && event.Type == "rate_limit_event" && len(event.Info.Windows) > 0 {
			latest = event.Info.Windows
		}
	}
	if latest == nil {
		return
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	t.usage = Usage{Windows: latest, Updated: time.Now()}
	u := t.usage
	t.table.Put(UsageKey, &u)
}
