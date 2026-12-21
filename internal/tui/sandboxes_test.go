package tui

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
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
	waitForText(t, program, "No sandboxes. Press c")
	if final := finishSandboxesTest(t, program); final.selectedSandboxID != "" {
		t.Fatalf("empty list selected %q", final.selectedSandboxID)
	}
}

func TestSandboxesNewSandboxRefreshesAndSelectsCreatedSandbox(t *testing.T) {
	harness := apptest.NewHarness(t)
	existing := createDashboardSandbox(t, harness, "existing")
	repo, commit := apptest.InitGitRepo(t, map[string]string{"original.txt": "untouched\n"})
	t.Chdir(repo)
	program, validation := runWizardTest(t, harness)
	waitForText(t, program, "> ● [RUN] "+existing.Name)
	program.Type("c")
	waitForText(t, program, "Repo path:")
	program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	waitForText(t, program, "Commit: HEAD")
	program.Send(tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl})
	program.Send(tea.PasteMsg{Content: commit})
	program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	waitForText(t, program, "> [OFFLINE] offline")
	finishWizardOptions(t, program, validation)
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

func TestSandboxesListSelectionAndLiveRefresh(t *testing.T) {
	harness := apptest.NewHarness(t)
	createDashboardSandbox(t, harness, "first")
	createDashboardSandbox(t, harness, "second")
	listed, err := harness.Services.Sandbox.List(t.Context())
	if err != nil || len(listed) != 2 {
		t.Fatalf("seed list: %+v, %v", listed, err)
	}

	program := runSandboxesTest(t, harness)
	waitForText(t, program, "CPU: 0.0%")
	program.Send(tea.KeyPressMsg{Code: tea.KeyDown})

	if err := harness.Runtime.Stop(t.Context(), listed[1].ContainerID, time.Second); err != nil {
		t.Fatal(err)
	}
	waitForText(t, program, "STOP")
	final := finishSandboxesTest(t, program)
	if final.selectedSandboxID != listed[1].ID {
		t.Fatalf("shared selection = %q; want %q", final.selectedSandboxID, listed[1].ID)
	}
	if view := ansi.Strip(final.tabs[0].view(180, 30)); !strings.Contains(view, "> ■ [STOP] "+listed[1].Name) {
		t.Fatalf("missing selected stopped card:\n%s", view)
	}
}

func TestSandboxCardsShowAllPhaseBadges(t *testing.T) {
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
	view := ansi.Strip(tab.view(80, 40))
	for _, row := range phases {
		if !strings.Contains(view, row.badge+" "+string(row.phase)) {
			t.Errorf("missing %s for %s in %q", row.badge, row.phase, view)
		}
	}
}

func TestSandboxCardsFitAndNavigateGrid(t *testing.T) {
	harness := apptest.NewHarness(t)
	for _, test := range []struct {
		name  string
		width int
		rows  int
		moves []struct {
			key  rune
			want string
		}
	}{
		{"wide", 120, 6, []struct {
			key  rune
			want string
		}{{tea.KeyRight, "one"}, {tea.KeyDown, "two"}, {'j', "three"}, {'h', "three"}, {tea.KeyDown, "four"},
			{'k', "three"}, {tea.KeyUp, "two"}}},
		{"narrow", 60, 6, []struct {
			key  rune
			want string
		}{{tea.KeyRight, "one"}, {tea.KeyDown, "two"}, {'j', "three"}, {'k', "two"}, {tea.KeyUp, "one"}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			current := newSandboxesTab(t.Context(), harness.Services.Sandbox, harness.Services.Workspace, harness.Services.Config)
			current.update(tea.WindowSizeMsg{Width: test.width, Height: 70})
			width := test.width - dashboardTheme.panel.GetHorizontalFrameSize()
			current.update(sandboxesListedMessage{request: 1, sandboxes: []app.SandboxView{
				{ID: "one", Name: "api", Phase: domain.PhaseRunning, Profile: "offline", Image: "alpine", WorkspacePath: "/checkout/api", Revision: "abc123"},
				{ID: "two", Phase: domain.PhaseStopped, Profile: "offline", Image: "alpine", WorkspacePath: "/very/long/checkout/that/needs/to/be/truncated/from/the/left/web"},
				{ID: "three"}, {ID: "four"}, {ID: "five"},
			}})
			current.update(sandboxStatsMessage{id: "one", stats: app.ResourceStats{CPUPercent: 12.5}})
			view := ansi.Strip(current.view(width, 70))
			for _, text := range []string{"> ● [RUN] api", "■ [STOP] two", "ID: one", "ID: two", "Profile: offline",
				"Image: alpine", "Workspace: /checkout/api", "Workspace: …", "/left/web", "abc123", "CPU: 12.5%", "Memory: 0 B / 0 B"} {
				if !strings.Contains(view, text) {
					t.Errorf("missing %q:\n%s", text, view)
				}
			}
			columns := 1
			if test.width >= sandboxSplitWidth {
				columns = 2 // The details pane repeats the selected sandbox's stats.
			}
			if strings.Contains(view, `""`) || strings.Count(view, "CPU:") != columns || strings.Count(view, "Memory:") != columns {
				t.Fatalf("unexpected empty name or resources:\n%s", view)
			}
			var rows int
			for line := range strings.SplitSeq(view, "\n") {
				if strings.Contains(line, "╭") {
					rows++
				}
			}
			if rows != test.rows || lipgloss.Width(view) > width {
				t.Fatalf("grid has %d rows and width %d; want %d rows within %d columns", rows, lipgloss.Width(view), test.rows, width)
			}
			for _, move := range test.moves {
				current.update(tea.KeyPressMsg{Code: move.key})
				if selected := current.(*sandboxesTab).selection().ID; selected != move.want {
					t.Fatalf("after %v selected %q, want %q", move.key, selected, move.want)
				}
			}
		})
	}
}

