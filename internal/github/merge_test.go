package github

import (
	"slices"
	"testing"
)

func TestCodeownersRegexp(t *testing.T) {
	cases := []struct {
		pattern string
		match   []string
		miss    []string
	}{
		{"*", []string{"a.go", "x/y/z.md"}, nil},
		{"*.js", []string{"a.js", "src/b.js"}, []string{"a.jsx"}},
		{"apps/", []string{"apps/a", "x/apps/b/c"}, []string{"apps", "myapps/a"}},
		{"/docs/", []string{"docs/a", "docs/b/c"}, []string{"x/docs/a"}},
		{"docs/*", []string{"docs/a.md"}, []string{"docs/b/c.md", "x/docs/a.md"}},
		{"modern/applications/manager-next", []string{"modern/applications/manager-next/src/a.tsx"}, []string{"modern/applications/manager-next-old/a"}},
		{"**/*.tsx", []string{"a.tsx", "x/y/a.tsx"}, []string{"a.ts"}},
		{"**/logs", []string{"logs/a", "x/logs/b"}, nil},
		{"src/**/test", []string{"src/test/a", "src/x/y/test/a"}, []string{"test/a"}},
		{"app/*/admin/*/courts", []string{"app/x/admin/y/courts/z.ts"}, []string{"app/x/admin/courts/z.ts"}},
		{"yarn.lock", []string{"yarn.lock", "sub/yarn.lock"}, []string{"yarn.locks"}},
	}
	for _, c := range cases {
		re, err := codeownersRegexp(c.pattern)
		if err != nil {
			t.Fatalf("%s: %v", c.pattern, err)
		}
		for _, f := range c.match {
			if !re.MatchString(f) {
				t.Errorf("%q doesn't match %q (%s)", c.pattern, f, re)
			}
		}
		for _, f := range c.miss {
			if re.MatchString(f) {
				t.Errorf("%q matches %q (%s)", c.pattern, f, re)
			}
		}
	}
}

func TestOwnerGroups(t *testing.T) {
	rules := parseCodeowners(`
# comment
*.md          @o/docs
legacy/       @o/provider @o/ball
legacy/admin/ @o/provider   # the last match wins
legacy/free/
shared        @o/provider @o/ball @o/finance
billing/      @o/finance
`)
	files := []string{"README.md", "legacy/a.js", "legacy/admin/b.js", "legacy/free/c.js", "shared/d.ts", "billing/e.ts", "other.go"}
	// ann approved for the ball team, which covers the "legacy/" and "shared" lines.
	groups := ownerGroups(rules, files, []approval{{login: "ann", teams: []string{"ball"}}})

	got := map[string][]string{}
	by := map[string]string{}
	for _, g := range groups {
		got[g.Pattern] = g.Files
		by[g.Pattern] = g.ApprovedBy
	}
	want := map[string][]string{
		"*.md": {"README.md"}, "legacy/": {"legacy/a.js"}, "legacy/admin/": {"legacy/admin/b.js"},
		"shared": {"shared/d.ts"}, "billing/": {"billing/e.ts"},
	}
	if len(got) != len(want) {
		t.Fatalf("groups = %v", got)
	}
	for p, files := range want {
		if !slices.Equal(got[p], files) {
			t.Errorf("%s: files %v, want %v", p, got[p], files)
		}
	}
	if by["legacy/"] != "ann" || by["shared"] != "ann" || by["legacy/admin/"] != "" {
		t.Errorf("approved by = %v", by)
	}

	m := MergeStatus{Rule: Rule{Source: "x", Approvals: 2, CodeOwners: true}, Approvals: []string{"ann"}, Owners: groups}
	// provider covers legacy/admin/, finance billing/, docs *.md: one each.
	if got := m.StillNeeded(); !slices.Equal(got, []string{"@o/docs", "@o/finance", "@o/provider"}) {
		t.Errorf("still needed = %v", got)
	}
	if m.MissingApprovals() != 1 || m.ReviewsDone() {
		t.Errorf("missing approvals %d, done %v", m.MissingApprovals(), m.ReviewsDone())
	}
	m.Rule.CodeOwners = false
	if m.MissingOwners() != nil {
		t.Error("code owners counted though the rule doesn't require them")
	}
}

