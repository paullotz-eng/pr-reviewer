package uitest

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"pr-reviewer/internal/db"
)

// A test in one process shows in another, and can be stopped from there.
func TestShared(t *testing.T) {
	dir := t.TempDir()
	d := db.MustOpen(filepath.Join(dir, "t.db"))
	defer d.Close()
	tester := &Tester{ctx: t.Context(), table: db.NewTable[Result](d, "uitests"), shots: dir}
	err := tester.start("a/b#1", "sha", func(ctx context.Context, _ *Result) error {
		tester.setPhase("Waiting")
		<-ctx.Done()
		return ctx.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	if tester.elsewhere() != nil {
		t.Error("its own test isn't elsewhere")
	}

	// As the other process sees it: the same file, with a PID that isn't its own.
	other := exec.Command("sleep", "30")
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	theirs := t.TempDir()
	b, _ := json.Marshal(runState{Key: "a/b#1", PID: other.Process.Pid, Started: time.Now(), Phase: "Waiting"})
	os.WriteFile(filepath.Join(theirs, "running.json"), b, 0o600)
	window := &Tester{shots: theirs, table: tester.table}
	if window.Running() != "a/b#1" || window.Phase() != "Waiting" || window.RunsHere() {
		t.Errorf("running %q, phase %q, here %v", window.Running(), window.Phase(), window.RunsHere())
	}
	other.Process.Kill()
	other.Wait()
	if window.Running() != "" {
		t.Error("the process died, so nothing runs")
	}

	window = &Tester{shots: dir}
	os.WriteFile(window.stopPath(), []byte("a/b#1"), 0o600)
	tester.Wait(5 * time.Second)
	if tester.Running() != "" {
		t.Fatal("it didn't stop")
	}
	if res := tester.table.Get("a/b#1"); res == nil || res.Error != "stopped" {
		t.Errorf("result: %+v", res)
	}
	if _, err := os.Stat(tester.statePath()); err == nil {
		t.Error("running.json is still there")
	}
}