func TestSandboxesStatsForEveryRunningSandboxWithoutPileUp(t *testing.T) {
	harness := apptest.NewHarness(t)
	createDashboardSandbox(t, harness, "first")
	createDashboardSandbox(t, harness, "second")
	createDashboardSandbox(t, harness, "third")
	stopped := createDashboardSandbox(t, harness, "stopped")
	if _, err := harness.Services.Sandbox.Stop(t.Context(), stopped.ID); err != nil {
		t.Fatal(err)
	}
	current := newSandboxesTab(t.Context(), harness.Services.Sandbox, harness.Services.Workspace, harness.Services.Config)
	listed := current.init()().(sandboxesListedMessage)
	current, command := current.update(listed)
	_, tick := current.update(tickMessage{})
	if _, refresh := current.update(tick()); refresh != nil {
		t.Fatal("requested more stats before the first requests completed")
	}
	requests := map[string]bool{}
	for _, sample := range command().(tea.BatchMsg) {
		if result, ok := sample().(sandboxStatsMessage); ok {
			if requests[result.id] {
				t.Fatalf("duplicate stats request for %s", result.id)
			}
			requests[result.id] = true
			result.stats.MemoryBytes = 1536 * 1024
			result.stats.MemoryLimitBytes = 1024 * 1024 * 1024
			current.update(result)
		}
	}
	for _, sandbox := range listed.sandboxes {
		if requests[sandbox.ID] != (sandbox.ID != stopped.ID) {
			t.Errorf("wrong stats eligibility for %s: %v", sandbox.Name, requests)
		}
	}
	if view := current.view(80, 30); strings.Count(view, "Memory: 1.5 MiB / 1.0 GiB") != 3 {
		t.Errorf("missing formatted memory stats for each running sandbox:\n%s", view)
	}
	_, tick = current.update(tickMessage{})
	if _, refresh := current.update(tick()); refresh == nil || len(refresh().(tea.BatchMsg)) != 3 {
		t.Fatal("did not refresh all running sandboxes after their requests completed")
	}
}

func TestSandboxesStatsErrorsUseLatestList(t *testing.T) {
	for _, change := range []string{"still running", "stopped", "removed"} {
		t.Run(change, func(t *testing.T) {
			harness := apptest.NewHarness(t)
			sandbox := createDashboardSandbox(t, harness, "api")
			current := newSandboxesTab(t.Context(), harness.Services.Sandbox, harness.Services.Workspace, harness.Services.Config)
			_, command := current.update(current.init()())
			sample := command().(tea.BatchMsg)[1]
			switch change {
			case "stopped":
				if _, err := harness.Services.Sandbox.Stop(t.Context(), sandbox.ID); err != nil {
					t.Fatal(err)
				}
				current.update(current.init()())
			case "removed":
				if err := harness.Services.Sandbox.Remove(t.Context(), app.RemoveSandboxRequest{ID: sandbox.ID, Force: true}); err != nil {
					t.Fatal(err)
				}
				current.update(current.init()())
			}
			if change != "removed" {
				// Fail Stats without changing the last phase delivered by List.
				if err := harness.Runtime.Remove(t.Context(), sandbox.ContainerID, true); err != nil {
					t.Fatal(err)
				}
			}
			result := sample()
			if _, ok := result.(sandboxStatsMessage); !ok {
				t.Fatalf("stats error bypassed the tab: %T", result)
			}
			_, report := current.update(result)
			if (report != nil) != (change == "still running") {
				t.Fatalf("stats error reported = %t after %s", report != nil, change)
			}
			if report != nil {
				if failure, ok := report().(errorMessage); !ok || failure.err == nil {
					t.Fatal("did not surface the app error")
				}
			}
		})
	}
}

func TestSandboxesStatsErrorDoesNotRaceStopRefresh(t *testing.T) {
	harness := apptest.NewHarness(t)
	sandbox := createDashboardSandbox(t, harness, "api")
	current := newSandboxesTab(t.Context(), harness.Services.Sandbox, harness.Services.Workspace, harness.Services.Config)
	current.update(current.init()())
	_, stop := current.update(tea.KeyPressMsg{Code: 's', Text: "s"})
	_, refresh := current.update(stop())
	_, report := current.update(sandboxStatsMessage{id: sandbox.ID, err: &domain.AppError{Code: "RUNTIME_PARSE_ERROR"}})
	if report != nil {
		t.Fatal("reported stale stats error after Stop succeeded but before List returned")
	}
	current.update(refresh())
	if selected := current.(*sandboxesTab).selection(); selected.Phase != domain.PhaseStopped {
		t.Fatalf("stop did not refresh the card: %+v", selected)
	}
}

