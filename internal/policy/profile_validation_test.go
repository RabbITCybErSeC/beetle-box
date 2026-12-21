package policy

import (
	"strings"
	"testing"
	"time"
)

func TestProfileValidationNamesBothContradictoryRulesAndRejectsShadowedAllow(t *testing.T) {
	for _, testCase := range []struct {
		name        string
		allow, deny Rule
		want        string
	}{
		{"contradictory", Rule{ID: "allow", Action: ActionAllow, Host: "PYPI.org", Port: 443},
			Rule{ID: "deny", Action: ActionBlock, Host: "pypi.org", Port: 443}, "contradictory"},
		{"all ports", Rule{ID: "allow", Action: ActionAllow, Host: "pypi.org", Port: 443},
			Rule{ID: "deny", Action: ActionBlock, Host: "pypi.org"}, "never matches"},
		{"broader wildcard", Rule{ID: "allow", Action: ActionAllow, Host: "*.packages.example.org", Port: 443},
			Rule{ID: "deny", Action: ActionBlock, Host: "*.example.org", Port: 443}, "never matches"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			problems := NewEngine().Validate(Profile{Name: "test-profile", Rules: []Rule{testCase.allow, testCase.deny}})
			for _, problem := range problems {
				if strings.Contains(problem.Message, testCase.want) &&
					strings.Contains(problem.Message, "rules[0]") && strings.Contains(problem.Message, "rules[1]") {
					return
				}
			}
			t.Fatalf("want %q naming both entries, got %+v", testCase.want, problems)
		})
	}
}

func TestDisabledRulesAreSkippedAndChangeRevisionHash(t *testing.T) {
	engine := NewEngine()
	enabled := Profile{
		Name:            "my-dev",
		RateLimitPerMin: 60,
		Rules: []Rule{
			{ID: "allow-openai", Action: ActionAllow, Host: "api.openai.com", Port: 443},
			{ID: "block-bad", Action: ActionBlock, Host: "bad.example.com", Port: 443},
		},
	}
	disabled := Profile{
		Name:            "my-dev",
		RateLimitPerMin: 60,
		Rules: []Rule{
			{ID: "allow-openai", Action: ActionAllow, Host: "api.openai.com", Port: 443, Disabled: true},
			{ID: "block-bad", Action: ActionBlock, Host: "bad.example.com", Port: 443, Disabled: true},
		},
	}

	if errs := engine.Validate(disabled); len(errs) != 0 {
		t.Fatalf("Validate(disabled) = %+v, want none", errs)
	}
	enabledRev, err := PinRevision(enabled, 1, time.Time{})
	if err != nil {
		t.Fatalf("PinRevision(enabled): %v", err)
	}
	disabledRev, err := PinRevision(disabled, 1, time.Time{})
	if err != nil {
		t.Fatalf("PinRevision(disabled): %v", err)
	}
	if enabledRev.Hash == disabledRev.Hash {
		t.Fatalf("expected different revision hashes, got %s", enabledRev.Hash)
	}
	if ProfileFingerprint(enabled) == ProfileFingerprint(disabled) {
		t.Fatalf("expected different profile fingerprints, got %s", ProfileFingerprint(enabled))
	}

	allowDecision := engine.Evaluate(disabledRev, EgressRequest{Host: "api.openai.com", Port: 443})
	if allowDecision.Allowed || allowDecision.Reason != ReasonNoMatchingAllow {
		t.Fatalf("disabled allow decision = %+v, want denied no_matching_allow", allowDecision)
	}
	blockDecision := engine.Evaluate(disabledRev, EgressRequest{Host: "bad.example.com", Port: 443})
	if blockDecision.Reason == ReasonMatchedBlock {
		t.Fatalf("disabled block rule still matched: %+v", blockDecision)
	}
	diff := engine.Diff(enabled, disabled)
	if !diff.Changed || len(diff.Modified) != 2 {
		t.Fatalf("Diff = %+v, want 2 modified rules", diff)
	}
}
