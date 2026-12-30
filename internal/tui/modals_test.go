package tui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
	teatest "github.com/charmbracelet/x/exp/teatest/v2"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/app/apptest"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

func TestConfirmModalRequiresExplicitYes(t *testing.T) {
	harness := apptest.NewHarness(t)
	for _, test := range []struct {
		name string
		key  tea.KeyPressMsg
		want bool
	}{
		{"enter", tea.KeyPressMsg{Code: tea.KeyEnter}, false},
		{"escape", tea.KeyPressMsg{Code: tea.KeyEscape}, false},
		{"ctrl+d", tea.KeyPressMsg{Code: 'd', Mod: tea.ModCtrl}, false},
		{"no", tea.KeyPressMsg{Code: 'n', Text: "n"}, false},
		{"yes", tea.KeyPressMsg{Code: 'y', Text: "y"}, true},
		{"uppercase", tea.KeyPressMsg{Code: 'Y', Text: "Y"}, false},
		{"quit key", tea.KeyPressMsg{Code: 'q', Text: "q"}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			dashboard := newModel(t.Context(), harness.Services)
			dashboard.openModal(confirmModal{prompt: "Remove sandbox?", confirm: func() tea.Msg {
				return statusMessage("Confirmed")
			}})
			_, command := dashboard.Update(test.key)
			if (command != nil) != test.want {
				t.Fatalf("confirmation command present = %v, want %v", command != nil, test.want)
			}
			if test.want && command() != statusMessage("Confirmed") {
				t.Fatal("yes did not call the confirmation action")
			}
			if test.name != "uppercase" && test.name != "quit key" && dashboard.topModal() != nil {
				t.Fatal("modal did not close")
			}
		})
	}
}

func TestPathModalConfirmsNonblankPathAndCancels(t *testing.T) {
	harness := apptest.NewHarness(t)
	dashboard := newModel(t.Context(), harness.Services)
	program := teatest.NewTestModel(t, dashboard, teatest.WithInitialTermSize(110, 30),
		teatest.WithProgramOptions(tea.WithColorProfile(colorprofile.ASCII)))
	t.Cleanup(func() { _ = program.Quit() })
	openPath := newPathInputModal("Destination path", func(path string) tea.Msg {
		return statusMessage("Confirmed " + path)
	})
	program.Send(openPath)
	waitForText(t, program, "│Destination path")
	program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	waitForText(t, program, "Enter a nonblank path")
	program.Type("quit 2")
	program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	waitForText(t, program, "Confirmed quit 2")

	program.Send(newPathInputModal("Another path", func(path string) tea.Msg {
		return statusMessage("Unexpected " + path)
	}))
	waitForText(t, program, "Another path")
	program.Type("ignored")
	program.Send(tea.KeyPressMsg{Code: 'd', Mod: tea.ModCtrl})
	confirmDashboardQuit(program)
	final := program.FinalModel(t, teatest.WithFinalTimeout(3*time.Second)).(*model)
	if latestNotification(final) != "Confirmed quit 2" || final.topModal() != nil {
		t.Fatalf("cancel changed notification or left modal open: %q, %T", latestNotification(final), final.topModal())
	}
}

func TestNewSandboxFormCancelsOnCtrlD(t *testing.T) {
	harness := apptest.NewHarness(t)
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.openModal(&wizard{})
	_, command := dashboard.Update(tea.KeyPressMsg{Code: 'd', Mod: tea.ModCtrl})
	if dashboard.topModal() != nil || command != nil {
		t.Fatal("ctrl+d should close the form without a command")
	}
}

