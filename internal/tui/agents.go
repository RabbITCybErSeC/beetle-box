package tui

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

const (
	agentSessionRunning = "running"
	agentSessionExited  = "exited"
	agentPickerHint     = "up/down: select · enter: start & attach · esc: cancel"
)

// agentAttach adapts the supervised agent attach call to tea.ExecCommand so it
// shares sandboxShell's terminal handoff and VT reset behavior.
type agentAttach struct {
	ctx     context.Context
	attach  func(context.Context, app.AttachAgentRequest) (app.AgentSessionView, error)
	request app.AttachAgentRequest
	view    app.AgentSessionView
}

func (command *agentAttach) Run() error {
	view, err := command.attach(command.ctx, command.request)
	command.view = view
	return err
}

func (command *agentAttach) SetStdin(input io.Reader)   { command.request.Stdin = input }
func (command *agentAttach) SetStdout(output io.Writer) { command.request.Stdout = output }
func (command *agentAttach) SetStderr(output io.Writer) { command.request.Stderr = output }

type agentPickerModal struct {
	sandbox  app.SandboxView
	agents   []app.AgentSpec
	ready    map[string]bool
	matches  map[string][]string
	selected int
	follow   bool
	start    func(app.AgentSpec) tea.Cmd
}

func newAgentPickerModal(sandbox app.SandboxView, agents []app.AgentSpec, credentials []app.Credential,
	start func(app.AgentSpec) tea.Cmd) *agentPickerModal {
	granted := make(map[string]bool, len(sandbox.Credentials))
	for _, name := range sandbox.Credentials {
		granted[name] = true
	}
	providers := make(map[string]string, len(credentials))
	for _, row := range credentials {
		if granted[row.Name] {
			providers[row.Name] = row.Provider
		}
	}
	ready := make(map[string]bool, len(agents))
	matches := make(map[string][]string, len(agents))
	for _, spec := range agents {
		names := make([]string, 0, len(providers))
		for name, provider := range providers {
			if slices.Contains(spec.Providers, provider) {
				names = append(names, name)
			}
		}
		slices.Sort(names)
		matches[spec.ID] = names
		ready[spec.ID] = len(names) > 0
	}
	picker := &agentPickerModal{sandbox: sandbox, agents: agents, ready: ready, matches: matches, start: start}
	if sandbox.Agent != "" {
		if index := slices.IndexFunc(agents, func(spec app.AgentSpec) bool { return spec.ID == sandbox.Agent }); index >= 0 {
			picker.selected = index
		}
	}
	return picker
}

func (picker *agentPickerModal) update(message tea.Msg) (modal, tea.Cmd) {
	if _, ok := message.(tea.WindowSizeMsg); ok {
		picker.follow = true
		return picker, nil
	}
	key, ok := message.(tea.KeyPressMsg)
	if !ok {
		return picker, nil
	}
	switch key.String() {
	case "esc", "ctrl+c", "ctrl+d":
		return nil, nil
	case "up", "k", "down", "j":
		if len(picker.agents) != 0 {
			picker.selected = moveCursor(key.String(), picker.selected, len(picker.agents))
			picker.follow = true
		}
	case "enter":
		if len(picker.agents) == 0 || picker.start == nil {
			return nil, nil
		}
		spec := picker.agents[picker.selected]
		return nil, picker.start(spec)
	}
	return picker, nil
}

func (picker *agentPickerModal) view() string {
	lines := []string{picker.title()}
	lines = append(lines, picker.rowLines()...)
	lines = append(lines, agentPickerHint)
	return strings.Join(lines, "\n")
}

func (picker *agentPickerModal) modalSections(int) (header, body, footer []string) {
	return []string{picker.title()}, picker.rowLines(), []string{agentPickerHint}
}

func (picker *agentPickerModal) modalSelectionLine() (int, bool) {
	follow := picker.follow
	picker.follow = false
	if !follow || picker.selected < 0 || picker.selected >= len(picker.agents) {
		return -1, false
	}
	return picker.selected, true
}

func (picker *agentPickerModal) title() string {
	title := "Run agent · " + safeText(sandboxTitle(picker.sandbox))
	if picker.sandbox.Agent != "" {
		title += " · preferred: " + safeText(picker.sandbox.Agent)
	}
	return title
}

func (picker *agentPickerModal) rowLines() []string {
	lines := make([]string, 0, len(picker.agents))
	for index, spec := range picker.agents {
		badge := "[NO CREDENTIAL]"
		if picker.ready[spec.ID] {
			badge = "[READY]"
		}
		label := badge + " " + safeText(spec.ID) + " · " + safeText(spec.Name)
		if len(spec.Providers) > 0 {
			label += " · " + safeText(strings.Join(spec.Providers, "/"))
		}
		if names := picker.matches[spec.ID]; len(names) > 0 {
			safeNames := make([]string, 0, len(names))
			for _, name := range names {
				safeNames = append(safeNames, safeText(name))
			}
			label += " · via " + strings.Join(safeNames, ", ")
		}
		lines = append(lines, selectionMarker(index == picker.selected)+label)
	}
	return lines
}

