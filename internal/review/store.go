package review

import (
	"sync"

	"pr-reviewer/internal/db"
)

// store keeps the latest review per PR. It reads the database every time: the
// web app and the terminal UI may run side by side, and each has to see what
// the other reviewed and posted.
type store struct {
	mu    sync.Mutex // one read-change-write at a time
	table *db.Table[Review]
}

func loadStore(d *db.DB) *store { return &store{table: db.NewTable[Review](d, "reviews")} }

func (s *store) get(key string) *Review { return s.table.Get(key) }

func (s *store) put(key string, r *Review) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.table.Put(key, r)
}

// markPosted records the posted (possibly edited) bodies, by comment index,
// and where they went.
func (s *store) markPosted(key string, bodies map[int]string, url string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.table.Get(key)
	if r == nil {
		return
	}
	for i, body := range bodies {
		if i >= 0 && i < len(r.Comments) {
			r.Comments[i].Body = body
			r.Comments[i].PostedURL = url
		}
	}
	s.table.Put(key, r)
}
