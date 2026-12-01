package github

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestMergePRs(t *testing.T) {
	now := time.Now()
	a := []PR{
		{Repo: "o/r", Number: 1, CreatedAt: now.Add(-time.Hour)},
		{Repo: "o/r", Number: 2, CreatedAt: now},
	}
	b := []PR{
		{Repo: "o/r", Number: 2, CreatedAt: now},
		{Repo: "o/x", Number: 1, CreatedAt: now.Add(-2 * time.Hour)},
	}
	var got []string
	for _, pr := range MergePRs(a, b) {
		got = append(got, pr.Key())
	}
	if !slices.Equal(got, []string{"o/r#2", "o/r#1", "o/x#1"}) {
		t.Errorf("merged = %v", got)
	}
}

// A comment that can't go inline gets its location at the end, so it still
// starts with its Conventional Comments prefix.
func TestWithLocation(t *testing.T) {
	got := withLocation(Comment{File: "a.go", Line: 3, Body: "issue(blocking): x"})
	if !strings.HasPrefix(got, "issue(blocking): x") || !strings.HasSuffix(got, "`a.go:3`") {
		t.Errorf("withLocation = %q", got)
	}
	if got := withLocation(Comment{Body: "general"}); got != "general" {
		t.Errorf("general comment got a location: %q", got)
	}
}
