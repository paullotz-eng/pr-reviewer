package review

import (
	"slices"
	"testing"
)

func TestApplyChallenge(t *testing.T) {
	r := &Review{Verdict: "request_changes", Comments: []Comment{
		{Subject: "a", Severity: "high", Decoration: "blocking"},
		{Subject: "b", Severity: "medium", Decoration: "blocking"},
		{Subject: "c", Severity: "critical", Decoration: "non-blocking"},
		{Subject: "d", Severity: "low"},
	}}
	applyChallenge(r, []challengeResult{
		{ID: 0, Outcome: "refuted", Reason: "guarded in caller"},
		{ID: 1, Outcome: "unresolved", Reason: "depends on config"},
		{ID: 2, Outcome: "confirmed", Reason: "traced"},
		{ID: 3, Outcome: "refuted", Reason: "not challenged, must be ignored"},
		{ID: 9, Outcome: "refuted", Reason: "out of range"},
	})
	var subjects []string
	for _, c := range r.Comments {
		subjects = append(subjects, c.Subject)
	}
	if !slices.Equal(subjects, []string{"b", "c", "d"}) {
		t.Errorf("kept = %v", subjects)
	}
	if len(r.Rejected) != 1 || r.Rejected[0].Subject != "a" || r.Rejected[0].Challenge != "refuted: guarded in caller" {
		t.Errorf("rejected = %+v", r.Rejected)
	}
	if r.Comments[0].Decoration != "non-blocking" {
		t.Errorf("unresolved finding should be non-blocking: %v", r.Comments[0].Decoration)
	}
	if r.Comments[2].Challenge != "" {
		t.Errorf("unchallenged finding got a challenge note")
	}
	if r.Verdict != "comment" {
		t.Errorf("verdict = %s, want comment once nothing blocks", r.Verdict)
	}
	if r.Challenge != "challenger: 1 confirmed, 1 unresolved, 1 refuted" {
		t.Errorf("challenge = %q", r.Challenge)
	}
}