func TestSandboxesUnknownRowAndStatusWarning(t *testing.T) {
	harness := apptest.NewHarness(t)
	sandbox := createDashboardSandbox(t, harness, "missing")
	if err := harness.Runtime.Remove(t.Context(), sandbox.ContainerID, true); err != nil {
		t.Fatal(err)
	}
	program := runSandboxesTest(t, harness)
	waitForText(t, program, "container not found in runtime")
	final := finishSandboxesTest(t, program)
	if !strings.Contains(ansi.Strip(final.tabs[0].view(180, 30)), "[UNKNOWN] "+sandbox.Name) {
		t.Fatal("missing unknown phase badge")
	}
	if latestNotification(final) != "container not found in runtime" {
		t.Fatalf("notification = %q; want the app warning", latestNotification(final))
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
	program.Type("s")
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
			program.Type("r")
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
	program.Type("r")
	waitForSandboxText(t, program, "Changed files could not be checked.", "Any unexported work will be lost.",
		"[ERROR SANDBOX_NOT_RUNNING]")
	program.Type("y")
	waitForText(t, program, "No sandboxes.")
	if final := finishSandboxesTest(t, program); !strings.Contains(latestNotification(final), "[ERROR SANDBOX_NOT_RUNNING]") {
		t.Fatalf("notification did not report review error: %q", latestNotification(final))
	}
}

func TestSandboxesShellHandsOffTerminalAndShowsGuestExitCode(t *testing.T) {
	harness := apptest.NewHarness(t)
	sandbox := createDashboardSandbox(t, harness, "shell")
	harness.SetExecExitCode("/bin/sh", 17)
	program := runSandboxesTest(t, harness)
	waitForText(t, program, "[RUN]")
	program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	waitForText(t, program, "Shell exited with status 17")
	final := finishSandboxesTest(t, program)
	if latestNotification(final) != "Shell exited with status 17" {
		t.Fatalf("notification = %q", latestNotification(final))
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
	program.Type("x")
	waitForSandboxText(t, program, "[ERROR SANDBOX_NOT_RUNNING]", "next: resume or start the sandbox before executing commands")
	finishSandboxesTest(t, program)
	if after := len(harness.Runtime.ExecCalls()); after != before {
		t.Fatalf("runtime exec was called for a stopped sandbox: before %d, after %d", before, after)
	}
}

func TestSandboxesExternalShellRequiresRunningSandbox(t *testing.T) {
	harness := apptest.NewHarness(t)
	sandbox := createDashboardSandbox(t, harness, "external")
	current := newSandboxesTab(t.Context(), harness.Services.Sandbox, harness.Services.Workspace, harness.Services.Config).(*sandboxesTab)
	current.launchExternal = true
	current.terminalArgv = `["sh"]`
	var started []string
	current.startTerminal = func(path string, args ...string) error {
		started = append([]string{path}, args...)
		return nil
	}
	if message := current.openExternalShell(sandbox.ID)(); message != successMessage("Opened shell in external terminal") {
		t.Fatalf("running sandbox returned %#v", message)
	}
	if len(started) == 0 {
		t.Fatal("running sandbox did not start the external terminal")
	}

	if _, err := harness.Services.Sandbox.Stop(t.Context(), sandbox.ID); err != nil {
		t.Fatal(err)
	}
	started = nil
	message := current.openExternalShell(sandbox.ID)()
	failure, ok := message.(errorMessage)
	if !ok {
		t.Fatalf("stopped sandbox returned %#v; want an error", message)
	}
	var appError *domain.AppError
	if !errors.As(failure.err, &appError) || appError.Code != "SANDBOX_NOT_RUNNING" {
		t.Fatalf("error = %v; want SANDBOX_NOT_RUNNING", failure.err)
	}
	if len(started) != 0 {
		t.Fatal("stopped sandbox still opened an external terminal")
	}
}

func TestSandboxesRemoveUsesIDForUnnamedSandbox(t *testing.T) {
	harness := apptest.NewHarness(t)
	sandbox := createDashboardSandbox(t, harness, "")
	program := runSandboxesTest(t, harness)
	waitForText(t, program, "> ● [RUN] "+sandbox.ID)
	program.Type("r")
	waitForText(t, program, "Remove sandbox "+sandbox.ID+"?")
	program.Send(tea.KeyPressMsg{Code: tea.KeyEscape})
	finishSandboxesTest(t, program)
}

func TestSandboxesResetRequiresExactConsentAndRestoresBaseline(t *testing.T) {
	harness := apptest.NewHarness(t)
	sandbox := createDashboardSandbox(t, harness, "api")
	harness.GuestFile(t, sandbox.ContainerID, "original.txt", "modified")
	harness.GuestFile(t, sandbox.ContainerID, "added.txt", "new")
	program := runSandboxesTest(t, harness)
	waitForText(t, program, "[RUN]")
	program.Type("D")
	waitForSandboxText(t, program, "2 changed files will be discarded", "type api to confirm")
	program.Send(tea.PasteMsg{Content: "API"})
	program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	waitForText(t, program, "✖ type api to confirm")
	changes, err := harness.Services.Workspace.ReviewChanges(t.Context(), sandbox.ID)
	if err != nil || len(changes.Changes) != 2 {
		t.Fatalf("wrong confirmation changed the workspace: %+v, %v", changes, err)
	}
	program.Send(tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl})
	program.Send(tea.PasteMsg{Content: "api"})
	program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	waitForText(t, program, "sandbox "+sandbox.ID)
	if final := finishSandboxesTest(t, program); latestNotification(final) != "Reset sandbox "+sandbox.ID {
		t.Fatalf("wrong reset notification: %q", latestNotification(final))
	}
	changes, err = harness.Services.Workspace.ReviewChanges(t.Context(), sandbox.ID)
	if err != nil || len(changes.Changes) != 0 {
		t.Fatalf("reset did not restore the baseline: %+v, %v", changes, err)
	}
}

func TestSandboxesResetOnStoppedSandboxWarnsAndShowsAppError(t *testing.T) {
	harness := apptest.NewHarness(t)
	sandbox := createDashboardSandbox(t, harness, "")
	harness.GuestFile(t, sandbox.ContainerID, "added.txt", "keep")
	if _, err := harness.Services.Sandbox.Stop(t.Context(), sandbox.ID); err != nil {
		t.Fatal(err)
	}
	program := runSandboxesTest(t, harness)
	waitForText(t, program, "[STOP]")
	program.Type("D")
	waitForSandboxText(t, program, "Changed files could not be checked", "type "+sandbox.ID+" to confirm", "[ERROR SANDBOX_NOT_RUNNING]")
	program.Send(tea.PasteMsg{Content: sandbox.ID})
	program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	waitForText(t, program, "next: resume the sandbox, then retry the reset")
	if final := finishSandboxesTest(t, program); !strings.Contains(latestNotification(final), "[ERROR SANDBOX_NOT_RUNNING]") {
		t.Fatalf("wrong reset error: %q", latestNotification(final))
	}
	if content, err := os.ReadFile(filepath.Join(harness.WorkspaceDir(sandbox.ContainerID), "added.txt")); err != nil || string(content) != "keep" {
		t.Fatalf("failed reset changed the workspace: %q, %v", content, err)
	}
}

func TestSandboxesRevokeKeyWithoutGrantsNeverResets(t *testing.T) {
	harness := apptest.NewHarness(t)
	createDashboardSandbox(t, harness, "api")
	current := newSandboxesTab(t.Context(), harness.Services.Sandbox, harness.Services.Workspace, harness.Services.Config).(*sandboxesTab)
	current.credentials = harness.Services.Credentials
	current.update(current.init()())
	_, command := current.update(tea.KeyPressMsg{Code: 'R', Text: "R"})
	if command == nil || current.reviewingWorkspace {
		t.Fatal("R without grants started a reset review or said nothing")
	}
	if message := command(); message != statusMessage("No credentials granted to this sandbox") {
		t.Fatalf("R without grants returned %#v", message)
	}
}

func TestSandboxNewSandboxDoesNotStaySelectedAfterCancel(t *testing.T) {
	harness := apptest.NewHarness(t)
	createDashboardSandbox(t, harness, "first")
	createDashboardSandbox(t, harness, "second")
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 90, Height: 30})
	deliverDashboardCommand(dashboard, dashboard.tabs[0].init())
	sandboxes := dashboard.tabs[0].(*sandboxesTab)

	sandboxes.selected = len(sandboxes.visible)
	_, command := dashboard.Update(tea.MouseClickMsg(mouseAt(t, dashboard, "+ New Sandbox")))
	deliverDashboardCommand(dashboard, command)
	if !strings.Contains(dashboard.View().Content, "Repo path:") {
		t.Fatal("clicking the new-sandbox card did not open the wizard")
	}
	dashboard.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if selected := sandboxes.selection(); selected.ID == "" {
		t.Fatal("canceling create left + New Sandbox selected after a click")
	}

	for _, open := range []struct {
		name string
		key  tea.KeyPressMsg
	}{
		{"enter", tea.KeyPressMsg{Code: tea.KeyEnter}},
		{"c", tea.KeyPressMsg{Code: 'c', Text: "c"}},
	} {
		sandboxes.selected = len(sandboxes.visible)
		_, command = dashboard.Update(open.key)
		deliverDashboardCommand(dashboard, command)
		if !strings.Contains(dashboard.View().Content, "Repo path:") {
			t.Fatalf("%s on the new-sandbox card did not open the wizard", open.name)
		}
		dashboard.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
		if selected := sandboxes.selection(); selected.ID == "" {
			t.Fatalf("canceling create left + New Sandbox selected after %s", open.name)
		}
	}
}

