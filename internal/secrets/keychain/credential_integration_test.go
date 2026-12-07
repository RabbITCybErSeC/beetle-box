//go:build darwin && cgo && integration

package keychain

import (
	"context"
	"crypto/rand"
	"fmt"
	"testing"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/secrets"
)

func TestGateG4NamedKeychainRoundTrip(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	store := NewStore()
	namespace := make([]byte, 8)
	if _, err := rand.Read(namespace); err != nil {
		t.Fatal(err)
	}
	store.credentialService = fmt.Sprintf("bbtest-credentials-%x", namespace)
	ref := secrets.SecretRef{Scope: secrets.CredentialScope, Name: "team-api", Provider: "openai"}
	t.Cleanup(func() {
		if err := store.Delete(context.Background(), ref); err != nil {
			t.Errorf("remove isolated Keychain item: %v", err)
		}
	})
	value := domain.NewSecret("dummy-local-test-key")
	if err := store.Set(ctx, ref, value); err != nil {
		t.Fatal(err)
	}
	items, err := store.List(ctx, secrets.NamedCredentialList)
	if err != nil || len(items) != 1 || items[0].Ref != ref || items[0].CreatedAt.IsZero() {
		t.Fatalf("unexpected named Keychain metadata: %v", err)
	}
	read, err := store.Get(ctx, secrets.SecretRef{Name: ref.Name, Scope: ref.Scope})
	if err != nil || !read.Equal(value) {
		t.Fatalf("native Keychain did not return the dummy secret: %v", err)
	}
	if read, err := store.Get(ctx, ref); err != nil || !read.Equal(value) {
		t.Fatalf("Get with the stored provider failed: %v", err)
	}
	otherProvider := ref
	otherProvider.Provider = "anthropic"
	_, err = store.Get(ctx, otherProvider)
	assertAppError(t, err, "SECRET_NOT_FOUND", domain.ExitError)
	if err := store.Set(ctx, ref, domain.NewSecret("dummy-rotated-test-key")); err != nil {
		t.Fatal(err)
	}
	updated, err := store.List(ctx, secrets.NamedCredentialList)
	if err != nil || len(updated) != 1 || !updated[0].CreatedAt.Equal(items[0].CreatedAt) {
		t.Fatal("updating the credential did not preserve its metadata")
	}
	if err := store.Delete(ctx, ref); err != nil {
		t.Fatal(err)
	}
	items, err = store.List(ctx, secrets.NamedCredentialList)
	if err != nil || len(items) != 0 {
		t.Fatal("credential was not removed")
	}
}
