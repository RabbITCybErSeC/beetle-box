package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	teatest "github.com/charmbracelet/x/exp/teatest/v2"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/app/apptest"
)

func TestSandboxDetailsLayout(t *testing.T) {
	harness := apptest.NewHarness(t)
	sandbox := createDashboardSandbox(t, harness, "details-box")
	event := app.ActivityEvent{ID: "details-event", SandboxID: sandbox.ID, Kind: "test.activity", Message: "ready for review"}
	if err := harness.Events.Append(t.Context(), event); err != nil {
		t.Fatal(err)
	}
	for _, width := range []int{120, 80} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			dashboard := newModel(t.Context(), harness.Services)
			dashboard.Update(tea.WindowSizeMsg{Width: width, Height: 30})
			current := dashboard.tabs[0].(*sandboxesTab)
			deliverDashboardCommand(dashboard, current.init())
			view := dashboard.View().Content
			for _, text := range []string{"+ New Sandbox", "Age:"} {
				if !strings.Contains(view, text) {
					t.Errorf("missing %q", text)
				}
			}
			if width == 120 {
				for _, text := range []string{"Sandbox details", sandbox.Profile + "@" + string(sandbox.Revision), "ready for review", "Proxy:"} {
					if !strings.Contains(view, text) {
						t.Errorf("missing %q", text)
					}
				}
			} else if strings.Contains(view, "Sandbox details") {
				t.Error("narrow grid showed the details pane")
			}
			if t.Failed() {
				t.FailNow()
			}
			current.visible[0].CreatedAt = time.Time{}
			current.visible[0].ID = "sandbox-id"
			current.visible[0].SnapshotCommit = "snapshot-commit"
			current.visible[0].WorkspacePath = "/checkout/box"
			current.stats["sandbox-id"] = current.stats[sandbox.ID]
			current.details.result.activity = []app.ActivityEvent{event}
			view = dashboard.View().Content
			lines := strings.Split(view, "\n")
			for index, line := range lines {
				lines[index] = strings.TrimRight(line, " ")
			}
			teatest.RequireEqualOutput(t, []byte(strings.Join(lines, "\n")+"\n"))
		})
	}
}

func TestSandboxCreateCardOpensFromKeyboardAndMouse(t *testing.T) {
	for _, mouse := range []bool{false, true} {
		dashboard := newModel(t.Context(), apptest.NewHarness(t).Services)
		dashboard.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
		deliverDashboardCommand(dashboard, dashboard.tabs[0].init())
		var command tea.Cmd
		if mouse {
			_, command = dashboard.Update(tea.MouseClickMsg(mouseAt(t, dashboard, "+ New Sandbox")))
		} else {
			_, command = dashboard.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		}
		deliverDashboardCommand(dashboard, command)
		if !strings.Contains(dashboard.View().Content, "Repo path:") {
			t.Errorf("create card did not open the wizard (mouse: %v)", mouse)
		}
	}
}

func TestSandboxDetailsDiscardsAResponseFromPreviousSelection(t *testing.T) {
	harness := apptest.NewHarness(t)
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	sandboxes := dashboard.tabs[0].(*sandboxesTab)
	first := createDashboardSandbox(t, harness, "first")
	second := createDashboardSandbox(t, harness, "second")
	sandboxes.visible = []app.SandboxView{first, second}
	_, request := sandboxes.update(sandboxSelectedMessage{id: first.ID})
	if request == nil {
		t.Fatal("wide selection did not load details")
	}
	sandboxes.selected = 1
	if _, command := sandboxes.update(sandboxSelectedMessage{id: second.ID}); command != nil {
		t.Fatal("new selection started a second request before the first finished")
	}
	_, next := sandboxes.update(request())
	if next == nil || sandboxes.details.result.id != "" {
		t.Fatal("a stale result did not release and advance the request")
	}
	sandboxes.update(next())
	if sandboxes.details.result.id != second.ID {
		t.Fatal("the current selection's details did not load")
	}
}

func TestSandboxAge(t *testing.T) {
	now := time.Now()
	for _, test := range []struct {
		age  time.Duration
		want string
	}{{2 * time.Minute, "2m"}, {3 * time.Hour, "3h"}, {4 * 24 * time.Hour, "4d"}} {
		card := renderSandboxCard(dashboardTheme, app.SandboxView{ID: "test", CreatedAt: now.Add(-test.age)}, true, nil, 38)
		if !strings.Contains(card, test.want) {
			t.Errorf("missing age %s", test.want)
		}
	}
}
