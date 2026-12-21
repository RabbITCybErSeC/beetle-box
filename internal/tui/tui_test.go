package tui

import (
	"bytes"
	"errors"
	"reflect"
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

func TestDashboardLateRemoveReviewNeverHijacksInput(t *testing.T) {
	for _, dismissed := range []bool{false, true} {
		name := "while typing"
		if dismissed {
			name = "after escape"
		}
		t.Run(name, func(t *testing.T) {
			harness := apptest.NewHarness(t)
			dashboard := newModel(t.Context(), harness.Services)
			dashboard.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
			sandboxes := dashboard.tabs[0].(*sandboxesTab)
			sandboxes.visible = []app.SandboxView{createDashboardSandbox(t, harness, "busy")}
			_, review := dashboard.Update(tea.KeyPressMsg{Code: 'r', Text: "r"})
			result := review()
			dashboard.Update(newTypedConfirmModal("Reset sandbox?", "busy", nil))
			dashboard.Update(tea.PasteMsg{Content: "bus"})
			if dismissed {
				dashboard.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
			}
			_, completed := dashboard.Update(result)
			deliverDashboardCommand(dashboard, completed)
			if dismissed {
				if dashboard.topModal() != nil {
					t.Fatal("late review reopened a dialog after escape")
				}
			} else if dialog, ok := dashboard.topModal().(typedConfirmModal); !ok || dialog.input.Value() != "bus" {
				t.Fatal("late review replaced the reset dialog or its input")
			}
			if content := dashboard.View().Content; !strings.Contains(content, "Confirmation not shown") {
				t.Fatal("late review did not appear as a notification")
			}
		})
	}
}

func deliverDashboardCommand(dashboard *model, command tea.Cmd) {
	if command == nil {
		return
	}
	result := command()
	if batch, ok := result.(tea.BatchMsg); ok {
		for _, child := range batch {
			deliverDashboardCommand(dashboard, child)
		}
		return
	}
	_, next := dashboard.Update(result)
	switch message := result.(type) {
	case statusMessage, successMessage, errorMessage, modal:
		return // Only an expiry timer may have been scheduled.
	case dialogResult:
		if _, ok := message.message.(modal); ok {
			return
		}
	}
	deliverDashboardCommand(dashboard, next)
}

type dashboardTestTab struct{ stubTab }

func TestDashboardHelpScrollsThroughEachSection(t *testing.T) {
	dashboard := newModel(t.Context(), apptest.NewHarness(t).Services)
	dashboard.tabs[0] = dashboardTestTab{stubTab{label: "Sandboxes"}}
	dashboard.Update(tea.WindowSizeMsg{Width: 80, Height: 20})
	dashboard.Update(tea.KeyPressMsg{Code: '?', Text: "?"})
	first := dashboard.View().Content
	if !strings.Contains(first, "Global") || lipgloss.Height(first) > 20 {
		t.Fatal("help did not start with the Global section inside the window")
	}
	dashboard.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	next := dashboard.View().Content
	if next == first || !strings.Contains(next, "This tab") ||
		!strings.Contains(next, "Test tab action") || !strings.Contains(next, "Dialogs") {
		t.Fatal("paging through help did not reach the active tab and dialog sections")
	}
	dashboard.Update(tea.KeyPressMsg{Code: '?', Text: "?"})
	if strings.Contains(dashboard.View().Content, "Help: Sandboxes") {
		t.Fatal("? did not close help")
	}
}

func TestDashboardQuitDefaultsToNoAndCanSuspend(t *testing.T) {
	dashboard := newModel(t.Context(), apptest.NewHarness(t).Services)
	for _, response := range []tea.KeyPressMsg{{Code: tea.KeyEnter}, {Code: 'n', Text: "n"}, {Code: 'y', Text: "y"}} {
		_, command := dashboard.Update(tea.KeyPressMsg{Code: 'q', Text: "q"})
		if command != nil || !strings.Contains(dashboard.View().Content, "Quit Beetle Box? Sandboxes keep running.") {
			t.Fatal("q did not ask before quitting")
		}
		_, command = dashboard.Update(response)
		if response.Code == 'y' {
			if command == nil {
				t.Fatal("explicit yes did not quit")
			}
			if _, quits := command().(tea.QuitMsg); !quits {
				t.Fatal("explicit yes did not return QuitMsg")
			}
		} else if command != nil || dashboard.topModal() != nil {
			t.Fatal("default No did not cancel quit")
		}
	}
	_, command := dashboard.Update(tea.KeyPressMsg{Code: 'z', Mod: tea.ModCtrl})
	if command == nil {
		t.Fatal("ctrl+z did not suspend")
	}
	if _, suspended := command().(tea.SuspendMsg); !suspended {
		t.Fatal("ctrl+z did not return SuspendMsg")
	}
}

func (dashboardTestTab) init() tea.Cmd {
	return func() tea.Msg { return statusMessage("Manual refresh") }
}

func (testTab dashboardTestTab) update(message tea.Msg) (tab, tea.Cmd) {
	switch message := message.(type) {
	case tickMessage:
		return testTab, func() tea.Msg { return statusMessage("Refreshed") }
	case tea.KeyPressMsg:
		if message.String() == "r" {
			return testTab, func() tea.Msg { return statusMessage("Tab received r") }
		}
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
		{tea.KeyPressMsg{Code: tea.KeyTab}, "[5 Profiles]"},
		{tea.KeyPressMsg{Code: tea.KeyTab}, "[1 Sandboxes]"},
		{tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift}, "[5 Profiles]"},
		{tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift}, "[4 Doctor & Storage]"},
		{tea.KeyPressMsg{Code: '1', Text: "1"}, "[1 Sandboxes]"},
	}
	for _, step := range steps {
		program.Send(step.key)
		waitForText(t, program, step.want)
	}
	program.Type("q")
	waitForText(t, program, "Quit Beetle Box? Sandboxes keep running.")
	program.Type("y")
	program.WaitFinished(t, teatest.WithFinalTimeout(3*time.Second))
}

