package main

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLoadConfig(t *testing.T) {
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	team := fs.String("team", "", "")
	watch := fs.Duration("watch", time.Minute, "")
	path := filepath.Join(t.TempDir(), "config")
	os.WriteFile(path, []byte("# work\nteam = acme/web\n\nwatch=10m\n"), 0o600)
	if err := loadConfig(fs, path); err != nil {
		t.Fatal(err)
	}
	fs.Parse([]string{"-team", "acme/api"})
	if *team != "acme/api" || *watch != 10*time.Minute {
		t.Errorf("team=%q watch=%s: command line should win, config should fill the rest", *team, *watch)
	}
	if err := loadConfig(fs, filepath.Join(t.TempDir(), "missing")); err != nil {
		t.Errorf("missing config should be fine: %v", err)
	}
	os.WriteFile(path, []byte("nope = 1\n"), 0o600)
	if err := loadConfig(fs, path); err == nil || !strings.Contains(err.Error(), ":1:") || !strings.Contains(err.Error(), "go install") {
		t.Errorf("unknown flag should fail with a line number and what to do: %v", err)
	}
}
