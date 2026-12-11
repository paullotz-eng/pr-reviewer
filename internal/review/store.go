package review

import (
	"slices"
	"sync"

	"pr-reviewer/internal/db"
)

// store keeps the latest review per PR, in memory and in the database.
type store struct {
	mu      sync.Mutex
	table   *db.Table[Review]
	reviews map[string]*Review // by github.Key
}

func loadStore(d *db.DB) *store {
	t := db.NewTable[Review](d, "reviews")
	return &store{table: t, reviews: t.All()}
}

// get returns a copy, so callers can read it without holding the lock.
func (s *store) get(key string) *Review {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.reviews[key]
	if r == nil {
		return nil
	}
	c := *r
	c.Comments = slices.Clone(r.Comments)
	return &c
}

func (s *store) put(key string, r *Review) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reviews[key] = r
	s.table.Put(key, r)
}

// markPosted records the posted (possibly edited) bodies, by comment index,
// and where they went.
func (s *store) markPosted(key string, bodies map[int]string, url string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.reviews[key]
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
