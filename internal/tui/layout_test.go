package tui

import (
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	teatest "github.com/charmbracelet/x/exp/teatest/v2"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/app/apptest"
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
				strings.Contains(first, "ctrl+s settings") {
				t.Fatal("header lacks the breadcrumb/help or advertises unavailable settings")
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

func assertDashboardFits(t *testing.T, content string, width, height int) {
	t.Helper()
	if lipgloss.Width(content) > width || lipgloss.Height(content) > height {
		t.Fatalf("layout exceeds %dx%d:\n%s", width, height, content)
	}
}
