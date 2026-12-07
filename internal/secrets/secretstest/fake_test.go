package secretstest

import (
	"context"
	"errors"
	"testing"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/secrets"
)

func TestFakeStoreFailClosedAndIdempotentDelete(t *testing.T) {
	ctx := context.Background()
	st := NewFakeStore()
	ref := secrets.SecretRef{SandboxID: "sbx-1", Name: "anthropic", Scope: "llm"}

	if err := st.Health(ctx, false); err != nil {
		t.Fatalf("Health(unlocked) error = %v", err)
	}
	if err := st.Set(ctx, ref, domain.NewSecret("sk-test-123")); err != nil {
		t.Fatalf("Set error = %v", err)
	}
	got, err := st.Get(ctx, ref)
	if err != nil || got.Expose() != "sk-test-123" {
		t.Fatalf("Get = (%v, %v), want sk-test-123", got, err)
	}

	// Idempotent delete of missing key succeeds.
	if err := st.Delete(ctx, secrets.SecretRef{SandboxID: "sbx-1", Name: "missing"}); err != nil {
		t.Fatalf("Delete(missing) error = %v, want nil", err)
	}

	// Locked keychain fails closed with ExitPrerequisiteError.
	st.SetLocked(true)
	if err := st.Health(ctx, false); domain.ExitCodeOf(err) != domain.ExitPrerequisiteError {
		t.Fatalf("Health(locked, non-interactive) exit = %d, want %d", domain.ExitCodeOf(err), domain.ExitPrerequisiteError)
	}
	if _, err := st.Get(ctx, ref); domain.ExitCodeOf(err) != domain.ExitPrerequisiteError {
		t.Fatalf("Get(locked) exit = %d, want %d", domain.ExitCodeOf(err), domain.ExitPrerequisiteError)
	}
}

func TestFakeStoreNamedGetRequiresMatchingProvider(t *testing.T) {
	ctx := context.Background()
	store := NewFakeStore()
	ref := secrets.SecretRef{Scope: secrets.CredentialScope, Name: "work-api", Provider: "openai"}
	if err := store.Set(ctx, ref, domain.NewSecret("dummy-openai-key")); err != nil {
		t.Fatal(err)
	}

	stale := ref
	stale.Provider = "anthropic"
	value, err := store.Get(ctx, stale)
	var appErr *domain.AppError
	if !errors.As(err, &appErr) || appErr.Code != "SECRET_NOT_FOUND" || !value.IsEmpty() {
		t.Fatalf("Get with another provider must return SECRET_NOT_FOUND, got %v", err)
	}

	for _, provider := range []string{"openai", ""} {
		ref.Provider = provider
		if _, err := store.Get(ctx, ref); err != nil {
			t.Fatalf("Get with provider %q: %v", provider, err)
		}
	}
}
