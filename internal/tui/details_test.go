package tui

import (
	"context"
	"fmt"
	"io"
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
		card := renderSandboxCard(dashboardTheme, app.SandboxView{ID: "test", CreatedAt: now.Add(-test.age)}, true, nil, 38, sandboxCardHeight)
		if !strings.Contains(card, test.want) {
			t.Errorf("missing age %s", test.want)
		}
	}
}

func TestSandboxInspectShowsCLIFieldsAndReturnsToList(t *testing.T) {
	harness := apptest.NewHarness(t)
	sandbox := createDashboardSandbox(t, harness, "inspect-box")
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 60, Height: 16})
	deliverDashboardCommand(dashboard, dashboard.tabs[0].init())
	if err := harness.Runtime.Remove(t.Context(), sandbox.ContainerID, true); err != nil {
		t.Fatal(err)
	}
	_, inspect := dashboard.Update(tea.KeyPressMsg{Code: 'i', Text: "i"})
	deliverDashboardCommand(dashboard, inspect)
	top := dashboard.View().Content
	for _, field := range []string{"Inspect", "ID:", "NAME: inspect-box", "PROFILE: offline", "PHASE:", "WARNING:", "runtime unreachable:", "IMAGE:"} {
		if !strings.Contains(top, field) {
			t.Errorf("missing inspect field %q", field)
		}
	}
	dashboard.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	bottom := dashboard.View().Content
	if bottom == top || !strings.Contains(bottom, "COMMIT:") || !strings.Contains(bottom, "WORKSPACE:") {
		t.Fatal("inspect could not scroll to the commit and workspace")
	}
	dashboard.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if dashboard.topModal() != nil || dashboard.selectedSandboxID != sandbox.ID {
		t.Fatal("escape did not return to the same selection")
	}
}

func TestSandboxInspectMissingShowsToastAndRefreshesList(t *testing.T) {
	harness := apptest.NewHarness(t)
	sandbox := createDashboardSandbox(t, harness, "inspect-gone")
	dashboard := newModel(t.Context(), harness.Services)
	deliverDashboardCommand(dashboard, dashboard.tabs[0].init())
	if err := harness.State.Delete(t.Context(), sandbox.ID); err != nil {
		t.Fatal(err)
	}
	_, command := dashboard.Update(tea.KeyPressMsg{Code: 'i', Text: "i"})
	deliverDashboardCommand(dashboard, command)
	screen := dashboard.View().Content
	if dashboard.topModal() != nil || dashboard.selectedSandboxID != "" ||
		!strings.Contains(screen, "SANDBOX_NOT_FOUND") || !strings.Contains(screen, "next:") {
		t.Fatal("missing sandbox did not refresh the list and explain the error")
	}
}

func TestSandboxLogsTailsFiltersAndEscapes(t *testing.T) {
	harness := apptest.NewHarness(t)
	sandbox := createDashboardSandbox(t, harness, "logs-box")
	lines := make([]string, 0, 501)
	for index := range 500 {
		lines = append(lines, fmt.Sprintf("2026-12-06T10:00:00Z item %03d", index))
	}
	lines = append(lines, "2026-12-06T10:00:01Z logs-red \x1b[31m \x1b]0;changed-title\a")
	harness.SetLogs(sandbox.ContainerID, lines...)
	if _, err := harness.Services.Sandbox.Stop(t.Context(), sandbox.ID); err != nil {
		t.Fatal(err)
	}
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 120, Height: 25})
	deliverDashboardCommand(dashboard, dashboard.tabs[0].init())
	_, command := dashboard.Update(tea.KeyPressMsg{Code: 'l', Text: "l"})
	deliverDashboardCommand(dashboard, command)
	screen := dashboard.View().Content
	if !strings.Contains(screen, "Logs: logs-box") || !strings.Contains(screen, `logs-red \x1b[31m \x1b]0;changed-title\a`) ||
		strings.Contains(screen, "2026-12-06T10:00:01Z") {
		t.Fatal("logs did not open at the tail with timestamps hidden and escapes visible")
	}
	dashboard.Update(tea.KeyPressMsg{Code: 'g', Text: "g"})
	if top := dashboard.View().Content; !strings.Contains(top, "item 001") || strings.Contains(top, "item 000") {
		t.Fatal("g did not jump to the beginning of exactly the latest 500 lines")
	}
	dashboard.Update(tea.KeyPressMsg{Code: 'G', Text: "G"})
	dashboard.Update(tea.KeyPressMsg{Code: 't', Text: "t"})
	if !strings.Contains(dashboard.View().Content, "2026-12-06T10:00:01Z logs-red") {
		t.Fatal("timestamps did not toggle on")
	}
	dashboard.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	dashboard.Update(tea.PasteMsg{Content: "logs-red"})
	dashboard.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if filtered := dashboard.View().Content; !strings.Contains(filtered, "logs-red") || strings.Contains(filtered, "item 499") {
		t.Fatal("filter did not retain only matching log lines")
	}
	dashboard.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if dashboard.topModal() != nil {
		t.Fatal("escape did not close the logs")
	}
}