func (sandboxes *sandboxesTab) openAgentPicker(selected app.SandboxView) tea.Cmd {
	start := func(spec app.AgentSpec) tea.Cmd {
		return sandboxes.startAgent(selected.ID, spec.ID)
	}
	return func() tea.Msg {
		if sandboxes.agents == nil {
			return errorMessage{&domain.AppError{
				Code: "AGENT_UNAVAILABLE", Message: "agent service is unavailable",
				ExitCode: domain.ExitPrerequisiteError,
			}}
		}
		specs := sandboxes.agents.ListAgents()
		if len(specs) == 0 {
			return statusMessage("No agent presets available")
		}
		var credentials []app.Credential
		if sandboxes.credentials != nil && len(selected.Credentials) != 0 {
			listed, err := sandboxes.credentials.List(sandboxes.ctx)
			if err != nil {
				return errorMessage{err}
			}
			credentials = listed
		}
		return newAgentPickerModal(selected, specs, credentials, start)
	}
}

func (sandboxes *sandboxesTab) startAgent(sandboxID, agent string) tea.Cmd {
	ctx, service := sandboxes.ctx, sandboxes.agents
	return func() tea.Msg {
		if service == nil {
			return agentStartedMessage{sandboxID: sandboxID, agent: agent, err: &domain.AppError{
				Code: "AGENT_UNAVAILABLE", Message: "agent service is unavailable",
				ExitCode: domain.ExitPrerequisiteError,
			}}
		}
		view, err := service.StartSession(ctx, app.StartAgentRequest{SandboxID: sandboxID, Agent: agent})
		return agentStartedMessage{sandboxID: sandboxID, agent: agent, view: view, err: err}
	}
}

func (sandboxes *sandboxesTab) attachAgent(sandboxID string) tea.Cmd {
	ctx, service := sandboxes.ctx, sandboxes.agents
	command := &agentAttach{
		ctx: ctx,
		attach: func(ctx context.Context, req app.AttachAgentRequest) (app.AgentSessionView, error) {
			if service == nil {
				return app.AgentSessionView{}, &domain.AppError{
					Code: "AGENT_UNAVAILABLE", Message: "agent service is unavailable",
					ExitCode: domain.ExitPrerequisiteError,
				}
			}
			return service.AttachSession(ctx, req)
		},
		request: app.AttachAgentRequest{SandboxID: sandboxID},
	}
	return execWithTerminalHandoff(command, func(err error) tea.Msg {
		if err != nil {
			return errorMessage{err}
		}
		if command.view.SessionPhase == agentSessionExited {
			return statusMessage(agentExitMessage(command.view))
		}
		return statusMessage("Detached from agent session")
	})
}

func agentExitMessage(view app.AgentSessionView) string {
	if view.SessionExitCode != nil {
		return fmt.Sprintf("Agent exited with status %d", *view.SessionExitCode)
	}
	return "Agent exited"
}

func agentLaunchNotRunningError(sandbox app.SandboxView) *domain.AppError {
	return &domain.AppError{
		Code:     "SANDBOX_NOT_RUNNING",
		Message:  fmt.Sprintf("sandbox %q is %s (must be running to launch an agent)", sandbox.ID, sandbox.Phase),
		NextStep: "resume or start the sandbox before launching an agent",
		ExitCode: domain.ExitRuntimeExecError,
	}
}

func hasAgentInfo(sandbox app.SandboxView) bool {
	return sandbox.Agent != "" || sandbox.SessionAgent != "" || sandbox.SessionID != "" ||
		sandbox.SessionPhase != "" || sandbox.SessionExitCode != nil
}

func agentDisplayName(sandbox app.SandboxView) string {
	if sandbox.SessionAgent != "" {
		return sandbox.SessionAgent
	}
	if sandbox.Agent != "" {
		return sandbox.Agent
	}
	return "session"
}

func agentPhaseBadge(sandbox app.SandboxView) string {
	switch sandbox.SessionPhase {
	case agentSessionRunning:
		return "[RUN]"
	case agentSessionExited:
		if sandbox.SessionExitCode != nil {
			return fmt.Sprintf("[EXIT %d]", *sandbox.SessionExitCode)
		}
		return "[EXIT]"
	default:
		return "[IDLE]"
	}
}

func (palette theme) agentBadge(sandbox app.SandboxView) string {
	if !hasAgentInfo(sandbox) {
		return ""
	}
	label := "AGENT " + safeText(agentDisplayName(sandbox)) + " " + agentPhaseBadge(sandbox)
	if sandbox.SessionPhase == agentSessionRunning {
		return palette.info.Render(label)
	}
	return palette.inactive.Render(label)
}

func agentMetadataLines(sandbox app.SandboxView, uppercase bool) []string {
	if !hasAgentInfo(sandbox) {
		return nil
	}
	agent := agentDisplayName(sandbox)
	session := "none"
	if sandbox.SessionPhase != "" {
		session = safeText(sandbox.SessionPhase)
	}
	if sandbox.SessionID != "" {
		session += " · " + safeText(sandbox.SessionID)
	}
	agentLabel, sessionLabel, exitLabel := "Agent: ", "Session: ", "Session exit: "
	if uppercase {
		agentLabel, sessionLabel, exitLabel = "AGENT: ", "SESSION: ", "SESSION EXIT: "
	}
	lines := []string{agentLabel + safeText(agent), sessionLabel + session}
	if sandbox.SessionExitCode != nil {
		lines = append(lines, fmt.Sprintf("%s%d", exitLabel, *sandbox.SessionExitCode))
	}
	return lines
}
