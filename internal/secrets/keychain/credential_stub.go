//go:build !darwin || !cgo

package keychain

import (
	"context"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/secrets"
)

const noCredentialBackend = "named credentials require a macOS build with native Keychain support"

func (store *Store) setNamedCredential(context.Context, secrets.SecretRef, domain.SecretValue) error {
	return unavailableNamedKeychain(noCredentialBackend)
}

func (store *Store) readNamedCredential(context.Context, secrets.SecretRef) (domain.SecretValue, error) {
	return domain.SecretValue{}, unavailableNamedKeychain(noCredentialBackend)
}

func (store *Store) deleteNamedCredential(context.Context, secrets.SecretRef) error {
	return unavailableNamedKeychain(noCredentialBackend)
}

func (store *Store) listNamedCredentials(context.Context) ([]secrets.SecretMeta, error) {
	return nil, unavailableNamedKeychain(noCredentialBackend)
}
