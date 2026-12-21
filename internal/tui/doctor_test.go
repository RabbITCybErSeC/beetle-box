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

func TestDoctorPendingChecksDiskAndBundleBlockRepeatsAndRecover(t *testing.T) {
	harness := apptest.NewHarness(t)
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	dashboard.activeTab = 3
	doctor := dashboard.tabs[3].(*doctorTab)
	footer := func() string {
		content := dashboard.View().Content
		return content[strings.LastIndex(content, "\n")+1:]
	}

	_, initial := dashboard.Update(policyKey('c'))
	if initial == nil || !doctor.checksLoading {
		t.Fatal("c did not mark checks as loading")
	}
	initialView := dashboard.View().Content
	if !strings.Contains(initialView, "Prerequisite checks — checking…") ||
		!strings.Contains(footer(), "checking prerequisites") || strings.Contains(footer(), "c re-run checks") {
		t.Fatalf("checks pending state missing:\n%s", initialView)
	}
	if _, duplicate := dashboard.Update(policyKey('c')); duplicate != nil {
		t.Fatal("repeated c started a second check")
	}
	checksMessage, ok := initial().(doctorChecksMessage)
	if !ok || checksMessage.err != nil {
		t.Fatalf("initial check = %#v; want success", initial())
	}
	dashboard.Update(checksMessage)
	if doctor.checksLoading || !strings.Contains(footer(), "c re-run checks") {
		t.Fatal("completed checks did not clear pending state")
	}

	_, pending := dashboard.Update(policyKey('c'))
	if pending == nil || !strings.Contains(dashboard.View().Content, "Prerequisite checks — refreshing…") {
		t.Fatal("re-run did not identify pending checks")
	}
	_, failure := dashboard.Update(doctorChecksMessage{err: &domain.AppError{Code: "DOCTOR_FAILED", Message: "check failed"}})
	if doctor.checksLoading || !doctor.checksStale {
		t.Fatalf("failed checks left loading=%t stale=%t", doctor.checksLoading, doctor.checksStale)
	}
	if failure == nil {
		t.Fatal("failed checks did not report an error")
	}
	deliverDashboardCommand(dashboard, failure)
	if len(dashboard.notifications.active) == 0 {
		t.Fatal("failed checks did not notify")
	}
	if !strings.Contains(dashboard.View().Content, "Prerequisite checks — stale (last refresh failed)") {
		t.Fatalf("failed checks still looked current:\n%s", dashboard.View().Content)
	}
	if len(doctor.checks) == 0 || !strings.Contains(footer(), "c re-run checks") {
		t.Fatal("failed checks discarded prior results or blocked retry")
	}
	_, retry := dashboard.Update(policyKey('c'))
	if retry == nil {
		t.Fatal("checks retry was blocked")
	}
	retryMessage := retry().(doctorChecksMessage)
	dashboard.Update(retryMessage)
	if doctor.checksStale || doctor.checksLoading || len(dashboard.notifications.active) != 0 ||
		strings.Contains(dashboard.View().Content, "stale (last refresh failed)") {
		t.Fatal("fresh checks did not clear stale state or error")
	}
	foundFailure := false
	for _, entry := range dashboard.notifications.history {
		if strings.Contains(entry.message(), "DOCTOR_FAILED") {
			foundFailure = true
		}
	}
	if !foundFailure {
		t.Fatal("fresh checks discarded the earlier failure from history")
	}

	disk := doctor.refreshDiskUsage()
	if disk == nil || !doctor.diskLoading || !strings.Contains(dashboard.View().Content, "Runtime disk usage (global) — loading…") {
		t.Fatalf("disk refresh did not identify pending work:\n%s", dashboard.View().Content)
	}
	if doctor.refreshDiskUsage() != nil {
		t.Fatal("repeated disk refresh started a duplicate request")
	}
	dashboard.Update(disk())
	dashboard.Update(doctorDiskUsageMessage{err: &domain.AppError{Code: "DISK_FAILED", Message: "disk failed"}})
	if !doctor.diskStale || !strings.Contains(dashboard.View().Content, "Runtime disk usage (global) — stale (last refresh failed)") {
		t.Fatalf("failed disk refresh looked current:\n%s", dashboard.View().Content)
	}
	retryDisk := doctor.refreshDiskUsage()
	if retryDisk == nil {
		t.Fatal("disk refresh retry was blocked")
	}
	dashboard.Update(retryDisk())
	if doctor.diskStale || strings.Contains(dashboard.View().Content, "stale (last refresh failed)") {
		t.Fatal("fresh disk usage did not clear stale state")
	}

	_, bundle := dashboard.Update(policyKey('g'))
	if bundle == nil {
		t.Fatal("g did not open the bundle path prompt")
	}
	prompt := bundle()
	if scoped, ok := prompt.(dialogResult); ok {
		prompt = scoped.message
	}
	if _, ok := prompt.(pathInputModal); !ok {
		t.Fatalf("g prompt = %T; want pathInputModal", prompt)
	}
	_, write := dashboard.Update(doctorBundleRequest{path: "/tmp/bundle.json"})
	if write == nil || !doctor.bundlePending || !strings.Contains(dashboard.View().Content, "Writing diagnostics bundle…") {
		t.Fatalf("bundle write did not identify pending work:\n%s", dashboard.View().Content)
	}
	if strings.Contains(footer(), "  g diagnostics bundle") || !strings.Contains(footer(), "writing diagnostics bundle") {
		t.Fatalf("bundle pending footer is inaccurate: %q", footer())
	}
	_, duplicate := dashboard.Update(policyKey('g'))
	if duplicate == nil || !strings.Contains(string(duplicate().(statusMessage)), "still being written") {
		t.Fatalf("repeated g = %#v; want still-being-written notice", duplicate)
	}
	_, bundleError := dashboard.Update(doctorBundleResult{path: "/tmp/bundle.json", err: &domain.AppError{
		Code: "BUNDLE_FAILED", Message: "bundle failed",
	}})
	if doctor.bundlePending || bundleError == nil {
		t.Fatalf("failed bundle left pending=%t report=%v", doctor.bundlePending, bundleError != nil)
	}
	_, retryBundle := dashboard.Update(doctorBundleRequest{path: "/tmp/bundle.json"})
	if retryBundle == nil || !doctor.bundlePending {
		t.Fatal("bundle failure blocked retry")
	}
	dashboard.Update(doctorBundleResult{path: "/tmp/bundle.json"})
	if doctor.bundlePending || strings.Contains(dashboard.View().Content, "Writing diagnostics bundle") {
		t.Fatal("successful bundle result left pending text")
	}
}

