package keychain

import (
	"context"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/secrets"
)

type recordedCall struct {
	name  string
	args  []string
	stdin string
}

type fakeRunner struct {
	calls   []recordedCall
	handler func(ctx context.Context, name string, args []string, stdin string) (commandResult, error)
}

func (runner *fakeRunner) run(ctx context.Context, name string, args []string, stdin string) (commandResult, error) {
	runner.calls = append(runner.calls, recordedCall{
		name:  name,
		args:  slices.Clone(args),
		stdin: stdin,
	})
	if runner.handler == nil {
		return commandResult{}, nil
	}
	return runner.handler(ctx, name, args, stdin)
}

func TestNonDarwinFailsClosed(t *testing.T) {
	runner := &fakeRunner{}
	store := NewStore(withOS("linux"), withRunner(runner))
	ctx := context.Background()
	ref := secrets.SecretRef{SandboxID: "sb-1", Name: "anthropic", Scope: "llm"}

	cases := []struct {
		name string
		call func() error
	}{
		{name: "Health", call: func() error { return store.Health(ctx, false) }},
		{name: "Set", call: func() error { return store.Set(ctx, ref, domain.NewSecret("sk-test")) }},
		{name: "Get", call: func() error { _, err := store.Get(ctx, ref); return err }},
		{name: "Delete", call: func() error { return store.Delete(ctx, ref) }},
		{name: "DeleteBySandbox", call: func() error { return store.DeleteBySandbox(ctx, "sb-1") }},
		{name: "List", call: func() error { _, err := store.List(ctx, "sb-1"); return err }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.call()
			assertAppError(t, err, "KEYCHAIN_UNSUPPORTED", domain.ExitPrerequisiteError)
		})
	}
	if len(runner.calls) != 0 {
		t.Fatalf("expected zero runner calls on non-darwin, got %d", len(runner.calls))
	}
}

func TestHealthAndKeychainErrors(t *testing.T) {
	ctx := context.Background()
	ref := secrets.SecretRef{SandboxID: "sb-1", Name: "anthropic", Scope: "llm"}

	cases := []struct {
		name         string
		result       commandResult
		runErr       error
		wantCode     string
		wantExitCode int
	}{
		{
			name:         "locked exit 36",
			result:       commandResult{exitCode: 36, stderr: "security: SecKeychainGetStatus: User interaction is not allowed."},
			wantCode:     "KEYCHAIN_LOCKED",
			wantExitCode: domain.ExitPrerequisiteError,
		},
		{
			name:         "locked errSecInteractionNotAllowed",
			result:       commandResult{exitCode: 1, stderr: "errSecInteractionNotAllowed"},
			wantCode:     "KEYCHAIN_LOCKED",
			wantExitCode: domain.ExitPrerequisiteError,
		},
		{
			name:         "missing keychain exit 51",
			result:       commandResult{exitCode: 51, stderr: "security: SecKeychainCopyDefault: A keychain could not be found."},
			wantCode:     "KEYCHAIN_UNAVAILABLE",
			wantExitCode: domain.ExitPrerequisiteError,
		},
		{
			name:         "binary missing",
			runErr:       errors.New("exec: \"/usr/bin/security\": executable file not found"),
			wantCode:     "KEYCHAIN_UNAVAILABLE",
			wantExitCode: domain.ExitPrerequisiteError,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runner := &fakeRunner{
				handler: func(context.Context, string, []string, string) (commandResult, error) {
					return tc.result, tc.runErr
				},
			}
			store := NewStore(withOS("darwin"), withRunner(runner))

			if err := store.Health(ctx, false); err == nil {
				t.Fatal("expected Health error, got nil")
			} else {
				assertAppError(t, err, tc.wantCode, tc.wantExitCode)
			}

			if _, err := store.Get(ctx, ref); err == nil {
				t.Fatal("expected Get error, got nil")
			} else {
				assertAppError(t, err, tc.wantCode, tc.wantExitCode)
			}
		})
	}
}

