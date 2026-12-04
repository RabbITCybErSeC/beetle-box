package tui

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"
	teatest "github.com/charmbracelet/x/exp/teatest/v2"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/app/apptest"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

func TestSandboxesEmptyFirstRun(t *testing.T) {
	harness := apptest.NewHarness(t)
	program := runSandboxesTest(t, harness)
	waitForText(t, program, "No sandboxes. Press n")
	if final := finishSandboxesTest(t, program); final.selectedSandboxID != "" {
		t.Fatalf("empty list selected %q", final.selectedSandboxID)
	}
}

func TestSandboxesNewSandboxRefreshesAndSelectsCreatedSandbox(t *testing.T) {
	harness := apptest.NewHarness(t)
	existing := createDashboardSandbox(t, harness, "existing")
	repo, commit := apptest.InitGitRepo(t, map[string]string{"original.txt": "untouched\n"})
	program := runSandboxesTest(t, harness)
	waitForText(t, program, "> ● [RUN] "+existing.ID)
	program.Type("n")
	waitForText(t, program, "Repo path:")
	program.Send(tea.PasteMsg{Content: repo})
	program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	program.Send(tea.PasteMsg{Content: commit})
	program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	waitForSandboxText(t, program, "Source path: "+repo, "Commit: "+commit)
	program.Type("y")
	waitForText(t, program, "Created sandbox")

	final := finishSandboxesTest(t, program)
	selected := final.tabs[0].(*sandboxesTab).selection()
	if selected.ID == "" || selected.ID == existing.ID || selected.ID != final.selectedSandboxID ||
		selected.SnapshotCommit != commit || selected.Profile != "offline" {
		t.Fatalf("wrong selection after create: %+v; shared ID %q", selected, final.selectedSandboxID)
	}
	if content, err := os.ReadFile(filepath.Join(repo, "original.txt")); err != nil || string(content) != "untouched\n" {
		t.Fatalf("creation changed the host checkout: %q, %v", content, err)
	}
}

func TestSandboxesListSelectionDetailAndLiveRefresh(t *testing.T) {
	harness := apptest.NewHarness(t)
	createDashboardSandbox(t, harness, "first")
	createDashboardSandbox(t, harness, "second")
	listed, err := harness.Services.Sandbox.List(t.Context())
	if err != nil || len(listed) != 2 {
		t.Fatalf("seed list: %+v, %v", listed, err)
	}

	program := runSandboxesTest(t, harness)
	waitForText(t, program, "CPU: 0.0%  Memory: 0 B / 0 B")
	program.Send(tea.KeyPressMsg{Code: 'j', Text: "j"})
	program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	waitForText(t, program, "Workspace: "+listed[1].WorkspacePath)

	if err := harness.Runtime.Stop(t.Context(), listed[1].ContainerID, time.Second); err != nil {
		t.Fatal(err)
	}
	waitForText(t, program, "STOP")
	final := finishSandboxesTest(t, program)
	if final.selectedSandboxID != listed[1].ID {
		t.Fatalf("shared selection = %q; want %q", final.selectedSandboxID, listed[1].ID)
	}
	view := ansi.Strip(final.tabs[0].view(180, 30))
	for index, sandbox := range listed {
		badge := []string{"[RUN]", "[STOP]"}[index]
		row := fmt.Sprintf("%s %s  %s  %s  %s", badge, sandbox.ID, sandbox.Name, sandbox.Profile, sandbox.Revision)
		if !strings.Contains(view, row) {
			t.Errorf("missing row %q in %q", row, view)
		}
	}
	if strings.Contains(view, "CPU:") {
		t.Fatal("showed stats for a stopped selection while another sandbox was running")
	}
}

func TestSandboxesRowsShowAllPhaseBadges(t *testing.T) {
	harness := apptest.NewHarness(t)
	tab := newSandboxesTab(t.Context(), harness.Services.Sandbox, harness.Services.Workspace, harness.Services.Config)
	phases := []struct {
		phase domain.SandboxPhase
		badge string
	}{
		{domain.PhasePreparing, "[PREP]"},
		{domain.PhaseRunning, "[RUN]"},
		{domain.PhaseExited, "[EXIT]"},
		{domain.PhaseStopped, "[STOP]"},
		{domain.PhaseFailed, "[FAIL]"},
		{domain.PhaseUnknown, "[UNKNOWN]"},
	}
	listed := sandboxesListedMessage{request: 1}
	for _, row := range phases {
		listed.sandboxes = append(listed.sandboxes, app.SandboxView{ID: string(row.phase), Phase: row.phase})
	}
	tab, _ = tab.update(listed)
	view := ansi.Strip(tab.view(180, 30))
	for _, row := range phases {
		if !strings.Contains(view, row.badge+" "+string(row.phase)) {
			t.Errorf("missing %s for %s in %q", row.badge, row.phase, view)
		}
	}
}

