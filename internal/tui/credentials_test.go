package tui

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/app/apptest"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

func TestSettingsCredentialsListAndConfirmDelete(t *testing.T) {
	harness := apptest.NewHarness(t)
	storeTestCredential(t, harness, "team-api")
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 110, Height: 36})
	sendWizardInput(dashboard, tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl})
	sendWizardInput(dashboard, policyKey('g'))
	for _, text := range []string{"Credentials", "team-api", "openai", "[GRANTED 0]"} {
		if !strings.Contains(dashboard.View().Content, text) {
			t.Errorf("missing credential metadata %q", text)
		}
	}
	sendWizardInput(dashboard, policyKey('n'))
	if !strings.Contains(dashboard.View().Content, "Name:") {
		t.Fatal("add action did not ask for metadata")
	}
	dashboard.Update(tea.PasteMsg{Content: "new-name"})
	dashboard.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	_, prompt := dashboard.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if prompt == nil {
		t.Fatal("metadata did not lead to private terminal input")
	}
	const dummy = "dummy-private-key"
	dashboard.Update(tea.PasteMsg{Content: dummy})
	if panel := dashboard.topModal().(*credentialPanel); strings.Contains(fmt.Sprintf("%+v", *panel.form), dummy) ||
		strings.Contains(dashboard.View().Content, dummy) {
		t.Fatal("the credential prompt retained raw paste in the dashboard")
	}
	sendWizardInput(dashboard, credentialStoredMessage{owner: dashboard.topModal(), err: errCredentialCanceled})
	sendWizardInput(dashboard, tea.KeyPressMsg{Code: tea.KeyEscape})
	sendWizardInput(dashboard, policyKey('g'))
	sendWizardInput(dashboard, policyKey('d'))
	sendWizardInput(dashboard, tea.KeyPressMsg{Code: tea.KeyEnter})
	if rows, err := harness.Services.Credentials.List(t.Context()); err != nil || len(rows) != 1 {
		t.Fatal("default confirmation must not delete the credential")
	}
	sendWizardInput(dashboard, policyKey('d'))
	sendWizardInput(dashboard, policyKey('y'))
	if rows, err := harness.Services.Credentials.List(t.Context()); err != nil || len(rows) != 0 {
		t.Fatal("explicit confirmation did not delete the credential")
	}
}

func TestCredentialPromptMasksPasteAndReturnsOnlyOutcome(t *testing.T) {
	const fixture = "dummy-private-key"
	var output bytes.Buffer
	harness := apptest.NewHarness(t)
	save := func(value domain.SecretValue) error {
		if !value.Equal(domain.NewSecret(fixture)) {
			t.Fatal("paste did not reach service intact")
		}
		return harness.Services.Credentials.Set(t.Context(), "paste-test", "openai", value)
	}
	if err := storeMaskedCredential(strings.NewReader("\x1b[200~"+fixture+"\x1b[201~\r"), &output, save); err != nil {
		t.Fatal("credential was not stored")
	}
	if strings.Contains(output.String(), fixture) || !strings.Contains(output.String(), "•••") {
		t.Fatal("terminal did not mask the credential")
	}
	for _, input := range []string{"\x1b[200~" + fixture + "\rtrailing\x1b[201~\r", fixture + "\x03"} {
		output.Reset()
		if err := storeMaskedCredential(strings.NewReader(input), &output, func(domain.SecretValue) error {
			t.Fatal("malformed or cancelled paste was saved")
			return nil
		}); err == nil || strings.Contains(output.String(), fixture) || strings.Contains(err.Error(), fixture) {
			t.Fatal("malformed or cancelled paste was not rejected safely")
		}
	}
	if err := storeMaskedCredential(strings.NewReader(fixture+"\r"), &output, func(domain.SecretValue) error {
		return errors.New(fixture)
	}); err == nil || strings.Contains(err.Error(), fixture) {
		t.Fatal("store failure exposed the credential input")
	}
}