func TestHealthSuccess(t *testing.T) {
	runner := &fakeRunner{
		handler: func(_ context.Context, name string, args []string, _ string) (commandResult, error) {
			if name != defaultSecurityBinary || !slices.Equal(args, []string{"show-keychain-info"}) {
				t.Fatalf("unexpected command %s %v", name, args)
			}
			return commandResult{exitCode: 0}, nil
		},
	}
	store := NewStore(withOS("darwin"), withRunner(runner))
	if err := store.Health(context.Background(), false); err != nil {
		t.Fatalf("expected nil health error, got %v", err)
	}
}

func TestContextCancellationFailsBeforeRunner(t *testing.T) {
	runner := &fakeRunner{}
	store := NewStore(withOS("darwin"), withRunner(runner))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	ref := secrets.SecretRef{SandboxID: "sb-1", Name: "anthropic"}
	for _, err := range []error{
		store.Health(ctx, false),
		store.Set(ctx, ref, domain.NewSecret("sk-test")),
		func() error { _, err := store.Get(ctx, ref); return err }(),
		store.Delete(ctx, ref),
		store.DeleteBySandbox(ctx, "sb-1"),
		func() error { _, err := store.List(ctx, "sb-1"); return err }(),
	} {
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	}
	if len(runner.calls) != 0 {
		t.Fatalf("expected zero runner calls on canceled ctx, got %d", len(runner.calls))
	}
}

func TestInvalidSecretRefAndValueRejected(t *testing.T) {
	runner := &fakeRunner{}
	store := NewStore(withOS("darwin"), withRunner(runner))
	ctx := context.Background()
	validSecret := domain.NewSecret("sk-valid")

	badRefs := []struct {
		name string
		ref  secrets.SecretRef
	}{
		{name: "empty sandbox", ref: secrets.SecretRef{SandboxID: "", Name: "anthropic"}},
		{name: "sandbox with space", ref: secrets.SecretRef{SandboxID: "sb 1", Name: "anthropic"}},
		{name: "sandbox with newline", ref: secrets.SecretRef{SandboxID: "sb\n1", Name: "anthropic"}},
		{name: "sandbox with traversal", ref: secrets.SecretRef{SandboxID: "../sb", Name: "anthropic"}},
		{name: "empty name", ref: secrets.SecretRef{SandboxID: "sb-1", Name: ""}},
		{name: "name with slash", ref: secrets.SecretRef{SandboxID: "sb-1", Name: "a/b"}},
		{name: "scope with space", ref: secrets.SecretRef{SandboxID: "sb-1", Name: "anthropic", Scope: "bad scope"}},
	}

	for _, tc := range badRefs {
		t.Run(tc.name, func(t *testing.T) {
			assertAppError(t, store.Set(ctx, tc.ref, validSecret), "INVALID_SECRET_REF", domain.ExitUsage)
			_, err := store.Get(ctx, tc.ref)
			assertAppError(t, err, "INVALID_SECRET_REF", domain.ExitUsage)
			assertAppError(t, store.Delete(ctx, tc.ref), "INVALID_SECRET_REF", domain.ExitUsage)
		})
	}

	t.Run("empty secret value on Set", func(t *testing.T) {
		ref := secrets.SecretRef{SandboxID: "sb-1", Name: "anthropic"}
		assertAppError(t, store.Set(ctx, ref, domain.SecretValue{}), "INVALID_SECRET_VALUE", domain.ExitUsage)
	})

	t.Run("invalid sandboxID on List and DeleteBySandbox", func(t *testing.T) {
		_, err := store.List(ctx, "../bad")
		assertAppError(t, err, "INVALID_SECRET_REF", domain.ExitUsage)
		assertAppError(t, store.DeleteBySandbox(ctx, ""), "INVALID_SECRET_REF", domain.ExitUsage)
		assertAppError(t, store.DeleteBySandbox(ctx, "bad id"), "INVALID_SECRET_REF", domain.ExitUsage)
	})

	if len(runner.calls) != 0 {
		t.Fatalf("expected zero runner calls on invalid inputs, got %d", len(runner.calls))
	}
}

