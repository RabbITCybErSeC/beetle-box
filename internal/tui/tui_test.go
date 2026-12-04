package tui

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	teatest "github.com/charmbracelet/x/exp/teatest/v2"

	"github.com/RabbITCybErSeC/beetle-box/internal/app/apptest"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

type dashboardTestTab struct{ stubTab }

func (testTab dashboardTestTab) update(message tea.Msg) (tab, tea.Cmd) {
	if _, ok := message.(tickMessage); ok {
		return testTab, func() tea.Msg { return statusMessage("Refreshed") }
	}
	return testTab, nil
}

func (dashboardTestTab) keyHelp() []keyHelp {
	return []keyHelp{{key: "x", description: "Test tab action"}}
}

func TestDashboardNavigationHelpAndQuit(t *testing.T) {
	harness := apptest.NewHarness(t)
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.tabs[1] = dashboardTestTab{stubTab{label: "Network & Policy"}}
	program := teatest.NewTestModel(t, dashboard, teatest.WithInitialTermSize(110, 30),
		teatest.WithProgramOptions(tea.WithColorProfile(colorprofile.ASCII)))
	t.Cleanup(func() { _ = program.Quit() })

	waitForText(t, program, "[1 Sandboxes]")
	steps := []struct {
		key  tea.KeyPressMsg
		want string
	}{
		{tea.KeyPressMsg{Code: '2', Text: "2"}, "[2 Network & Policy]"},
		{tea.KeyPressMsg{Code: '?', Text: "?"}, "Test tab action"},
		{tea.KeyPressMsg{Code: tea.KeyEscape}, "Network & Policy: not implemented"},
		{tea.KeyPressMsg{Code: '3', Text: "3"}, "[3 Changes & Export]"},
		{tea.KeyPressMsg{Code: '4', Text: "4"}, "[4 Doctor & Storage]"},
		{tea.KeyPressMsg{Code: tea.KeyTab}, "[1 Sandboxes]"},
		{tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift}, "[4 Doctor & Storage]"},
		{tea.KeyPressMsg{Code: '1', Text: "1"}, "[1 Sandboxes]"},
	}
	for _, step := range steps {
		program.Send(step.key)
		waitForText(t, program, step.want)
	}
	program.Type("q")
	program.WaitFinished(t, teatest.WithFinalTimeout(3*time.Second))
}

func TestDashboardShowsErrorsAndTextBadgesInASCII(t *testing.T) {
	harness := apptest.NewHarness(t)
	dashboard := newModel(t.Context(), harness.Services)
	program := teatest.NewTestModel(t, dashboard, teatest.WithInitialTermSize(110, 30),
		teatest.WithProgramOptions(tea.WithColorProfile(colorprofile.ASCII)))
	t.Cleanup(func() { _ = program.Quit() })

	program.Send(errorMessage{err: errors.Join(errors.New("outer"), &domain.AppError{
		Code: "RUNTIME_UNAVAILABLE", Message: "runtime is down", NextStep: "run beetle doctor",
	})})
	waitForText(t, program, "[ERROR RUNTIME_UNAVAILABLE] runtime is down — next: run beetle doctor")
	badges := strings.Join([]string{
		phaseBadge(domain.PhasePreparing), phaseBadge(domain.PhaseRunning),
		phaseBadge(domain.PhaseExited), phaseBadge(domain.PhaseStopped),
		phaseBadge(domain.PhaseFailed), phaseBadge(domain.PhaseUnknown),
	}, " ")
	program.Send(statusMessage(badges))
	waitForText(t, program, "[PREP] [RUN] [EXIT] [STOP] [FAIL] [UNKNOWN]")
	program.Send(errorMessage{err: errors.New("unavailable")})
	program.Send(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	final := program.FinalModel(t, teatest.WithFinalTimeout(3*time.Second)).(*model)
	if final.status != "[ERROR] unavailable" {
		t.Fatalf("status = %q; want generic error", final.status)
	}
}

func TestDashboardRefreshesActiveTabWithoutKeypress(t *testing.T) {
	harness := apptest.NewHarness(t)
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.tabs[0] = dashboardTestTab{stubTab{label: "Sandboxes"}}
	program := teatest.NewTestModel(t, dashboard, teatest.WithInitialTermSize(110, 30),
		teatest.WithProgramOptions(tea.WithColorProfile(colorprofile.ASCII)))
	t.Cleanup(func() { _ = program.Quit() })

	waitForText(t, program, "Refreshed")
	program.Type("q")
	program.WaitFinished(t, teatest.WithFinalTimeout(3*time.Second))
}

func TestDashboardRendersTerminalControlsAsText(t *testing.T) {
	harness := apptest.NewHarness(t)
	createDashboardSandbox(t, harness, "sandbox\x1b[31mname")
	harness.SetDoctorError(errors.New("runtime\x1b[31mdetail"))

	program := runSandboxesTest(t, harness)
	waitForText(t, program, `sandbox\x1b[31mname`)
	program.Send(errorMessage{err: errors.New("runtime\x1b[31mstatus")})
	waitForText(t, program, `[ERROR] runtime\x1b[31mstatus`)
	program.Type("4")
	waitForText(t, program, `runtime\x1b[31mdetail`)
	finishSandboxesTest(t, program)
}

func waitForText(t *testing.T, program *teatest.TestModel, text string) {
	t.Helper()
	teatest.WaitFor(t, program.Output(), func(output []byte) bool {
		return bytes.Contains(output, []byte(text))
	}, teatest.WithDuration(3*time.Second))
}
