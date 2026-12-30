package tui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/app/apptest"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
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
	deliverDashboardCommand(dashboard, openCreateWizard(t.Context(), harness.Services.Config, harness.Services.Credentials, harness.Services.Agents, harness.Services.Sandbox.ValidateCreate,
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

func startCreateWizardModel(t *testing.T, harness *apptest.Harness, create func(context.Context, app.CreateSandboxRequest) (app.CreateSandboxResult, error)) *model {
	t.Helper()
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	deliverDashboardCommand(dashboard, openCreateWizard(t.Context(), harness.Services.Config, harness.Services.Credentials, harness.Services.Agents, harness.Services.Sandbox.ValidateCreate,
		create, func(id string) tea.Msg { return successMessage("Created " + id) }))
	return dashboard
}

func TestCreateWizardShowsEffectiveDefaultsAndClearedImage(t *testing.T) {
	enter := tea.KeyPressMsg{Code: tea.KeyEnter}
	t.Run("configured defaults accepted", func(t *testing.T) {
		harness := apptest.NewHarness(t)
		repo, _ := apptest.InitGitRepo(t, map[string]string{"README": "test\n"})
		t.Chdir(repo)
		for key, value := range map[string]string{"defaults.profile": "agent-only", "defaults.image": "local/default:2"} {
			if err := harness.Services.Config.SetSetting(t.Context(), key, value); err != nil {
				t.Fatal(err)
			}
		}
		var requests []app.CreateSandboxRequest
		dashboard := startCreateWizardModel(t, harness, func(_ context.Context, request app.CreateSandboxRequest) (app.CreateSandboxResult, error) {
			requests = append(requests, request)
			return app.CreateSandboxResult{Sandbox: app.SandboxView{ID: "defaults"}}, nil
		})
		for range 2 {
			sendWizardInput(dashboard, enter)
		}
		if view := dashboard.View().Content; !strings.Contains(view, "> [NETWORK] agent-only") {
			t.Fatalf("configured default profile was not selected:\n%s", view)
		}
		sendWizardInput(dashboard, enter)
		sendWizardInput(dashboard, enter)
		if view := dashboard.View().Content; !strings.Contains(view, "Image: local/default:2") {
			t.Fatalf("options did not show the configured default image:\n%s", view)
		}
		for range len(createOptionKeys) {
			sendWizardInput(dashboard, enter)
		}
		review := dashboard.View().Content
		for _, want := range []string{"Step 6/6", "Image: local/default:2", "Profile: agent-only", "Network access: policy-controlled", "No live host writes"} {
			if !strings.Contains(review, want) {
				t.Fatalf("review lost effective default %q:\n%s", want, review)
			}
		}
		if len(requests) != 0 {
			t.Fatal("validation submitted create before confirmation")
		}
		sendWizardInput(dashboard, tea.KeyPressMsg{Code: 'y', Text: "y"})
		want := app.CreateSandboxRequest{RepoPath: repo, Commit: "HEAD", Profile: "agent-only", Image: "local/default:2"}
		if len(requests) != 1 || requests[0].RepoPath != want.RepoPath || requests[0].Commit != want.Commit ||
			requests[0].Profile != want.Profile || requests[0].Image != want.Image {
			t.Fatalf("default create request = %#v; want %#v", requests, want)
		}
	})

	t.Run("cleared image shows configured default", func(t *testing.T) {
		harness := apptest.NewHarness(t)
		repo, _ := apptest.InitGitRepo(t, map[string]string{"README": "test\n"})
		t.Chdir(repo)
		for key, value := range map[string]string{"defaults.profile": "agent-only", "defaults.image": "local/default:2"} {
			if err := harness.Services.Config.SetSetting(t.Context(), key, value); err != nil {
				t.Fatal(err)
			}
		}
		var requests []app.CreateSandboxRequest
		dashboard := startCreateWizardModel(t, harness, func(_ context.Context, request app.CreateSandboxRequest) (app.CreateSandboxResult, error) {
			requests = append(requests, request)
			return app.CreateSandboxResult{Sandbox: app.SandboxView{ID: "cleared"}}, nil
		})
		for range 2 {
			sendWizardInput(dashboard, enter)
		}
		sendWizardInput(dashboard, enter)
		sendWizardInput(dashboard, enter)
		sendWizardInput(dashboard, tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl})
		sendWizardInput(dashboard, tea.PasteMsg{Content: "api"})
		sendWizardInput(dashboard, enter)
		sendWizardInput(dashboard, tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl})
		sendWizardInput(dashboard, enter)
		for range 3 {
			sendWizardInput(dashboard, enter)
		}
		review := dashboard.View().Content
		for _, want := range []string{"Step 6/6", "Name: api", "Image: local/default:2", "Profile: agent-only", "Network access: policy-controlled"} {
			if !strings.Contains(review, want) {
				t.Fatalf("review did not show effective value %q:\n%s", want, review)
			}
		}
		if len(requests) != 0 {
			t.Fatal("validation submitted create before confirmation")
		}
		sendWizardInput(dashboard, tea.KeyPressMsg{Code: 'y', Text: "y"})
		want := app.CreateSandboxRequest{RepoPath: repo, Commit: "HEAD", Profile: "agent-only", Name: "api"}
		if len(requests) != 1 || !reflect.DeepEqual(requests[0], want) {
			t.Fatalf("cleared image create request = %#v; want %#v", requests, want)
		}
	})
}

