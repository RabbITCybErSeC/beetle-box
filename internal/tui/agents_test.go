package tui

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"
	teatest "github.com/charmbracelet/x/exp/teatest/v2"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/app/apptest"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

func TestAgentBadgesCardsDetailsAndNOCOLOR(t *testing.T) {
	exitZero := 0
	sandboxes := []struct {
		name    string
		sandbox app.SandboxView
		want    string
	}{
		{"running agent", app.SandboxView{
			ID: "run", Name: "api", Phase: domain.PhaseRunning, Agent: "claude",
			SessionID: "ag-1", SessionPhase: "running",
		}, "AGENT claude [RUN]"},
		{"exited agent", app.SandboxView{
			ID: "exit0", Name: "api", Phase: domain.PhaseRunning, Agent: "claude",
			SessionID: "ag-2", SessionPhase: "exited", SessionExitCode: &exitZero,
		}, "AGENT claude [EXIT 0]"},
		{"configured agent", app.SandboxView{
			ID: "idle", Name: "api", Phase: domain.PhaseRunning, Agent: "codex",
		}, "AGENT codex [IDLE]"},
		{"session without preset", app.SandboxView{
			ID: "session", Name: "api", Phase: domain.PhaseRunning, SessionID: "ag-3", SessionPhase: "running",
		}, "AGENT session [RUN]"},
	}
	for _, test := range sandboxes {
		t.Run(test.name, func(t *testing.T) {
			card := renderSandboxCard(newTheme(themeNone), test.sandbox, true, nil, sandboxCardWidth, sandboxCardHeight+1)
			if !strings.Contains(card, test.want) {
				t.Fatalf("card missing %q:\n%s", test.want, card)
			}
			if strings.ContainsRune(card, '\x1b') {
				t.Fatalf("NO_COLOR card contained ANSI escapes: %q", card)
			}
			compact := compactSandboxLine(newTheme(themeNone), test.sandbox, true, nil, false, 60)
			if !strings.Contains(compact, test.want) {
				t.Fatalf("compact card missing %q: %q", test.want, compact)
			}
		})
	}

	plain := renderSandboxCard(newTheme(themeNone), app.SandboxView{ID: "plain", Name: "api", Phase: domain.PhaseRunning},
		false, nil, sandboxCardWidth, sandboxCardHeight)
	if strings.Contains(plain, "AGENT ") {
		t.Fatalf("sandbox without agent rendered a badge:\n%s", plain)
	}

	running := app.SandboxView{
		ID: "sb-1", Name: "api", Phase: domain.PhaseRunning, Agent: "claude",
		SessionID: "ag-1", SessionPhase: "running",
	}
	tab := &sandboxesTab{details: sandboxDetails{region: viewport.New()}, visible: []app.SandboxView{running}}
	details := ansi.Strip(tab.viewDetails(100, 30))
	for _, want := range []string{"Agent: claude", "Session: running · ag-1"} {
		if !strings.Contains(details, want) {
			t.Fatalf("details missing %q:\n%s", want, details)
		}
	}
	inspect := renderModal(openInspectView(running, newTheme(themeNone)), newTheme(themeNone), 80, 30, 0).content
	for _, want := range []string{"AGENT: claude", "SESSION: running · ag-1"} {
		if !strings.Contains(inspect, want) {
			t.Fatalf("inspect missing %q:\n%s", want, inspect)
		}
	}
	exited := running
	exited.SessionPhase = "exited"
	exited.SessionExitCode = &exitZero
	if details := ansi.Strip(tabWithSandbox(exited).viewDetails(100, 30)); !strings.Contains(details, "Session exit: 0") {
		t.Fatalf("details missing exit code:\n%s", details)
	}
	if inspect := renderModal(openInspectView(exited, newTheme(themeNone)), newTheme(themeNone), 80, 30, 0).content; !strings.Contains(inspect, "SESSION EXIT: 0") {
		t.Fatalf("inspect missing exit code:\n%s", inspect)
	}

	harness := apptest.NewHarness(t)
	for _, size := range []struct{ width, height int }{{60, 16}, {120, 30}} {
		dashboard := newModel(t.Context(), harness.Services)
		dashboard.Update(tea.ColorProfileMsg{Profile: colorprofile.ASCII})
		dashboard.Update(tea.WindowSizeMsg{Width: size.width, Height: size.height})
		dashboard.Update(sandboxesListedMessage{request: 1, sandboxes: []app.SandboxView{running, exited}})
		content := dashboard.View().Content
		assertDashboardFits(t, content, size.width, size.height)
		if strings.ContainsRune(content, '\x1b') {
			t.Fatal("NO_COLOR dashboard frame contained ANSI escapes")
		}
		if !strings.Contains(content, "AGENT claude [RUN]") {
			t.Fatalf("%dx%d view lost the running agent badge:\n%s", size.width, size.height, content)
		}
	}
}