func TestSetUsesStdinHexAndGetDecodesSecret(t *testing.T) {
	now := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	rawSecret := "sk-ant-secret-with spaces & \"quotes\"\nline2-utf8-✓"
	hexSecret := hex.EncodeToString([]byte(rawSecret))

	cases := []struct {
		name      string
		ref       secrets.SecretRef
		wantAcct  string
		getStderr string
	}{
		{
			name:      "scoped secret with hex password line",
			ref:       secrets.SecretRef{SandboxID: "sb-1", Name: "anthropic", Scope: "llm"},
			wantAcct:  "llm/anthropic",
			getStderr: "password: 0x" + hexSecret + "  \"sk-ant-secret...\"\n",
		},
		{
			name:      "unscoped secret with quoted password line",
			ref:       secrets.SecretRef{SandboxID: "sb-1", Name: "github"},
			wantAcct:  "github",
			getStderr: "password: 0x" + hexSecret + "\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runner := &fakeRunner{
				handler: func(_ context.Context, _ string, args []string, _ string) (commandResult, error) {
					if len(args) > 0 && args[0] == "find-generic-password" {
						if slices.Contains(args, "-g") {
							return commandResult{stderr: tc.getStderr}, nil
						}
						return commandResult{exitCode: 44}, nil
					}
					return commandResult{exitCode: 0}, nil
				},
			}
			store := NewStore(
				withOS("darwin"),
				withRunner(runner),
				withClock(func() time.Time { return now }),
			)

			ctx := context.Background()
			if err := store.Set(ctx, tc.ref, domain.NewSecret(rawSecret)); err != nil {
				t.Fatalf("Set failed: %v", err)
			}

			var setCall *recordedCall
			for index := range runner.calls {
				if slices.Equal(runner.calls[index].args, []string{"-i"}) {
					setCall = &runner.calls[index]
					break
				}
			}
			if setCall == nil {
				t.Fatal("expected security -i call during Set")
			}

			for _, call := range runner.calls {
				joinedArgs := strings.Join(call.args, " ")
				if strings.Contains(joinedArgs, rawSecret) || strings.Contains(joinedArgs, hexSecret) {
					t.Fatalf("secret material leaked into argv: %v", call.args)
				}
			}

			wantService := "beetle-box.sandbox." + tc.ref.SandboxID
			for _, substr := range []string{
				"add-generic-password",
				"-U",
				"-s " + wantService,
				"-a " + tc.wantAcct,
				"-X " + hexSecret,
			} {
				if !strings.Contains(setCall.stdin, substr) {
					t.Fatalf("stdin %q missing %q", setCall.stdin, substr)
				}
			}

			got, err := store.Get(ctx, tc.ref)
			if err != nil {
				t.Fatalf("Get failed: %v", err)
			}
			if !got.Equal(domain.NewSecret(rawSecret)) {
				t.Fatalf("Get returned mismatched secret")
			}
		})
	}
}

