package app

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/policy"
	"github.com/RabbITCybErSeC/beetle-box/internal/proxy"
	"github.com/RabbITCybErSeC/beetle-box/internal/runtime"
	"github.com/RabbITCybErSeC/beetle-box/internal/secrets"
	"github.com/RabbITCybErSeC/beetle-box/internal/state"
)

const GuestCredentialTokenPath = "/run/beetle/credentials/session-token"

var credentialNamePattern = regexp.MustCompile(`^[a-z0-9-]{1,40}$`)

var credentialProviders = map[string]proxy.UpstreamRoute{
	"anthropic": {Kind: "llm", Name: "anthropic", TargetURL: "https://api.anthropic.com", AuthHeader: "X-Api-Key"},
	"openai":    {Kind: "llm", Name: "openai", TargetURL: "https://api.openai.com", AuthHeader: "Authorization", AuthPrefix: "Bearer "},
}

func (credentialService *CredentialService) List(ctx context.Context) ([]Credential, error) {
	metadata, err := credentialService.secrets.List(ctx, secrets.NamedCredentialList)
	if err != nil {
		return nil, err
	}
	records, err := credentialService.state.List(ctx)
	if err != nil {
		return nil, err
	}
	result := make([]Credential, 0)
	for _, entry := range metadata {
		if !isNamedCredential(entry.Ref) {
			continue
		}
		result = append(result, Credential{
			Name: entry.Ref.Name, Provider: entry.Ref.Provider, CreatedAt: entry.CreatedAt,
			GrantedTo: credentialUsers(records, entry.Ref.Name),
		})
	}
	return result, nil
}

func (credentialService *CredentialService) Set(ctx context.Context, name, provider string, value domain.SecretValue) error {
	if !credentialNamePattern.MatchString(name) {
		return invalidCredentialName()
	}
	if _, ok := credentialProviders[provider]; !ok {
		return credentialError("INVALID_CREDENTIAL_PROVIDER", "credential provider must be anthropic or openai", domain.ExitUsage)
	}
	raw := value.Expose()
	if raw == "" || len(raw) > 4096 || strings.ContainsAny(raw, " \t\r\n\x00") {
		return credentialError("INVALID_CREDENTIAL_VALUE", "credential must be one nonempty API key of at most 4096 bytes", domain.ExitUsage)
	}
	return credentialService.state.WithCredentialLock(ctx, func() error {
		metadata, err := credentialService.secrets.List(ctx, secrets.NamedCredentialList)
		if err != nil {
			return err
		}
		for _, entry := range metadata {
			if isNamedCredential(entry.Ref) && entry.Ref.Name == name && entry.Ref.Provider != provider {
				return credentialError("CREDENTIAL_PROVIDER_CHANGED", "choose a different name to store a credential for another provider", domain.ExitUsage)
			}
		}
		ref := secrets.SecretRef{Scope: secrets.CredentialScope, Name: name, Provider: provider}
		return credentialService.secrets.Set(ctx, ref, value)
	})
}

func (credentialService *CredentialService) Remove(ctx context.Context, name string) error {
	if !credentialNamePattern.MatchString(name) {
		return invalidCredentialName()
	}
	return credentialService.state.WithCredentialLock(ctx, func() error {
		records, err := credentialService.state.List(ctx)
		if err != nil {
			return err
		}
		if users := credentialUsers(records, name); len(users) != 0 {
			message := fmt.Sprintf("credential %q is granted to: %s", name, strings.Join(users, ", "))
			return credentialError("CREDENTIAL_IN_USE", message, domain.ExitError)
		}
		return credentialService.secrets.Delete(ctx, secrets.SecretRef{Scope: secrets.CredentialScope, Name: name})
	})
}

func (credentialService *CredentialService) Grant(ctx context.Context, id string, names []string) error {
	if len(names) == 0 {
		return credentialError("CREDENTIAL_REQUIRED", "specify at least one credential to grant", domain.ExitUsage)
	}
	return credentialService.updateGrants(ctx, id, names, "")
}