func TestCredentialPromptEscapeKeysAndPastedNewlines(t *testing.T) {
	// Every chunk is one read. The long key fills a whole read, ending on the marker ESC.
	longKey := strings.Repeat("k", credentialReadSize-len("\x1b[200~\x1b"))
	for _, test := range []struct {
		name   string
		chunks []string
		saved  string
	}{
		{name: "bare escape cancels without waiting for more keys", chunks: []string{"abc", "\x1b", "def\r"}},
		{name: "arrow key does not swallow ctrl+c", chunks: []string{"\x1b[A\x03"}},
		{name: "application mode arrow does not swallow ctrl+c", chunks: []string{"\x1bOA\x03"}},
		{name: "broken sequence does not swallow ctrl+c", chunks: []string{"\x1b[\x03"}},
		{name: "escape then ctrl+c in one read", chunks: []string{"\x1b\x03"}},
		{name: "arrow split across reads", chunks: []string{"\x1b[", "A", "\x03"}},
		{name: "pasted trailing newline is trimmed", chunks: []string{"\x1b[200~pasted-key\r\n\x1b[201~", "\r"}, saved: "pasted-key"},
		{name: "paste end marker split at a full read", chunks: []string{"\x1b[200~" + longKey + "\x1b", "[201~", "\r"}, saved: longKey},
	} {
		t.Run(test.name, func(t *testing.T) {
			readers := make([]io.Reader, len(test.chunks))
			for index, chunk := range test.chunks {
				readers[index] = strings.NewReader(chunk)
			}
			saved := false
			err := storeMaskedCredential(io.MultiReader(readers...), io.Discard, func(value domain.SecretValue) error {
				saved = value.Equal(domain.NewSecret(test.saved))
				return nil
			})
			if test.saved == "" && !errors.Is(err, errCredentialCanceled) {
				t.Fatalf("got %v; want cancellation", err)
			}
			if test.saved != "" && (err != nil || !saved) {
				t.Fatalf("paste was not saved intact: %v", err)
			}
		})
	}
}

func TestWizardCredentialsExplicitTickAndInlineAdd(t *testing.T) {
	harness := apptest.NewHarness(t)
	storeTestCredential(t, harness, "stored")
	dashboard := newModel(t.Context(), harness.Services)
	sendWizardInput(dashboard, policyKey('c'))
	dialog := dashboard.topModal().(*wizard)
	dialog.step = createProfile
	sendWizardInput(dashboard, tea.KeyPressMsg{Code: tea.KeyEnter})
	for _, text := range []string{"Credentials", "✓ set", "[ ]", "The guest gets a sandbox token, not your key."} {
		if !strings.Contains(dashboard.View().Content, text) {
			t.Errorf("wizard missing %q", text)
		}
	}
	sendWizardInput(dashboard, tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	sendWizardInput(dashboard, policyKey('n'))
	if !strings.Contains(dashboard.View().Content, "Name:") {
		t.Fatal("wizard did not open inline add")
	}
	storeTestCredential(t, harness, "inline")
	sendWizardInput(dashboard, credentialStoredMessage{owner: dialog})
	request, _ := dialog.request()
	if !strings.Contains(dashboard.View().Content, "inline") || !slices.Equal(request.Credentials, []string{"stored"}) {
		t.Fatal("inline add was missing or implicitly granted, or explicit tick was lost")
	}
}

func TestDetailsCredentialActionsRequireExplicitConfirmation(t *testing.T) {
	harness := apptest.NewHarness(t)
	storeTestCredential(t, harness, "stored")
	repo, commit := apptest.InitGitRepo(t, map[string]string{"readme": "fixture"})
	created, err := harness.Services.Sandbox.Create(t.Context(), app.CreateSandboxRequest{
		RepoPath: repo, Commit: commit, Credentials: []string{"stored"},
	})
	if err != nil {
		t.Fatal(err)
	}
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 120, Height: 36})
	sandboxes := dashboard.tabs[0].(*sandboxesTab)
	sandboxes.visible = []app.SandboxView{created.Sandbox}
	if !strings.Contains(sandboxes.viewDetails(70, 32), "gateway (guest cannot read)") {
		t.Fatal("details do not disclose the credential route")
	}
	sendWizardInput(dashboard, policyKey('R'))
	sendWizardInput(dashboard, tea.KeyPressMsg{Code: tea.KeyEnter})
	sendWizardInput(dashboard, tea.KeyPressMsg{Code: tea.KeyEnter})
	assertCredentialGranted(t, harness, created.Sandbox.ID, true)
	sendWizardInput(dashboard, tea.KeyPressMsg{Code: tea.KeyEnter})
	sendWizardInput(dashboard, policyKey('y'))
	assertCredentialGranted(t, harness, created.Sandbox.ID, false)
	sendWizardInput(dashboard, policyKey('g'))
	sendWizardInput(dashboard, tea.KeyPressMsg{Code: tea.KeyEnter})
	sendWizardInput(dashboard, policyKey('y'))
	assertCredentialGranted(t, harness, created.Sandbox.ID, true)
}