func TestGetPreservesHexAndMultilineSecrets(t *testing.T) {
	cases := []struct {
		name      string
		want      string
		getStderr string
		getStdout string
	}{
		{
			name:      "0x-prefixed 32-hex string",
			want:      "0xdeadbeef0123456789abcdef01234567",
			getStderr: `password: "0xdeadbeef0123456789abcdef01234567"` + "\n",
		},
		{
			name:      "0x41424344 literal",
			want:      "0x41424344",
			getStderr: `password: "0x41424344"` + "\n",
		},
		{
			name:      "plain 16-digit hex string",
			want:      "0123456701234567",
			getStderr: `password: "0123456701234567"` + "\n",
		},
		{
			name:      "hex string decoding to newline+hello",
			want:      "0a68656c6c6f",
			getStderr: `password: "0a68656c6c6f"` + "\n",
		},
		{
			name:      "multiline with trailing newlines via 0x hex",
			want:      "line1\nline2\n\n",
			getStderr: "password: 0x" + hex.EncodeToString([]byte("line1\nline2\n\n")) + "  \"line1\\012line2\\012\\012\"\n",
		},
		// The remaining lines are copied from /usr/bin/security output on macOS 27.
		{
			name:      "double quotes are printed verbatim",
			want:      `a"quote"b`,
			getStdout: `password: "a"quote"b"` + "\n",
		},
		{
			name:      "doubled backslashes arrive as hex",
			want:      `two\\slashes`,
			getStderr: `password: 0x74776F5C5C736C6173686573  "two\134\134slashes"` + "\n",
		},
		{
			name:      "backslash quote arrives as hex",
			want:      `esc\"quote`,
			getStderr: `password: 0x6573635C2271756F7465  "esc\134"quote"` + "\n",
		},
		{
			name:      "quoted form is never unescaped",
			want:      `keep\\both\"pairs`,
			getStderr: `password: "keep\\both\"pairs"` + "\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runner := &fakeRunner{
				handler: func(_ context.Context, _ string, args []string, _ string) (commandResult, error) {
					if !slices.Contains(args, "-g") {
						t.Fatalf("expected -g flag in Get args, got %v", args)
					}
					if slices.Contains(args, "-w") {
						t.Fatalf("Get must not use -w flag, got %v", args)
					}
					return commandResult{stdout: tc.getStdout, stderr: tc.getStderr}, nil
				},
			}
			store := NewStore(withOS("darwin"), withRunner(runner))

			got, err := store.Get(context.Background(), secrets.SecretRef{SandboxID: "sb-1", Name: "token"})
			if err != nil {
				t.Fatalf("Get failed: %v", err)
			}
			if got.Expose() != tc.want {
				t.Fatalf("expected %q, got %q", tc.want, got.Expose())
			}
		})
	}
}

func TestErrorsRedactSecretMaterial(t *testing.T) {
	rawSecret := "super-secret-api-key-999"
	hexSecret := hex.EncodeToString([]byte(rawSecret))
	runner := &fakeRunner{
		handler: func(_ context.Context, _ string, args []string, _ string) (commandResult, error) {
			if len(args) > 0 && args[0] == "find-generic-password" && !slices.Contains(args, "-g") {
				return commandResult{exitCode: 44}, nil
			}
			return commandResult{
				exitCode: 1,
				stderr:   "security failed echoing " + rawSecret + " and " + hexSecret,
			}, nil
		},
	}
	store := NewStore(withOS("darwin"), withRunner(runner))
	ctx := context.Background()
	ref := secrets.SecretRef{SandboxID: "sb-1", Name: "anthropic"}

	setErr := store.Set(ctx, ref, domain.NewSecret(rawSecret))
	if setErr == nil {
		t.Fatal("expected Set error")
	}
	if strings.Contains(setErr.Error(), rawSecret) || strings.Contains(setErr.Error(), hexSecret) {
		t.Fatalf("Set error leaked secret: %s", setErr.Error())
	}

	_, getErr := store.Get(ctx, ref)
	if getErr == nil {
		t.Fatal("expected Get error")
	}
	if strings.Contains(getErr.Error(), rawSecret) || strings.Contains(getErr.Error(), hexSecret) {
		t.Fatalf("Get error leaked secret: %s", getErr.Error())
	}
}

func TestAbsentSecretGetAndIdempotentDelete(t *testing.T) {
	runner := &fakeRunner{
		handler: func(context.Context, string, []string, string) (commandResult, error) {
			return commandResult{exitCode: 44, stderr: "security: SecKeychainSearchCopyNext: The specified item could not be found in the keychain."}, nil
		},
	}
	store := NewStore(withOS("darwin"), withRunner(runner))
	ctx := context.Background()
	ref := secrets.SecretRef{SandboxID: "sb-1", Name: "missing"}

	_, err := store.Get(ctx, ref)
	assertAppError(t, err, "SECRET_NOT_FOUND", domain.ExitError)

	if err := store.Delete(ctx, ref); err != nil {
		t.Fatalf("expected idempotent nil on Delete, got %v", err)
	}
}