func TestCreateWizardShowsUnavailableConfiguredDefaultProfile(t *testing.T) {
	harness := apptest.NewHarness(t)
	repo, _ := apptest.InitGitRepo(t, map[string]string{"README": "test\n"})
	t.Chdir(repo)
	if err := harness.Services.Config.CopyProfile(t.Context(), "offline", "mine"); err != nil {
		t.Fatal(err)
	}
	if err := harness.Services.Config.SetSetting(t.Context(), "defaults.profile", "mine"); err != nil {
		t.Fatal(err)
	}
	details, err := harness.Services.Config.Profile(t.Context(), "mine")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(details.Path); err != nil {
		t.Fatal(err)
	}
	dashboard := startCreateWizardModel(t, harness, func(context.Context, app.CreateSandboxRequest) (app.CreateSandboxResult, error) {
		return app.CreateSandboxResult{Sandbox: app.SandboxView{ID: "unused"}}, nil
	})
	enter := tea.KeyPressMsg{Code: tea.KeyEnter}
	for range 2 {
		sendWizardInput(dashboard, enter)
	}
	view := dashboard.View().Content
	if !strings.Contains(flatLayout(view), "Configured default profile mine is unavailable; choose a profile.") {
		t.Fatalf("unavailable configured default profile was hidden:\n%s", view)
	}
	dashboard.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	if strings.Contains(flatLayout(dashboard.View().Content), "Configured default profile") {
		t.Fatal("choosing another profile kept the stale default-profile notice")
	}
}

func TestCreateWizardBlocksInvalidProfileChoiceWithRecovery(t *testing.T) {
	harness := apptest.NewHarness(t)
	repo, _ := apptest.InitGitRepo(t, map[string]string{"README": "test\n"})
	t.Chdir(repo)
	profilesDir := filepath.Join(harness.BaseDir, "config", "profiles")
	if err := os.MkdirAll(profilesDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profilesDir, "broken.yaml"), []byte("name: other\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dashboard := startCreateWizardModel(t, harness, func(context.Context, app.CreateSandboxRequest) (app.CreateSandboxResult, error) {
		return app.CreateSandboxResult{Sandbox: app.SandboxView{ID: "unused"}}, nil
	})
	enter := tea.KeyPressMsg{Code: tea.KeyEnter}
	for range 2 {
		sendWizardInput(dashboard, enter)
	}
	view := dashboard.View().Content
	if !strings.Contains(view, "[INVALID] broken") || strings.Contains(view, "[NETWORK] broken") {
		t.Fatalf("invalid profile was not marked as a blocker:\n%s", view)
	}
	for range 3 {
		dashboard.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	}
	selected := dashboard.View().Content
	if !strings.Contains(selected, "> [INVALID] broken") || !strings.Contains(flatLayout(selected), "name must match the filename") {
		t.Fatalf("selected invalid profile did not show its problem:\n%s", selected)
	}
	sendWizardInput(dashboard, enter)
	stayed := dashboard.View().Content
	if !strings.Contains(stayed, "Step 3/6 · Profile") || !strings.Contains(flatLayout(stayed), "Choose another profile or fix it in Profiles.") {
		t.Fatalf("invalid profile did not stay on Profile with recovery:\n%s", stayed)
	}
	dashboard.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	recovered := dashboard.View().Content
	if !strings.Contains(recovered, "> [NETWORK] project-dev") || strings.Contains(flatLayout(recovered), "Choose another profile") {
		t.Fatalf("changing profile did not clear the blocker:\n%s", recovered)
	}
	sendWizardInput(dashboard, enter)
	if view := dashboard.View().Content; !strings.Contains(view, "Step 4/6 · Credentials") {
		t.Fatalf("valid profile did not advance:\n%s", view)
	}
}