func tabWithSandbox(sandbox app.SandboxView) *sandboxesTab {
	return &sandboxesTab{details: sandboxDetails{region: viewport.New()}, visible: []app.SandboxView{sandbox}}
}

func TestAgentPickerListsPresetsReadinessAndPreference(t *testing.T) {
	harness := apptest.NewHarness(t)
	if err := harness.Services.Credentials.Set(t.Context(), "team-claude", "anthropic", domain.NewSecret("dummy-private-key")); err != nil {
		t.Fatal(err)
	}
	sandbox := createAgentDashboardSandbox(t, harness, "picker-box", "droid", "team-claude")
	dashboard := newModel(t.Context(), harness.Services)
	sandboxes := dashboard.tabs[0].(*sandboxesTab)
	if sandboxes.agents != harness.Services.Agents {
		t.Fatal("newModel did not wire services.Agents into the Sandboxes tab")
	}
	dashboard.Update(tea.WindowSizeMsg{Width: 200, Height: 36})
	deliverDashboardCommand(dashboard, sandboxes.init())
	if sandboxes.selection().ID != sandbox.ID {
		t.Fatalf("selected sandbox = %q; want %q", sandboxes.selection().ID, sandbox.ID)
	}
	if !hasKeyHelp(sandboxes.keyHelp(), "a", "run agent") {
		t.Fatalf("running sandbox key help lacks the agent action: %+v", sandboxes.keyHelp())
	}
	if content := dashboard.View().Content; !strings.Contains(content, "a run agent") {
		t.Fatalf("footer does not advertise the agent action:\n%s", content)
	}

	_, command := dashboard.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	deliverDashboardCommand(dashboard, command)
	picker, ok := dashboard.topModal().(*agentPickerModal)
	if !ok {
		t.Fatalf("a did not open the agent picker: %T", dashboard.topModal())
	}
	specs := harness.Services.Agents.ListAgents()
	if len(picker.agents) != len(specs) {
		t.Fatalf("picker listed %d agents; want %d", len(picker.agents), len(specs))
	}
	wantSelected := slices.IndexFunc(specs, func(spec app.AgentSpec) bool { return spec.ID == "droid" })
	if picker.selected != wantSelected {
		t.Fatalf("picker selected %d; want preferred agent droid at %d", picker.selected, wantSelected)
	}
	view := picker.view()
	for _, want := range []string{
		"preferred: droid", "> [READY] droid", "[READY] claude",
		"[NO CREDENTIAL] codex", "[NO CREDENTIAL] gemini", "[READY] opencode",
		"via team-claude",
	} {
		if !strings.Contains(view, want) {
			t.Fatalf("picker missing %q:\n%s", want, view)
		}
	}
	dashboard.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	if picker.selected != wantSelected-1 {
		t.Fatalf("up moved selection to %d; want %d", picker.selected, wantSelected-1)
	}
	dashboard.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if dashboard.topModal() != nil {
		t.Fatal("escape did not close the agent picker")
	}

	plain := createDashboardSandbox(t, harness, "no-credentials")
	dashboard = newModel(t.Context(), harness.Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 120, Height: 36})
	deliverDashboardCommand(dashboard, dashboard.tabs[0].init())
	sandboxes = dashboard.tabs[0].(*sandboxesTab)
	sandboxes.visible = []app.SandboxView{plain}
	_, command = sandboxes.update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	picker, ok = command().(*agentPickerModal)
	if !ok {
		t.Fatalf("picker command returned %T", command())
	}
	if strings.Contains(picker.view(), "[READY]") || strings.Count(picker.view(), "[NO CREDENTIAL]") != len(specs) {
		t.Fatalf("ungranted sandbox annotated readiness incorrectly:\n%s", picker.view())
	}
}

func hasKeyHelp(entries []keyHelp, key, description string) bool {
	return slices.ContainsFunc(entries, func(entry keyHelp) bool {
		return entry.key == key && entry.description == description
	})
}

