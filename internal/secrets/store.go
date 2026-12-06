package secrets

import (
	"context"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

const (
	CredentialScope     = "credential"
	NamedCredentialList = "@credentials"
)

// Store manages sandbox-scoped credentials in a fail-closed host backend (macOS Keychain in v1).
//
// Semantics:
//   - Health(ctx, false) checks non-interactive (--no-input) readiness and fails
//     closed without triggering GUI prompts if the keychain is locked (BB-04, BB-10).
//   - Get returns an *domain.AppError with code "SECRET_NOT_FOUND" when absent.
//   - Delete and DeleteBySandbox are idempotent and return nil when no matching
//     entries exist.
type Store interface {
	Health(ctx context.Context, interactive bool) error
	Set(ctx context.Context, ref SecretRef, value domain.SecretValue) error
	Get(ctx context.Context, ref SecretRef) (domain.SecretValue, error)
	Delete(ctx context.Context, ref SecretRef) error
	DeleteBySandbox(ctx context.Context, sandboxID string) error
	// NamedCredentialList selects metadata for unscoped named credentials.
	List(ctx context.Context, sandboxID string) ([]SecretMeta, error)
}

// SecretRef uniquely identifies a stored credential.
type SecretRef struct {
	SandboxID string
	Name      string
	Scope     string
	Provider  string // metadata, not part of the Keychain account identity
}

// SecretMeta describes non-sensitive metadata for a stored credential.
type SecretMeta struct {
	Ref       SecretRef
	CreatedAt time.Time
	UpdatedAt time.Time
}