func TestDashboardRefusesQuitWhileCreateIsRunning(t *testing.T) {
	for _, key := range []tea.KeyPressMsg{{Code: 'q', Text: "q"}, {Code: 'c', Mod: tea.ModCtrl}} {
		t.Run(key.String(), func(t *testing.T) {
			dashboard := newModel(t.Context(), apptest.NewHarness(t).Services)
			dialog := &wizard{
				step: createReview, profiles: []app.ProfileSummary{{Name: "offline"}},
				startedAt: time.Now(), onCreated: func(id string) tea.Msg { return statusMessage(id) },
			}
			dashboard.Update(dialog)
			_, command := dashboard.Update(key)
			if command != nil {
				if _, quits := command().(tea.QuitMsg); quits {
					t.Fatal("quit interrupted an in-flight create or rollback")
				}
			}
			if content := dashboard.View().Content; !strings.Contains(content, "create is still running") {
				t.Fatal("quit attempt did not explain why it was refused")
			}
			if content := dashboard.View().Content; !strings.Contains(content, "Quit Beetle Box? Sandboxes keep running.") {
				t.Fatal("quit attempt did not show the quit dialog")
			}
			_, command = dashboard.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
			if command != nil {
				t.Fatal("yes offered to quit before create returned")
			}
			_, command = dashboard.Update(createFinishedMessage{wizard: dialog, id: "created"})
			if command == nil || command() != statusMessage("created") {
				t.Fatal("quit dialog blocked delivery of the create result")
			}
			dashboard.Update(tea.KeyPressMsg{Code: 'n', Text: "n"})
			if dashboard.topModal() != nil {
				t.Fatal("create did not finish and close")
			}
		})
	}
}

func TestTypedConfirmationRequiresExactValue(t *testing.T) {
	harness := apptest.NewHarness(t)
	for _, test := range []struct {
		name        string
		value       string
		key         tea.KeyPressMsg
		wantOpen    bool
		wantConfirm bool
	}{
		{"empty enter", "", tea.KeyPressMsg{Code: tea.KeyEnter}, true, false},
		{"wrong case", "API", tea.KeyPressMsg{Code: tea.KeyEnter}, true, false},
		{"extra space", "api ", tea.KeyPressMsg{Code: tea.KeyEnter}, true, false},
		{"escape", "api", tea.KeyPressMsg{Code: tea.KeyEscape}, false, false},
		{"ctrl+d", "api", tea.KeyPressMsg{Code: 'd', Mod: tea.ModCtrl}, false, false},
		{"exact", "api", tea.KeyPressMsg{Code: tea.KeyEnter}, false, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			dashboard := newModel(t.Context(), harness.Services)
			dashboard.Update(newTypedConfirmModal("Discard 2 changed files?", "api",
				func() tea.Msg { return statusMessage("Confirmed") }))
			dashboard.Update(tea.PasteMsg{Content: test.value})
			if content := dashboard.View().Content; !strings.Contains(content, "Discard 2 changed files?") ||
				!strings.Contains(content, "type api to confirm") {
				t.Fatalf("missing typed confirmation prompt: %q", content)
			}
			_, command := dashboard.Update(test.key)
			if (command != nil) != test.wantConfirm || (dashboard.topModal() != nil) != test.wantOpen {
				t.Fatalf("open = %t, command present = %t; want %t, %t",
					dashboard.topModal() != nil, command != nil, test.wantOpen, test.wantConfirm)
			}
			if test.wantOpen && !strings.Contains(dashboard.View().Content, "✖ type api to confirm") {
				t.Fatal("wrong value did not show a correction prompt")
			}
			if test.wantConfirm && command() != statusMessage("Confirmed") {
				t.Fatal("exact value did not call the confirmation action")
			}
		})
	}
}

func TestNewSandboxDefaultsAndSummaryDoNotCreate(t *testing.T) {
	harness := apptest.NewHarness(t)
	repo, _ := apptest.InitGitRepo(t, map[string]string{"original.txt": "original\n"})
	t.Chdir(repo)

	program, validation := runWizardTest(t, harness)
	waitForText(t, program, "No sandboxes.")
	program.Type("c")
	waitForSandboxText(t, program, "New sandbox", "Repo path: "+repo, "Use this folder ↵")
	program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	waitForText(t, program, "Commit: HEAD")
	program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	waitForSandboxText(t, program, "> [OFFLINE] offline", "[NETWORK] agent-only", "[NETWORK] project-dev")
	finishWizardOptions(t, program, validation)
	waitForSandboxText(t, program, "Source path: "+repo, "Commit: HEAD", "Profile: offline",
		"Network access: none", "No live host writes")

	program.Type("n")
	if final := finishSandboxesTest(t, program); final.topModal() != nil {
		t.Fatal("cancellation did not close the modal")
	}
	if listed, err := harness.Services.Sandbox.List(t.Context()); err != nil || len(listed) != 0 {
		t.Fatalf("created without explicit confirmation: %+v, %v", listed, err)
	}
}