func TestCreateWizardRecoversFromMissingNetworkPrerequisite(t *testing.T) {
	harness := apptest.NewHarness(t)
	repo, _ := apptest.InitGitRepo(t, map[string]string{"README": "test\n"})
	t.Chdir(repo)
	var requests []app.CreateSandboxRequest
	dashboard := startCreateWizardModel(t, harness, func(_ context.Context, request app.CreateSandboxRequest) (app.CreateSandboxResult, error) {
		requests = append(requests, request)
		if len(requests) == 1 {
			return app.CreateSandboxResult{}, &domain.AppError{
				Code: "GUEST_BINARY_REQUIRED", Message: "networked profiles need the executable Linux ARM64 guest helper",
				NextStep: "place beetle-guest-linux-arm64 next to beetle or set BEETLE_GUEST_BIN", ExitCode: domain.ExitPrerequisiteError,
			}
		}
		return app.CreateSandboxResult{Sandbox: app.SandboxView{ID: "agent-box-id"}}, nil
	})
	enter := tea.KeyPressMsg{Code: tea.KeyEnter}
	for range 2 {
		sendWizardInput(dashboard, enter)
	}
	dashboard.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	if view := dashboard.View().Content; !strings.Contains(view, "> [NETWORK] agent-only") {
		t.Fatalf("supported network profile was not selectable:\n%s", view)
	}
	sendWizardInput(dashboard, enter)
	sendWizardInput(dashboard, enter)
	replace := func(value string) {
		sendWizardInput(dashboard, tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl})
		sendWizardInput(dashboard, tea.PasteMsg{Content: value})
		sendWizardInput(dashboard, enter)
	}
	replace("agent-box")
	replace("local/dev:1")
	replace("2")
	replace("1024")
	replace("node_modules,dist")
	review := dashboard.View().Content
	if !strings.Contains(review, "Step 6/6") || !strings.Contains(review, "Network access: policy-controlled") ||
		!strings.Contains(review, "Profile: agent-only") {
		t.Fatalf("network profile did not reach review:\n%s", review)
	}
	if len(requests) != 0 {
		t.Fatal("validation submitted create before confirmation")
	}
	sendWizardInput(dashboard, tea.KeyPressMsg{Code: 'y', Text: "y"})
	if len(requests) != 1 {
		t.Fatalf("create requests = %d; want one", len(requests))
	}
	failed := dashboard.View().Content
	failedFlat := flatLayout(failed)
	for _, want := range []string{
		"GUEST_BINARY_REQUIRED", "place beetle-", "guest-linux-arm64 next to beetle or set BEETLE_GUEST_BIN",
		"Source path:", "Commit: HEAD", "Profile: agent-only", "Network access: policy-controlled", "Name: agent-box",
	} {
		if !strings.Contains(failedFlat, want) {
			t.Fatalf("failed network create lost %q:\n%s", want, failed)
		}
	}
	sendWizardInput(dashboard, tea.KeyPressMsg{Code: 'b', Text: "b"})
	if view := dashboard.View().Content; !strings.Contains(view, "Step 3/6 · Profile") || !strings.Contains(view, "> [NETWORK] agent-only") {
		t.Fatalf("back after prerequisite failure did not open Profile:\n%s", view)
	}
	dashboard.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	sendWizardInput(dashboard, enter)
	sendWizardInput(dashboard, enter)
	options := dashboard.View().Content
	for _, want := range []string{"> Name: agent-box", "local/dev:1", "1024", "node_modules,dist"} {
		if !strings.Contains(flatLayout(options), want) {
			t.Fatalf("options lost %q after changing profile:\n%s", want, options)
		}
	}
	for range len(createOptionKeys) {
		sendWizardInput(dashboard, enter)
	}
	offlineReview := dashboard.View().Content
	for _, want := range []string{"Profile: offline", "Network access: none", "Name: agent-box", "Image: local/dev:1", "CPUs: 2", "Memory MB: 1024", "node_modules,dist"} {
		if !strings.Contains(flatLayout(offlineReview), want) {
			t.Fatalf("offline review lost %q:\n%s", want, offlineReview)
		}
	}
	sendWizardInput(dashboard, tea.KeyPressMsg{Code: 'y', Text: "y"})
	want := app.CreateSandboxRequest{
		RepoPath: repo, Commit: "HEAD", Profile: "offline", Name: "agent-box", Image: "local/dev:1",
		CPUs: 2, MemoryMB: 1024, ExcludePatterns: []string{"node_modules", "dist"},
	}
	if len(requests) != 2 || !reflect.DeepEqual(requests[1], want) {
		t.Fatalf("recovered create request = %#v; want %#v", requests, want)
	}
	networkWant := want
	networkWant.Profile = "agent-only"
	networkWant.Name = "agent-box"
	if !reflect.DeepEqual(requests[0], networkWant) {
		t.Fatalf("first create request = %#v; want %#v", requests[0], networkWant)
	}
	if dashboard.topModal() != nil {
		t.Fatal("successful retry did not close the wizard")
	}
}