func TestStillNeededPicksSharedOwner(t *testing.T) {
	m := MergeStatus{Rule: Rule{CodeOwners: true}, Owners: []OwnerGroup{
		{Owners: []string{"@o/a", "@o/b"}},
		{Owners: []string{"@o/b", "@o/c"}},
		{Owners: []string{"@o/b"}, ApprovedBy: "x"},
	}}
	if got := m.StillNeeded(); !slices.Equal(got, []string{"@o/b"}) {
		t.Errorf("still needed = %v", got)
	}
}

func TestPickRule(t *testing.T) {
	var sets []ruleset
	add := func(name, enforcement string, include []string, approvals int, owners bool) {
		s := ruleset{Name: name, Enforcement: enforcement}
		s.Conditions.RefName.Include = include
		s.Rules = make([]rulesetEntry, 1)
		s.Rules[0].Type = "pull_request"
		s.Rules[0].Parameters.RequiredApprovingReviewCount = approvals
		s.Rules[0].Parameters.RequireCodeOwnerReview = owners
		sets = append(sets, s)
	}
	add("main", "evaluate", []string{"~DEFAULT_BRANCH"}, 2, true)
	add("releases", "active", []string{"refs/heads/release/*"}, 1, false)
	add("off", "disabled", []string{"~ALL"}, 5, false)

	if r := pickRule(sets, "master", "master"); r.Approvals != 2 || !r.CodeOwners || r.Source != `ruleset "main" (evaluate mode)` {
		t.Errorf("master: %+v", r)
	}
	if r := pickRule(sets, "release/1", "master"); r.Approvals != 1 || r.CodeOwners {
		t.Errorf("release/1: %+v", r)
	}
	if r := pickRule(sets, "feature", "master"); r.Source != "" {
		t.Errorf("feature: %+v", r)
	}
}

func TestParseMergeStatus(t *testing.T) {
	data := `{"repository": {"defaultBranchRef": {"name": "master"}, "pullRequest": {
		"baseRefName": "master", "reviewDecision": "REVIEW_REQUIRED", "mergeStateStatus": "BLOCKED",
		"author": {"login": "me"}, "baseRef": {"branchProtectionRule": null},
		"reviewRequests": {"nodes": [
			{"asCodeOwner": true, "requestedReviewer": {"slug": "provider"}},
			{"asCodeOwner": false, "requestedReviewer": {"login": "bob"}},
			{"asCodeOwner": false, "requestedReviewer": {"login": "cat"}}
		]},
		"latestOpinionatedReviews": {"nodes": [
			{"state": "APPROVED", "author": {"login": "ann"}, "onBehalfOf": {"nodes": [{"slug": "ball"}]}},
			{"state": "CHANGES_REQUESTED", "author": {"login": "cat"}, "onBehalfOf": {"nodes": []}},
			{"state": "DISMISSED", "author": {"login": "dan"}, "onBehalfOf": {"nodes": []}},
			{"state": "COMMENTED", "author": null, "onBehalfOf": {"nodes": []}}
		]},
		"reviewThreads": {"nodes": [{"isResolved": true}, {"isResolved": false}]}
	}}}`
	m, approvals, def, err := parseMergeStatus([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	if def != "master" || m.Base != "master" || m.Decision != "REVIEW_REQUIRED" || m.Rule.Source != "" || m.Unresolved != 1 {
		t.Errorf("status = %+v", m)
	}
	if !slices.Equal(m.Approvals, []string{"ann"}) || !slices.Equal(m.Changes, []string{"cat"}) || !slices.Equal(m.Requested, []string{"bob"}) {
		t.Errorf("approvals %v, changes %v, requested %v", m.Approvals, m.Changes, m.Requested)
	}
	if len(approvals) != 1 || !slices.Equal(approvals[0].teams, []string{"ball"}) {
		t.Errorf("approvals = %+v", approvals)
	}
}
