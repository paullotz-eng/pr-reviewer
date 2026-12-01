package main

import (
	"testing"
	"time"
)

func TestRunnerDedupes(t *testing.T) {
	r := &runner{running: map[string]*call{}}
	release, calls := make(chan struct{}), 0
	done := make(chan *Review)
	go func() {
		rev, _ := r.do("k", func() (*Review, error) { calls++; <-release; return &Review{Verdict: "approve"}, nil })
		done <- rev
	}()
	for !r.isRunning("k") {
		time.Sleep(time.Millisecond)
	}
	go func() { rev, _ := r.do("k", func() (*Review, error) { calls++; return nil, nil }); done <- rev }()
	time.Sleep(10 * time.Millisecond)
	close(release)
	a, b := <-done, <-done
	if calls != 1 || a != b || a.Verdict != "approve" {
		t.Errorf("calls = %d, results %v %v", calls, a, b)
	}
}
