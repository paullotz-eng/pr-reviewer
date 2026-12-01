package review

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

func TestStatus(t *testing.T) {
	cases := []struct {
		name     string
		rev      *Review
		running  bool
		text     string
		wantKind string
	}{
		{"not reviewed", nil, false, "", ""},
		{"running", nil, true, "reviewing…", "running"},
		{"clean", &Review{}, false, "looks good", "clean"},
		{"one", &Review{Comments: []Comment{{}}}, false, "1 comment", "comments"},
		{"blocking", &Review{Comments: []Comment{{Decoration: "blocking"}, {}, {Decoration: "blocking"}}},
			false, "2 blocking", "blocking"},
		{"posted", &Review{Comments: []Comment{{Decoration: "blocking"}, {PostedURL: "u"}}},
			false, "✓ posted", "posted"},
	}
	for _, c := range cases {
		if text, kind := status(c.rev, c.running); text != c.text || kind != c.wantKind {
			t.Errorf("%s: got %q/%q, want %q/%q", c.name, text, kind, c.text, c.wantKind)
		}
	}
}