func TestCredentialFormRejectsWhitespaceOnlyName(t *testing.T) {
	form := newCredentialForm()
	form.name.SetValue("   ")
	updated, command := form.update(tea.KeyPressMsg{Code: tea.KeyEnter}, t.Context(), nil, nil)
	if updated == nil || updated.chooseProvider {
		t.Fatal("whitespace-only name advanced to the raw secret prompt")
	}
	if command == nil {
		t.Fatal("whitespace-only name produced no hint")
	}
	if notice, ok := command().(statusMessage); !ok || !strings.Contains(string(notice), "credential name") {
		t.Fatalf("whitespace-only guard = %#v; want a name hint", command())
	}
}

func TestCredentialPromptPreservesAppErrorDetails(t *testing.T) {
	const fixture = "dummy-private-key"
	failure := &domain.AppError{
		Code: "KEYCHAIN_LOCKED", Message: "unlock the login keychain",
		NextStep: "run security unlock-keychain", ExitCode: domain.ExitPrerequisiteError,
	}
	err := storeMaskedCredential(strings.NewReader(fixture+"\r"), io.Discard,
		func(domain.SecretValue) error { return failure })
	var appError *domain.AppError
	if !errors.As(err, &appError) {
		t.Fatalf("store error = %v; want the sanitized AppError", err)
	}
	if appError.Code != failure.Code || appError.Message != failure.Message ||
		appError.NextStep != failure.NextStep || appError.ExitCode != failure.ExitCode {
		t.Fatalf("store error = %+v; want the sanitized AppError details preserved", appError)
	}
	if strings.Contains(err.Error(), fixture) {
		t.Fatal("store failure exposed the credential input")
	}
}

func TestCredentialPromptAllowsFixingForbiddenCharacters(t *testing.T) {
	for _, test := range []struct {
		name, input, saved string
	}{
		{name: "removed internal space", input: "ab cd\x7f\x7f\x7f\r", saved: "ab"},
		{name: "removed trailing space", input: "abc \x7f\r", saved: "abc"},
		{name: "kept internal space", input: "ab cd\r"},
	} {
		t.Run(test.name, func(t *testing.T) {
			saved := 0
			err := storeMaskedCredential(strings.NewReader(test.input), io.Discard, func(value domain.SecretValue) error {
				saved++
				if test.saved == "" || !value.Equal(domain.NewSecret(test.saved)) {
					t.Fatalf("saved %d bytes; want %q", len(test.saved), test.saved)
				}
				return nil
			})
			if test.saved == "" {
				if err == nil || saved != 0 {
					t.Fatalf("internal space was saved: err = %v, saves = %d", err, saved)
				}
				return
			}
			if err != nil || saved != 1 {
				t.Fatalf("edited key was not saved: err = %v, saves = %d", err, saved)
			}
		})
	}
}

func TestCredentialPromptRecoversFromOverflowAndInvalidKeys(t *testing.T) {
	full := strings.Repeat("k", 4096)
	for _, test := range []struct {
		name, input, saved string
	}{
		{name: "overflow refuses enter", input: full + "k\r"},
		{name: "overflow backspaces recover", input: full + "k\x7f\r", saved: full},
		{name: "arrow key clears after backspacing everything", input: "abc\x1b[A\x7f\x7f\x7fok\r", saved: "ok"},
		{name: "pasted newline clears after backspacing everything", input: "\x1b[200~ab\rcd\x1b[201~\x7f\x7f\x7f\x7fok\r", saved: "ok"},
	} {
		t.Run(test.name, func(t *testing.T) {
			saved := false
			err := storeMaskedCredential(strings.NewReader(test.input), io.Discard, func(value domain.SecretValue) error {
				saved = value.Equal(domain.NewSecret(test.saved))
				return nil
			})
			if test.saved == "" {
				if err == nil || saved {
					t.Fatalf("invalid key was saved: err = %v, saved = %t", err, saved)
				}
				return
			}
			if err != nil || !saved {
				t.Fatalf("edited key %d bytes was not saved intact: %v, saved = %t", len(test.saved), err, saved)
			}
		})
	}
}

