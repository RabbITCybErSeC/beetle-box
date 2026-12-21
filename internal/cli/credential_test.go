package cli_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/app/apptest"
	"github.com/RabbITCybErSeC/beetle-box/internal/cli"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

func TestCredentialCLIUsesOnlyExplicitSecretInputAndGrants(t *testing.T) {
	harness := apptest.NewHarness(t)
	const dummy = "dummy-testing-key"
	runCredential := func(input string, args ...string) (int, string, string) {
		t.Helper()
		var output, diagnostics bytes.Buffer
		code := cli.Execute(cli.Options{Services: harness.Services, In: strings.NewReader(input), Out: &output, ErrOut: &diagnostics}, args)
		if strings.Contains(output.String()+diagnostics.String(), dummy) {
			t.Fatal("command echoed a credential value")
		}
		return code, output.String(), diagnostics.String()
	}
	t.Setenv("BEETLE_CREDENTIAL_VALUE", dummy)
	for _, args := range [][]string{
		{"credential", "set", "team-api", "--provider", "openai"},
		{"credential", "set", "team-api", "--provider", "openai", "--value=" + dummy},
		{"credential", "set", "team-api", "--provider", "openai", "--no-input"},
	} {
		if code, _, _ := runCredential(dummy, args...); code != domain.ExitUsage {
			t.Fatalf("credential set without explicit input: exit %d", code)
		}
	}
	harness.Secrets.SetLocked(true)
	if code, _, diagnostics := runCredential(dummy, "credential", "set", "team-api", "--provider", "openai", "--stdin", "--no-input"); code != domain.ExitPrerequisiteError ||
		!strings.Contains(diagnostics, "KEYCHAIN_LOCKED") {
		t.Fatalf("locked Keychain returned exit %d", code)
	}
	harness.Secrets.SetLocked(false)
	if code, _, diagnostic := runCredential(dummy+"\r\n", "credential", "set", "team-api", "--provider", "openai", "--stdin", "--no-input"); code != domain.ExitOK {
		t.Fatalf("credential set failed: %s", diagnostic)
	}
	repo, _ := apptest.InitGitRepo(t, map[string]string{"README.md": "fixture\n"})
	code, output, diagnostics := runCredential("", "create", repo, "--profile", "offline", "--credential", "team-api", "--json")
	var created app.CreateSandboxResult
	if code != domain.ExitOK || json.Unmarshal([]byte(output), &created) != nil || len(created.Sandbox.Credentials) != 1 {
		t.Fatalf("create did not record explicit credential: exit %d, %s", code, diagnostics)
	}
	id := created.Sandbox.ID
	code, output, diagnostics = runCredential("", "credential", "ls", "--json")
	var credentials []app.Credential
	if code != domain.ExitOK || json.Unmarshal([]byte(output), &credentials) != nil || len(credentials) != 1 ||
		len(credentials[0].GrantedTo) != 1 || credentials[0].GrantedTo[0] != id {
		t.Fatalf("credential ls did not show grants: exit %d, %s", code, diagnostics)
	}
	if code, _, diagnostics := runCredential("", "credential", "rm", "team-api"); code == domain.ExitOK ||
		!strings.Contains(diagnostics, "CREDENTIAL_IN_USE") {
		t.Fatal("credential rm accepted an in-use credential")
	}
	for _, args := range [][]string{
		{"credential", "revoke", id, "team-api"},
		{"credential", "grant", id, "team-api"},
		{"credential", "revoke", id, "team-api"},
		{"credential", "rm", "team-api"},
	} {
		if code, _, diagnostics := runCredential("", args...); code != domain.ExitOK {
			t.Fatalf("%s %s failed: %s", args[0], args[1], diagnostics)
		}
	}
}
