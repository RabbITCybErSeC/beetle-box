package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/app/apptest"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

func TestDashboardMouseSelectsTabsAndCardsAndOpensShellOnDoubleClick(t *testing.T) {
	dashboard := newModel(t.Context(), apptest.NewHarness(t).Services)
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	dashboard.now = func() time.Time { return now }
	dashboard.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	if dashboard.View().MouseMode != tea.MouseModeCellMotion {
		t.Error("dashboard did not request cell-motion mouse mode")
	}
	dashboard.Update(tea.MouseClickMsg(mouseAt(t, dashboard, "4 Doctor & Storage")))
	if dashboard.activeTab != 3 {
		t.Error("clicking Doctor did not switch tabs")
	}
	dashboard.Update(tea.KeyPressMsg{Code: '1', Text: "1"})

	sandboxes := dashboard.tabs[0].(*sandboxesTab)
	sandboxes.sandboxes = []app.SandboxView{{ID: "one", Name: "first-card"}, {ID: "two", Name: "second-card"}}
	sandboxes.applyFilter("one")
	sandboxes.appliedList = 1
	_, command := dashboard.Update(tea.MouseClickMsg(mouseAt(t, dashboard, "[UNKNOWN] second-card")))
	if sandboxes.selection().ID != "two" || command == nil {
		t.Fatal("click did not select the second card")
	}
	selected, ok := command().(sandboxSelectedMessage)
	if !ok || selected.id != "two" {
		t.Fatal("first click did not only publish the new selection")
	}
	now = now.Add(150 * time.Millisecond)
	_, doubleClick := dashboard.Update(tea.MouseClickMsg(mouseAt(t, dashboard, "[UNKNOWN] second-card")))
	_, keyboard := dashboard.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if doubleClick == nil || keyboard == nil || fmt.Sprintf("%T", doubleClick()) != fmt.Sprintf("%T", keyboard()) {
		t.Fatal("double click did not route to the same shell action as Enter")
	}
	now = now.Add(time.Second)
	if _, command := dashboard.Update(tea.MouseClickMsg(mouseAt(t, dashboard, "[UNKNOWN] second-card"))); command != nil {
		t.Fatal("a later single click opened a shell")
	}
}

func TestDashboardMouseRequiresExplicitButtonAndScrollsDoctor(t *testing.T) {
	dashboard := newModel(t.Context(), apptest.NewHarness(t).Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 80, Height: 20})
	dashboard.Update(confirmModal{prompt: "Remove sandbox?", destructive: true, confirm: func() tea.Msg {
		return statusMessage("confirmed remove")
	}})
	outside := mouseAt(t, dashboard, "Remove sandbox?")
	_, command := dashboard.Update(tea.MouseClickMsg(outside))
	if command != nil || dashboard.topModal() == nil {
		t.Fatal("clicking the prompt activated a destructive button")
	}
	button := mouseAt(t, dashboard, "[y]")
	button.Button = tea.MouseRight
	if _, command := dashboard.Update(tea.MouseClickMsg(button)); command != nil {
		t.Fatal("right click activated a destructive button")
	}
	button.Button = tea.MouseLeft
	_, command = dashboard.Update(tea.MouseClickMsg(button))
	if command == nil || command() != statusMessage("confirmed remove") || dashboard.topModal() != nil {
		t.Fatalf("left click at (%d,%d) did not confirm; rendered button bounds: %+v", button.X, button.Y, dashboard.hits.buttons)
	}
	dashboard.Update(confirmModal{prompt: "Other destructive action?", confirm: func() tea.Msg {
		return statusMessage("confirmed other action")
	}})
	if _, command := dashboard.Update(tea.MouseClickMsg(button)); command != nil {
		t.Fatal("a stale click hit a newly opened, undrawn dialog")
	}
	dashboard.Update(tea.KeyPressMsg{Code: tea.KeyEscape})

	dashboard.activeTab = 3
	diagnostics := dashboard.tabs[3].(*doctorTab)
	for index := range 40 {
		diagnostics.checks = append(diagnostics.checks, app.DoctorCheck{Status: "ok", Name: fmt.Sprintf("check %02d", index)})
	}
	wheel := mouseAt(t, dashboard, "Prerequisite checks")
	wheel.Button = tea.MouseWheelDown
	dashboard.Update(tea.MouseWheelMsg(wheel))
	if content := dashboard.View().Content; strings.Contains(content, "Prerequisite checks") || !strings.Contains(content, "check 01") {
		t.Fatal("mouse wheel did not scroll the Doctor viewport")
	}
}

func TestDashboardMouseCancelButtonCancelsConfirmationWithoutConfirming(t *testing.T) {
	dashboard := newModel(t.Context(), apptest.NewHarness(t).Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 80, Height: 20})
	confirmed := false
	dashboard.Update(confirmModal{
		prompt: "Prune 20 stopped sandbox(es)?\nReclaims stopped-sandbox state", action: "Prune", destructive: true,
		confirm: func() tea.Msg {
			confirmed = true
			return statusMessage("pruned")
		},
	})
	cancel := mouseAt(t, dashboard, "[n] cancel (default)")
	_, command := dashboard.Update(tea.MouseClickMsg(cancel))
	if command != nil || dashboard.topModal() != nil || confirmed {
		t.Fatalf("cancel click command=%v modal=%T confirmed=%t; want no action",
			command, dashboard.topModal(), confirmed)
	}
}

func TestDashboardMouseTracksCompactSandboxRowsAcrossBreakpoint(t *testing.T) {
	dashboard := newModel(t.Context(), apptest.NewHarness(t).Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	dashboard.Update(sandboxesListedMessage{request: 1, sandboxes: []app.SandboxView{
		{ID: "sb-one", Name: "api", Phase: domain.PhaseRunning, Profile: "offline"},
		{ID: "sb-two", Name: "web", Phase: domain.PhaseRunning, Profile: "offline"},
	}})
	sandboxes := dashboard.tabs[0].(*sandboxesTab)
	for _, step := range []struct {
		width, height int
		text          string
		wantID        string
	}{
		{80, 24, "web", "sb-two"},
		{120, 30, "api", "sb-one"},
		{60, 16, "web", "sb-two"},
	} {
		dashboard.Update(tea.WindowSizeMsg{Width: step.width, Height: step.height})
		click := mouseAt(t, dashboard, step.text)
		_, command := dashboard.Update(tea.MouseClickMsg(click))
		if sandboxes.selection().ID != step.wantID || command == nil {
			t.Fatalf("click on %q at %dx%d selected %q, command=%v; want %q",
				step.text, step.width, step.height, sandboxes.selection().ID, command != nil, step.wantID)
		}
		selected, ok := command().(sandboxSelectedMessage)
		if !ok || selected.id != step.wantID {
			t.Fatalf("click on %q published %#v; want sandbox %q", step.text, command(), step.wantID)
		}
	}
}

func mouseAt(t *testing.T, dashboard *model, text string) tea.Mouse {
	t.Helper()
	for row, line := range strings.Split(dashboard.View().Content, "\n") {
		if index := strings.Index(line, text); index >= 0 {
			return tea.Mouse{X: lipgloss.Width(line[:index]), Y: row, Button: tea.MouseLeft}
		}
	}
	t.Fatalf("no visible mouse target %q", text)
	return tea.Mouse{}
}