func TestNewSandboxShowsProgressAndSendsShownDefaults(t *testing.T) {
	harness := apptest.NewHarness(t)
	repo, _ := apptest.InitGitRepo(t, map[string]string{"original.txt": "original\n"})
	t.Chdir(repo)

	program, validation := runWizardTest(t, harness)
	waitForText(t, program, "No sandboxes.")
	requests := make(chan app.CreateSandboxRequest, 1)
	release := make(chan struct{})
	open := openCreateWizard(t.Context(), harness.Services.Config, harness.Services.Credentials, harness.Services.Agents, harness.Services.Sandbox.ValidateCreate,
		func(ctx context.Context, request app.CreateSandboxRequest) (app.CreateSandboxResult, error) {
			requests <- request
			select {
			case <-ctx.Done():
				return app.CreateSandboxResult{}, ctx.Err()
			case <-release:
				return app.CreateSandboxResult{Sandbox: app.SandboxView{ID: "test-id"}}, nil
			}
		}, func(id string) tea.Msg { return statusMessage("Created " + id) })
	program.Send(open())
	waitForText(t, program, "Repo path: "+repo)
	program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	waitForText(t, program, "Commit: HEAD")
	program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	waitForText(t, program, "> [OFFLINE] offline")
	finishWizardOptions(t, program, validation)
	waitForSandboxText(t, program, "Source path: "+repo, "Commit: HEAD")
	program.Type("y")
	waitForSandboxText(t, program, "Creating sandbox…", "(0s elapsed)", "First image pull can take a while.")
	program.Send(tea.KeyPressMsg{Code: tea.KeyEscape})
	teatest.WaitFor(t, program.Output(), func(output []byte) bool {
		return strings.Contains(string(output), "Creating sandbox… (1") &&
			strings.ContainsAny(string(output), "⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏")
	}, teatest.WithDuration(3*time.Second))
	select {
	case request := <-requests:
		if request.RepoPath != repo || request.Commit != "HEAD" || request.Profile != "offline" {
			t.Fatalf("wrong create defaults: %+v", request)
		}
	default:
		t.Fatal("create did not start")
	}
	close(release)
	waitForText(t, program, "Created test-id")
	if final := finishSandboxesTest(t, program); final.topModal() != nil {
		t.Fatal("progress remained open after create")
	}
}

func TestNewSandboxLongCreateErrorKeepsNextStepVisible(t *testing.T) {
	dashboard := newModel(t.Context(), apptest.NewHarness(t).Services)
	dialog := &wizard{step: createReview}
	dashboard.Update(dialog)
	dashboard.Update(tea.WindowSizeMsg{Width: 60, Height: 30})
	dashboard.Update(createFinishedMessage{wizard: dialog, err: &domain.AppError{
		Code: "IMAGE_PULL_FAILED", Message: strings.Repeat("network timeout while pulling image: ", 3) + "request rejected",
		NextStep: "check the registry and retry",
	}})
	content := dashboard.View().Content
	for _, line := range []string{"[ERROR IMAGE_PULL_FAILED]", "request rejected", "retry"} {
		if !strings.Contains(content, line) {
			t.Errorf("missing %q:\n%s", line, content)
		}
	}
	if width := lipgloss.Width(content); width > 60 {
		t.Fatalf("error overflowed the terminal: %d columns", width)
	}
}

func TestNewSandboxInvalidCommitKeepsValueForCorrection(t *testing.T) {
	harness := apptest.NewHarness(t)
	repo, _ := apptest.InitGitRepo(t, map[string]string{"original.txt": "original\n"})
	t.Chdir(repo)
	program := runSandboxesTest(t, harness)
	waitForText(t, program, "No sandboxes.")
	program.Type("c")
	waitForText(t, program, "Repo path:")
	program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	waitForText(t, program, "Commit: HEAD")
	program.Send(tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl})
	program.Send(tea.PasteMsg{Content: "HEAD~1"})
	program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	waitForText(t, program, "failed to resolve commit")
	program.Send(tea.Quit())
	final := program.FinalModel(t, teatest.WithFinalTimeout(3*time.Second)).(*model)
	if view := final.View().Content; !strings.Contains(view, "Step 2/6") || !strings.Contains(view, "Commit: HEAD~1") {
		t.Fatal("validation did not keep the invalid commit for editing")
	}
}