func TestSandboxesFilterMatchesNameIDAndProfile(t *testing.T) {
	harness := apptest.NewHarness(t)
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 99, Height: 40})
	dashboard.Update(sandboxesListedMessage{request: 1, sandboxes: []app.SandboxView{
		{ID: "one", Name: "Api", Profile: "offline", Phase: domain.PhaseRunning},
		{ID: "queue-2", Name: "web", Profile: "agent-only", Phase: domain.PhaseRunning},
		{ID: "three", Name: "api-2", Profile: "offline", Phase: domain.PhaseRunning},
	}})
	for _, test := range []struct {
		query string
		want  []string
	}{
		{"API", []string{"ID: one", "ID: three"}},
		{"queue-2", []string{"ID: queue-2"}},
		{"AGENT-only", []string{"ID: queue-2"}},
		{"missing", nil},
	} {
		t.Run(test.query, func(t *testing.T) {
			_, open := dashboard.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
			if open == nil {
				t.Fatal("slash did not open a filter")
			}
			dashboard.Update(open())
			for _, char := range test.query {
				dashboard.Update(tea.KeyPressMsg{Code: char, Text: string(char)})
			}
			if _, selected := dashboard.Update(tea.KeyPressMsg{Code: tea.KeyEnter}); selected != nil {
				dashboard.Update(selected())
			}
			view := dashboard.View().Content
			if !strings.Contains(view, "filter: "+test.query) || strings.Count(view, "ID: ") != len(test.want) {
				t.Fatalf("wrong filtered view:\n%s", view)
			}
			for _, id := range test.want {
				if !strings.Contains(view, id) {
					t.Errorf("missing %q:\n%s", id, view)
				}
			}
			dashboard.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
			if view := dashboard.View().Content; strings.Contains(view, "filter: ") || strings.Count(view, "ID: ") != 3 {
				t.Fatalf("escape did not clear the filter:\n%s", view)
			}
		})
	}
	dashboard.Update(tea.WindowSizeMsg{Width: 200, Height: 40})
	view := dashboard.View().Content
	for _, hint := range []string{"c create", "s stop", "x/enter shell", "r remove", "D reset", "g/R grant/revoke credential", "/ filter", "↑/↓ or j/k move"} {
		if !strings.Contains(view, hint) {
			t.Errorf("footer missing %q:\n%s", hint, view)
		}
	}
}