func TestCredentialPanelListsRegisteredProvidersAndRotatesWithMaskedPrompt(t *testing.T) {
	harness := apptest.NewHarness(t)
	const original, rotated = "dummy-original-key", "dummy-rotated-key-123"
	if err := harness.Services.Credentials.Set(t.Context(), "team-api", "openai", domain.NewSecret(original)); err != nil {
		t.Fatal(err)
	}
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 110, Height: 36})
	sendWizardInput(dashboard, tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl})
	sendWizardInput(dashboard, policyKey('g'))
	panel, ok := dashboard.topModal().(*credentialPanel)
	if !ok || len(panel.rows) != 1 || panel.action != "" {
		t.Fatalf("credentials panel did not open for management: %#v", dashboard.topModal())
	}
	if view := dashboard.View().Content; !strings.Contains(view, "r: rotate") {
		t.Fatalf("credentials panel did not advertise rotate:\n%s", view)
	}
	sendWizardInput(dashboard, policyKey('n'))
	if view := dashboard.View().Content; !strings.Contains(view, "Name:") {
		t.Fatalf("add action did not ask for metadata:\n%s", view)
	}
	dashboard.Update(tea.PasteMsg{Content: "gemini-work"})
	dashboard.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	providerView := dashboard.View().Content
	for _, provider := range harness.Services.Credentials.Providers() {
		if !strings.Contains(providerView, provider.ID) {
			t.Fatalf("provider list missing %q:\n%s", provider.ID, providerView)
		}
	}
	sendWizardInput(dashboard, tea.KeyPressMsg{Code: tea.KeyEscape})

	_, command := dashboard.Update(policyKey('r'))
	rotatingView := dashboard.View().Content
	if command == nil || !panel.rotating || !strings.Contains(rotatingView, "Waiting for the private terminal prompt") {
		t.Fatal("r did not start the masked rotation prompt")
	}
	if strings.Contains(rotatingView, "[n] Add") || !strings.Contains(rotatingView, "waiting for private terminal prompt") {
		t.Fatalf("rotating modal left buttons visible or missed waiting footer:\n%s", rotatingView)
	}
	var output bytes.Buffer
	if err := storeMaskedCredential(strings.NewReader(rotated+"\r"), &output, func(value domain.SecretValue) error {
		return harness.Services.Credentials.Rotate(t.Context(), "team-api", value)
	}); err != nil {
		t.Fatal("rotate prompt did not save the credential")
	}
	if strings.Contains(output.String(), rotated) || !strings.Contains(output.String(), "•") {
		t.Fatal("terminal did not mask the rotated credential")
	}
	sendWizardInput(dashboard, credentialStoredMessage{owner: panel, err: nil})
	if panel.rotating || panel.busy {
		t.Fatal("panel did not return to idle after rotation")
	}
	if rows, err := harness.Services.Credentials.List(t.Context()); err != nil || len(rows) != 1 ||
		rows[0].Name != "team-api" || rows[0].Provider != "openai" {
		t.Fatalf("rotation lost credential metadata: %+v, %v", rows, err)
	}
	if strings.Contains(fmt.Sprintf("%+v", *panel), rotated) || strings.Contains(dashboard.View().Content, rotated) {
		t.Fatal("dashboard retained the rotated secret in its model or view")
	}
}

func storeTestCredential(t *testing.T, harness *apptest.Harness, name string) {
	t.Helper()
	if err := harness.Services.Credentials.Set(t.Context(), name, "openai", domain.NewSecret("dummy-private-key")); err != nil {
		t.Fatal(err)
	}
}

func assertCredentialGranted(t *testing.T, harness *apptest.Harness, id string, want bool) {
	t.Helper()
	sandbox, err := harness.Services.Sandbox.Inspect(t.Context(), id)
	if err != nil || slices.Contains(sandbox.Credentials, "stored") != want {
		t.Fatalf("stored credential grant differs from %v", want)
	}
}