func TestAgentReattachRunningSessionDetachAndExitStatus(t *testing.T) {
	for _, test := range []struct {
		name        string
		probeOutput string
		probeErr    error
		want        string
		wantAttach  bool
	}{
		{
			name:        "detach",
			probeOutput: "RUNNING\n",
			want:        "Detached from agent session",
			wantAttach:  true,
		},
		{
			name:        "exit",
			probeOutput: `{"exit_code":7}`,
			want:        "AGENT_SESSION_EXITED",
		},
		{
			name:     "error",
			probeErr: errors.New("attach transport broke"),
			want:     "AGENT_SESSION_PROBE_FAILED",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			harness := apptest.NewHarness(t)
			sandbox := createAgentDashboardSandbox(t, harness, "reattach-"+test.name, "claude")
			harness.Runtime.SetExecHandler(nil)
			harness.Runtime.SetExecResult(0, "RUNNING\n", nil)
			if _, err := harness.Services.Agents.StartSession(t.Context(), app.StartAgentRequest{SandboxID: sandbox.ID, Agent: "claude"}); err != nil {
				t.Fatal(err)
			}

			dashboard := newModel(t.Context(), harness.Services)
			dashboard.refreshInterval = time.Hour
			program := teatest.NewTestModel(t, dashboard, teatest.WithInitialTermSize(160, 30),
				teatest.WithProgramOptions(tea.WithColorProfile(colorprofile.ASCII)))
			t.Cleanup(func() { _ = program.Quit() })
			waitForText(t, program, "AGENT claude [RUN]")
			harness.Runtime.SetExecResult(0, test.probeOutput, test.probeErr)
			program.Type("a")
			waitForText(t, program, test.want)
			if test.wantAttach {
				foundAttach := false
				for _, call := range harness.Runtime.ExecCalls() {
					if len(call.Request.Command) >= 2 && call.Request.Command[1] == "attach" {
						foundAttach = true
						if !call.Request.TTY || call.Request.Stdin == nil || call.Request.Stdout == nil || call.Request.Stderr == nil {
							t.Fatalf("attach request missing TTY/streams: %+v", call.Request)
						}
					}
				}
				if !foundAttach {
					t.Fatal("a on a running session did not hand off to AttachSession")
				}
			}
			final := finishSandboxesTest(t, program)
			if !strings.Contains(latestNotification(final), test.want) {
				t.Fatalf("notification = %q; want %q", latestNotification(final), test.want)
			}
		})
	}
}

func TestAgentPickerStartsAndAttachesChosenAgent(t *testing.T) {
	harness := apptest.NewHarness(t)
	createDashboardSandbox(t, harness, "agent-flow")
	harness.Runtime.SetExecHandler(nil)
	harness.Runtime.SetExecResult(0, "RUNNING\n", nil)
	dashboard := newModel(t.Context(), harness.Services)
	program := teatest.NewTestModel(t, dashboard, teatest.WithInitialTermSize(180, 30),
		teatest.WithProgramOptions(tea.WithColorProfile(colorprofile.ASCII)))
	t.Cleanup(func() { _ = program.Quit() })
	waitForText(t, program, "[RUN]")
	program.Type("a")
	waitForText(t, program, "Run agent")
	program.Send(tea.KeyPressMsg{Code: tea.KeyDown})
	program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	waitForText(t, program, "Detached from agent session")
	foundSupervise, foundAttach := false, false
	for _, call := range harness.Runtime.ExecCalls() {
		if len(call.Request.Command) >= 2 && call.Request.Command[1] == "supervise" {
			foundSupervise = true
			if !slices.Contains(call.Request.Command, "codex") {
				t.Fatalf("supervise command = %v; want selected codex preset", call.Request.Command)
			}
		}
		if len(call.Request.Command) >= 2 && call.Request.Command[1] == "attach" {
			foundAttach = true
			if call.Request.Stdin == nil || call.Request.Stdout == nil || call.Request.Stderr == nil {
				t.Fatalf("attach request did not receive terminal streams: %+v", call.Request)
			}
		}
	}
	if !foundSupervise {
		t.Fatal("Enter did not start the selected agent")
	}
	if !foundAttach {
		t.Fatal("started session was not attached")
	}
	if final := finishSandboxesTest(t, program); latestNotification(final) != "Detached from agent session" {
		t.Fatalf("notification = %q", latestNotification(final))
	}
}