func TestCreateWizardRetriesAfterImageFailure(t *testing.T) {
	enter := tea.KeyPressMsg{Code: tea.KeyEnter}
	t.Run("same request", func(t *testing.T) {
		harness := apptest.NewHarness(t)
		repo, _ := apptest.InitGitRepo(t, map[string]string{"README": "test\n"})
		t.Chdir(repo)
		var requests []app.CreateSandboxRequest
		dashboard := startCreateWizardModel(t, harness, func(_ context.Context, request app.CreateSandboxRequest) (app.CreateSandboxResult, error) {
			requests = append(requests, request)
			if len(requests) == 1 {
				return app.CreateSandboxResult{}, &domain.AppError{
					Code: "IMAGE_PULL_FAILED", Message: "network timeout while pulling image",
					NextStep: "check the image reference and retry",
				}
			}
			return app.CreateSandboxResult{Sandbox: app.SandboxView{ID: "retried"}}, nil
		})
		for range 2 {
			sendWizardInput(dashboard, enter)
		}
		sendWizardInput(dashboard, enter)
		sendWizardInput(dashboard, enter)
		for range len(createOptionKeys) {
			sendWizardInput(dashboard, enter)
		}
		sendWizardInput(dashboard, tea.KeyPressMsg{Code: 'y', Text: "y"})
		if len(requests) != 1 {
			t.Fatalf("create requests = %d; want failure recorded", len(requests))
		}
		failed := dashboard.View().Content
		for _, want := range []string{"IMAGE_PULL_FAILED", "network timeout while pulling image", "check the image reference and retry", "Step 6/6"} {
			if !strings.Contains(flatLayout(failed), want) {
				t.Fatalf("failed image create lost %q:\n%s", want, failed)
			}
		}
		sendWizardInput(dashboard, tea.KeyPressMsg{Code: 'y', Text: "y"})
		if len(requests) != 2 || !reflect.DeepEqual(requests[0], requests[1]) {
			t.Fatalf("retry requests = %#v; want identical retry", requests)
		}
		if dashboard.topModal() != nil {
			t.Fatal("successful retry did not close the wizard")
		}
	})

	t.Run("edit image and retry", func(t *testing.T) {
		harness := apptest.NewHarness(t)
		repo, _ := apptest.InitGitRepo(t, map[string]string{"README": "test\n"})
		t.Chdir(repo)
		var requests []app.CreateSandboxRequest
		dashboard := startCreateWizardModel(t, harness, func(_ context.Context, request app.CreateSandboxRequest) (app.CreateSandboxResult, error) {
			requests = append(requests, request)
			if len(requests) == 1 {
				return app.CreateSandboxResult{}, &domain.AppError{
					Code: "IMAGE_PULL_FAILED", Message: "network timeout while pulling image",
					NextStep: "check the image reference and retry",
				}
			}
			return app.CreateSandboxResult{Sandbox: app.SandboxView{ID: "edited"}}, nil
		})
		for range 2 {
			sendWizardInput(dashboard, enter)
		}
		sendWizardInput(dashboard, enter)
		sendWizardInput(dashboard, enter)
		sendWizardInput(dashboard, tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl})
		sendWizardInput(dashboard, tea.PasteMsg{Content: "image-box"})
		sendWizardInput(dashboard, enter)
		for range 4 {
			sendWizardInput(dashboard, enter)
		}
		sendWizardInput(dashboard, tea.KeyPressMsg{Code: 'y', Text: "y"})
		if len(requests) != 1 {
			t.Fatalf("create requests = %d; want failure recorded", len(requests))
		}
		sendWizardInput(dashboard, tea.KeyPressMsg{Code: 'b', Text: "b"})
		options := dashboard.View().Content
		if !strings.Contains(options, "Step 5/6 · Options") || !strings.Contains(flatLayout(options), "> Image:") {
			t.Fatalf("back after image failure did not focus Image:\n%s", options)
		}
		sendWizardInput(dashboard, tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl})
		sendWizardInput(dashboard, tea.PasteMsg{Content: "local/good:1"})
		sendWizardInput(dashboard, enter)
		for range 3 {
			sendWizardInput(dashboard, enter)
		}
		review := dashboard.View().Content
		for _, want := range []string{"Step 6/6", "Profile: offline", "Name: image-box", "Image: local/good:1"} {
			if !strings.Contains(flatLayout(review), want) {
				t.Fatalf("edited review lost %q:\n%s", want, review)
			}
		}
		sendWizardInput(dashboard, tea.KeyPressMsg{Code: 'y', Text: "y"})
		if len(requests) != 2 {
			t.Fatalf("create requests = %d; want retry", len(requests))
		}
		if requests[0].Image == "local/good:1" || requests[0].Name != "image-box" ||
			requests[1].Image != "local/good:1" || requests[1].Name != "image-box" {
			t.Fatalf("image retry requests = %#v", requests)
		}
		if dashboard.topModal() != nil {
			t.Fatal("successful retry did not close the wizard")
		}
	})
}