func TestListMetadataAndDeleteBySandbox(t *testing.T) {
	dumpOutput := `keychain: "/Users/test/Library/Keychains/login.keychain-db"
version: 512
class: "genp"
attributes:
    0x00000007 <blob>="com.apple.safari"
    "acct"<blob>="user"
    "svce"<blob>="com.apple.safari"
keychain: "/Users/test/Library/Keychains/login.keychain-db"
version: 512
class: "genp"
attributes:
    "acct"<blob>="mcp/github-mcp"
    "icmt"<blob>="{"scope":"mcp","created_at":"2026-04-01T10:00:00Z","updated_at":"2026-04-01T11:00:00Z"}"
    "svce"<blob>="beetle-box.sandbox.sb-1"
keychain: "/Users/test/Library/Keychains/login.keychain-db"
version: 512
class: "genp"
attributes:
    "acct"<blob>="llm/anthropic"
    "icmt"<blob>="{"scope":"llm","created_at":"2026-04-01T09:00:00Z","updated_at":"2026-04-01T09:30:00Z"}"
    "svce"<blob>="beetle-box.sandbox.sb-1"
keychain: "/Users/test/Library/Keychains/login.keychain-db"
version: 512
class: "genp"
attributes:
    "acct"<blob>="llm/openai"
    "svce"<blob>="beetle-box.sandbox.sb-2"
`

	var deletedAccounts []string
	runner := &fakeRunner{
		handler: func(_ context.Context, _ string, args []string, _ string) (commandResult, error) {
			if len(args) > 0 && args[0] == "dump-keychain" {
				if slices.Contains(args, "-d") {
					t.Fatal("List must never pass -d to dump-keychain")
				}
				return commandResult{stdout: dumpOutput}, nil
			}
			if len(args) > 0 && args[0] == "delete-generic-password" {
				deletedAccounts = append(deletedAccounts, strings.Join(args, " "))
				return commandResult{exitCode: 0}, nil
			}
			return commandResult{}, nil
		},
	}
	store := NewStore(withOS("darwin"), withRunner(runner))
	ctx := context.Background()

	items, err := store.List(ctx, "sb-1")
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("expected 2 items for sb-1, got %d: %+v", len(items), items)
	}
	if items[0].Ref != (secrets.SecretRef{SandboxID: "sb-1", Name: "anthropic", Scope: "llm"}) {
		t.Fatalf("unexpected first item: %+v", items[0])
	}
	if items[1].Ref != (secrets.SecretRef{SandboxID: "sb-1", Name: "github-mcp", Scope: "mcp"}) {
		t.Fatalf("unexpected second item: %+v", items[1])
	}
	if items[0].CreatedAt.IsZero() || items[0].UpdatedAt.IsZero() {
		t.Fatalf("expected parsed timestamps on item 0, got %+v", items[0])
	}

	if err := store.DeleteBySandbox(ctx, "sb-1"); err != nil {
		t.Fatalf("DeleteBySandbox failed: %v", err)
	}
	if len(deletedAccounts) != 2 {
		t.Fatalf("expected 2 deletions for sb-1, got %d: %v", len(deletedAccounts), deletedAccounts)
	}
	for _, cmd := range deletedAccounts {
		if strings.Contains(cmd, "sb-2") || strings.Contains(cmd, "safari") {
			t.Fatalf("DeleteBySandbox touched unrelated item: %s", cmd)
		}
	}
}

