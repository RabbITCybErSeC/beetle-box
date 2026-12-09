package tui

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	teatest "github.com/charmbracelet/x/exp/teatest/v2"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/app/apptest"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

func TestDashboardResponsiveLayout(t *testing.T) {
	tests := []struct{ width, height int }{{60, 16}, {80, 20}, {120, 24}, {200, 30}}
	for _, test := range tests {
		t.Run(fmt.Sprint(test.width), func(t *testing.T) {
			dashboard := newModel(t.Context(), apptest.NewHarness(t).Services)
			dashboard.Update(tea.WindowSizeMsg{Width: test.width, Height: test.height})
			dashboard.activeTab = 2
			changes := dashboard.tabs[2].(*changesTab)
			changes.sandboxID = "test-id"
			changes.openDetail("Diff", []string{"example.txt", "+content"})
			first := dashboard.View().Content
			if !strings.Contains(first, "❮ esc") || !strings.Contains(first, "? help") ||
				!strings.Contains(first, "ctrl+s settings") {
				t.Fatal("header lacks the breadcrumb, help, or settings hint")
			}
			footer := first[strings.LastIndex(first, "\n")+1:]
			if !strings.Contains(footer, "q quit") || !strings.Contains(footer, "ctrl+r refresh") {
				t.Fatal("footer dropped primary shortcuts before lower-priority hints")
			}

			dashboard.activeTab = 3
			doctor := dashboard.tabs[3].(*doctorTab)
			for index := range 40 {
				doctor.checks = append(doctor.checks, app.DoctorCheck{Status: "ok", Name: fmt.Sprintf("check %02d", index)})
			}
			top := dashboard.View().Content
			for range 50 {
				dashboard.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
			}
			bottom := dashboard.View().Content
			if !strings.Contains(top, "check 00") || strings.Contains(top, "check 39") ||
				!strings.Contains(bottom, "check 39") || strings.Contains(bottom, "check 00") {
				t.Fatal("Doctor did not scroll through its hidden rows")
			}
			for _, content := range []string{first, top, bottom} {
				assertDashboardFits(t, content, test.width, test.height)
			}
			lines := strings.Split(first+"\n\n"+top+"\n\n"+bottom+"\n", "\n")
			for index, line := range lines {
				lines[index] = strings.TrimRight(line, " ")
			}
			teatest.RequireEqualOutput(t, []byte(strings.Join(lines, "\n")))
		})
	}
}

func TestDashboardTooSmallStillAsksBeforeQuit(t *testing.T) {
	dashboard := newModel(t.Context(), apptest.NewHarness(t).Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 50, Height: 12})
	content := dashboard.View().Content
	if !strings.Contains(content, "Terminal too small (need 60×16)") || strings.Contains(content, "[1 Sandboxes]") {
		t.Fatal("undersized terminal did not show the size guard")
	}
	dashboard.Update(tea.KeyPressMsg{Code: 'q', Text: "q"})
	if !strings.Contains(dashboard.View().Content, "Quit Beetle Box? Sandboxes keep running.") {
		t.Fatal("q did not open quit confirmation below the size guard")
	}
	teatest.RequireEqualOutput(t, []byte(content+"\n"))
}

func TestSandboxCardsClampHeightToBody(t *testing.T) {
	harness := apptest.NewHarness(t)
	current := newSandboxesTab(t.Context(), harness.Services.Sandbox, harness.Services.Workspace, harness.Services.Config)
	current.update(sandboxesListedMessage{request: 1, sandboxes: []app.SandboxView{
		{ID: "one", Name: "first", Phase: domain.PhaseStopped},
		{ID: "two", Name: "second", Phase: domain.PhaseStopped},
		{ID: "three", Name: "third", Phase: domain.PhaseStopped},
	}})
	for _, height := range []int{3, 7, 10} {
		view := ansi.Strip(current.view(90, height))
		if lipgloss.Height(view) > height {
			t.Errorf("height %d: view has %d rows:\n%s", height, lipgloss.Height(view), view)
		}
		if borders := strings.Count(view, "╰"); borders != 2 {
			t.Errorf("height %d: found %d bottom borders; want 2 complete cards:\n%s", height, borders, view)
		}
	}
}

func TestFitContentExpandsTabsBeforeTruncation(t *testing.T) {
	expanded := fitContent("ab\tcd", 10, 1)
	if expanded != "ab    cd" {
		t.Fatalf("expanded = %q; want tabs rendered as four spaces", expanded)
	}
	truncated := fitContent("ab\tcd", 6, 1)
	if strings.ContainsRune(truncated, '\t') || lipgloss.Width(truncated) > 6 {
		t.Fatalf("truncated = %q; want a tab-free line within 6 columns", truncated)
	}
}

func TestDashboardModalScrollFooterAppearsOnFirstFrame(t *testing.T) {
	dashboard := newModel(t.Context(), apptest.NewHarness(t).Services)
	dashboard.tabs[0] = dashboardTestTab{stubTab{label: "Sandboxes"}}
	dashboard.Update(tea.WindowSizeMsg{Width: 60, Height: 16})
	dashboard.Update(confirmModal{prompt: strings.Repeat("long modal line\n", 30)})
	content := dashboard.View().Content
	if dashboard.modalOverflow == 0 || !strings.Contains(content, "pgup/pgdn scroll") {
		t.Fatalf("first frame did not advertise modal scrolling:\n%s", content)
	}
}

func TestDashboardToastsLeaveRoomForSandboxCards(t *testing.T) {
	harness := apptest.NewHarness(t)
	sandbox := createDashboardSandbox(t, harness, "toast-room")
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 60, Height: 20})
	deliverDashboardCommand(dashboard, dashboard.tabs[0].init())
	sandboxes := dashboard.tabs[0].(*sandboxesTab)
	sandboxes.stats[sandbox.ID] = app.ResourceStats{CPUPercent: 1}
	for range 3 {
		dashboard.Update(errorMessage{errors.New(strings.Repeat("runtime detail ", 20))})
	}
	content := dashboard.View().Content
	headerRows := strings.Count(content[:strings.Index(content, "╭")], "\n")
	if headerRows > 7 {
		t.Fatalf("toasts occupy %d header rows; want at most four:\n%s", headerRows-3, content)
	}
	if !strings.Contains(content, "CPU: 1.0%") {
		t.Fatalf("multi-line toasts crushed the sandbox card:\n%s", content)
	}
}

func TestSandboxesWideningToSplitRefreshesDetails(t *testing.T) {
	harness := apptest.NewHarness(t)
	createDashboardSandbox(t, harness, "split")
	current := newSandboxesTab(t.Context(), harness.Services.Sandbox, harness.Services.Workspace, harness.Services.Config).(*sandboxesTab)
	current.policy = harness.Services.Policy
	current.update(tea.WindowSizeMsg{Width: 80, Height: 30})
	current.update(current.init()())
	_, command := current.update(tea.WindowSizeMsg{Width: 120, Height: 30})
	if command == nil {
		t.Fatal("widening into the split layout did not reload details")
	}
	if _, ok := command().(sandboxDetailsMessage); !ok {
		t.Fatalf("details refresh returned %T", command())
	}
}

func assertDashboardFits(t *testing.T, content string, width, height int) {
	t.Helper()
	if lipgloss.Width(content) > width || lipgloss.Height(content) > height {
		t.Fatalf("layout exceeds %dx%d:\n%s", width, height, content)
	}
}
