package tui

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	teatest "github.com/charmbracelet/x/exp/teatest/v2"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/app/apptest"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

func TestDoctorTabShowsChecksAndDiskUsageAndRerunsChecks(t *testing.T) {
	harness := apptest.NewHarness(t)
	repo, _ := apptest.InitGitRepo(t, map[string]string{"README.md": "storage test"})
	sandbox := createDoctorTestSandbox(t, harness, repo, "stopped-box")
	if _, err := harness.Services.Sandbox.Stop(t.Context(), sandbox.ID); err != nil {
		t.Fatal(err)
	}
	program := startDoctorTestProgram(t, harness)
	teatest.WaitFor(t, program.Output(), func(output []byte) bool {
		return strings.Contains(string(output), "[OK] runtime: fake-runtime 0.0.0-test") &&
			strings.Contains(string(output), "Stopped sandboxes: 1")
	}, teatest.WithDuration(3*time.Second))

	harness.SetDoctorError(&domain.AppError{
		Code: "RUNTIME_UNAVAILABLE", Message: "daemon is stopped", NextStep: "start the runtime",
	})
	program.Type("c")
	waitForText(t, program, "next: start the runtime")
	confirmDashboardQuit(program)
	final := program.FinalModel(t, teatest.WithFinalTimeout(3*time.Second)).(*model)
	for _, want := range []string{
		"[FAIL] runtime:", "daemon is stopped", "next: start the runtime",
		"[OK] secrets: keychain accessible",
		"Images: 1.0 MiB", "Containers: 2.0 KiB", "Volumes: 512 B",
		"Total: 1.0 MiB", "Stopped sandboxes: 1", "◐ [WARN] 1 sandbox(es) are stopped",
	} {
		if !strings.Contains(final.View().Content, want) {
			t.Errorf("doctor view missing %q:\n%s", want, final.View().Content)
		}
	}
}

func TestDoctorTabReportsDiskUsageError(t *testing.T) {
	harness := apptest.NewHarness(t)
	harness.SetDiskUsageError(&domain.AppError{
		Code: "TEST_DISK_USAGE", Message: "storage unavailable", NextStep: "check the runtime",
	})
	program := startDoctorTestProgram(t, harness)
	waitForText(t, program, "[ERROR TEST_DISK_USAGE] storage unavailable — next: check the runtime")
	confirmDashboardQuit(program)
	program.WaitFinished(t, teatest.WithFinalTimeout(3*time.Second))
}

func TestDoctorTabDoesNotScheduleAppCallsOnTick(t *testing.T) {
	harness := apptest.NewHarness(t)
	current := newDoctorTab(t.Context(), harness.Services.Doctor, harness.Services.Sandbox)
	if _, command := current.update(tickMessage{}); command != nil {
		t.Fatal("doctor tab scheduled a refresh on tick; checks and disk usage should load on demand")
	}
}

func TestDoctorPruneClearsSharedSandboxSelection(t *testing.T) {
	harness := apptest.NewHarness(t)
	repo, _ := apptest.InitGitRepo(t, map[string]string{"README.md": "prune selection"})
	stopped := createDoctorTestSandbox(t, harness, repo, "stopped-box")
	if _, err := harness.Services.Sandbox.Stop(t.Context(), stopped.ID); err != nil {
		t.Fatal(err)
	}
	dashboard := newModel(t.Context(), harness.Services)
	deliverDashboardCommand(dashboard, dashboard.tabs[0].init())
	if dashboard.selectedSandboxID != stopped.ID {
		t.Fatal("stopped sandbox was not selected before pruning")
	}
	dashboard.activeTab = 3
	_, preview := dashboard.Update(tea.KeyPressMsg{Code: 'p', Text: "p"})
	deliverDashboardCommand(dashboard, preview)
	_, prune := dashboard.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	if prune == nil {
		t.Fatal("prune confirmation did not produce an action")
	}
	result, ok := prune().(doctorPrunedMessage)
	if !ok || len(result.result.Removed) != 1 || result.result.Removed[0] != stopped.ID {
		t.Fatal("prune did not remove the stopped sandbox")
	}
	_, refresh := dashboard.Update(result)
	deliverDashboardCommand(dashboard, refresh)
	if dashboard.selectedSandboxID != "" || dashboard.tabs[0].(*sandboxesTab).selection().ID != "" ||
		dashboard.tabs[1].(*policyTab).sandboxID != "" || dashboard.tabs[2].(*changesTab).sandboxID != "" {
		t.Fatal("dashboard or tab kept the pruned sandbox selected")
	}
}