func (credentialService *CredentialService) Revoke(ctx context.Context, id, name string) error {
	if !credentialNamePattern.MatchString(name) {
		return invalidCredentialName()
	}
	return credentialService.updateGrants(ctx, id, nil, name)
}

func (credentialService *CredentialService) updateGrants(ctx context.Context, id string, grant []string, revoke string) error {
	return credentialService.state.WithCredentialLock(ctx, func() error {
		record, err := credentialService.state.Get(ctx, id)
		if err != nil {
			return err
		}
		names := canonicalCredentialNames(append(slices.Clone(record.Credentials), grant...))
		if revoke != "" {
			names = slices.DeleteFunc(names, func(name string) bool { return name == revoke })
		}
		if slices.Equal(names, canonicalCredentialNames(record.Credentials)) {
			return nil
		}
		if len(names) != 0 && (record.ProxySocket == "" || record.GatewaySocket == "") {
			return credentialError("CREDENTIAL_GATEWAY_UNAVAILABLE",
				"this sandbox has no gateway mount; recreate it with --credential", domain.ExitPrerequisiteError)
		}

		sandbox := credentialService.sandbox
		var routes []proxy.UpstreamRoute
		if revoke == "" {
			routes, err = BuildCredentialRoutes(ctx, credentialService.secrets, names)
			if err != nil {
				return err
			}
		}
		info, err := sandbox.runtime.Inspect(ctx, containerIDFor(record))
		if err != nil {
			return err
		}
		isRunning := info.Phase == domain.PhaseRunning
		if record.ProxySocket != "" {
			// A persisted change must not leave the old worker serving old grants.
			if err := sandbox.proxy.Stop(ctx, id); err != nil && !hasErrorCode(err, "PROXY_NOT_RUNNING") {
				return err
			}
		}
		if err := credentialService.state.WithLock(ctx, id, func(current *state.SandboxRecord) error {
			if current.ContainerID == "" {
				return credentialError("SANDBOX_NOT_FOUND", "sandbox no longer exists", domain.ExitError)
			}
			current.Credentials = names
			current.ProxyPID = 0
			current.UpdatedAt = time.Now().UTC()
			record = *current
			return nil
		}); err != nil || !isRunning {
			return err
		}
		if revoke != "" {
			routes, err = BuildCredentialRoutes(ctx, credentialService.secrets, names)
			if err != nil {
				return err
			}
		}
		profile, err := pinnedProfileFor(ctx, sandbox.config, record)
		if err != nil {
			return err
		}
		handle, token, err := sandbox.startPinnedProxy(ctx, record, policyRevisionFor(profile), routes)
		if err != nil {
			return err
		}
		if len(routes) > 0 {
			if err := sandbox.writeGuestCredentialToken(ctx, containerIDFor(record), token); err != nil {
				_ = sandbox.proxy.Stop(context.Background(), id)
				return err
			}
		}
		if err := credentialService.state.WithLock(ctx, id, func(current *state.SandboxRecord) error {
			current.ProxyPID = handle.PID
			return nil
		}); err != nil || len(routes) > 0 {
			return err
		}
		return sandbox.removeGuestCredentialToken(ctx, containerIDFor(record))
	})
}

func (sandboxService *SandboxService) startPinnedProxy(ctx context.Context, record state.SandboxRecord,
	revision policy.PolicyRevision, routes []proxy.UpstreamRoute) (proxy.Handle, domain.SecretValue, error) {
	token, err := randomSecretToken()
	if err != nil {
		return proxy.Handle{}, domain.SecretValue{}, err
	}
	handle, err := sandboxService.proxy.Start(ctx, proxy.StartConfig{
		SandboxID: record.ID, Revision: revision, Routes: routes, NarrowedHosts: record.NarrowedHosts,
		GatewaySessionToken: token, ProxySocketPath: record.ProxySocket, GatewaySocketPath: record.GatewaySocket,
	})
	return handle, token, err
}

