package app

import (
	"strings"
	"testing"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

func TestNewServicesRejectsNilDependencies(t *testing.T) {
	svcs, err := NewServices(Dependencies{})
	if svcs != nil {
		t.Fatalf("NewServices(empty) returned non-nil Services")
	}
	if err == nil {
		t.Fatalf("NewServices(empty) error = nil, want error")
	}
	if got := domain.ExitCodeOf(err); got != domain.ExitPrerequisiteError {
		t.Fatalf("ExitCodeOf(err) = %d, want %d", got, domain.ExitPrerequisiteError)
	}
	for _, name := range []string{"Runtime", "Policy", "Proxy", "Secrets", "Workspace", "Config", "State", "Events"} {
		if !strings.Contains(err.Error(), name) {
			t.Fatalf("error %q should mention missing %s", err.Error(), name)
		}
	}
}