func TestAgentExternalTerminalAttachAndPickerStart(t *testing.T) {
	harness := apptest.NewHarness(t)
	sandbox := createDashboardSandbox(t, harness, "external-agent")
	dashboard := newModel(t.Context(), harness.Services)
	sandboxes := dashboard.tabs[0].(*sandboxesTab)
	sandboxes.launchExternal = true
	sandboxes.terminalArgv = `["/bin/echo","-e"]`
	beetle, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var started []string
	sandboxes.startTerminal = func(path string, args ...string) error {
		started = append([]string{path}, args...)
		return nil
	}
	withSession := sandbox
	withSession.Agent = "claude"
	withSession.SessionID = "ag-1"
	withSession.SessionPhase = "running"
	sandboxes.visible = []app.SandboxView{withSession}
	_, command := sandboxes.update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	if command == nil {
		t.Fatal("a on an active session did not prepare an external attach")
	}
	want := []string{"/bin/echo", "-e", beetle, "attach", sandbox.ID}
	if message := command(); message != successMessage("Opened agent in external terminal") {
		t.Fatalf("external attach returned %#v", message)
	}
	if !slices.Equal(started, want) {
		t.Fatalf("external attach argv = %q; want %q", started, want)
	}

	fresh := createDashboardSandbox(t, harness, "external-picker")
	sandboxes.visible = []app.SandboxView{fresh}
	started = nil
	harness.Runtime.SetExecHandler(nil)
	harness.Runtime.SetExecResult(0, "RUNNING\n", nil)
	_, pickerCommand := sandboxes.update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	picker, ok := pickerCommand().(*agentPickerModal)
	if !ok {
		t.Fatalf("a without an active session opened %T; want picker", pickerCommand())
	}
	_, startCommand := picker.update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if startCommand == nil {
		t.Fatal("picker Enter did not start the agent")
	}
	startedMessage, ok := startCommand().(agentStartedMessage)
	if !ok {
		t.Fatalf("start command returned %T", startCommand())
	}
	_, attachCommand := sandboxes.update(startedMessage)
	if attachCommand == nil {
		t.Fatal("started agent did not prepare an external attach")
	}
	if message := attachCommand(); message != successMessage("Opened agent in external terminal") {
		t.Fatalf("external picker attach returned %#v", message)
	}
	want = []string{"/bin/echo", "-e", beetle, "attach", fresh.ID}
	if !slices.Equal(started, want) {
		t.Fatalf("external picker argv = %q; want %q", started, want)
	}

	if _, err := harness.Services.Sandbox.Stop(t.Context(), fresh.ID); err != nil {
		t.Fatal(err)
	}
	message := sandboxes.openExternalTerminalCommand(fresh.ID, "attach", "agent")()
	failure, ok := message.(errorMessage)
	if !ok {
		t.Fatalf("stopped sandbox returned %#v; want error", message)
	}
	var appError *domain.AppError
	if !errors.As(failure.err, &appError) || appError.Code != "SANDBOX_NOT_RUNNING" {
		t.Fatalf("error = %v; want SANDBOX_NOT_RUNNING", failure.err)
	}
}

func TestStaleAgentStartedMessageDoesNotHijackTerminal(t *testing.T) {
	harness := apptest.NewHarness(t)
	sandbox := createDashboardSandbox(t, harness, "stale-start")
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	originContext := dashboard.dialogContext

	// Simulate switching away or opening another modal before StartSession completes.
	dashboard.openModal(confirmModal{action: "Delete", prompt: "Delete sandbox?"})
	staleMsg := dialogResult{
		context: originContext,
		message: agentStartedMessage{
			sandboxID: sandbox.ID,
			agent:     "claude",
			view:      app.AgentSessionView{SandboxID: sandbox.ID, Agent: "claude", SessionID: "ag-1", SessionPhase: "running"},
		},
	}
	_, command := dashboard.Update(staleMsg)
	if command == nil {
		t.Fatal("stale agentStartedMessage did not notify or refresh")
	}
	if dashboard.topModal() == nil {
		t.Fatal("stale agentStartedMessage closed the active modal")
	}
	if got := latestNotification(dashboard); !strings.Contains(got, "background") {
		t.Fatalf("stale agentStartedMessage notification = %q; want background notice", got)
	}
}

func TestAgentStoppedSandboxShowsNextStep(t *testing.T) {
	harness := apptest.NewHarness(t)
	sandbox := createDashboardSandbox(t, harness, "stopped-agent")
	if _, err := harness.Services.Sandbox.Stop(t.Context(), sandbox.ID); err != nil {
		t.Fatal(err)
	}
	dashboard := newModel(t.Context(), harness.Services)
	sandboxes := dashboard.tabs[0].(*sandboxesTab)
	sandboxes.visible = []app.SandboxView{sandbox}
	sandboxes.visible[0].Phase = domain.PhaseStopped
	_, command := sandboxes.update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	if command == nil {
		t.Fatal("a on a stopped sandbox did not report a next step")
	}
	failure, ok := command().(errorMessage)
	if !ok {
		t.Fatalf("stopped sandbox returned %T; want error", command())
	}
	var appError *domain.AppError
	if !errors.As(failure.err, &appError) || appError.Code != "SANDBOX_NOT_RUNNING" || appError.NextStep == "" {
		t.Fatalf("error = %#v; want SANDBOX_NOT_RUNNING with next step", failure.err)
	}
}