func TestSandboxCompactFirstScreenShowsFiveChoices(t *testing.T) {
	harness := apptest.NewHarness(t)
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	const unnamedID = "sb-unnamed"
	dashboard.Update(sandboxesListedMessage{request: 1, sandboxes: []app.SandboxView{
		{ID: "sb-api", Name: "api", Phase: domain.PhaseRunning, Profile: "offline", Revision: "rev-api", Image: "alpine", WorkspacePath: "/checkout/api", SnapshotCommit: "commit-api"},
		{ID: "sb-web", Name: "web", Phase: domain.PhaseRunning, Profile: "offline"},
		{ID: "sb-worker", Name: "worker", Phase: domain.PhaseStopped, Profile: "offline"},
		{ID: "sb-exp", Name: "experiments", Phase: domain.PhaseStopped, Profile: "offline"},
		{ID: unnamedID, Phase: domain.PhaseStopped, Profile: "offline"},
	}})
	dashboard.Update(sandboxStatsMessage{id: "sb-api", stats: app.ResourceStats{
		CPUPercent: 12.5, MemoryBytes: 2 * 1024 * 1024, MemoryLimitBytes: 1024 * 1024 * 1024,
	}})
	view := dashboard.View().Content
	assertDashboardFits(t, view, 80, 24)
	flat := flatLayout(view)
	for _, want := range []string{
		"Sandboxes 1 of 5", "> ● [RUN] api", "● [RUN] web", "■ [STOP] worker", "■ [STOP] experiments",
		"■ [STOP] " + unnamedID, "+ New Sandbox", "offline", "CPU: 12.5%", "Memory: 2.0 MiB / 1.0 GiB",
	} {
		if !strings.Contains(flat, want) {
			t.Fatalf("compact first screen lost %q:\n%s", want, view)
		}
	}
	if count := strings.Count(view, unnamedID); count != 1 {
		t.Fatalf("unnamed ID appears %d times on its compact card; want once:\n%s", count, view)
	}
	if strings.Contains(view, "ID: "+unnamedID) {
		t.Fatalf("unnamed card duplicated its fallback ID:\n%s", view)
	}
	dashboard.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	next := dashboard.View().Content
	if !strings.Contains(flatLayout(next), "Sandboxes 2 of 5") || !strings.Contains(next, "> ● [RUN] web") {
		t.Fatalf("compact movement did not update position and selection:\n%s", next)
	}
}

func TestSandboxCompactStatsFailureLabelsStaleAndRecovers(t *testing.T) {
	harness := apptest.NewHarness(t)
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	dashboard.Update(sandboxesListedMessage{request: 1, sandboxes: []app.SandboxView{
		{ID: "sb-api", Name: "api", Phase: domain.PhaseRunning, Profile: "offline"},
	}})
	dashboard.Update(sandboxStatsMessage{id: "sb-api", stats: app.ResourceStats{
		CPUPercent: 12.5, MemoryBytes: 1536 * 1024, MemoryLimitBytes: 1024 * 1024 * 1024,
	}})
	if view := dashboard.View().Content; !strings.Contains(view, "CPU: 12.5%") || !strings.Contains(view, "Memory: 1.5 MiB / 1.0 GiB") {
		t.Fatalf("initial live stats missing from compact card:\n%s", view)
	}
	_, report := dashboard.Update(sandboxStatsMessage{id: "sb-api", err: &domain.AppError{
		Code: "RUNTIME_UNAVAILABLE", Message: "stats sample failed",
	}})
	if report == nil {
		t.Fatal("failed sample was not reported")
	}
	stale := dashboard.View().Content
	assertDashboardFits(t, stale, 80, 24)
	if !strings.Contains(stale, "CPU: 12.5% (stale)") || !strings.Contains(stale, "Memory: 1.5 MiB / 1.0 GiB (stale)") {
		t.Fatalf("failed sample did not label old values stale:\n%s", stale)
	}
	dashboard.Update(sandboxStatsMessage{id: "sb-api", stats: app.ResourceStats{
		CPUPercent: 43.5, MemoryBytes: 3 * 1024 * 1024, MemoryLimitBytes: 1024 * 1024 * 1024,
	}})
	recovered := dashboard.View().Content
	if strings.Contains(recovered, "stale") || !strings.Contains(recovered, "CPU: 43.5%") ||
		!strings.Contains(recovered, "Memory: 3.0 MiB / 1.0 GiB") {
		t.Fatalf("fresh sample did not restore live stats:\n%s", recovered)
	}
	dashboard.Update(sandboxLifecycleMessage{sandbox: app.SandboxView{
		ID: "sb-api", Name: "api", Phase: domain.PhaseStopped, Profile: "offline",
	}})
	stopped := dashboard.View().Content
	if strings.Contains(stopped, "CPU:") || strings.Contains(stopped, "Memory:") {
		t.Fatalf("stopped sandbox still showed live figures:\n%s", stopped)
	}
}