func TestCreateWizardRepeatedConfirmationStartsOneCreate(t *testing.T) {
	harness := apptest.NewHarness(t)
	repo, _ := apptest.InitGitRepo(t, map[string]string{"README": "test\n"})
	t.Chdir(repo)
	created := 0
	dashboard := startCreateWizardModel(t, harness, func(context.Context, app.CreateSandboxRequest) (app.CreateSandboxResult, error) {
		created++
		return app.CreateSandboxResult{Sandbox: app.SandboxView{ID: "once"}}, nil
	})
	enter := tea.KeyPressMsg{Code: tea.KeyEnter}
	for range 2 {
		sendWizardInput(dashboard, enter)
	}
	sendWizardInput(dashboard, enter)
	sendWizardInput(dashboard, enter)
	for range len(createOptionKeys) {
		sendWizardInput(dashboard, enter)
	}
	_, first := dashboard.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	if first == nil {
		t.Fatal("first confirmation did not start create")
	}
	if _, second := dashboard.Update(tea.KeyPressMsg{Code: 'y', Text: "y"}); second != nil {
		t.Fatal("repeated confirmation started another command while create was pending")
	}
	if created != 0 {
		t.Fatal("create ran before its command executed")
	}
	batch, ok := first().(tea.BatchMsg)
	if !ok || len(batch) == 0 {
		t.Fatalf("create command = %T; want batch with create work", first())
	}
	finished, ok := batch[0]().(createFinishedMessage)
	if !ok || finished.err != nil || finished.id != "once" {
		t.Fatalf("create result = %#v; want one successful result", batch[0]())
	}
	dashboard.Update(finished)
	if created != 1 || dashboard.topModal() != nil {
		t.Fatalf("create calls = %d, modal=%T; want one completed create", created, dashboard.topModal())
	}
}