func TestSandboxesStatsCommandTargetsOnlySelectedRunningSandbox(t *testing.T) {
	harness := apptest.NewHarness(t)
	createDashboardSandbox(t, harness, "first")
	createDashboardSandbox(t, harness, "second")
	current := newSandboxesTab(t.Context(), harness.Services.Sandbox, harness.Services.Workspace, harness.Services.Config)
	listed := current.init()().(sandboxesListedMessage)
	current, command := current.update(listed)
	batch := command().(tea.BatchMsg)
	if len(batch) != 2 {
		t.Fatalf("want one stats command and one selection announcement; got %d commands", len(batch))
	}
	result := batch[1]().(sandboxStatsMessage)
	if result.id != listed.sandboxes[0].ID || result.stats.ContainerID != listed.sandboxes[0].ContainerID {
		t.Fatalf("stats result was for the wrong sandbox: %+v", result)
	}
	result.stats.MemoryBytes = 1536 * 1024
	result.stats.MemoryLimitBytes = 1024 * 1024 * 1024
	current, _ = current.update(result)
	if view := current.view(180, 30); !strings.Contains(view, "Memory: 1.5 MiB / 1.0 GiB") {
		t.Errorf("missing formatted memory stats in %q", view)
	}
	if err := harness.Runtime.Stop(t.Context(), listed.sandboxes[0].ContainerID, time.Second); err != nil {
		t.Fatal(err)
	}
	current, command = current.update(tickMessage{})
	_, refresh := current.update(command())
	if refresh != nil {
		t.Fatal("requested stats despite the selected sandbox being stopped")
	}
}

func TestSandboxesUnknownRowAndStatusWarning(t *testing.T) {
	harness := apptest.NewHarness(t)
	sandbox := createDashboardSandbox(t, harness, "missing")
	if err := harness.Runtime.Remove(t.Context(), sandbox.ContainerID, true); err != nil {
		t.Fatal(err)
	}
	program := runSandboxesTest(t, harness)
	waitForText(t, program, "Warning: container not found in runtime")
	final := finishSandboxesTest(t, program)
	if !strings.Contains(ansi.Strip(final.tabs[0].view(180, 30)), "[UNKNOWN] "+sandbox.ID) {
		t.Fatal("missing unknown phase badge")
	}
	if final.status != "container not found in runtime" {
		t.Fatalf("status = %q; want the app warning", final.status)
	}
}

func TestSandboxesStopAndResumeRefresh(t *testing.T) {
	harness := apptest.NewHarness(t)
	sandbox := createDashboardSandbox(t, harness, "lifecycle")
	program := runSandboxesTest(t, harness)
	waitForText(t, program, "[RUN]")
	program.Type("s")
	waitForText(t, program, "STOP")
	if record, err := harness.State.Get(t.Context(), sandbox.ID); err != nil || record.Phase != "stopped" {
		t.Fatalf("stop did not persist: phase %q, err %v", record.Phase, err)
	}
	program.Type("u")
	waitForText(t, program, "RUN")
	if record, err := harness.State.Get(t.Context(), sandbox.ID); err != nil || record.Phase != "running" {
		t.Fatalf("resume did not persist: phase %q, err %v", record.Phase, err)
	}
	finishSandboxesTest(t, program)
}

func TestSandboxesRemoveWarnsAndRequiresConsent(t *testing.T) {
	for _, step := range []struct {
		name    string
		key     tea.KeyPressMsg
		removed bool
	}{
		{name: "no", key: tea.KeyPressMsg{Code: 'n', Text: "n"}},
		{name: "escape", key: tea.KeyPressMsg{Code: tea.KeyEscape}},
		{name: "default enter", key: tea.KeyPressMsg{Code: tea.KeyEnter}},
		{name: "yes", key: tea.KeyPressMsg{Code: 'y', Text: "y"}, removed: true},
	} {
		t.Run(step.name, func(t *testing.T) {
			harness := apptest.NewHarness(t)
			sandbox := createDashboardSandbox(t, harness, "remove-demo")
			for _, name := range []string{"a.txt", "b.txt", "c.txt"} {
				harness.GuestFile(t, sandbox.ContainerID, name, "added")
			}
			program := runSandboxesTest(t, harness)
			waitForText(t, program, "[RUN]")
			program.Type("d")
			waitForSandboxText(t, program, "remove-demo", "3 changed files are not confirmed as exported",
				"host checkout and existing exports stay untouched")
			if _, err := harness.State.Get(t.Context(), sandbox.ID); err != nil {
				t.Fatalf("removed before confirmation: %v", err)
			}
			program.Send(step.key)
			if step.removed {
				waitForText(t, program, "No sandboxes.")
			}
			final := finishSandboxesTest(t, program)
			listed, err := harness.Services.Sandbox.List(t.Context())
			if err != nil || (len(listed) == 0) != step.removed {
				t.Fatalf("listed = %+v, error = %v; want removed = %t", listed, err, step.removed)
			}
			if step.removed && final.selectedSandboxID != "" {
				t.Fatalf("removed sandbox still selected: %q", final.selectedSandboxID)
			}
			content, err := os.ReadFile(filepath.Join(sandbox.WorkspacePath, "original.txt"))
			if err != nil || string(content) != "original\n" {
				t.Fatalf("host checkout changed: %q, %v", content, err)
			}
		})
	}
}