func TestSandboxCompactSelectionSurvivesResizeAcrossBreakpoint(t *testing.T) {
	harness := apptest.NewHarness(t)
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	dashboard.Update(sandboxesListedMessage{request: 1, sandboxes: []app.SandboxView{
		{ID: "one", Name: "api", Phase: domain.PhaseRunning, Profile: "offline"},
		{ID: "four", Name: "web", Phase: domain.PhaseRunning, Profile: "offline"},
		{ID: "five", Name: "worker", Phase: domain.PhaseStopped, Profile: "offline"},
		{ID: "nine", Name: "experiments", Phase: domain.PhaseRunning, Profile: "offline"},
		{ID: "zero", Name: "staging", Phase: domain.PhaseStopped, Profile: "offline"},
	}})
	sandboxes := dashboard.tabs[0].(*sandboxesTab)
	sandboxes.filter = "t"
	if !sandboxes.applyFilter("nine") {
		t.Fatal("filter lost the selected sandbox")
	}
	view := dashboard.View().Content
	if !strings.Contains(view, "Sandboxes 1 of 2") {
		t.Fatalf("filtered compact view lost its position:\n%s", view)
	}
	dashboard.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	if sandboxes.selection().ID != "zero" {
		t.Fatalf("filtered compact movement selected %q; want zero", sandboxes.selection().ID)
	}
	dashboard.Update(tea.KeyPressMsg{Code: tea.KeyRight})
	if sandboxes.selection().ID != "zero" {
		t.Fatal("right arrow moved selection outside the compact single-column layout")
	}
	for _, size := range []struct{ width, height int }{{60, 16}, {99, 24}} {
		dashboard.Update(tea.WindowSizeMsg{Width: size.width, Height: size.height})
		view = dashboard.View().Content
		assertDashboardFits(t, view, size.width, size.height)
		if sandboxes.selection().ID != "zero" || !strings.Contains(view, "> ■ [STOP] staging") ||
			strings.Contains(view, "Sandbox details") {
			t.Fatalf("compact resize %dx%d lost selection or details boundary:\n%s", size.width, size.height, view)
		}
	}
	dashboard.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	wide := dashboard.View().Content
	assertDashboardFits(t, wide, 100, 24)
	if sandboxes.selection().ID != "zero" || !strings.Contains(wide, "Sandbox details") ||
		!strings.Contains(wide, "Name: staging") || !strings.Contains(wide, "> ■ [STOP] staging") {
		t.Fatalf("wide resize lost selection, selected border or details:\n%s", wide)
	}
	dashboard.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	if sandboxes.selected != len(sandboxes.visible) {
		t.Fatalf("wide movement selected index %d; want New at %d", sandboxes.selected, len(sandboxes.visible))
	}
	dashboard.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	back := dashboard.View().Content
	if !strings.Contains(back, "> + New Sandbox") {
		t.Fatalf("resize back to compact lost the New selection:\n%s", back)
	}
	dashboard.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	restored := dashboard.View().Content
	if sandboxes.selection().ID != "zero" || !strings.Contains(restored, "> ■ [STOP] staging") ||
		!strings.Contains(restored, "Sandboxes 2 of 2") {
		t.Fatalf("compact resize did not preserve the staging selection:\n%s", restored)
	}
}

func TestSandboxesKeyHelpAndPendingWorkMatchState(t *testing.T) {
	harness := apptest.NewHarness(t)
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 200, Height: 30})
	footer := func() string {
		content := dashboard.View().Content
		return content[strings.LastIndex(content, "\n")+1:]
	}
	dashboard.Update(sandboxesListedMessage{request: 1})
	emptyFooter := footer()
	if !strings.Contains(emptyFooter, "c create") {
		t.Fatalf("empty footer did not advertise creation: %q", emptyFooter)
	}
	for _, unavailable := range []string{"s stop", "s start", "x/enter shell", "i inspect", "l logs", "r remove", "D reset"} {
		if strings.Contains(emptyFooter, unavailable) {
			t.Fatalf("empty footer advertised unavailable %q: %q", unavailable, emptyFooter)
		}
	}

	dashboard.Update(sandboxesListedMessage{request: 2, sandboxes: []app.SandboxView{
		{ID: "sb-run", Name: "api", Phase: domain.PhaseRunning, Profile: "offline"},
		{ID: "sb-stop", Name: "worker", Phase: domain.PhaseStopped, Profile: "offline"},
	}})
	running := footer()
	for _, want := range []string{"c create", "s stop", "x/enter shell", "i inspect", "l logs", "↑/↓ or j/k move", "r remove", "D reset", "g/R grant/revoke credential", "/ filter"} {
		if !strings.Contains(running, want) {
			t.Fatalf("running footer lost %q: %q", want, running)
		}
	}
	if strings.Contains(running, "s start") {
		t.Fatalf("running footer also advertised start: %q", running)
	}
	dashboard.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	stopped := footer()
	if !strings.Contains(stopped, "s start") || strings.Contains(stopped, "s stop") || strings.Contains(stopped, "x/enter shell") {
		t.Fatalf("stopped footer did not distinguish start or hid unavailable shell: %q", stopped)
	}
	_, review := dashboard.Update(tea.KeyPressMsg{Code: 'r', Text: "r"})
	if review == nil {
		t.Fatal("r did not start a workspace review")
	}
	pending := dashboard.View().Content
	if !strings.Contains(flatLayout(pending), "Checking workspace changes…") {
		t.Fatalf("workspace review work was not identified:\n%s", pending)
	}
	pendingFooter := footer()
	if strings.Contains(pendingFooter, "r remove") || strings.Contains(pendingFooter, "D reset") {
		t.Fatalf("footer advertised blocked remove/reset while reviewing:\n%s", pendingFooter)
	}
}