func TestCreateWizardReturnsToProfileWhenValidationReportsMissingProfile(t *testing.T) {
	harness := apptest.NewHarness(t)
	repo, _ := apptest.InitGitRepo(t, map[string]string{"README": "test\n"})
	t.Chdir(repo)
	if err := harness.Services.Config.CopyProfile(t.Context(), "offline", "mine"); err != nil {
		t.Fatal(err)
	}
	if err := harness.Services.Config.SetSetting(t.Context(), "defaults.profile", "mine"); err != nil {
		t.Fatal(err)
	}
	dashboard := startCreateWizardModel(t, harness, func(context.Context, app.CreateSandboxRequest) (app.CreateSandboxResult, error) {
		return app.CreateSandboxResult{Sandbox: app.SandboxView{ID: "unused"}}, nil
	})
	enter := tea.KeyPressMsg{Code: tea.KeyEnter}
	for range 2 {
		sendWizardInput(dashboard, enter)
	}
	if view := dashboard.View().Content; !strings.Contains(view, "> [OFFLINE] mine") {
		t.Fatalf("configured user profile was not selected:\n%s", view)
	}
	details, err := harness.Services.Config.Profile(t.Context(), "mine")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(details.Path); err != nil {
		t.Fatal(err)
	}
	sendWizardInput(dashboard, enter)
	sendWizardInput(dashboard, enter)
	sendWizardInput(dashboard, enter)
	view := dashboard.View().Content
	if !strings.Contains(view, "Step 3/6 · Profile") || !strings.Contains(flatLayout(view), "PROFILE_NOT_FOUND") ||
		!strings.Contains(flatLayout(view), "use beetle profile ls to find an existing profile") {
		t.Fatalf("missing profile validation did not return to Profile with recovery:\n%s", view)
	}
	dashboard.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	recovered := dashboard.View().Content
	if !strings.Contains(recovered, "> [OFFLINE] offline") || strings.Contains(dashboard.topModal().(*wizard).view(), "PROFILE_NOT_FOUND") {
		t.Fatalf("choosing another profile did not clear the stale error:\n%s", recovered)
	}
}

