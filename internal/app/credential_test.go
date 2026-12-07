package app

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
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
