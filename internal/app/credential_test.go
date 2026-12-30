package app

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/proxy"
	"github.com/RabbITCybErSeC/beetle-box/internal/runtime"
	"github.com/RabbITCybErSeC/beetle-box/internal/secrets"
)

func TestCredentialGrantsAreExplicitAndRevocationRestartsOnlyTheProxy(t *testing.T) {
	ctx := t.Context()
	harness := newTestHarness(t)
	service := harness.svcs.Credentials
	const dummy = "dummy-credential-never-disclosed"
	if err := service.Set(ctx, "work-api", "anthropic", domain.NewSecret(dummy)); err != nil {
		t.Fatal(err)
	}
	list, err := service.List(ctx)
	raw, _ := json.Marshal(list)
	if err != nil || len(list) != 1 || list[0].Provider != "anthropic" || len(list[0].GrantedTo) != 0 ||
		list[0].CreatedAt.IsZero() || strings.Contains(string(raw), dummy) {
		t.Fatal("only ungranted, non-sensitive credential metadata should be listed")
	}
	view := createBox(t, harness, "existing", "agent-only").Sandbox
	if routes := harness.proxy.startCalls[0].Routes; len(routes) != 0 {
		t.Fatal("an existing credential was granted implicitly")
	}
	if err := service.Grant(ctx, view.ID, []string{"work-api"}); err != nil {
		t.Fatal(err)
	}
	if err := service.Remove(ctx, "work-api"); !hasErrorCode(err, "CREDENTIAL_IN_USE") || !strings.Contains(err.Error(), view.ID) {
		t.Fatalf("delete did not explain the in-use grant: %v", err)
	}
	if calls := harness.proxy.startCalls; len(calls) != 2 || len(calls[1].Routes) != 1 ||
		calls[1].Routes[0].TargetURL != "https://api.anthropic.com" {
		t.Fatal("explicit grant did not start a pinned gateway route")
	}
	effective, err := harness.svcs.Policy.InspectEffective(ctx, view.ID)
	if err != nil || len(effective.GatewayRoutes) != 1 || effective.GatewayRoutes[0].Path != "/llm/anthropic" {
		t.Fatal("effective policy did not disclose the added gateway path")
	}
	if err := service.Revoke(ctx, view.ID, "work-api"); err != nil {
		t.Fatal(err)
	}
	if calls := harness.proxy.startCalls; len(calls) != 3 || len(calls[2].Routes) != 0 || len(harness.proxy.stopCalls) != 2 {
		t.Fatal("live revoke did not replace the worker without the route")
	}
	record, err := harness.state.Get(ctx, view.ID)
	if err != nil || len(record.Credentials) != 0 {
		t.Fatal("revocation was not recorded")
	}
	if err := service.Remove(ctx, "work-api"); err != nil {
		t.Fatal(err)
	}
}