func TestDoctorTabPrunePreviewsStoppedSandboxesAndRequiresY(t *testing.T) {
	harness := apptest.NewHarness(t)
	repo, _ := apptest.InitGitRepo(t, map[string]string{"README.md": "prune test"})
	running := createDoctorTestSandbox(t, harness, repo, "running-box")
	stopped := createDoctorTestSandbox(t, harness, repo, "stopped-box")
	restarted := createDoctorTestSandbox(t, harness, repo, "restarted-box")
	for _, sandbox := range []app.SandboxView{stopped, restarted} {
		if _, err := harness.Services.Sandbox.Stop(t.Context(), sandbox.ID); err != nil {
			t.Fatal(err)
		}
	}
	program := startDoctorTestProgram(t, harness)
	waitForText(t, program, "Stopped sandboxes: 2")
	preview := func() {
		t.Helper()
		program.Type("p")
		teatest.WaitFor(t, program.Output(), func(output []byte) bool {
			text := string(output)
			return strings.Contains(text, "Reclaims stopped-sandbox state") &&
				strings.Contains(text, stopped.Name) && strings.Contains(text, restarted.Name) &&
				strings.Contains(text, "cancel (default)") &&
				!strings.Contains(text, running.Name) && !strings.Contains(text, running.ID)
		}, teatest.WithDuration(3*time.Second))
	}
	assertPhase := func(sandbox app.SandboxView, phase domain.SandboxPhase) {
		t.Helper()
		view, err := harness.Services.Sandbox.Inspect(t.Context(), sandbox.ID)
		if err != nil || view.Phase != phase {
			t.Fatalf("inspect %s = %s, %v; want %s", sandbox.Name, view.Phase, err, phase)
		}
	}
	cancellations := []tea.KeyPressMsg{{Code: tea.KeyEnter}, {Code: 'n', Text: "n"}, {Code: tea.KeyEscape}}
	for _, key := range cancellations {
		preview()
		program.Send(key)
		waitForText(t, program, "Stopped sandboxes: 2")
		assertPhase(stopped, domain.PhaseStopped)
		assertPhase(restarted, domain.PhaseStopped)
	}

	preview()
	assertPhase(stopped, domain.PhaseStopped)
	if err := harness.Runtime.Start(t.Context(), restarted.ContainerID); err != nil {
		t.Fatal(err)
	}
	program.Type("y")
	waitForText(t, program, "removed "+stopped.ID+"; skipped "+restarted.ID)
	remaining, err := harness.Services.Sandbox.List(t.Context())
	if err != nil || len(remaining) != 2 {
		t.Fatalf("remaining sandboxes = %v, %v; want two", remaining, err)
	}
	assertPhase(running, domain.PhaseRunning)
	assertPhase(restarted, domain.PhaseRunning)
	confirmDashboardQuit(program)
	program.WaitFinished(t, teatest.WithFinalTimeout(3*time.Second))
}

