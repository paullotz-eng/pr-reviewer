package review

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sync"
)

// store keeps the latest review per PR and persists it to disk.
type store struct {
	mu      sync.Mutex
	path    string
	reviews map[string]*Review // by github.Key
}

func loadStore(path string) *store {
	s := &store{path: path, reviews: map[string]*Review{}}
	if b, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(b, &s.reviews); err != nil {
			log.Printf("ignoring corrupt %s: %v", path, err)
		}
	}
	return s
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
	s.save()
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
	s.save()
}

// save writes the reviews to disk. The caller holds s.mu.
func (s *store) save() {
	b, _ := json.Marshal(s.reviews)
	err := os.MkdirAll(filepath.Dir(s.path), 0o700)
	if err == nil {
		err = os.WriteFile(s.path, b, 0o600)
	}
	if err != nil {
		log.Printf("saving reviews: %v", err)
	}
}
