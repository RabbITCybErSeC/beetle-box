package tui

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/app/apptest"
)

func TestCreateWizardFiltersFoldersAndValidatesSource(t *testing.T) {
	harness := apptest.NewHarness(t)
	parent := t.TempDir()
	repo, _ := apptest.InitGitRepo(t, map[string]string{"README": "test\n"})
	directory := filepath.Join(parent, "Project API")
	if err := os.Rename(repo, directory); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(parent, "Other"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(parent)
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	sendWizardInput(dashboard, tea.KeyPressMsg{Code: 'c', Text: "c"})
	for _, text := range []string{"Step 1/6", "[GIT] Project API", "..", "Other"} {
		if !strings.Contains(dashboard.View().Content, text) {
			t.Errorf("source picker did not display %q", text)
		}
	}
	sendWizardInput(dashboard, tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	if view := dashboard.View().Content; !strings.Contains(view, "Step 1/6") || !strings.Contains(view, "WORKSPACE_NOT_GIT") {
		t.Fatal("invalid source did not stay on step 1 with the app validation")
	}
	sendWizardInput(dashboard, tea.PasteMsg{Content: "project"})
	if view := dashboard.View().Content; strings.Contains(view, "Other") || !strings.Contains(view, "[GIT] Project API") {
		t.Fatal("typed filter did not reduce the folder list")
	}
	sendWizardInput(dashboard, tea.KeyPressMsg{Code: tea.KeyEnter})
	assertWizardDirectory(t, dashboard, directory)
	sendWizardInput(dashboard, tea.KeyPressMsg{Code: tea.KeyDown})
	sendWizardInput(dashboard, tea.KeyPressMsg{Code: tea.KeyEnter})
	assertWizardDirectory(t, dashboard, parent)
}

func TestCreateWizardUsesSettingsAndSendsReviewedRequest(t *testing.T) {
	harness := apptest.NewHarness(t)
	createDashboardSandbox(t, harness, "already-used")
	parent := t.TempDir()
	repo, _ := apptest.InitGitRepo(t, map[string]string{"README": "test\n"})
	directory := filepath.Join(parent, "Project API")
	if err := os.Rename(repo, directory); err != nil {
		t.Fatal(err)
	}
	t.Chdir(directory)
	for key, value := range map[string]string{"defaults.profile": "agent-only", "defaults.image": "local/default:2"} {
		if err := harness.Services.Config.SetSetting(t.Context(), key, value); err != nil {
			t.Fatal(err)
		}
	}
	var requests []app.CreateSandboxRequest
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	deliverDashboardCommand(dashboard, openCreateWizard(t.Context(), harness.Services.Config, harness.Services.Credentials, harness.Services.Sandbox.ValidateCreate,
		func(_ context.Context, request app.CreateSandboxRequest) (app.CreateSandboxResult, error) {
			requests = append(requests, request)
			return app.CreateSandboxResult{Sandbox: app.SandboxView{ID: "test-id"}}, nil
		}, func(id string) tea.Msg { return successMessage(id) }))
	enter := tea.KeyPressMsg{Code: tea.KeyEnter}
	sendWizardInput(dashboard, enter)
	if !strings.Contains(dashboard.View().Content, "Step 2/6") || !strings.Contains(dashboard.View().Content, "Commit: HEAD") {
		t.Fatal("commit did not default to HEAD")
	}
	sendWizardInput(dashboard, enter)
	if !strings.Contains(dashboard.View().Content, "> [NETWORK] agent-only") {
		t.Fatal("the configured profile was not selected")
	}
	sendWizardInput(dashboard, enter)
	if !strings.Contains(dashboard.View().Content, "Step 4/6 · Credentials") {
		t.Fatal("profile did not lead to the Credentials step")
	}
	sendWizardInput(dashboard, enter)
	for _, text := range []string{"Step 5/6", "Name: project-api", "Image: local/default:2"} {
		if !strings.Contains(dashboard.View().Content, text) {
			t.Errorf("options were missing %q", text)
		}
	}
	replaceField := func(value string) {
		sendWizardInput(dashboard, tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl})
		sendWizardInput(dashboard, tea.PasteMsg{Content: value})
		sendWizardInput(dashboard, enter)
	}
	replaceField("already-used")
	if view := dashboard.View().Content; !strings.Contains(view, "SANDBOX_NAME_COLLISION") || !strings.Contains(view, "> Name: already-used") {
		t.Fatal("name collision did not keep focus on Name with the app validation")
	}
	replaceField("api")
	replaceField("not a valid image")
	if !strings.Contains(dashboard.View().Content, "INVALID_SPEC") || !strings.Contains(dashboard.View().Content, "Step 5/6") {
		t.Fatal("invalid image did not stay on Options with the app validation")
	}
	replaceField("local/dev:1")
	replaceField("many")
	if !strings.Contains(dashboard.View().Content, "Enter a whole number") {
		t.Fatal("unparseable CPU count did not show an inline problem")
	}
	replaceField("2")
	replaceField("2048")
	replaceField("node_modules,dist")
	review := dashboard.View().Content
	for _, text := range []string{"Step 6/6", "Image: local/dev:1", "CPUs: 2", "Memory MB: 2048", "node_modules,dist", "No live host writes", "Create ↵"} {
		if !strings.Contains(review, text) {
			t.Errorf("review was missing %q", text)
		}
	}
	sendWizardInput(dashboard, tea.KeyPressMsg{Code: 'b', Text: "b"})
	sendWizardInput(dashboard, enter)
	if after := dashboard.View().Content; after != review || len(requests) != 0 {
		t.Fatal("back/forward changed the reviewed values or started Create early")
	}
	sendWizardInput(dashboard, enter)
	want := app.CreateSandboxRequest{RepoPath: directory, Commit: "HEAD", Profile: "agent-only", Name: "api", Image: "local/dev:1",
		CPUs: 2, MemoryMB: 2048, ExcludePatterns: []string{"node_modules", "dist"}}
	if len(requests) != 1 || !reflect.DeepEqual(requests[0], want) {
		t.Fatalf("create requests: %#v; want %#v", requests, want)
	}
}

func TestCreateWizardReceivesValidationBehindQuitPrompt(t *testing.T) {
	harness := apptest.NewHarness(t)
	repo, _ := apptest.InitGitRepo(t, map[string]string{"README": "test\n"})
	t.Chdir(repo)
	dashboard := newModel(t.Context(), harness.Services)
	sendWizardInput(dashboard, tea.KeyPressMsg{Code: 'c', Text: "c"})
	_, validate := dashboard.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if validate == nil {
		t.Fatal("source validation did not start")
	}
	dashboard.Update(tea.WindowSizeMsg{Width: 50, Height: 12})
	dashboard.Update(tea.KeyPressMsg{Code: 'q', Text: "q"})
	deliverDashboardCommand(dashboard, validate)
	dashboard.Update(tea.KeyPressMsg{Code: 'n', Text: "n"})
	dashboard.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	if !strings.Contains(dashboard.View().Content, "Commit: HEAD") {
		t.Fatal("the quit dialog swallowed validation for the wizard below it")
	}
}

func TestCreateWizardLeftArrowMovesInsideNonEmptyFilter(t *testing.T) {
	harness := apptest.NewHarness(t)
	parent := t.TempDir()
	repo, _ := apptest.InitGitRepo(t, map[string]string{"README": "test\n"})
	if err := os.Rename(repo, filepath.Join(parent, "Project")); err != nil {
		t.Fatal(err)
	}
	t.Chdir(parent)
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	sendWizardInput(dashboard, tea.KeyPressMsg{Code: 'c', Text: "c"})
	dialog := dashboard.topModal().(*wizard)
	sendWizardInput(dashboard, tea.PasteMsg{Content: "project"})
	before := dialog.folderFilter.Position()
	if before == 0 {
		t.Fatal("filter cursor did not start at the end of the typed text")
	}
	// The cursor move returns a blink command; update directly so the test does not
	// chase an endless blink loop instead of checking the synchronous cursor move.
	dashboard.Update(tea.KeyPressMsg{Code: tea.KeyLeft})
	if got := dialog.folderFilter.Position(); got != before-1 {
		t.Fatalf("left arrow moved the filter cursor from %d to %d; want %d", before, got, before-1)
	}
	assertWizardDirectory(t, dashboard, parent)
}

func TestCreateWizardRecoversFromMissingFolderPath(t *testing.T) {
	harness := apptest.NewHarness(t)
	repo, _ := apptest.InitGitRepo(t, map[string]string{"README": "test\n"})
	t.Chdir(repo)
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	sendWizardInput(dashboard, tea.KeyPressMsg{Code: 'c', Text: "c"})
	dialog := dashboard.topModal().(*wizard)
	sendWizardInput(dashboard, tea.PasteMsg{Content: filepath.Join(t.TempDir(), "missing")})
	sendWizardInput(dashboard, tea.KeyPressMsg{Code: tea.KeyEnter})
	if dialog.folderFilter.Value() != "" {
		t.Fatalf("failed path filter = %q; want it cleared", dialog.folderFilter.Value())
	}
	if dialog.formError == nil {
		t.Fatal("failed path did not surface an error")
	}
	sendWizardInput(dashboard, tea.KeyPressMsg{Code: tea.KeyEnter})
	if view := dashboard.View().Content; !strings.Contains(view, "Step 2/6") {
		t.Fatalf("could not continue with the current folder after a failed filter path:\n%s", view)
	}
}

func sendWizardInput(dashboard *model, message tea.Msg) {
	_, command := dashboard.Update(message)
	if input, ok := message.(tea.KeyPressMsg); ok {
		switch input.String() {
		case "c", "enter", "space", " ", "left", "ctrl+s", "g", "R", "d", "y", "n":
			deliverDashboardCommand(dashboard, command)
		}
	}
	if _, ok := message.(credentialStoredMessage); ok {
		deliverDashboardCommand(dashboard, command)
	}
}

func assertWizardDirectory(t *testing.T, dashboard *model, want string) {
	t.Helper()
	dialog, ok := dashboard.topModal().(*wizard)
	if !ok {
		t.Fatal("source picker did not remain open")
	}
	want, err := filepath.EvalSymlinks(want)
	if err != nil {
		t.Fatal(err)
	}
	got, err := filepath.EvalSymlinks(dialog.directory)
	if err != nil || got != want {
		t.Fatalf("source directory = %q (%v), want %q", got, err, want)
	}
}