func TestSandboxesLifecycleBlocksRepeatsAndClearsFailure(t *testing.T) {
	harness := apptest.NewHarness(t)
	sandbox := createDashboardSandbox(t, harness, "lifecycle-pending")
	current := newSandboxesTab(t.Context(), harness.Services.Sandbox, harness.Services.Workspace, harness.Services.Config).(*sandboxesTab)
	current.update(current.init()())
	if current.selection().ID != sandbox.ID {
		t.Fatalf("selected %q; want %q", current.selection().ID, sandbox.ID)
	}
	_, stop := current.update(tea.KeyPressMsg{Code: 's', Text: "s"})
	if stop == nil || current.lifecyclePendingID != sandbox.ID {
		t.Fatal("s did not mark the stop as pending")
	}
	if view := current.view(80, 24); !strings.Contains(view, "Stopping lifecycle-pending…") {
		t.Fatalf("stop pending notice missing:\n%s", view)
	}
	if _, duplicate := current.update(tea.KeyPressMsg{Code: 's', Text: "s"}); duplicate != nil {
		t.Fatal("repeated s started a duplicate stop")
	}
	result, ok := stop().(sandboxLifecycleMessage)
	if !ok {
		t.Fatalf("stop result = %T; want sandboxLifecycleMessage", stop())
	}
	current.update(result)
	if current.lifecyclePendingID != "" || current.selection().Phase != domain.PhaseStopped {
		t.Fatalf("stop completion left pending=%q phase=%s", current.lifecyclePendingID, current.selection().Phase)
	}

	_, start := current.update(tea.KeyPressMsg{Code: 's', Text: "s"})
	if start == nil || !strings.Contains(current.view(80, 24), "Starting lifecycle-pending…") {
		t.Fatal("retry start did not mark pending work")
	}
	if _, duplicate := current.update(tea.KeyPressMsg{Code: 's', Text: "s"}); duplicate != nil {
		t.Fatal("repeated s started a duplicate start")
	}
	_, report := current.update(sandboxLifecycleMessage{err: &domain.AppError{Code: "RUNTIME_UNAVAILABLE", Message: "resume failed"}})
	if current.lifecyclePendingID != "" || report == nil {
		t.Fatalf("failed start left pending=%q command=%v", current.lifecyclePendingID, report != nil)
	}
	if _, ok := report().(errorMessage); !ok {
		t.Fatalf("failed start returned %T; want errorMessage", report())
	}
	if strings.Contains(current.view(80, 24), "Starting lifecycle-pending") {
		t.Fatal("failed start kept its pending notice")
	}
	_, retry := current.update(tea.KeyPressMsg{Code: 's', Text: "s"})
	if retry == nil || current.lifecyclePendingID != sandbox.ID {
		t.Fatal("failure blocked retry start")
	}
	current.update(retry())
	if current.lifecyclePendingID != "" || current.selection().Phase != domain.PhaseRunning {
		t.Fatalf("successful retry left pending=%q phase=%s", current.lifecyclePendingID, current.selection().Phase)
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
	confirmDashboardQuit(program)
	return program.FinalModel(t, teatest.WithFinalTimeout(3*time.Second)).(*model)
}

func TestSandboxesReloadRefreshesDetailsAndStatsForSameSelection(t *testing.T) {
	harness := apptest.NewHarness(t)
	sandbox := createDashboardSandbox(t, harness, "shell-return")
	if err := harness.Events.Append(t.Context(), app.ActivityEvent{
		ID: "before", SandboxID: sandbox.ID, Kind: "test.activity", Message: "before shell",
	}); err != nil {
		t.Fatal(err)
	}
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	deliverDashboardCommand(dashboard, dashboard.tabs[0].init())
	sandboxes := dashboard.tabs[0].(*sandboxesTab)
	if sandboxes.selection().ID != sandbox.ID || sandboxes.details.result.id != sandbox.ID {
		t.Fatalf("initial details not loaded: selection=%q details=%q", sandboxes.selection().ID, sandboxes.details.result.id)
	}
	if err := harness.Events.Append(t.Context(), app.ActivityEvent{
		ID: "after", SandboxID: sandbox.ID, Kind: "test.activity", Message: "after shell",
	}); err != nil {
		t.Fatal(err)
	}

	listed := sandboxes.init()().(sandboxesListedMessage)
	_, command := sandboxes.update(listed)
	var details *sandboxDetailsMessage
	statsRequests := 0
	var deliver func(tea.Cmd)
	deliver = func(cmd tea.Cmd) {
		if cmd == nil {
			return
		}
		switch result := cmd().(type) {
		case tea.BatchMsg:
			for _, child := range result {
				deliver(child)
			}
		case sandboxDetailsMessage:
			copied := result
			details = &copied
			_, next := sandboxes.update(result)
			deliver(next)
		case sandboxStatsMessage:
			statsRequests++
			_, next := sandboxes.update(result)
			deliver(next)
		default:
			_, next := sandboxes.update(result)
			deliver(next)
		}
	}
	deliver(command)
	if details == nil || details.id != sandbox.ID || len(details.activity) == 0 ||
		details.activity[len(details.activity)-1].Message != "after shell" {
		t.Fatalf("same-selection reload did not refresh details: %+v", details)
	}
	if statsRequests != 1 {
		t.Fatalf("same-selection reload stats requests = %d; want 1", statsRequests)
	}
}

func TestSandboxesReloadDoesNotGetStuckBehindInFlightGuards(t *testing.T) {
	harness := apptest.NewHarness(t)
	sandbox := createDashboardSandbox(t, harness, "shell-in-flight")
	if err := harness.Events.Append(t.Context(), app.ActivityEvent{
		ID: "before", SandboxID: sandbox.ID, Kind: "test.activity", Message: "before shell",
	}); err != nil {
		t.Fatal(err)
	}
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	deliverDashboardCommand(dashboard, dashboard.tabs[0].init())
	sandboxes := dashboard.tabs[0].(*sandboxesTab)
	if sandboxes.details.result.id != sandbox.ID {
		t.Fatalf("initial details not loaded: %+v", sandboxes.details.result)
	}
	if err := harness.Events.Append(t.Context(), app.ActivityEvent{
		ID: "after", SandboxID: sandbox.ID, Kind: "test.activity", Message: "after shell",
	}); err != nil {
		t.Fatal(err)
	}

	// A stats and details request were already running when the shell took the TTY.
	sandboxes.details.inFlight = true
	sandboxes.statsInFlight[sandbox.ID] = true
	listed := sandboxes.init()().(sandboxesListedMessage)
	if _, command := sandboxes.update(listed); command != nil {
		t.Fatal("shell return raced replacement requests past the in-flight guards")
	}

	_, detailsCommand := sandboxes.update(sandboxDetailsMessage{
		id: sandbox.ID, generation: sandboxes.details.generation,
		activity: []app.ActivityEvent{{Message: "before shell"}},
	})
	if detailsCommand == nil {
		t.Fatal("in-flight details guard stayed stuck after the old response returned")
	}
	refreshed, ok := detailsCommand().(sandboxDetailsMessage)
	if !ok || refreshed.id != sandbox.ID || len(refreshed.activity) == 0 ||
		refreshed.activity[len(refreshed.activity)-1].Message != "after shell" {
		t.Fatalf("queued details refresh = %#v; want fresh after-shell activity", refreshed)
	}

	_, statsCommand := sandboxes.update(sandboxStatsMessage{
		id: sandbox.ID, stats: app.ResourceStats{CPUPercent: 1},
	})
	if statsCommand != nil {
		t.Fatalf("stats result unexpectedly queued another request: %#v", statsCommand())
	}
	requests := sandboxes.refreshStats()
	if len(requests) != 1 {
		t.Fatalf("in-flight stats guard stayed stuck: refresh requests = %d; want 1", len(requests))
	}
	if result := requests[0](); result == nil {
		t.Fatal("refresh after old stats result produced no request")
	} else if sample, ok := result.(sandboxStatsMessage); !ok || sample.id != sandbox.ID {
		t.Fatalf("refreshed stats = %#v; want stats for %s", result, sandbox.ID)
	}
}

func TestSandboxesTickRefreshesDetailsOnceAndClearsPendingWhenNarrow(t *testing.T) {
	harness := apptest.NewHarness(t)
	sandbox := createDashboardSandbox(t, harness, "wide-tick")
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	deliverDashboardCommand(dashboard, dashboard.tabs[0].init())
	sandboxes := dashboard.tabs[0].(*sandboxesTab)

	_, tickCommand := sandboxes.update(tickMessage{})
	if tickCommand == nil {
		t.Fatal("tick produced no command")
	}
	listed, ok := tickCommand().(sandboxesListedMessage)
	if !ok {
		t.Fatalf("tick command returned %T; want single sandboxesListedMessage (no eager duplicate details refresh)", tickCommand())
	}

	detailsRequests := 0
	var deliver func(tea.Cmd)
	deliver = func(cmd tea.Cmd) {
		if cmd == nil {
			return
		}
		switch result := cmd().(type) {
		case tea.BatchMsg:
			for _, child := range result {
				deliver(child)
			}
		case sandboxDetailsMessage:
			detailsRequests++
			_, next := sandboxes.update(result)
			deliver(next)
		default:
			_, next := sandboxes.update(result)
			deliver(next)
		}
	}
	_, listCommand := sandboxes.update(listed)
	deliver(listCommand)
	if detailsRequests != 1 {
		t.Fatalf("details requests per tick = %d; want 1", detailsRequests)
	}

	// Resizing narrow while a details request is pending must clear pending when the response lands.
	sandboxes.details.inFlight = true
	sandboxes.details.pending = true
	sandboxes.width = 80 - sandboxes.colors().panel.GetHorizontalFrameSize()
	_, narrowCommand := sandboxes.update(sandboxDetailsMessage{
		id: sandbox.ID, generation: sandboxes.details.generation,
	})
	if narrowCommand != nil {
		t.Fatalf("narrow details completion queued %#v; want nil", narrowCommand())
	}
	if sandboxes.details.pending {
		t.Fatal("details.pending stayed true after completion in narrow layout")
	}
}

func TestSandboxesStatsErrorReportedOncePerSandbox(t *testing.T) {
	harness := apptest.NewHarness(t)
	sandbox := createDashboardSandbox(t, harness, "api")
	current := newSandboxesTab(t.Context(), harness.Services.Sandbox, harness.Services.Workspace, harness.Services.Config)
	current.update(current.init()())
	failure := sandboxStatsMessage{id: sandbox.ID, err: &domain.AppError{Code: "RUNTIME_PARSE_ERROR"}}
	for _, step := range []struct {
		message    sandboxStatsMessage
		wantReport bool
	}{
		{failure, true},
		{failure, false},
		{sandboxStatsMessage{id: sandbox.ID}, false},
		{failure, true},
	} {
		if _, report := current.update(step.message); (report != nil) != step.wantReport {
			t.Fatalf("stats error reported = %t, want %t", report != nil, step.wantReport)
		}
	}
}

func TestSandboxesKeysStayUsableWhileReviewingWorkspace(t *testing.T) {
	harness := apptest.NewHarness(t)
	createDashboardSandbox(t, harness, "api")
	current := newSandboxesTab(t.Context(), harness.Services.Sandbox, harness.Services.Workspace, harness.Services.Config)
	current.update(current.init()())
	if _, review := current.update(tea.KeyPressMsg{Code: 'r', Text: "r"}); review == nil {
		t.Fatal("r did not start a workspace review")
	}
	if _, again := current.update(tea.KeyPressMsg{Code: 'D', Text: "D"}); again != nil {
		t.Fatal("started a second review while one is in flight")
	}
	if _, stop := current.update(tea.KeyPressMsg{Code: 's', Text: "s"}); stop == nil {
		t.Fatal("a slow review blocked the other sandbox keys")
	}
}