func TestDashboardShowsErrorsInASCII(t *testing.T) {
	harness := apptest.NewHarness(t)
	dashboard := newModel(t.Context(), harness.Services)
	program := teatest.NewTestModel(t, dashboard, teatest.WithInitialTermSize(110, 30),
		teatest.WithProgramOptions(tea.WithColorProfile(colorprofile.ASCII)))
	t.Cleanup(func() { _ = program.Quit() })

	program.Send(errorMessage{err: errors.Join(errors.New("outer"), &domain.AppError{
		Code: "RUNTIME_UNAVAILABLE", Message: "runtime is down", NextStep: "run beetle doctor",
	})})
	waitForText(t, program, "[ERROR RUNTIME_UNAVAILABLE] runtime is down — next: run beetle doctor")
	program.Send(errorMessage{err: errors.New("unavailable")})
	program.Send(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	program.Type("y")
	final := program.FinalModel(t, teatest.WithFinalTimeout(3*time.Second)).(*model)
	if got := latestNotification(final); got != "[ERROR] unavailable" {
		t.Fatalf("notification = %q; want generic error", got)
	}
}

func TestDashboardLayoutAndWrappedStatus(t *testing.T) {
	harness := apptest.NewHarness(t)
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.tabs[1] = dashboardTestTab{stubTab{label: "Network & Policy"}}
	dashboard.Update(tea.ColorProfileMsg{Profile: colorprofile.ASCII})
	dashboard.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	dashboard.Update(tea.KeyPressMsg{Code: '2', Text: "2"})
	dashboard.Update(statusMessage("Test notification"))

	content := dashboard.View().Content
	last := -1
	for _, region := range []string{"Beetle Box", "[2 Network & Policy]", "Test notification", "╭", "Network & Policy: not implemented", "╰",
		"ctrl+r refresh", "? help", "q quit", "x Test tab action"} {
		index := strings.Index(content, region)
		if region == "? help" {
			index = strings.LastIndex(content, region)
		}
		if index <= last {
			t.Errorf("missing or out-of-order layout region %q:\n%s", region, content)
		} else {
			last = index
		}
	}

	dashboard.Update(tea.WindowSizeMsg{Width: 60, Height: 20})
	detail := "the runtime did not respond while collecting diagnostics for the selected sandbox"
	dashboard.Update(errorMessage{err: &domain.AppError{
		Code: "RUNTIME_UNAVAILABLE", Message: detail, NextStep: "run beetle doctor",
	}})
	content = dashboard.View().Content
	for _, line := range strings.Split(content, "\n") {
		if lipgloss.Width(line) > 60 {
			t.Errorf("line exceeds 60 columns: %q", line)
		}
	}
	status := content[:strings.Index(content, "╭")]
	if !strings.Contains(strings.Join(strings.Fields(status), " "), "the runtime did not respond while collecting") ||
		!strings.Contains(status, "…") {
		t.Errorf("wrapped error toast lost its lead details or truncation marker: %q", status)
	}
	if full := latestNotification(dashboard); !strings.Contains(full, detail) || !strings.Contains(full, "next: run beetle doctor") {
		t.Errorf("notification history lost the full error: %q", full)
	}
}

func latestNotification(dashboard *model) string {
	history := dashboard.notifications.history
	if len(history) == 0 {
		return ""
	}
	return history[len(history)-1].message()
}

func TestDashboardRoutesManualRefreshAndPlainR(t *testing.T) {
	harness := apptest.NewHarness(t)
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.tabs[1] = dashboardTestTab{stubTab{label: "Network & Policy"}}
	dashboard.activeTab = 1
	for _, test := range []struct {
		key  tea.KeyPressMsg
		want statusMessage
	}{
		{tea.KeyPressMsg{Code: 'r', Text: "r"}, "Tab received r"},
		{tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl}, "Manual refresh"},
	} {
		_, command := dashboard.Update(test.key)
		if command == nil {
			t.Errorf("%s produced no command; want %q", test.key, test.want)
		} else if got := command(); got != test.want {
			t.Errorf("%s produced %v; want %q", test.key, got, test.want)
		}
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
	confirmDashboardQuit(program)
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

func confirmDashboardQuit(program *teatest.TestModel) {
	program.Send(tea.KeyPressMsg{Code: 'q', Text: "q"})
	program.Send(tea.KeyPressMsg{Code: 'y', Text: "y"})
}

func TestDashboardRedrawsAfterTerminalHandoffAndResume(t *testing.T) {
	dashboard := newModel(t.Context(), apptest.NewHarness(t).Services)
	dashboard.tabs[0] = dashboardTestTab{stubTab{label: "Sandboxes"}}
	for _, test := range []struct {
		name      string
		message   tea.Msg
		wantInner tea.Msg
	}{
		{"handoff", terminalRestoredMessage{inner: statusMessage("shell exited")}, statusMessage("shell exited")},
		{"handoff without inner", terminalRestoredMessage{}, nil},
		{"resume", tea.ResumeMsg{}, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, command := dashboard.Update(test.message)
			if command == nil {
				t.Fatal("no redraw command after the terminal returned")
			}
			commands := orderedCommands(t, command)
			wantCommands := 3
			if test.wantInner != nil {
				wantCommands = 4
			}
			if len(commands) != wantCommands {
				t.Fatalf("sequence has %d commands; want %d", len(commands), wantCommands)
			}
			if got := reflect.TypeOf(commands[0]()).Name(); got != "clearScreenMsg" {
				t.Fatalf("first command returned %s; want a screen clear", got)
			}
			if got := reflect.TypeOf(commands[1]()).Name(); got != "windowSizeMsg" {
				t.Fatalf("second command returned %s; want a window size request", got)
			}
			if test.wantInner != nil {
				if got := commands[2](); got != test.wantInner {
					t.Fatalf("inner message = %#v; want %#v", got, test.wantInner)
				}
				if refreshed := commands[3](); refreshed != statusMessage("Manual refresh") {
					t.Fatalf("active tab was not refreshed after the inner message: %#v", refreshed)
				}
			} else if refreshed := commands[2](); refreshed != statusMessage("Manual refresh") {
				t.Fatalf("active tab was not refreshed after the redraw: %#v", refreshed)
			}
		})
	}
}

func orderedCommands(t *testing.T, command tea.Cmd) []tea.Cmd {
	t.Helper()
	result := command()
	if reflect.TypeOf(result).Name() != "sequenceMsg" {
		t.Fatalf("command returned %T; want an ordered tea.Sequence", result)
	}
	value := reflect.ValueOf(result)
	commands := make([]tea.Cmd, value.Len())
	for index := range value.Len() {
		commands[index] = value.Index(index).Interface().(tea.Cmd)
	}
	return commands
}

func TestDashboardTerminalReturnRepaintsFullFrameAtSyncedSize(t *testing.T) {
	harness := apptest.NewHarness(t)
	createDashboardSandbox(t, harness, "api")
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	deliverDashboardCommand(dashboard, dashboard.tabs[0].init())

	for _, test := range []struct {
		width, height int
		status        string
		details       bool
	}{
		{80, 24, "Shell exited with status 3", false},
		{120, 30, "Shell exited with status 7", true},
	} {
		dashboard.Update(tea.WindowSizeMsg{Width: test.width, Height: test.height})
		_, command := dashboard.Update(terminalRestoredMessage{inner: statusMessage(test.status)})
		for _, child := range orderedCommands(t, command) {
			message := child()
			if message == nil {
				continue
			}
			_, next := dashboard.Update(message)
			if _, isStatus := message.(statusMessage); !isStatus {
				deliverDashboardCommand(dashboard, next)
			}
		}
		view := dashboard.View().Content
		assertDashboardFits(t, view, test.width, test.height)
		flat := flatLayout(view)
		for _, want := range []string{"Beetle Box", "[1 Sandboxes]", "api", test.status} {
			if !strings.Contains(flat, want) {
				t.Fatalf("%dx%d frame missing %q:\n%s", test.width, test.height, want, view)
			}
		}
		if !strings.Contains(view, "╭") || !strings.Contains(view, "╰") {
			t.Fatalf("%dx%d frame lost its panel border:\n%s", test.width, test.height, view)
		}
		hasDetails := strings.Contains(flat, "Sandbox details") && strings.Contains(flat, "Name: api")
		if hasDetails != test.details {
			t.Fatalf("%dx%d details pane shown = %t; want %t:\n%s", test.width, test.height, hasDetails, test.details, view)
		}
	}
}

func TestDashboardSkipsTabRefreshWhileModalCoversTerminalReturn(t *testing.T) {
	dashboard := newModel(t.Context(), apptest.NewHarness(t).Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	dashboard.activeTab = 2
	changes := dashboard.tabs[2].(*changesTab)
	changes.sandboxID = "test-id"
	dashboard.openModal(confirmModal{prompt: "dialog"})
	for _, message := range []tea.Msg{terminalRestoredMessage{}, tea.ResumeMsg{}} {
		dashboard.Update(message)
		if changes.loading || changes.request != 0 {
			t.Fatalf("%T refreshed the covered Changes tab", message)
		}
	}
	dashboard.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	dashboard.Update(tea.ResumeMsg{})
	if !changes.loading || changes.request != 1 {
		t.Fatal("resume did not refresh the Changes tab after the dialog closed")
	}
}

func TestDashboardTerminalReturnDoesNotDoubleRefreshProfiles(t *testing.T) {
	dashboard := newModel(t.Context(), apptest.NewHarness(t).Services)
	dashboard.activeTab = 4
	profiles := dashboard.tabs[4].(*profilesTab)
	_, command := dashboard.Update(terminalRestoredMessage{inner: profilesChangedMessage{name: "offline", status: "saved"}})
	for _, child := range orderedCommands(t, command) {
		if message := child(); message != nil {
			dashboard.Update(message)
		}
	}
	if profiles.request != 1 {
		t.Fatalf("profile reloads = %d; want exactly one", profiles.request)
	}
}

func TestDashboardFooterShowsModalKeysWhileModalOpen(t *testing.T) {
	harness := apptest.NewHarness(t)
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.tabs[0] = dashboardTestTab{stubTab{label: "Sandboxes"}}
	dashboard.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	dashboard.Update(confirmModal{prompt: "Remove sandbox?"})
	content := dashboard.View().Content
	footer := content[strings.LastIndex(content, "╰"):]
	if strings.Contains(footer, "x Test tab action") || !strings.Contains(footer, modalCancelHint) {
		t.Fatalf("footer does not describe the open modal:\n%s", footer)
	}
}

type stubTab struct{ label string }

func (stub stubTab) title() string                 { return stub.label }
func (stubTab) init() tea.Cmd                      { return nil }
func (stub stubTab) update(tea.Msg) (tab, tea.Cmd) { return stub, nil }
func (stub stubTab) view(int, int) string          { return stub.label + ": not implemented" }
func (stubTab) keyHelp() []keyHelp                 { return nil }