func TestAgentTUIStartAttachAndExitReconcileWithServices(t *testing.T) {
	harness := apptest.NewHarness(t)
	sandbox := createAgentDashboardSandbox(t, harness, "real-agent", "claude")
	harness.Runtime.SetExecHandler(nil)
	harness.Runtime.SetExecResult(0, "RUNNING\n", nil)
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.refreshInterval = time.Hour
	program := teatest.NewTestModel(t, dashboard, teatest.WithInitialTermSize(180, 30),
		teatest.WithProgramOptions(tea.WithColorProfile(colorprofile.ASCII)))
	t.Cleanup(func() { _ = program.Quit() })
	waitForText(t, program, "AGENT claude [IDLE]")
	program.Type("a")
	waitForText(t, program, "Run agent")
	program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	waitForSandboxText(t, program, "Detached from agent session", "running · ag-")
	status, err := harness.Services.Agents.SessionStatus(t.Context(), sandbox.ID)
	if err != nil || status.SessionPhase != "running" || status.SessionID == "" {
		t.Fatalf("session status after attach = %+v, %v", status, err)
	}

	harness.Runtime.SetExecResult(0, `{"exit_code":7}`, nil)
	program.Type("a")
	waitForSandboxText(t, program, "AGENT_SESSION_EXITED", "exited · ag-")
	status, err = harness.Services.Agents.SessionStatus(t.Context(), sandbox.ID)
	if err != nil || status.SessionPhase != "exited" || status.SessionExitCode == nil || *status.SessionExitCode != 7 {
		t.Fatalf("session status after exit = %+v, %v", status, err)
	}
	final := finishSandboxesTest(t, program)
	if !strings.Contains(final.View().Content, "AGENT claude [EXIT 7]") ||
		!strings.Contains(latestNotification(final), "AGENT_SESSION_EXITED") {
		t.Fatalf("final dashboard lost exit badge or error: %q\n%s", latestNotification(final), final.View().Content)
	}
}

func TestAgentPickerFitsMinimumAndWideLayouts(t *testing.T) {
	harness := apptest.NewHarness(t)
	sandbox := app.SandboxView{ID: "sb-picker", Name: "api", Phase: domain.PhaseRunning, Agent: "claude", Credentials: []string{"team-claude"}}
	specs := harness.Services.Agents.ListAgents()
	rows := []app.Credential{{Name: "team-claude", Provider: "anthropic"}}
	for _, size := range []struct{ width, height int }{{60, 16}, {120, 30}} {
		t.Run(fmt.Sprintf("%dx%d", size.width, size.height), func(t *testing.T) {
			dashboard := newModel(t.Context(), harness.Services)
			dashboard.Update(tea.ColorProfileMsg{Profile: colorprofile.ASCII})
			dashboard.Update(tea.WindowSizeMsg{Width: size.width, Height: size.height})
			picker := newAgentPickerModal(sandbox, specs, rows, func(app.AgentSpec) tea.Cmd { return nil })
			dashboard.openModal(picker)
			content := dashboard.View().Content
			assertDashboardFits(t, content, size.width, size.height)
			if strings.ContainsRune(content, '\x1b') {
				t.Fatal("NO_COLOR picker contained ANSI escapes")
			}
			flat := flatLayout(content)
			for _, want := range []string{"Run agent", "preferred: claude", "[READY] claude", "[NO CREDENTIAL] codex", "up/down: select", "enter: start & attach"} {
				if !strings.Contains(flat, want) {
					t.Fatalf("picker %dx%d missing %q:\n%s", size.width, size.height, want, content)
				}
			}
			dashboard.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
			moved := dashboard.View().Content
			assertDashboardFits(t, moved, size.width, size.height)
		})
	}
}

func createAgentDashboardSandbox(t *testing.T, harness *apptest.Harness, name, agent string, credentials ...string) app.SandboxView {
	t.Helper()
	repo, commit := apptest.InitGitRepo(t, map[string]string{"README.md": "agent test\n"})
	result, err := harness.Services.Sandbox.Create(t.Context(), app.CreateSandboxRequest{
		Name: name, RepoPath: repo, Commit: commit, Agent: agent, Credentials: credentials,
	})
	if err != nil {
		t.Fatal(err)
	}
	return result.Sandbox
}