func TestCredentialPreflightBeforeCreateAndResume(t *testing.T) {
	harness := newTestHarness(t)
	ctx := t.Context()
	service := harness.svcs.Credentials
	req := CreateSandboxRequest{
		RepoPath: harness.rootDir + "/repo", Profile: "offline", Credentials: []string{"work-api"},
		ProxySocketDir: harness.rootDir + "/run",
	}
	initGitRepo(t, req.RepoPath, map[string]string{"a": "test\n"})
	if _, err := harness.svcs.Sandbox.Create(ctx, req); !hasErrorCode(err, "CREDENTIAL_MISSING") {
		t.Fatalf("create did not report missing credential: %v", err)
	}
	if len(harness.proxy.startCalls) != 0 {
		t.Fatal("create started a worker without a verified grant")
	}
	if err := service.Set(ctx, "work-api", "openai", domain.NewSecret("dummy-api-key")); err != nil {
		t.Fatal(err)
	}
	result, err := harness.svcs.Sandbox.Create(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	id := result.Sandbox.ID
	if !slices.Equal(result.Sandbox.Credentials, req.Credentials) || len(harness.proxy.startCalls[0].Routes) != 1 {
		t.Fatal("explicit gateway grant was not mounted on the offline profile")
	}
	if _, err := harness.svcs.Sandbox.Stop(ctx, id); err != nil {
		t.Fatal(err)
	}
	harness.secrets.SetLocked(true)
	if _, err := harness.svcs.Sandbox.Resume(ctx, id); !hasErrorCode(err, "KEYCHAIN_LOCKED") ||
		domain.ExitCodeOf(err) != domain.ExitPrerequisiteError || len(harness.proxy.startCalls) != 1 {
		t.Fatalf("locked Keychain did not abort resume: %v", err)
	}
	harness.secrets.SetLocked(false)
	if err := harness.secrets.Delete(ctx, secrets.SecretRef{Scope: secrets.CredentialScope, Name: "work-api"}); err != nil {
		t.Fatal(err)
	}
	if _, err := harness.svcs.Sandbox.Resume(ctx, id); !hasErrorCode(err, "CREDENTIAL_MISSING") || len(harness.proxy.startCalls) != 1 {
		t.Fatalf("deleted credential did not abort resume: %v", err)
	}
}

func TestRevokingLastCredentialRemovesGuestToken(t *testing.T) {
	ctx := t.Context()
	harness := newTestHarness(t)
	service := harness.svcs.Credentials
	for name, provider := range map[string]string{"claude": "anthropic", "codex": "openai"} {
		if err := service.Set(ctx, name, provider, domain.NewSecret("dummy-api-key")); err != nil {
			t.Fatal(err)
		}
	}
	box := createBox(t, harness, "tokens", "agent-only").Sandbox
	if err := service.Grant(ctx, box.ID, []string{"claude", "codex"}); err != nil {
		t.Fatal(err)
	}
	countRemovals := func() int {
		count := 0
		for _, call := range harness.rt.ExecCalls() {
			if slices.Equal(call.Request.Command, []string{"rm", "-f", "--", GuestCredentialTokenPath}) {
				count++
			}
		}
		return count
	}
	if err := service.Revoke(ctx, box.ID, "claude"); err != nil || countRemovals() != 0 {
		t.Fatalf("token must stay while a grant remains: %v", err)
	}
	if err := service.Revoke(ctx, box.ID, "codex"); err != nil || countRemovals() != 1 {
		t.Fatalf("last revoke left the guest token behind: %v", err)
	}

	if err := service.Grant(ctx, box.ID, []string{"claude"}); err != nil {
		t.Fatal(err)
	}
	harness.rt.SetExecHandler(func(_ context.Context, _ string, request runtime.ExecRequest) (int, error) {
		if request.Command[0] == "rm" {
			return 1, nil
		}
		return 0, nil
	})
	if err := service.Revoke(ctx, box.ID, "claude"); !hasErrorCode(err, "GUEST_CREDENTIAL_CLEANUP_FAILED") {
		t.Fatalf("a failed token removal must be reported: %v", err)
	}
	record, err := harness.state.Get(ctx, box.ID)
	if err != nil || len(record.Credentials) != 0 || record.ProxyPID == 0 {
		t.Fatalf("revocation and replacement worker must still be recorded: %+v, %v", record, err)
	}
}

func TestRevokeToleratesProxyThatIsNotRunning(t *testing.T) {
	ctx := t.Context()
	harness := newTestHarness(t)
	service := harness.svcs.Credentials
	if err := service.Set(ctx, "work-api", "anthropic", domain.NewSecret("dummy-api-key")); err != nil {
		t.Fatal(err)
	}
	box := createBox(t, harness, "revoke-dead", "agent-only").Sandbox
	if err := service.Grant(ctx, box.ID, []string{"work-api"}); err != nil {
		t.Fatal(err)
	}
	harness.proxy.stopErr = &domain.AppError{Code: "PROXY_NOT_RUNNING", ExitCode: domain.ExitError}
	if err := service.Revoke(ctx, box.ID, "work-api"); err != nil {
		t.Fatalf("Revoke with a missing worker: %v", err)
	}
}

func TestCredentialProvidersRegistryIsDeterministic(t *testing.T) {
	service := newTestHarness(t).svcs.Credentials
	providers := service.Providers()
	want := []ProviderSpec{
		{
			ID: "anthropic", Label: "Anthropic",
			Route:      proxy.UpstreamRoute{Kind: "llm", Name: "anthropic", TargetURL: "https://api.anthropic.com", AuthHeader: "X-Api-Key"},
			BaseURLEnv: "ANTHROPIC_BASE_URL", APIKeyEnv: "ANTHROPIC_API_KEY",
		},
		{
			ID: "openai", Label: "OpenAI",
			Route:      proxy.UpstreamRoute{Kind: "llm", Name: "openai", TargetURL: "https://api.openai.com", AuthHeader: "Authorization", AuthPrefix: "Bearer "},
			BaseURLEnv: "OPENAI_BASE_URL", BaseURLPathSuffix: "/v1", APIKeyEnv: "OPENAI_API_KEY",
		},
		{
			ID: "gemini", Label: "Google Gemini",
			Route:      proxy.UpstreamRoute{Kind: "llm", Name: "gemini", TargetURL: "https://generativelanguage.googleapis.com", AuthHeader: "x-goog-api-key"},
			BaseURLEnv: "GOOGLE_GEMINI_BASE_URL", APIKeyEnv: "GEMINI_API_KEY",
		},
		{
			ID: "factory", Label: "Factory",
			Route:      proxy.UpstreamRoute{Kind: "llm", Name: "factory", TargetURL: "https://api.factory.ai", AuthHeader: "Authorization", AuthPrefix: "Bearer "},
			BaseURLEnv: "FACTORY_API_BASE_URL", APIKeyEnv: "FACTORY_API_KEY",
		},
	}
	if !slices.Equal(providers, want) {
		t.Fatalf("Providers() = %+v, want %+v", providers, want)
	}
	for _, spec := range providers {
		if !strings.HasPrefix(spec.Route.TargetURL, "https://") || spec.Route.AuthHeader == "" {
			t.Fatalf("provider %q has invalid route metadata: %+v", spec.ID, spec.Route)
		}
	}
	providers[0].ID = "mutated"
	if service.Providers()[0].ID != "anthropic" {
		t.Fatal("Providers() exposed mutable registry storage")
	}
}

func TestCredentialSetRejectsUnknownProviderDynamically(t *testing.T) {
	ctx := t.Context()
	service := newTestHarness(t).svcs.Credentials
	err := service.Set(ctx, "bad-provider", "unknown", domain.NewSecret("dummy-key"))
	if !hasErrorCode(err, "INVALID_CREDENTIAL_PROVIDER") || domain.ExitCodeOf(err) != domain.ExitUsage {
		t.Fatalf("unknown provider error = %v", err)
	}
	for _, spec := range service.Providers() {
		if !strings.Contains(err.Error(), spec.ID) {
			t.Fatalf("unknown provider error %q does not list %q", err, spec.ID)
		}
	}
	for _, provider := range []string{"gemini", "factory"} {
		if err := service.Set(ctx, "work-"+provider, provider, domain.NewSecret("dummy-key")); err != nil {
			t.Fatalf("Set(%s): %v", provider, err)
		}
	}
	rows, err := service.List(ctx)
	if err != nil || len(rows) != 2 || rows[0].Provider != "factory" || rows[1].Provider != "gemini" {
		t.Fatalf("stored providers = %+v, %v", rows, err)
	}
}

func TestCredentialRoutesUseRegisteredProvidersAndRejectConflicts(t *testing.T) {
	ctx := t.Context()
	harness := newTestHarness(t)
	service := harness.svcs.Credentials
	for name, provider := range map[string]string{"gemini-work": "gemini", "gemini-other": "gemini", "factory-work": "factory"} {
		if err := service.Set(ctx, name, provider, domain.NewSecret("dummy-key")); err != nil {
			t.Fatal(err)
		}
	}
	routes, err := BuildCredentialRoutes(ctx, harness.secrets, []string{"gemini-work", "factory-work"})
	if err != nil || len(routes) != 2 {
		t.Fatalf("BuildCredentialRoutes = %+v, %v", routes, err)
	}
	factory, gemini := routes[0], routes[1]
	if factory.Name != "factory" || factory.TargetURL != "https://api.factory.ai" ||
		factory.AuthHeader != "Authorization" || factory.AuthPrefix != "Bearer " ||
		factory.SecretRef.Provider != "factory" || factory.SecretRef.Name != "factory-work" {
		t.Fatalf("factory route = %+v", factory)
	}
	if gemini.Name != "gemini" || gemini.TargetURL != "https://generativelanguage.googleapis.com" ||
		gemini.AuthHeader != "x-goog-api-key" || gemini.AuthPrefix != "" ||
		gemini.SecretRef.Provider != "gemini" || gemini.SecretRef.Name != "gemini-work" {
		t.Fatalf("gemini route = %+v", gemini)
	}
	_, err = BuildCredentialRoutes(ctx, harness.secrets, []string{"gemini-work", "gemini-other"})
	if !hasErrorCode(err, "CREDENTIAL_PROVIDER_CONFLICT") || domain.ExitCodeOf(err) != domain.ExitUsage {
		t.Fatalf("provider conflict error = %v", err)
	}
}

func TestRotateCredentialPreservesGrantsAndRejectsProviderChanges(t *testing.T) {
	ctx := t.Context()
	harness := newTestHarness(t)
	service := harness.svcs.Credentials
	const original, rotated = "dummy-original-secret", "dummy-rotated-secret"
	if err := service.Set(ctx, "work-claude", "anthropic", domain.NewSecret(original)); err != nil {
		t.Fatal(err)
	}
	box := createBox(t, harness, "rotate", "agent-only").Sandbox
	if err := service.Grant(ctx, box.ID, []string{"work-claude"}); err != nil {
		t.Fatal(err)
	}
	proxyStarts := len(harness.proxy.startCalls)
	if err := service.Rotate(ctx, "work-claude", domain.NewSecret(rotated)); err != nil {
		t.Fatal(err)
	}
	stored, err := harness.secrets.Get(ctx, secrets.SecretRef{
		Scope: secrets.CredentialScope, Name: "work-claude", Provider: "anthropic",
	})
	if err != nil || !stored.Equal(domain.NewSecret(rotated)) {
		t.Fatal("rotation did not overwrite the stored secret for the same provider")
	}
	record, err := harness.state.Get(ctx, box.ID)
	if err != nil || !slices.Equal(record.Credentials, []string{"work-claude"}) {
		t.Fatalf("rotation changed sandbox grants: %+v, %v", record.Credentials, err)
	}
	if len(harness.proxy.startCalls) != proxyStarts {
		t.Fatal("rotation restarted the proxy; the gateway reads the secret on demand")
	}
	rows, err := service.List(ctx)
	if err != nil || len(rows) != 1 || !slices.Equal(rows[0].GrantedTo, []string{box.ID}) {
		t.Fatalf("rotation lost credential grant metadata: %+v, %v", rows, err)
	}

	err = service.Set(ctx, "work-claude", "openai", domain.NewSecret("dummy-openai-attempt"))
	if !hasErrorCode(err, "CREDENTIAL_PROVIDER_CHANGED") || domain.ExitCodeOf(err) != domain.ExitUsage {
		t.Fatalf("provider change error = %v", err)
	}
	stored, err = harness.secrets.Get(ctx, secrets.SecretRef{
		Scope: secrets.CredentialScope, Name: "work-claude", Provider: "anthropic",
	})
	if err != nil || !stored.Equal(domain.NewSecret(rotated)) {
		t.Fatal("rejected provider change modified the existing secret")
	}

	err = service.Rotate(ctx, "missing", domain.NewSecret(rotated))
	if !hasErrorCode(err, "SECRET_NOT_FOUND") || strings.Contains(err.Error(), rotated) {
		t.Fatalf("missing rotation error = %v", err)
	}
	if err := service.Rotate(ctx, "work-claude", domain.NewSecret("has space")); !hasErrorCode(err, "INVALID_CREDENTIAL_VALUE") {
		t.Fatalf("invalid rotation value error = %v", err)
	}
}
