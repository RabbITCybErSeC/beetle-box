package policy

import (
	"strings"
	"testing"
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