func TestDoctorTabWritesRedactedBundleOnlyAfterPathConfirmation(t *testing.T) {
	harness := apptest.NewHarness(t)
	repo, _ := apptest.InitGitRepo(t, map[string]string{"README.md": "bundle test"})
	sandbox := createDoctorTestSandbox(t, harness, repo, "diagnostics-box")
	const secret = "test-diagnostic-secret-value"
	err := harness.Events.Append(t.Context(), app.ActivityEvent{
		ID: "test-diagnostic-event", SandboxID: sandbox.ID, Timestamp: time.Now().UTC(),
		Kind: "credential.injected", Fields: map[string]any{"credential": domain.NewSecret(secret)},
	})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "support.json")
	program := startDoctorTestProgram(t, harness)
	waitForText(t, program, "Prerequisite checks")
	openInput := func() {
		t.Helper()
		program.Type("g")
		waitForText(t, program, "Redacted diagnostics bundle output path")
	}
	openInput()
	program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	waitForText(t, program, "Enter a nonblank path")
	program.Send(tea.PasteMsg{Content: path})
	program.Send(tea.KeyPressMsg{Code: tea.KeyEscape})
	waitForText(t, program, "Prerequisite checks")
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("canceled bundle path stat = %v; want not found", err)
	}

	openInput()
	program.Send(tea.PasteMsg{Content: path})
	program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	waitForText(t, program, "Support bundle written to")
	payload, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(payload), "[REDACTED]") || strings.Contains(string(payload), secret) {
		t.Fatal("bundle did not redact the event credential")
	}

	openInput()
	program.Send(tea.PasteMsg{Content: path})
	program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	waitForText(t, program, "[ERROR OVERWRITE_REQUIRED]")
	unchanged, err := os.ReadFile(path)
	if err != nil || string(unchanged) != string(payload) {
		t.Fatalf("existing bundle changed after overwrite refusal (read error: %v)", err)
	}
	confirmDashboardQuit(program)
	program.WaitFinished(t, teatest.WithFinalTimeout(3*time.Second))
}