func TestSetPreservesCreatedAtOnUpdate(t *testing.T) {
	createdAt := "2026-01-01T00:00:00Z"
	now := time.Date(2026, 4, 2, 8, 30, 0, 0, time.UTC)
	runner := &fakeRunner{
		handler: func(_ context.Context, _ string, args []string, _ string) (commandResult, error) {
			if len(args) > 0 && args[0] == "find-generic-password" {
				return commandResult{
					stdout: `    "icmt"<blob>="{"scope":"llm","created_at":"` + createdAt + `","updated_at":"2026-01-02T00:00:00Z"}"`,
				}, nil
			}
			return commandResult{}, nil
		},
	}
	store := NewStore(
		withOS("darwin"),
		withRunner(runner),
		withClock(func() time.Time { return now }),
	)

	ref := secrets.SecretRef{SandboxID: "sb-1", Name: "anthropic", Scope: "llm"}
	if err := store.Set(context.Background(), ref, domain.NewSecret("sk-updated")); err != nil {
		t.Fatalf("Set failed: %v", err)
	}
	setStdin := runner.calls[len(runner.calls)-1].stdin
	if !strings.Contains(setStdin, `"created_at":"`+createdAt+`"`) {
		t.Fatalf("expected preserved created_at in stdin, got %q", setStdin)
	}
	if !strings.Contains(setStdin, `"updated_at":"2026-04-02T08:30:00Z"`) {
		t.Fatalf("expected updated_at in stdin, got %q", setStdin)
	}
}

func TestListAllSandboxesHexAttributesAndDeleteLocked(t *testing.T) {
	hexService := hex.EncodeToString([]byte("beetle-box.sandbox.sb-2"))
	dumpOutput := `keychain: "/Users/test/Library/Keychains/login.keychain-db"
class: "inet"
attributes:
    "svce"<blob>="beetle-box.sandbox.sb-ignored"
    "acct"<blob>="ignored"
keychain: "/Users/test/Library/Keychains/login.keychain-db"
class: "genp"
attributes:
    "svce"<blob>=0x` + hexService + `
    "acct"<blob>="openai"
keychain: "/Users/test/Library/Keychains/login.keychain-db"
class: "genp"
attributes:
    "svce"<blob>="beetle-box.sandbox.sb-1"
    "acct"<blob>="anthropic"
`
	locked := false
	runner := &fakeRunner{
		handler: func(_ context.Context, _ string, args []string, _ string) (commandResult, error) {
			if locked {
				return commandResult{exitCode: 36, stderr: "User interaction is not allowed"}, nil
			}
			if len(args) > 0 && args[0] == "dump-keychain" {
				return commandResult{stdout: dumpOutput}, nil
			}
			return commandResult{}, nil
		},
	}
	store := NewStore(withOS("darwin"), withRunner(runner))
	ctx := context.Background()

	items, err := store.List(ctx, "")
	if err != nil {
		t.Fatalf("List all failed: %v", err)
	}
	if len(items) != 2 || items[0].Ref.SandboxID != "sb-1" || items[1].Ref.SandboxID != "sb-2" {
		t.Fatalf("unexpected sorted items: %+v", items)
	}

	locked = true
	assertAppError(t, store.Delete(ctx, secrets.SecretRef{SandboxID: "sb-1", Name: "anthropic"}), "KEYCHAIN_LOCKED", domain.ExitPrerequisiteError)
	assertAppError(t, store.DeleteBySandbox(ctx, "sb-1"), "KEYCHAIN_LOCKED", domain.ExitPrerequisiteError)
}