func TestNewSandboxEscapesDefaultPath(t *testing.T) {
	harness := apptest.NewHarness(t)
	directory := filepath.Join(t.TempDir(), "repo\x1b[31m\nnext")
	repo, _ := apptest.InitGitRepo(t, map[string]string{"original.txt": "original\n"})
	if err := os.Rename(repo, directory); err != nil {
		t.Fatal(err)
	}
	t.Chdir(directory)
	program, validation := runWizardTest(t, harness)
	waitForText(t, program, "No sandboxes.")
	program.Type("c")
	waitForText(t, program, `repo\x1b[31m\nnext`)
	program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	waitForText(t, program, "Commit: HEAD")
	program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	waitForText(t, program, "> [OFFLINE] offline")
	finishWizardOptions(t, program, validation)
	program.Send(tea.Quit())
	final := program.FinalModel(t, teatest.WithFinalTimeout(3*time.Second)).(*model)
	if view := final.View().Content; !strings.Contains(view, "Source path:") || !strings.Contains(view, `repo\x1b[31m\nnext`) {
		t.Fatal("review did not escape the source path")
	}
}

func TestNewSandboxNetworkFailureShowsNextStepAndKeepsProfile(t *testing.T) {
	harness := apptest.NewHarness(t)
	repo, _ := apptest.InitGitRepo(t, map[string]string{"original.txt": "original\n"})
	t.Chdir(repo)
	program, validation := runWizardTest(t, harness)
	waitForText(t, program, "No sandboxes.")
	requests := make(chan app.CreateSandboxRequest, 1)
	open := openCreateWizard(t.Context(), harness.Services.Config, harness.Services.Credentials, harness.Services.Agents, harness.Services.Sandbox.ValidateCreate,
		func(_ context.Context, request app.CreateSandboxRequest) (app.CreateSandboxResult, error) {
			requests <- request
			return app.CreateSandboxResult{}, &domain.AppError{
				Code: "PROXY_UNSUPPORTED", Message: "detached egress proxy unavailable", NextStep: "use --profile offline",
			}
		}, func(id string) tea.Msg {
			return statusMessage("Unexpected create: " + id)
		})
	program.Send(open())
	waitForText(t, program, "Repo path:")
	program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	waitForText(t, program, "Commit: HEAD")
	program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	waitForText(t, program, "> [OFFLINE] offline")
	program.Send(tea.KeyPressMsg{Code: tea.KeyDown})
	finishWizardOptions(t, program, validation)
	select {
	case request := <-requests:
		t.Fatalf("called Create before confirmation: %+v", request)
	default:
	}

	program.Type("y")
	waitForSandboxText(t, program, "[ERROR PROXY_UNSUPPORTED] detached egress proxy unavailable", "next: use --profile offline")
	select {
	case request := <-requests:
		if request.RepoPath != repo || request.Commit != "HEAD" || request.Profile != "agent-only" || request.NoInput {
			t.Fatalf("wrong create request: %+v", request)
		}
	default:
		t.Fatal("confirmation did not call Create")
	}
	program.Send(tea.Quit())
	final := program.FinalModel(t, teatest.WithFinalTimeout(3*time.Second)).(*model)
	if final.selectedSandboxID != "" || !strings.Contains(latestNotification(final), "[ERROR PROXY_UNSUPPORTED]") {
		t.Fatalf("failed creation changed the dashboard: selection %q, notification %q", final.selectedSandboxID, latestNotification(final))
	}
	view := final.View().Content
	for _, text := range []string{"Source path: " + repo, "Commit: HEAD", "Profile: agent-only", "Network access: policy-controlled"} {
		if !strings.Contains(view, text) {
			t.Errorf("missing %q after failed creation: %s", text, view)
		}
	}
}

func runWizardTest(t *testing.T, harness *apptest.Harness) (*teatest.TestModel, <-chan createValidatedMessage) {
	t.Helper()
	validation := make(chan createValidatedMessage, len(createOptionKeys))
	program := teatest.NewTestModel(t, newModel(t.Context(), harness.Services), teatest.WithInitialTermSize(180, 30),
		teatest.WithProgramOptions(tea.WithColorProfile(colorprofile.ASCII),
			tea.WithFilter(func(_ tea.Model, message tea.Msg) tea.Msg {
				if result, ok := message.(createValidatedMessage); ok && result.wizard.step == createOptions {
					validation <- result
				}
				return message
			})))
	t.Cleanup(func() { _ = program.Quit() })
	return program, validation
}