func TestCreateWizardAgentPresetSelectionAndCredentialHints(t *testing.T) {
	harness := apptest.NewHarness(t)
	for name, provider := range map[string]string{"team-claude": "anthropic", "team-openai": "openai"} {
		if err := harness.Services.Credentials.Set(t.Context(), name, provider, domain.NewSecret("dummy-private-key")); err != nil {
			t.Fatal(err)
		}
	}
	repo, _ := apptest.InitGitRepo(t, map[string]string{"README": "test\n"})
	t.Chdir(repo)
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	sendWizardInput(dashboard, tea.KeyPressMsg{Code: 'c', Text: "c"})
	dialog, ok := dashboard.topModal().(*wizard)
	if !ok {
		t.Fatalf("create wizard did not open: %T", dashboard.topModal())
	}
	if len(dialog.agents) != len(harness.Services.Agents.ListAgents()) {
		t.Fatalf("wizard agents = %d; want %d", len(dialog.agents), len(harness.Services.Agents.ListAgents()))
	}
	dialog.step = createProfile
	sendWizardInput(dashboard, tea.KeyPressMsg{Code: tea.KeyEnter})
	view := dashboard.View().Content
	for _, want := range []string{"Agent: (none)", "team-claude", "team-openai"} {
		if !strings.Contains(view, want) {
			t.Fatalf("credentials step missing %q:\n%s", want, view)
		}
	}
	if strings.Contains(view, "[MATCH") {
		t.Fatalf("credentials step highlighted matches before an agent was chosen:\n%s", view)
	}

	sendWizardInput(dashboard, tea.KeyPressMsg{Code: 'a', Text: "a"})
	if !dialog.choosingAgent {
		t.Fatal("a did not open the agent preset chooser")
	}
	chooser := dashboard.View().Content
	for _, want := range []string{"Choose agent preset", "(none)", "[AGENT] claude", "[AGENT] opencode", "esc: cancel"} {
		if !strings.Contains(flatLayout(chooser), want) {
			t.Fatalf("chooser missing %q:\n%s", want, chooser)
		}
	}
	sendWizardInput(dashboard, tea.KeyPressMsg{Code: tea.KeyEscape})
	if dialog.choosingAgent || dialog.selectedAgentID() != "" {
		t.Fatal("escape did not cancel the agent chooser without changing the preset")
	}

	sendWizardInput(dashboard, tea.KeyPressMsg{Code: 'a', Text: "a"})
	sendWizardInput(dashboard, tea.KeyPressMsg{Code: tea.KeyDown})
	sendWizardInput(dashboard, tea.KeyPressMsg{Code: tea.KeyEnter})
	if dialog.selectedAgentID() != "claude" {
		t.Fatalf("selected agent = %q; want claude", dialog.selectedAgentID())
	}
	flat := flatLayout(dashboard.View().Content)
	for _, want := range []string{"Agent: claude", "[ ] ✓ set · team-claude · anthropic · [MATCH claude]"} {
		if !strings.Contains(flat, want) {
			t.Fatalf("credentials step missing %q:\n%s", want, dashboard.View().Content)
		}
	}
	if strings.Contains(flat, "team-openai · openai · [MATCH claude]") {
		t.Fatalf("non-matching credential was highlighted:\n%s", dashboard.View().Content)
	}
	if len(dialog.grants) != 0 {
		t.Fatalf("agent selection auto-granted credentials: %+v", dialog.grants)
	}
	request, _ := dialog.request()
	if request.Agent != "claude" || len(request.Credentials) != 0 {
		t.Fatalf("request after agent selection = %+v; want claude with no implicit grants", request)
	}

	sendWizardInput(dashboard, tea.KeyPressMsg{Code: 'a', Text: "a"})
	for range 4 {
		sendWizardInput(dashboard, tea.KeyPressMsg{Code: tea.KeyDown})
	}
	sendWizardInput(dashboard, tea.KeyPressMsg{Code: tea.KeyEnter})
	if dialog.selectedAgentID() != "opencode" {
		t.Fatalf("selected agent = %q; want opencode", dialog.selectedAgentID())
	}
	flat = flatLayout(dashboard.View().Content)
	if strings.Count(flat, "[MATCH opencode]") != 2 {
		t.Fatalf("opencode did not highlight both matching credentials:\n%s", dashboard.View().Content)
	}
	if len(dialog.grants) != 0 {
		t.Fatal("switching agent preset auto-granted credentials")
	}
	sendWizardInput(dashboard, tea.KeyPressMsg{Code: tea.KeyEnter})
	if options := flatLayout(dashboard.View().Content); !strings.Contains(options, "Agent: opencode") {
		t.Fatalf("options step lost the selected agent preset:\n%s", dashboard.View().Content)
	}
}