func TestSandboxesRemoveAfterFailedReviewWarnsOfLoss(t *testing.T) {
	harness := apptest.NewHarness(t)
	sandbox := createDashboardSandbox(t, harness, "stopped")
	if _, err := harness.Services.Sandbox.Stop(t.Context(), sandbox.ID); err != nil {
		t.Fatal(err)
	}
	program := runSandboxesTest(t, harness)
	waitForText(t, program, "[STOP]")
	program.Type("d")
	waitForSandboxText(t, program, "Changed files could not be checked.", "Any unexported work will be lost.",
		"[ERROR GUEST_TAR_FAILED] failed to stream /workspace from guest")
	program.Type("y")
	waitForText(t, program, "No sandboxes.")
	if final := finishSandboxesTest(t, program); !strings.Contains(final.status, "[ERROR GUEST_TAR_FAILED]") {
		t.Fatalf("status did not report review error: %q", final.status)
	}
}

func TestSandboxesShellHandsOffTerminalAndShowsGuestExitCode(t *testing.T) {
	harness := apptest.NewHarness(t)
	sandbox := createDashboardSandbox(t, harness, "shell")
	harness.SetExecExitCode("/bin/sh", 17)
	program := runSandboxesTest(t, harness)
	waitForText(t, program, "[RUN]")
	program.Type("a")
	waitForText(t, program, "Shell exited with status 17")
	final := finishSandboxesTest(t, program)
	if final.status != "Shell exited with status 17" {
		t.Fatalf("status = %q", final.status)
	}
	calls := harness.Runtime.ExecCalls()
	last := calls[len(calls)-1]
	request := last.Request
	if last.ContainerID != sandbox.ContainerID || !slices.Equal(request.Command, []string{"/bin/sh"}) || !request.TTY {
		t.Fatalf("wrong shell invocation: %+v", last)
	}
	if request.Stdin == nil || request.Stdout == nil || request.Stderr != os.Stderr {
		t.Fatalf("wrong shell streams: stdin=%v, stdout=%v, stderr=%v", request.Stdin, request.Stdout, request.Stderr)
	}
	if view, err := harness.Services.Sandbox.Inspect(t.Context(), sandbox.ID); err != nil || view.Phase != "running" {
		t.Fatalf("sandbox after shell exit and dashboard quit: phase %q, err %v", view.Phase, err)
	}
}

func TestSandboxesShellOnStoppedSandboxShowsNextStep(t *testing.T) {
	harness := apptest.NewHarness(t)
	sandbox := createDashboardSandbox(t, harness, "stopped-shell")
	if _, err := harness.Services.Sandbox.Stop(t.Context(), sandbox.ID); err != nil {
		t.Fatal(err)
	}
	before := len(harness.Runtime.ExecCalls())
	program := runSandboxesTest(t, harness)
	waitForText(t, program, "[STOP]")
	program.Type("a")
	waitForSandboxText(t, program, "[ERROR SANDBOX_NOT_RUNNING]", "next: resume or start the sandbox before executing commands")
	finishSandboxesTest(t, program)
	if after := len(harness.Runtime.ExecCalls()); after != before {
		t.Fatalf("runtime exec was called for a stopped sandbox: before %d, after %d", before, after)
	}
}

func waitForSandboxText(t *testing.T, program *teatest.TestModel, fragments ...string) {
	t.Helper()
	teatest.WaitFor(t, program.Output(), func(output []byte) bool {
		for _, text := range fragments {
			if !bytes.Contains(output, []byte(text)) {
				return false
			}
		}
		return true
	}, teatest.WithDuration(3*time.Second))
}

func createDashboardSandbox(t *testing.T, harness *apptest.Harness, name string) app.SandboxView {
	t.Helper()
	repo, commit := apptest.InitGitRepo(t, map[string]string{"original.txt": "original\n"})
	result, err := harness.Services.Sandbox.Create(t.Context(), app.CreateSandboxRequest{
		Name: name, RepoPath: repo, Commit: commit,
	})
	if err != nil {
		t.Fatal(err)
	}
	return result.Sandbox
}

func runSandboxesTest(t *testing.T, harness *apptest.Harness) *teatest.TestModel {
	t.Helper()
	program := teatest.NewTestModel(t, newModel(t.Context(), harness.Services),
		teatest.WithInitialTermSize(180, 30),
		teatest.WithProgramOptions(tea.WithColorProfile(colorprofile.ASCII)))
	t.Cleanup(func() { _ = program.Quit() })
	return program
}

func finishSandboxesTest(t *testing.T, program *teatest.TestModel) *model {
	t.Helper()
	program.Send(tea.KeyPressMsg{Code: 'q', Text: "q"})
	return program.FinalModel(t, teatest.WithFinalTimeout(3*time.Second)).(*model)
}
