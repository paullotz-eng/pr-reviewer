package main

import (
	"testing"
)

func TestIsFrontend(t *testing.T) {
	pr := func(paths ...string) *PRDetails {
		d := &PRDetails{}
		for _, p := range paths {
			d.Files = append(d.Files, struct {
				Path string `json:"path"`
			}{p})
		}
		return d
	}
	if !isFrontend(pr("api/a.go", "web/UserCard.tsx")) || !isFrontend(pr("hooks/use-user.ts")) {
		t.Error("expected frontend")
	}
	if isFrontend(pr("api/user.ts", "README.md", "src/user-use.ts")) {
		t.Error("expected not frontend")
	}
}