func TestDoctorPrunePendingBlocksRepeatsAndClears(t *testing.T) {
	harness := apptest.NewHarness(t)
	repo, _ := apptest.InitGitRepo(t, map[string]string{"README.md": "prune pending"})
	stopped := createDoctorTestSandbox(t, harness, repo, "stopped-box")
	if _, err := harness.Services.Sandbox.Stop(t.Context(), stopped.ID); err != nil {
		t.Fatal(err)
	}
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	dashboard.activeTab = 3
	doctor := dashboard.tabs[3].(*doctorTab)
	_, preview := dashboard.Update(tea.KeyPressMsg{Code: 'p', Text: "p"})
	deliverDashboardCommand(dashboard, preview)
	if _, ok := dashboard.topModal().(confirmModal); !ok {
		t.Fatalf("preview = %T; want confirmation", dashboard.topModal())
	}
	_, prune := dashboard.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	if prune == nil || !doctor.pruning {
		t.Fatal("confirmation did not mark prune pending")
	}
	if view := dashboard.View().Content; !strings.Contains(view, "Pruning stopped sandboxes…") {
		t.Fatalf("prune pending notice missing:\n%s", view)
	}
	footer := dashboard.View().Content
	footer = footer[strings.LastIndex(footer, "\n")+1:]
	if !strings.Contains(footer, "pruning stopped sandboxes") || strings.Contains(footer, "p prune") {
		t.Fatalf("prune pending footer is inaccurate: %q", footer)
	}
	_, duplicate := dashboard.Update(tea.KeyPressMsg{Code: 'p', Text: "p"})
	if duplicate == nil || !strings.Contains(string(duplicate().(statusMessage)), "Prune is still running") {
		t.Fatalf("repeated p during prune = %#v; want prune-running notice", duplicate)
	}
	result, ok := prune().(doctorPrunedMessage)
	if !ok || result.err != nil || len(result.result.Removed) != 1 {
		t.Fatalf("prune result = %#v; want one removed", prune())
	}
	dashboard.Update(result)
	if doctor.pruning || strings.Contains(dashboard.View().Content, "Pruning stopped sandboxes") {
		t.Fatal("prune completion left pending state")
	}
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

func TestDoctorSummaryLeadsWithFailuresAndNeverClaimsHealthyWithoutEvidence(t *testing.T) {
	harness := apptest.NewHarness(t)
	t.Run("pending", func(t *testing.T) {
		doctor := newTestDoctorTab(t, harness)
		doctor.checksLoading = true
		view := doctor.view(100, 24)
		if !strings.Contains(view, "Prerequisite checks — checking…") || !strings.Contains(view, "No check results yet") {
			t.Fatalf("pending checks state missing:\n%s", view)
		}
		if strings.Contains(view, "All checks passed") || strings.Contains(view, "● [OK]") {
			t.Fatalf("pending checks claimed healthy results:\n%s", view)
		}
	})

	t.Run("verified healthy", func(t *testing.T) {
		doctor := newTestDoctorTab(t, harness)
		doctor.checks = []app.DoctorCheck{
			{Status: "ok", Name: "runtime", Detail: "ready"},
			{Status: "OK", Name: "secrets", Detail: "accessible"},
		}
		view := doctor.view(100, 24)
		if !strings.Contains(view, "All checks passed (2)") || !strings.Contains(view, "● [OK] runtime: ready") {
			t.Fatalf("verified healthy checks were not summarized:\n%s", view)
		}
	})

	t.Run("failed checks lead with next steps", func(t *testing.T) {
		doctor := newTestDoctorTab(t, harness)
		doctor.checks = []app.DoctorCheck{
			{Status: "OK", Name: "runtime", Detail: "healthy"},
			{Status: "WARN", Name: "cache", Detail: "slow", NextStep: "clear the cache"},
			{Status: "FAIL", Name: "secrets", Detail: "locked", NextStep: "unlock the macOS Keychain"},
		}
		view := doctor.view(120, 30)
		for _, want := range []string{"1 failed", "1 warning", "1 passed"} {
			if !strings.Contains(view, want) {
				t.Fatalf("check summary missing %q:\n%s", want, view)
			}
		}
		if strings.Contains(view, "All checks passed") {
			t.Fatalf("failed checks were reported healthy:\n%s", view)
		}
		failAt := strings.Index(view, "✖ [FAIL] secrets")
		warnAt := strings.Index(view, "◐ [WARN] cache")
		okAt := strings.Index(view, "● [OK] runtime")
		if failAt < 0 || warnAt < 0 || okAt < 0 || !(failAt < warnAt && warnAt < okAt) {
			t.Fatalf("checks were not ordered failures first: fail=%d warn=%d ok=%d\n%s", failAt, warnAt, okAt, view)
		}
		summaryLine := ""
		for _, line := range strings.Split(view, "\n") {
			if strings.Contains(line, "1 failed") {
				summaryLine = line
				break
			}
		}
		if !strings.Contains(summaryLine, "unlock the macOS Keychain") || summaryLine > "" && strings.Index(view, summaryLine) > failAt {
			t.Fatalf("failure next step was not in the leading summary: %q\n%s", summaryLine, view)
		}
	})

	t.Run("unknown status is not healthy", func(t *testing.T) {
		doctor := newTestDoctorTab(t, harness)
		doctor.checks = []app.DoctorCheck{{Status: "pending", Name: "storage", Detail: "waiting"}}
		view := doctor.view(100, 24)
		if strings.Contains(view, "All checks passed") || !strings.Contains(view, "1 unknown") {
			t.Fatalf("unknown check status was not distinguished from healthy:\n%s", view)
		}
	})

	t.Run("stale checks keep recovery separate from healthy", func(t *testing.T) {
		doctor := newTestDoctorTab(t, harness)
		doctor.checks = []app.DoctorCheck{{Status: "OK", Name: "runtime", Detail: "ready"}}
		doctor.checksStale = true
		view := doctor.view(100, 24)
		if !strings.Contains(view, "Prerequisite checks — stale (last refresh failed)") ||
			!strings.Contains(view, "re-run checks") || strings.Contains(view, "All checks passed") {
			t.Fatalf("stale passing checks read as current and healthy:\n%s", view)
		}
	})

	t.Run("failed refresh without prior results recovers", func(t *testing.T) {
		doctor := newTestDoctorTab(t, harness)
		_, report := doctor.update(doctorChecksMessage{
			err: &domain.AppError{Code: "DOCTOR_FAILED", Message: "checks unavailable", NextStep: "retry doctor"},
		})
		if report == nil || !doctor.checksStale {
			t.Fatalf("failed check refresh = report %v stale %t; want unknown failure state", report, doctor.checksStale)
		}
		view := doctor.view(100, 24)
		if !strings.Contains(view, "Prerequisite checks — unavailable (last refresh failed)") ||
			!strings.Contains(view, "re-run checks") || strings.Contains(view, "All checks passed") {
			t.Fatalf("empty failed checks state read as healthy or lacked retry:\n%s", view)
		}
		_, retry := doctor.update(policyKey('c'))
		if retry == nil {
			t.Fatal("failed checks did not allow retry")
		}
		doctor.update(retry())
		recovered := doctor.view(100, 24)
		if !strings.Contains(recovered, "All checks passed (2)") || strings.Contains(recovered, "last refresh failed") {
			t.Fatalf("checks retry did not restore verified healthy state:\n%s", recovered)
		}
	})

	t.Run("escapes controls in summary", func(t *testing.T) {
		doctor := newTestDoctorTab(t, harness)
		doctor.checks = []app.DoctorCheck{{
			Status: "FAIL", Name: "bad\x1b[31m", Detail: "detail\x07", NextStep: "fix\x1b[0m now",
		}}
		view := doctor.view(100, 24)
		if strings.ContainsRune(view, '\x1b') || strings.ContainsRune(view, '\x07') {
			t.Fatal("doctor summary leaked terminal controls")
		}
		if !strings.Contains(view, "fix\\x1b[0m now") {
			t.Fatalf("doctor summary lost escaped next step:\n%s", view)
		}
	})
}

func TestDoctorDiskUsageMarksUnavailableGlobalScopeAndStoppedCounts(t *testing.T) {
	harness := apptest.NewHarness(t)
	repo, _ := apptest.InitGitRepo(t, map[string]string{"README.md": "disk test"})
	stopped := createDoctorTestSandbox(t, harness, repo, "stopped-disk")
	if _, err := harness.Services.Sandbox.Stop(t.Context(), stopped.ID); err != nil {
		t.Fatal(err)
	}

	t.Run("pending disk data", func(t *testing.T) {
		doctor := newTestDoctorTab(t, harness)
		command := doctor.refreshDiskUsage()
		if command == nil || !doctor.diskLoading {
			t.Fatal("disk refresh did not start")
		}
		view := doctor.view(100, 24)
		if !strings.Contains(view, "Runtime disk usage (global) — loading…") {
			t.Fatalf("pending disk usage not identified:\n%s", view)
		}
		for _, absent := range []string{"Images:", "Total:", "Stopped sandboxes: 0", "0 B"} {
			if strings.Contains(view, absent) {
				t.Fatalf("pending disk usage fabricated %q:\n%s", absent, view)
			}
		}
	})

	t.Run("failure without prior usage", func(t *testing.T) {
		doctor := newTestDoctorTab(t, harness)
		_, report := doctor.update(doctorDiskUsageMessage{
			err: &domain.AppError{Code: "TEST_DISK_USAGE", Message: "storage unavailable", NextStep: "check the runtime"},
		})
		if report == nil || !doctor.diskStale {
			t.Fatalf("disk failure = report %v stale %t; want unavailable state", report, doctor.diskStale)
		}
		view := doctor.view(100, 24)
		if !strings.Contains(view, "Runtime disk usage (global) — unavailable (last refresh failed)") ||
			!strings.Contains(view, "No disk usage available") || !strings.Contains(view, "ctrl+r: retry") {
			t.Fatalf("unavailable disk usage was not marked separately with retry:\n%s", view)
		}
		for _, absent := range []string{"Total:", "Images:", "Stopped sandboxes: 0"} {
			if strings.Contains(view, absent) {
				t.Fatalf("unavailable disk usage fabricated %q:\n%s", absent, view)
			}
		}
		retry := doctor.refreshDiskUsage()
		if retry == nil {
			t.Fatal("unavailable disk usage did not allow retry")
		}
		doctor.update(retry())
		recovered := doctor.view(100, 24)
		if strings.Contains(recovered, "last refresh failed") ||
			!strings.Contains(recovered, "Total: 1.0 MiB") || !strings.Contains(recovered, "Stopped sandboxes: 1") {
			t.Fatalf("disk usage retry did not restore verified usage:\n%s", recovered)
		}
	})

	t.Run("available usage labels global scope and stopped count", func(t *testing.T) {
		doctor := newTestDoctorTab(t, harness)
		command := doctor.refreshDiskUsage()
		if command == nil {
			t.Fatal("disk refresh did not start")
		}
		doctor.update(command())
		if doctor.diskUsage == nil || doctor.diskStale {
			t.Fatal("disk usage did not load")
		}
		view := doctor.view(120, 30)
		for _, want := range []string{
			"Runtime disk usage (global)", "Images: 1.0 MiB", "Containers: 2.0 KiB", "Volumes: 512 B",
			"Total: 1.0 MiB", "Stopped sandboxes: 1", "not a prune estimate", "beetle prune",
		} {
			if !strings.Contains(view, want) {
				t.Fatalf("global disk summary missing %q:\n%s", want, view)
			}
		}
		if strings.Contains(strings.ToLower(view), "reclaim") {
			t.Fatalf("global runtime totals were presented as reclaim space:\n%s", view)
		}
		_, report := doctor.update(doctorDiskUsageMessage{
			err: &domain.AppError{Code: "DISK_FAILED", Message: "disk failed"},
		})
		if report == nil {
			t.Fatal("stale disk failure was not reported")
		}
		stale := doctor.view(120, 30)
		if !strings.Contains(stale, "Runtime disk usage (global) — stale (last refresh failed)") ||
			!strings.Contains(stale, "Total: 1.0 MiB") || !strings.Contains(stale, "Stopped sandboxes: 1") {
			t.Fatalf("stale disk usage lost prior totals or failure marker:\n%s", stale)
		}
	})

	t.Run("verified zero stopped count", func(t *testing.T) {
		emptyHarness := apptest.NewHarness(t)
		doctor := newTestDoctorTab(t, emptyHarness)
		command := doctor.refreshDiskUsage()
		if command == nil {
			t.Fatal("disk refresh did not start")
		}
		doctor.update(command())
		view := doctor.view(120, 30)
		if !strings.Contains(view, "Stopped sandboxes: 0") || !strings.Contains(view, "Runtime disk usage (global)") {
			t.Fatalf("verified zero stopped count missing:\n%s", view)
		}
		if strings.Contains(view, "sandbox(es) are stopped") || strings.Contains(view, "last refresh failed") {
			t.Fatalf("zero stopped count looked stale or warned:\n%s", view)
		}
	})
}

func newTestDoctorTab(t *testing.T, harness *apptest.Harness) *doctorTab {
	t.Helper()
	doctor := newDoctorTab(t.Context(), harness.Services.Doctor, harness.Services.Sandbox).(*doctorTab)
	palette := newTheme(themeNone)
	doctor.attachTheme(&palette)
	return doctor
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
