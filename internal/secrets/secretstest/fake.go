// Package secretstest provides a thread-safe in-memory fake for internal/secrets.
// It is intended solely for tests; internal/arch_test.go forbids importing it from non-test files.
package secretstest

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/secrets"
)

var _ secrets.Store = (*FakeStore)(nil)

type fakeEntry struct {
	value domain.SecretValue
	meta  secrets.SecretMeta
}

// FakeStore is a thread-safe in-memory Store for unit tests.
// Use SetLocked(true) to simulate a locked host keychain under --no-input.
type FakeStore struct {
	mu      sync.RWMutex
	locked  bool
	entries map[secrets.SecretRef]fakeEntry
}

// NewFakeStore creates an empty, unlocked FakeStore.
func NewFakeStore() *FakeStore {
	return &FakeStore{
		entries: make(map[secrets.SecretRef]fakeEntry),
	}
}

// SetLocked toggles the simulated keychain lock state safely under the mutex.
func (f *FakeStore) SetLocked(locked bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.locked = locked
}

func (f *FakeStore) Health(ctx context.Context, _ bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.RLock()
	defer f.mu.RUnlock()
	if f.locked {
		return lockedError()
	}
	return nil
}

func (f *FakeStore) Set(ctx context.Context, ref secrets.SecretRef, value domain.SecretValue) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.locked {
		return lockedError()
	}

	now := time.Now().UTC()
	key := ref
	key.Provider = ""
	created := now
	if existing, ok := f.entries[key]; ok {
		created = existing.meta.CreatedAt
	}
	f.entries[key] = fakeEntry{
		value: value,
		meta: secrets.SecretMeta{
			Ref:       ref,
			CreatedAt: created,
			UpdatedAt: now,
		},
	}
	return nil
}

func (f *FakeStore) Get(ctx context.Context, ref secrets.SecretRef) (domain.SecretValue, error) {
	if err := ctx.Err(); err != nil {
		return domain.SecretValue{}, err
	}
	f.mu.RLock()
	defer f.mu.RUnlock()
	if f.locked {
		return domain.SecretValue{}, lockedError()
	}

	provider := ref.Provider
	ref.Provider = ""
	entry, ok := f.entries[ref]
	// Like the Keychain adapter, only named credentials are bound to a provider.
	otherProvider := ref.SandboxID == "" && provider != "" && entry.meta.Ref.Provider != provider
	if !ok || otherProvider {
		return domain.SecretValue{}, &domain.AppError{
			Code:     "SECRET_NOT_FOUND",
			Message:  fmt.Sprintf("secret %q not found for sandbox %q", ref.Name, ref.SandboxID),
			ExitCode: domain.ExitError,
		}
	}
	return entry.value, nil
}

func (f *FakeStore) Delete(ctx context.Context, ref secrets.SecretRef) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.locked {
		return lockedError()
	}

	ref.Provider = ""
	delete(f.entries, ref)
	return nil
}

func (f *FakeStore) DeleteBySandbox(ctx context.Context, sandboxID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.locked {
		return lockedError()
	}

	for ref := range f.entries {
		if ref.SandboxID == sandboxID {
			delete(f.entries, ref)
		}
	}
	return nil
}

func (f *FakeStore) List(ctx context.Context, sandboxID string) ([]secrets.SecretMeta, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.mu.RLock()
	defer f.mu.RUnlock()
	if f.locked {
		return nil, lockedError()
	}

	var out []secrets.SecretMeta
	for _, ref := range slices.SortedFunc(maps.Keys(f.entries), compareSecretRef) {
		if sandboxID == "" || ref.SandboxID == sandboxID ||
			(sandboxID == secrets.NamedCredentialList && ref.SandboxID == "" && ref.Scope == secrets.CredentialScope) {
			out = append(out, f.entries[ref].meta)
		}
	}
	return out, nil
}

func compareSecretRef(a, b secrets.SecretRef) int {
	if a.SandboxID != b.SandboxID {
		if a.SandboxID < b.SandboxID {
			return -1
		}
		return 1
	}
	if a.Name != b.Name {
		if a.Name < b.Name {
			return -1
		}
		return 1
	}
	if a.Scope < b.Scope {
		return -1
	}
	if a.Scope > b.Scope {
		return 1
	}
	return 0
}

func lockedError() error {
	return &domain.AppError{
		Code:     "KEYCHAIN_LOCKED",
		Message:  "secret store is locked",
		NextStep: "unlock the host keychain before retrying",
		ExitCode: domain.ExitPrerequisiteError,
	}
}