func TestSandboxLogsFollowCancelsAndBoundsHistory(t *testing.T) {
	stopped := make(chan struct{}, 2)
	readLogs := func(ctx context.Context, request app.LogsRequest) error {
		if !request.Follow {
			_, err := io.WriteString(request.Out, "initial\n")
			return err
		}
		defer func() { stopped <- struct{}{} }()
		for index := range 5001 {
			if _, err := fmt.Fprintf(request.Out, "following %04d\n", index); err != nil {
				return err
			}
		}
		<-ctx.Done()
		return ctx.Err()
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	dashboard := newModel(ctx, apptest.NewHarness(t).Services)
	deliverDashboardCommand(dashboard, openSandboxLogs(ctx, app.SandboxView{ID: "test"}, readLogs))
	for _, response := range []rune{'f', tea.KeyEscape} {
		_, follow := dashboard.Update(tea.KeyPressMsg{Code: 'f', Text: "f"})
		commands, ok := follow().(tea.BatchMsg)
		if !ok {
			t.Fatal("follow did not provide a producer and reader")
		}
		go commands[0]()
		next := commands[1]
		for range 5001 {
			if next == nil {
				t.Fatal("following stopped before the producer had finished")
			}
			_, next = dashboard.Update(next())
		}
		dashboard.Update(tea.KeyPressMsg{Code: 'g', Text: "g"})
		if view := dashboard.View().Content; strings.Contains(view, "initial") ||
			strings.Contains(view, "following 0000") || !strings.Contains(view, "following 0001") {
			t.Fatal("the log viewer did not retain exactly the latest 5,000 lines")
		}
		dashboard.Update(tea.KeyPressMsg{Code: response})
		select {
		case <-stopped:
		case <-time.After(3 * time.Second):
			t.Fatal("disabling or closing follow did not cancel its context")
		}
	}
}

func TestSandboxLogsKeepFollowingUnderAnotherDialog(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	dashboard, logs := openTestLogs(t, ctx)
	dashboard.Update(tea.KeyPressMsg{Code: 'f', Text: "f"})
	stream := logs.stream
	dashboard.openModal(quitModal{})
	_, next := dashboard.Update(logBatch{stream: stream, lines: []string{"covered line"}})
	dashboard.Update(tea.KeyPressMsg{Code: 'n', Text: "n"})
	if next == nil {
		t.Fatal("the covered log viewer stopped reading its stream")
	}
	if err := stream.send(logBatch{stream: stream, lines: []string{"later line"}}); err != nil {
		t.Fatal(err)
	}
	dashboard.Update(next())
	if view := dashboard.View().Content; !strings.Contains(view, "covered line") ||
		!strings.Contains(view, "later line") || !strings.Contains(view, "follow on") {
		t.Fatalf("follow did not continue:\n%s", view)
	}
}

func TestSandboxLogsCancelStreamWithoutViewer(t *testing.T) {
	dashboard := newModel(t.Context(), apptest.NewHarness(t).Services)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stream := &logStream{ctx: ctx, cancel: cancel, batches: make(chan logBatch)}
	dashboard.Update(logBatch{stream: stream, lines: []string{"orphan"}})
	if ctx.Err() == nil {
		t.Fatal("a stream without a viewer kept its producer running")
	}
}

func TestSandboxLogsEscapeLeavesFilterEditingAndKeepsFollow(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	dashboard, logs := openTestLogs(t, ctx)
	dashboard.Update(tea.KeyPressMsg{Code: 'f', Text: "f"})
	stream := logs.stream
	dashboard.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	dashboard.Update(tea.PasteMsg{Content: "unapplied"})
	dashboard.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if dashboard.topModal() != modal(logs) || logs.input != nil || logs.filter != "" {
		t.Fatal("escape did not just abandon the filter edit")
	}
	if logs.stream != stream || stream.ctx.Err() != nil {
		t.Fatal("escape stopped following")
	}
	dashboard.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if dashboard.topModal() != nil || stream.ctx.Err() == nil {
		t.Fatal("a second escape did not close the logs")
	}
}

func openTestLogs(t *testing.T, ctx context.Context) (*model, *logsModal) {
	t.Helper()
	dashboard := newModel(ctx, apptest.NewHarness(t).Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 120, Height: 25})
	readLogs := func(context.Context, app.LogsRequest) error { return nil }
	deliverDashboardCommand(dashboard, openSandboxLogs(ctx, app.SandboxView{ID: "test"}, readLogs))
	return dashboard, dashboard.topModal().(*logsModal)
}