func TestDoctorDelayedPruneDoesNotReplaceBundlePathInput(t *testing.T) {
	harness := apptest.NewHarness(t)
	repo, _ := apptest.InitGitRepo(t, map[string]string{"README.md": "late prune"})
	stopped := createDoctorTestSandbox(t, harness, repo, "stopped-box")
	if _, err := harness.Services.Sandbox.Stop(t.Context(), stopped.ID); err != nil {
		t.Fatal(err)
	}

	dashboard := newModel(t.Context(), harness.Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	dashboard.activeTab = 3
	deliverDashboardCommand(dashboard, dashboard.tabs[3].init())

	_, preview := dashboard.Update(tea.KeyPressMsg{Code: 'p', Text: "p"})
	_, openBundle := dashboard.Update(tea.KeyPressMsg{Code: 'g', Text: "g"})
	deliverDashboardCommand(dashboard, openBundle)
	if _, ok := dashboard.topModal().(pathInputModal); !ok {
		t.Fatalf("bundle prompt = %T; want path input", dashboard.topModal())
	}
	dashboard.Update(tea.KeyPressMsg{Code: 'm', Text: "m"})

	deliverDashboardCommand(dashboard, preview)
	if _, ok := dashboard.topModal().(pathInputModal); !ok {
		t.Fatalf("late prune preview replaced bundle prompt with %T", dashboard.topModal())
	}
	dashboard.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	prompt, ok := dashboard.topModal().(pathInputModal)
	if !ok || prompt.input.Value() != "my" {
		t.Fatalf("bundle path input = %#v; want focused input containing my", dashboard.topModal())
	}

	dashboard.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if dashboard.topModal() != nil {
		t.Fatalf("escape left %T open", dashboard.topModal())
	}
	view, err := harness.Services.Sandbox.Inspect(t.Context(), stopped.ID)
	if err != nil || view.Phase != domain.PhaseStopped {
		t.Fatalf("sandbox = %+v, %v; typing y pruned it", view, err)
	}
}

func TestDoctorStalePrunePromptsNeverReopenAfterCancelOrContextChange(t *testing.T) {
	harness := apptest.NewHarness(t)
	repo, _ := apptest.InitGitRepo(t, map[string]string{"README.md": "stale prune"})
	stopped := createDoctorTestSandbox(t, harness, repo, "stopped-box")
	if _, err := harness.Services.Sandbox.Stop(t.Context(), stopped.ID); err != nil {
		t.Fatal(err)
	}
	newDashboard := func() *model {
		dashboard := newModel(t.Context(), harness.Services)
		dashboard.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
		dashboard.activeTab = 3
		deliverDashboardCommand(dashboard, dashboard.tabs[3].init())
		return dashboard
	}
	assertStillStopped := func(t *testing.T) {
		t.Helper()
		view, err := harness.Services.Sandbox.Inspect(t.Context(), stopped.ID)
		if err != nil || view.Phase != domain.PhaseStopped {
			t.Fatalf("sandbox = %+v, %v; want still stopped", view, err)
		}
	}
	t.Run("cancelled bundle prompt", func(t *testing.T) {
		dashboard := newDashboard()
		_, preview := dashboard.Update(tea.KeyPressMsg{Code: 'p', Text: "p"})
		_, openBundle := dashboard.Update(tea.KeyPressMsg{Code: 'g', Text: "g"})
		deliverDashboardCommand(dashboard, openBundle)
		dashboard.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
		if dashboard.topModal() != nil {
			t.Fatal("escape did not close bundle prompt")
		}
		deliverDashboardCommand(dashboard, preview)
		if dashboard.topModal() != nil {
			t.Fatalf("late prune preview reopened %T after cancel", dashboard.topModal())
		}
		assertStillStopped(t)
	})
	t.Run("switched tab", func(t *testing.T) {
		dashboard := newDashboard()
		_, preview := dashboard.Update(tea.KeyPressMsg{Code: 'p', Text: "p"})
		dashboard.Update(tea.KeyPressMsg{Code: '1', Text: "1"})
		deliverDashboardCommand(dashboard, preview)
		if dashboard.topModal() != nil {
			t.Fatalf("late prune preview opened %T after tab switch", dashboard.topModal())
		}
		assertStillStopped(t)
	})
	t.Run("superseded preview", func(t *testing.T) {
		dashboard := newDashboard()
		_, first := dashboard.Update(tea.KeyPressMsg{Code: 'p', Text: "p"})
		_, second := dashboard.Update(tea.KeyPressMsg{Code: 'p', Text: "p"})
		deliverDashboardCommand(dashboard, first)
		if dashboard.topModal() != nil {
			t.Fatalf("superseded prune preview opened %T", dashboard.topModal())
		}
		deliverDashboardCommand(dashboard, second)
		if _, ok := dashboard.topModal().(confirmModal); !ok {
			t.Fatalf("current prune preview = %T; want confirmation", dashboard.topModal())
		}
		dashboard.Update(tea.KeyPressMsg{Code: 'n', Text: "n"})
		if dashboard.topModal() != nil {
			t.Fatal("cancelling the current preview left a modal open")
		}
		assertStillStopped(t)
	})
	t.Run("pending bundle prompt", func(t *testing.T) {
		dashboard := newDashboard()
		_, pendingBundle := dashboard.Update(tea.KeyPressMsg{Code: 'g', Text: "g"})
		_, preview := dashboard.Update(tea.KeyPressMsg{Code: 'p', Text: "p"})
		deliverDashboardCommand(dashboard, preview)
		if _, ok := dashboard.topModal().(confirmModal); !ok {
			t.Fatalf("prune preview = %T; want confirmation", dashboard.topModal())
		}
		deliverDashboardCommand(dashboard, pendingBundle)
		if _, ok := dashboard.topModal().(confirmModal); !ok {
			t.Fatalf("late bundle prompt replaced confirmation with %T", dashboard.topModal())
		}
		dashboard.Update(tea.KeyPressMsg{Code: 'n', Text: "n"})
		assertStillStopped(t)
	})
}

func TestDoctorPrunePreviewPinsSummaryAndReachesEveryCandidate(t *testing.T) {
	harness := apptest.NewHarness(t)
	repo, _ := apptest.InitGitRepo(t, map[string]string{"README.md": "many pruned sandboxes"})
	stopped := make([]app.SandboxView, 0, 20)
	for index := range 20 {
		sandbox := createDoctorTestSandbox(t, harness, repo, fmt.Sprintf("stopped-%02d", index))
		if _, err := harness.Services.Sandbox.Stop(t.Context(), sandbox.ID); err != nil {
			t.Fatal(err)
		}
		stopped = append(stopped, sandbox)
	}
	running := createDoctorTestSandbox(t, harness, repo, "running-box")

	dashboard := newModel(t.Context(), harness.Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	dashboard.activeTab = 3
	deliverDashboardCommand(dashboard, dashboard.tabs[3].init())
	_, preview := dashboard.Update(tea.KeyPressMsg{Code: 'p', Text: "p"})
	deliverDashboardCommand(dashboard, preview)
	if _, ok := dashboard.topModal().(confirmModal); !ok {
		t.Fatalf("prune preview = %T; want confirmation", dashboard.topModal())
	}

	assertPinned := func(width, height int) string {
		t.Helper()
		content := dashboard.View().Content
		assertDashboardFits(t, content, width, height)
		borders := strings.NewReplacer("│", " ", "╭", " ", "╮", " ", "╰", " ", "╯", " ", "─", " ")
		visible := strings.Join(strings.Fields(borders.Replace(content)), " ")
		for _, want := range []string{
			"Prune 20 stopped sandbox(es)?",
			"Reclaims stopped-sandbox state, including sandbox changes.",
			"Only the sandboxes listed below that are still stopped will be pruned:",
		} {
			if !strings.Contains(visible, want) {
				t.Fatalf("%dx%d prune preview missing pinned %q:\n%s", width, height, want, content)
			}
		}
		for _, want := range []string{"[y] Prune", "[n] cancel (default)"} {
			if !strings.Contains(content, want) {
				t.Fatalf("%dx%d prune preview missing control %q:\n%s", width, height, want, content)
			}
		}
		if strings.Contains(content, running.Name) || strings.Contains(content, running.ID) {
			t.Fatalf("%dx%d prune preview listed running sandbox:\n%s", width, height, content)
		}
		return content
	}
	first := assertPinned(80, 24)
	if dashboard.modalOverflow == 0 {
		t.Fatalf("20 candidates did not overflow at 80x24:\n%s", first)
	}

	dashboard.Update(tea.WindowSizeMsg{Width: 60, Height: 16})
	dashboard.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	if dashboard.modalOffset != 1 {
		t.Fatalf("j did not scroll the prune preview: offset=%d", dashboard.modalOffset)
	}
	dashboard.Update(tea.KeyPressMsg{Code: 'k', Text: "k"})
	if dashboard.modalOffset != 0 {
		t.Fatalf("k did not scroll the prune preview back: offset=%d", dashboard.modalOffset)
	}
	var seen strings.Builder
	for {
		seen.WriteString(assertPinned(60, 16))
		seen.WriteByte('\n')
		if dashboard.modalOffset >= dashboard.modalOverflow {
			break
		}
		before := dashboard.modalOffset
		dashboard.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
		if dashboard.modalOffset <= before {
			t.Fatalf("pgdn did not advance prune preview from offset %d", before)
		}
	}
	for _, sandbox := range stopped {
		if !strings.Contains(seen.String(), sandbox.ID) {
			t.Errorf("candidate %s (%q) was unreachable at 60x16", sandbox.ID, sandbox.Name)
		}
	}

	dashboard.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if dashboard.topModal() != nil {
		t.Fatal("enter did not cancel the prune confirmation")
	}
	for _, sandbox := range stopped {
		view, err := harness.Services.Sandbox.Inspect(t.Context(), sandbox.ID)
		if err != nil || view.Phase != domain.PhaseStopped {
			t.Fatalf("sandbox %s = %+v, %v after enter cancel; want still stopped", sandbox.Name, view, err)
		}
	}
}

func createDoctorTestSandbox(t *testing.T, harness *apptest.Harness, repo, name string) app.SandboxView {
	t.Helper()
	result, err := harness.Services.Sandbox.Create(t.Context(), app.CreateSandboxRequest{
		Name: name, RepoPath: repo, Profile: "offline",
	})
	if err != nil {
		t.Fatal(err)
	}
	return result.Sandbox
}

func startDoctorTestProgram(t *testing.T, harness *apptest.Harness) *teatest.TestModel {
	t.Helper()
	dashboard := newModel(t.Context(), harness.Services)
	program := teatest.NewTestModel(t, dashboard, teatest.WithInitialTermSize(140, 30),
		teatest.WithProgramOptions(tea.WithColorProfile(colorprofile.ASCII)))
	t.Cleanup(func() { _ = program.Quit() })
	program.Type("4")
	return program
}
