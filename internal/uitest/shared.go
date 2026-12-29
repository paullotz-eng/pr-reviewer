package uitest

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// A test can run in another window of the app or in `pr-reviewer test`. The
// process that runs it keeps running.json up to date, so the others can show
// it, and stops when someone writes its key to the stop file.

type runState struct {
	Key     string    `json:"key"`
	PID     int       `json:"pid"`
	Started time.Time `json:"started"`
	Phase   string    `json:"phase"`
}

func (t *Tester) statePath() string { return filepath.Join(t.shots, "running.json") }
func (t *Tester) stopPath() string  { return filepath.Join(t.shots, "stop") }

// share tells the other processes what runs here. The caller holds t.mu.
func (t *Tester) share() {
	b, _ := json.Marshal(runState{t.running, os.Getpid(), t.started, t.phase})
	tmp := t.statePath() + ".new"
	err := os.WriteFile(tmp, b, 0o600)
	if err == nil {
		err = os.Rename(tmp, t.statePath()) // never half a file for a reader
	}
	if err != nil {
		log.Printf("sharing the UI test's state: %v", err)
	}
}

// elsewhere is the test another process runs, or nil.
func (t *Tester) elsewhere() *runState {
	b, err := os.ReadFile(t.statePath())
	if err != nil {
		return nil
	}
	var s runState
	if json.Unmarshal(b, &s) != nil || s.PID <= 0 || s.PID == os.Getpid() || syscall.Kill(s.PID, 0) != nil {
		return nil // or its process died
	}
	if time.Since(s.Started) > maxTest+time.Minute {
		return nil // it died, and its PID belongs to something else now
	}
	return &s
}

// state is the running test, here or elsewhere; its Key is "" without one.
func (t *Tester) state() runState {
	t.mu.Lock()
	s := runState{t.running, os.Getpid(), t.started, t.phase}
	t.mu.Unlock()
	if s.Key == "" {
		if other := t.elsewhere(); other != nil {
			return *other
		}
	}
	return s
}

// watchStop cancels the test of key when another process asks for it.
func (t *Tester) watchStop(ctx context.Context, key string, cancel context.CancelFunc) {
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if b, err := os.ReadFile(t.stopPath()); err == nil && string(b) == key {
				os.Remove(t.stopPath())
				cancel()
				return
			}
		}
	}
}