func TestListDerivesScopeFromAccountAndSkipsNullOrMalformedItems(t *testing.T) {
	dumpOutput := `keychain: "/Users/test/Library/Keychains/login.keychain-db"
class: "genp"
attributes:
    "svce"<blob>="beetle-box.sandbox.sb-1"
    "acct"<blob>="llm/anthropic"
    "icmt"<blob>="{"scope":"spoofed-scope","created_at":"2026-04-01T09:00:00Z","updated_at":"2026-04-01T09:30:00Z"}"
keychain: "/Users/test/Library/Keychains/login.keychain-db"
class: "genp"
attributes:
    "svce"<blob>="beetle-box.sandbox.sb-1"
    "acct"<blob>=<NULL>
    "icmt"<blob>=<NULL>
keychain: "/Users/test/Library/Keychains/login.keychain-db"
class: "genp"
attributes:
    "svce"<blob>="beetle-box.sandbox.sb-1"
    "acct"<blob>="bad scope/bad name!"
    "icmt"<blob>=<NULL>
`
	var deleted []string
	runner := &fakeRunner{
		handler: func(_ context.Context, _ string, args []string, _ string) (commandResult, error) {
			if len(args) > 0 && args[0] == "dump-keychain" {
				return commandResult{stdout: dumpOutput}, nil
			}
			if len(args) > 0 && args[0] == "delete-generic-password" {
				deleted = append(deleted, strings.Join(args, " "))
			}
			return commandResult{}, nil
		},
	}
	store := NewStore(withOS("darwin"), withRunner(runner))
	ctx := context.Background()

	items, err := store.List(ctx, "sb-1")
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("expected 1 valid item, got %d: %+v", len(items), items)
	}
	wantRef := secrets.SecretRef{SandboxID: "sb-1", Name: "anthropic", Scope: "llm"}
	if items[0].Ref != wantRef {
		t.Fatalf("expected %+v (scope from acct, not icmt), got %+v", wantRef, items[0].Ref)
	}

	if err := store.DeleteBySandbox(ctx, "sb-1"); err != nil {
		t.Fatalf("DeleteBySandbox failed: %v", err)
	}
	if len(deleted) != 1 {
		t.Fatalf("expected 1 valid deletion, got %d: %v", len(deleted), deleted)
	}
}

func TestMidCommandContextCancellationReturnsCtxErr(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	runner := &fakeRunner{
		handler: func(_ context.Context, _ string, _ []string, _ string) (commandResult, error) {
			cancel()
			return commandResult{exitCode: -1}, context.Canceled
		},
	}
	store := NewStore(withOS("darwin"), withRunner(runner))
	ref := secrets.SecretRef{SandboxID: "sb-1", Name: "anthropic"}

	cases := []struct {
		name string
		call func() error
	}{
		{name: "Health", call: func() error { return store.Health(ctx, false) }},
		{name: "Set", call: func() error { return store.Set(ctx, ref, domain.NewSecret("sk-test")) }},
		{name: "Get", call: func() error { _, err := store.Get(ctx, ref); return err }},
		{name: "Delete", call: func() error { return store.Delete(ctx, ref) }},
		{name: "List", call: func() error { _, err := store.List(ctx, "sb-1"); return err }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel = context.WithCancel(context.Background())
			err := tc.call()
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("expected context.Canceled, got %T: %v", err, err)
			}
		})
	}
}

func TestExecRunnerCapturesExitAndMissingBinary(t *testing.T) {
	runner := execRunner{}
	ctx := context.Background()

	res, err := runner.run(ctx, "sh", []string{"-c", "cat"}, "hello")
	if err != nil || res.exitCode != 0 || res.stdout != "hello" {
		t.Fatalf("unexpected sh cat result: res=%+v err=%v", res, err)
	}

	res, err = runner.run(ctx, "sh", []string{"-c", "exit 44"}, "")
	if err != nil || res.exitCode != 44 {
		t.Fatalf("expected exitCode 44 with nil err, got res=%+v err=%v", res, err)
	}

	_, err = runner.run(ctx, "/nonexistent/binary/beetle-test", nil, "")
	if err == nil {
		t.Fatal("expected error for missing binary")
	}
}

func assertAppError(t *testing.T, err error, wantCode string, wantExit int) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected *domain.AppError(%s), got nil", wantCode)
	}
	var appErr *domain.AppError
	if !errors.As(err, &appErr) {
		t.Fatalf("expected *domain.AppError(%s), got %T: %v", wantCode, err, err)
	}
	if appErr.Code != wantCode {
		t.Fatalf("expected Code %q, got %q (err=%v)", wantCode, appErr.Code, err)
	}
	if appErr.ExitCode != wantExit {
		t.Fatalf("expected ExitCode %d, got %d (err=%v)", wantExit, appErr.ExitCode, err)
	}
}