func TestCreateWizardSubmitsSelectedAgentPreset(t *testing.T) {
	harness := apptest.NewHarness(t)
	repo, _ := apptest.InitGitRepo(t, map[string]string{"README": "test\n"})
	t.Chdir(repo)
	var requests []app.CreateSandboxRequest
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	deliverDashboardCommand(dashboard, openCreateWizard(t.Context(), harness.Services.Config,
		harness.Services.Credentials, harness.Services.Agents, harness.Services.Sandbox.ValidateCreate,
		func(_ context.Context, request app.CreateSandboxRequest) (app.CreateSandboxResult, error) {
			requests = append(requests, request)
			return app.CreateSandboxResult{Sandbox: app.SandboxView{ID: "agent-created"}}, nil
		}, func(id string) tea.Msg { return successMessage("Created " + id) }))
	enter := tea.KeyPressMsg{Code: tea.KeyEnter}
	sendWizardInput(dashboard, enter)
	sendWizardInput(dashboard, enter)
	if view := dashboard.View().Content; !strings.Contains(view, "Step 3/6") {
		t.Fatalf("wizard did not reach Profile:\n%s", view)
	}
	sendWizardInput(dashboard, enter)
	if view := dashboard.View().Content; !strings.Contains(view, "Step 4/6 · Credentials") {
		t.Fatalf("profile did not lead to Credentials:\n%s", view)
	}
	sendWizardInput(dashboard, tea.KeyPressMsg{Code: 'a', Text: "a"})
	sendWizardInput(dashboard, tea.KeyPressMsg{Code: tea.KeyDown})
	sendWizardInput(dashboard, enter)
	dialog := dashboard.topModal().(*wizard)
	if dialog.selectedAgentID() != "claude" {
		t.Fatalf("selected agent = %q; want claude", dialog.selectedAgentID())
	}
	sendWizardInput(dashboard, enter)
	if view := dashboard.View().Content; !strings.Contains(view, "Step 5/6") {
		t.Fatalf("credentials did not lead to Options:\n%s", view)
	}
	for range len(createOptionKeys) {
		sendWizardInput(dashboard, enter)
	}
	review := dashboard.View().Content
	for _, want := range []string{"Step 6/6", "Agent: claude"} {
		if !strings.Contains(flatLayout(review), want) {
			t.Fatalf("review missing %q:\n%s", want, review)
		}
	}
	if len(requests) != 0 {
		t.Fatal("validation submitted create before confirmation")
	}
	sendWizardInput(dashboard, tea.KeyPressMsg{Code: 'y', Text: "y"})
	if len(requests) != 1 || requests[0].Agent != "claude" || len(requests[0].Credentials) != 0 {
		t.Fatalf("create requests = %#v; want one request with agent claude and no grants", requests)
	}
}

func TestCreateWizardAgentChooserFitsMinimumAndWideLayouts(t *testing.T) {
	harness := apptest.NewHarness(t)
	specs := harness.Services.Agents.ListAgents()
	for _, size := range []struct{ width, height int }{{60, 16}, {120, 30}} {
		t.Run(fmt.Sprintf("%dx%d", size.width, size.height), func(t *testing.T) {
			dashboard := newModel(t.Context(), harness.Services)
			dashboard.Update(tea.ColorProfileMsg{Profile: colorprofile.ASCII})
			dashboard.Update(tea.WindowSizeMsg{Width: size.width, Height: size.height})
			dialog := layoutWizard(createCredentials)
			dialog.agents = specs
			dialog.choosingAgent = true
			dialog.agentPickIndex = 1
			dialog.credentialRows = []app.Credential{{Name: "team-claude", Provider: "anthropic"}}
			dashboard.openModal(dialog)
			content := dashboard.View().Content
			assertDashboardFits(t, content, size.width, size.height)
			if strings.ContainsRune(content, '\x1b') {
				t.Fatal("NO_COLOR agent chooser contained ANSI escapes")
			}
			flat := flatLayout(content)
			for _, want := range []string{"Choose agent preset", "(none)", "[AGENT] claude", "esc: cancel"} {
				if !strings.Contains(flat, want) {
					t.Fatalf("chooser %dx%d missing %q:\n%s", size.width, size.height, want, content)
				}
			}
			for range 5 {
				flat = flatLayout(dashboard.View().Content)
				if strings.Contains(flat, "[AGENT] opencode") {
					break
				}
				dashboard.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
			}
			scrolled := dashboard.View().Content
			assertDashboardFits(t, scrolled, size.width, size.height)
			if !strings.Contains(flatLayout(scrolled), "[AGENT] opencode") {
				t.Fatalf("chooser %dx%d could not scroll to opencode:\n%s", size.width, size.height, scrolled)
			}
			dialog.choosingAgent = false
			dialog.agentIndex = 1
			credentials := dashboard.View().Content
			assertDashboardFits(t, credentials, size.width, size.height)
			if flat := flatLayout(credentials); !strings.Contains(flat, "[MATCH claude]") || !strings.Contains(flat, "Agent: claude") {
				t.Fatalf("credentials step %dx%d lost agent match hint:\n%s", size.width, size.height, credentials)
			}
		})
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
