package uitest

import (
	"context"
	"strings"
	"testing"
)

func TestRepoOf(t *testing.T) {
	for remote, want := range map[string]string{
		"git@github.com:acme/shop.git\n":     "acme/shop",
		"https://github.com/acme/shop.git":   "acme/shop",
		"https://github.com/acme/shop":       "acme/shop",
		"ssh://git@github.com/acme/shop.git": "acme/shop",
	} {
		if got := repoOf(remote); got != want {
			t.Errorf("repoOf(%q) = %q, want %q", remote, got, want)
		}
	}
}

func TestStartRefusesOtherRepos(t *testing.T) {
	tester := &Tester{repo: "acme/shop"}
	if !tester.Supports("ACME/shop") || tester.Supports("acme/other") {
		t.Error("Supports should match the checkout's repo only, ignoring case")
	}
	err := tester.Start(context.Background(), "acme/other", 1)
	if err == nil || !strings.Contains(err.Error(), "runs acme/shop") {
		t.Errorf("got %v, want a refusal", err)
	}
	var off *Tester
	if off.Supports("acme/shop") {
		t.Error("a nil tester supports nothing")
	}
}