// BuildCredentialRoutes is also used by the detached worker to verify routes against saved grants.
func BuildCredentialRoutes(ctx context.Context, store secrets.Store, names []string) ([]proxy.UpstreamRoute, error) {
	if len(names) == 0 {
		return nil, nil
	}
	names = canonicalCredentialNames(names)
	for _, name := range names {
		if !credentialNamePattern.MatchString(name) {
			return nil, invalidCredentialName()
		}
	}
	metadata, err := store.List(ctx, secrets.NamedCredentialList)
	if err != nil {
		return nil, err
	}
	routes := make([]proxy.UpstreamRoute, 0, len(names))
	providers := make(map[string]bool)
	for _, name := range names {
		index := slices.IndexFunc(metadata, func(entry secrets.SecretMeta) bool {
			return isNamedCredential(entry.Ref) && entry.Ref.Name == name
		})
		if index == -1 {
			return nil, missingCredential(name)
		}
		ref := metadata[index].Ref
		route, exists := credentialProviders[ref.Provider]
		if !exists {
			return nil, credentialError("INVALID_CREDENTIAL_PROVIDER", "stored credential provider is unsupported", domain.ExitError)
		}
		if providers[ref.Provider] {
			return nil, credentialError("CREDENTIAL_PROVIDER_CONFLICT", "grant only one credential per provider", domain.ExitUsage)
		}
		value, err := store.Get(ctx, ref)
		if hasErrorCode(err, "SECRET_NOT_FOUND") || (err == nil && value.IsEmpty()) {
			return nil, missingCredential(name)
		}
		if err != nil {
			return nil, err
		}
		providers[ref.Provider] = true
		route.SecretRef = ref
		routes = append(routes, route)
	}
	return routes, nil
}

func (sandboxService *SandboxService) writeGuestCredentialToken(ctx context.Context, id string, token domain.SecretValue) error {
	// Pass the guest-readable token through stdin, outside the snapshot/export workspace.
	const directory = "/run/beetle/credentials"
	const command = "umask 077; mkdir -p " + directory + " && chmod 700 " + directory +
		` && tokenFile=$(mktemp ` + directory + `/.session-token.XXXXXX) &&
trap 'rm -f "$tokenFile"' EXIT && cat > "$tokenFile" && mv -f "$tokenFile" ` + GuestCredentialTokenPath
	code, err := sandboxService.runtime.Exec(ctx, id, runtime.ExecRequest{
		Command: []string{"/bin/sh", "-c", command}, Stdin: strings.NewReader(token.Expose()),
	})
	if err != nil || code != 0 {
		return credentialError("GUEST_CREDENTIAL_SETUP_FAILED", "could not install the sandbox gateway token", domain.ExitRuntimeExecError)
	}
	return nil
}

func (sandboxService *SandboxService) removeGuestCredentialToken(ctx context.Context, id string) error {
	code, err := sandboxService.runtime.Exec(ctx, id, runtime.ExecRequest{
		Command: []string{"rm", "-f", "--", GuestCredentialTokenPath},
	})
	if err != nil || code != 0 {
		return credentialError("GUEST_CREDENTIAL_CLEANUP_FAILED", "access was revoked, but the old gateway token file remains in the sandbox",
			domain.ExitRuntimeExecError)
	}
	return nil
}

func credentialUsers(records []state.SandboxRecord, name string) []string {
	users := make([]string, 0)
	for _, record := range records {
		if slices.Contains(record.Credentials, name) {
			users = append(users, record.ID)
		}
	}
	slices.Sort(users)
	return users
}

func canonicalCredentialNames(names []string) []string {
	names = slices.Clone(names)
	slices.Sort(names)
	return slices.Compact(names)
}

func isNamedCredential(ref secrets.SecretRef) bool {
	return ref.SandboxID == "" && ref.Scope == secrets.CredentialScope
}

func missingCredential(name string) error {
	return credentialError("CREDENTIAL_MISSING", fmt.Sprintf("credential %q is missing from the Keychain", name), domain.ExitPrerequisiteError)
}

func invalidCredentialName() error {
	return credentialError("INVALID_CREDENTIAL_NAME", "credential name must contain 1–40 lowercase letters, digits or hyphens", domain.ExitUsage)
}

func credentialError(code, message string, exitCode int) error {
	return &domain.AppError{Code: code, Message: message, ExitCode: exitCode}
}