func finishWizardOptions(t *testing.T, program *teatest.TestModel, validation <-chan createValidatedMessage) {
	t.Helper()
	program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	waitForText(t, program, "The guest gets a sandbox token, not your key.")
	program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	for _, field := range createOptionKeys {
		program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
		select {
		case result := <-validation:
			if result.err != nil || len(result.problems) > 0 {
				t.Fatalf("unexpected validation for %s: %v, %v", field, result.problems, result.err)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out validating %s", field)
		}
	}
}

func TestBusyAndEditingModalFootersDescribeAvailableKeys(t *testing.T) {
	footer := func(dashboard *model) string {
		content := dashboard.View().Content
		return content[strings.LastIndex(content, "\n")+1:]
	}
	for _, test := range []struct {
		name         string
		open         func(*model)
		wantBody     string
		wantFooter   []string
		forbidFooter []string
	}{
		{
			name: "busy create",
			open: func(dashboard *model) {
				dashboard.openModal(&wizard{step: createReview, startedAt: time.Now()})
			},
			wantBody:     "Creating sandbox…",
			wantFooter:   []string{"creating sandbox — wait for completion"},
			forbidFooter: []string{"cancel", "esc / ctrl+d: cancel"},
		},
		{
			name: "busy settings",
			open: func(dashboard *model) {
				dashboard.openModal(&settingsModal{busy: true, palette: &dashboard.palette})
			},
			wantBody:     "Working…",
			wantFooter:   []string{"saving settings — wait"},
			forbidFooter: []string{"cancel", "g credentials"},
		},
		{
			name: "editing settings",
			open: func(dashboard *model) {
				input := newPromptInput()
				input.SetValue("alpine")
				dashboard.openModal(&settingsModal{
					editing: true, rows: []app.SettingEntry{{Key: "defaults.image", Value: "alpine", Editable: true}},
					palette: &dashboard.palette, input: input,
				})
			},
			wantBody:     "Edit defaults.image",
			wantFooter:   []string{"enter save", "esc / ctrl+d back"},
			forbidFooter: []string{"g credentials", "cancel", "edit / reset setting"},
		},
		{
			name: "busy credentials",
			open: func(dashboard *model) {
				dashboard.openModal(&credentialPanel{busy: true})
			},
			wantBody:     "Working…",
			wantFooter:   []string{"working…"},
			forbidFooter: []string{"cancel"},
		},
		{
			name: "waiting credential prompt",
			open: func(dashboard *model) {
				dashboard.openModal(&credentialPanel{form: &credentialForm{waiting: true}})
			},
			wantBody:     "Waiting for the private terminal prompt…",
			wantFooter:   []string{"waiting for private terminal prompt"},
			forbidFooter: []string{"cancel"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			dashboard := newModel(t.Context(), apptest.NewHarness(t).Services)
			dashboard.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
			test.open(dashboard)
			content := dashboard.View().Content
			if !strings.Contains(flatLayout(content), test.wantBody) {
				t.Fatalf("body missing %q:\n%s", test.wantBody, content)
			}
			bar := footer(dashboard)
			for _, want := range test.wantFooter {
				if !strings.Contains(bar, want) {
					t.Fatalf("footer missing %q: %q", want, bar)
				}
			}
			for _, forbidden := range test.forbidFooter {
				if strings.Contains(bar, forbidden) {
					t.Fatalf("footer advertised unavailability %q: %q", forbidden, bar)
				}
			}
		})
	}
}

func TestDestructiveModalsUseDangerBorder(t *testing.T) {
	const danger = "31m╭" // ANSI red foreground on the top-left border corner
	for _, test := range []struct {
		name       string
		dialog     modal
		wantDanger bool
	}{
		{"destructive confirm", confirmModal{prompt: "Remove sandbox?", destructive: true}, true},
		{"typed confirm", newTypedConfirmModal("Reset sandbox?", "api", nil), true},
		{"narrowing confirm", confirmModal{prompt: "Block host?"}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			rendered := renderModal(test.dialog, dashboardTheme, 80, 20, 0)
			if got := strings.Contains(rendered.content, danger); got != test.wantDanger {
				t.Fatalf("danger border = %t, want %t", got, test.wantDanger)
			}
		})
	}
}
