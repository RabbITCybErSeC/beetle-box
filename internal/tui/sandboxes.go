package tui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

const (
	sandboxCardWidth  = 38
	sandboxCardGap    = "  "
	sandboxCardHeight = 10
	sandboxSplitWidth = 100
	// A hung runtime call must not freeze a card's numbers forever.
	statsTimeout = 10 * time.Second
)

type sandboxesTab struct {
	tabDisplay
	ctx                      context.Context
	service                  *app.SandboxService
	workspaces               *app.WorkspaceService
	config                   *app.ConfigService
	credentials              *app.CredentialService
	agents                   *app.AgentService
	policy                   *app.PolicyService
	sandboxes                []app.SandboxView
	visible                  []app.SandboxView
	filter                   string
	selected                 int
	createdID                string
	stats                    map[string]app.ResourceStats
	statsInFlight            map[string]bool
	statsFailed              map[string]bool
	listRequest, appliedList uint64
	warning                  string
	reviewingWorkspace       bool
	cardHits                 []cardHit
	details                  sandboxDetails
	launchExternal           bool
	terminalArgv             string
	startTerminal            func(path string, args ...string) error
	lifecyclePendingID       string
	lifecyclePendingNotice   string
}

type sandboxDetails struct {
	id         string
	generation uint64
	inFlight   bool
	pending    bool
	result     sandboxDetailsMessage
	region     viewport.Model
}

type sandboxDetailsMessage struct {
	id         string
	generation uint64
	policy     app.EffectivePolicy
	activity   []app.ActivityEvent
}

type sandboxesListedMessage struct {
	request   uint64
	sandboxes []app.SandboxView
	status    string
}

type sandboxStatsMessage struct {
	id    string
	stats app.ResourceStats
	err   error
}

type sandboxLifecycleMessage struct {
	sandbox   app.SandboxView
	removedID string
	status    string
	err       error
}

type sandboxApprovalPromptMessage struct{ dialog confirmModal }

type sandboxCreatedMessage struct{ id string }

type sandboxWorkspaceReviewMessage struct {
	id          string
	reset       bool
	changed     int
	unsupported int
	err         error
}

type sandboxShell struct {
	ctx      context.Context
	service  *app.SandboxService
	request  app.ExecRequest
	exitCode int
}

func newSandboxesTab(ctx context.Context, service *app.SandboxService, workspaces *app.WorkspaceService, config *app.ConfigService) tab {
	region := viewport.New()
	region.SoftWrap = true
	return &sandboxesTab{
		ctx: ctx, service: service, workspaces: workspaces, config: config,
		stats: make(map[string]app.ResourceStats), statsInFlight: make(map[string]bool), statsFailed: make(map[string]bool),
		details:       sandboxDetails{region: region},
		startTerminal: startExternalTerminal,
	}
}

func (*sandboxesTab) title() string { return "Sandboxes" }

func (sandboxes *sandboxesTab) init() tea.Cmd {
	return sandboxes.list("")
}

func (sandboxes *sandboxesTab) list(status string) tea.Cmd {
	sandboxes.listRequest++
	request := sandboxes.listRequest
	return func() tea.Msg {
		listed, err := sandboxes.service.List(sandboxes.ctx)
		if err != nil {
			return errorMessage{err}
		}
		return sandboxesListedMessage{request: request, sandboxes: listed, status: status}
	}
}

func (sandboxes *sandboxesTab) update(message tea.Msg) (tab, tea.Cmd) {
	previous := sandboxes.selection()
	switch message := message.(type) {
	case tea.WindowSizeMsg:
		wasSplit := sandboxes.isSplit(sandboxes.bodyWidth())
		sandboxes.width = max(1, message.Width-sandboxes.colors().panel.GetHorizontalFrameSize())
		if !wasSplit && sandboxes.isSplit(sandboxes.bodyWidth()) {
			return sandboxes, sandboxes.refreshDetails()
		}
	case tickMessage:
		return sandboxes, sandboxes.init()
	case profilesChangedMessage:
		return sandboxes, sandboxes.init()
	case sandboxSelectedMessage:
		if message.id == previous.ID {
			return sandboxes, sandboxes.refreshDetails()
		}
	case sandboxDetailsMessage:
		sandboxes.details.inFlight = false
		pending := sandboxes.details.pending
		sandboxes.details.pending = false
		if message.id == previous.ID && message.generation == sandboxes.details.generation {
			sandboxes.details.result = message
			if !pending {
				return sandboxes, nil
			}
		}
		return sandboxes, sandboxes.refreshDetails()
	case doctorPrunedMessage:
		if len(message.result.Removed) == 0 {
			return sandboxes, nil
		}
		// Invalidate older lists and clear the selection without waiting for the refresh.
		sandboxes.appliedList = sandboxes.listRequest
		sandboxes.sandboxes = slices.DeleteFunc(sandboxes.sandboxes, func(sandbox app.SandboxView) bool {
			return slices.Contains(message.result.Removed, sandbox.ID)
		})
		sandboxes.applyFilter(previous.ID)
		return sandboxes, tea.Batch(sandboxes.refreshSelection(previous), sandboxes.init())
	case agentStartedMessage:
		if message.err != nil {
			return sandboxes, func() tea.Msg { return errorMessage{message.err} }
		}
		if message.view.SessionPhase == agentSessionRunning {
			if sandboxes.launchExternal {
				return sandboxes, sandboxes.openExternalTerminalCommand(message.sandboxID, "attach", "agent")
			}
			return sandboxes, sandboxes.attachAgent(message.sandboxID)
		}
		return sandboxes, tea.Batch(sandboxes.init(), func() tea.Msg {
			return statusMessage(agentExitMessage(message.view))
		})
	case sandboxLifecycleMessage:
		sandboxes.clearLifecyclePending()
		if message.err != nil {
			return sandboxes, func() tea.Msg { return errorMessage{message.err} }
		}
		if message.removedID != "" || message.sandbox.ID != "" {
			// A list initiated before this mutation may still show the old phase.
			sandboxes.appliedList = sandboxes.listRequest
			sandboxes.sandboxes = slices.DeleteFunc(sandboxes.sandboxes, func(sandbox app.SandboxView) bool {
				return sandbox.ID == message.removedID
			})
			for index, sandbox := range sandboxes.sandboxes {
				if sandbox.ID == message.sandbox.ID {
					sandboxes.sandboxes[index] = message.sandbox
					break
				}
			}
			sandboxes.applyFilter(previous.ID)
		}
		return sandboxes, tea.Batch(sandboxes.refreshSelection(previous), sandboxes.list(message.status))
	case sandboxCreatedMessage:
		sandboxes.createdID = message.id
		return sandboxes, sandboxes.init()
	case sandboxWorkspaceReviewMessage:
		sandboxes.reviewingWorkspace = false
		return sandboxes, sandboxes.confirmWorkspaceAction(previous, message)
	case sandboxInspectedMessage:
		if message.err == nil {
			if message.sandbox.ID != previous.ID {
				return sandboxes, func() tea.Msg { return statusMessage("Inspect result not shown: the selection changed.") }
			}
			dialog := openInspectView(message.sandbox, sandboxes.colors())
			return sandboxes, func() tea.Msg { return dialog }
		}
		err, missing := inspectFailure(message.err)
		report := func() tea.Msg { return errorMessage{err} }
		if missing {
			return sandboxes, tea.Batch(report, sandboxes.init())
		}
		return sandboxes, report
	case sandboxesListedMessage:
		if message.request <= sandboxes.appliedList {
			return sandboxes, nil
		}
		sandboxes.appliedList = message.request
		sandboxes.sandboxes = message.sandboxes
		commands := []tea.Cmd{sandboxes.applyListSelection(previous)}
		if message.status != "" {
			commands = append(commands, func() tea.Msg { return successMessage(message.status) })
		}
		return sandboxes, tea.Batch(append(commands, sandboxes.refreshStats()...)...)
	case sandboxStatsMessage:
		delete(sandboxes.statsInFlight, message.id)
		if !sandboxes.isRunning(message.id) {
			return sandboxes, nil
		}
		if message.err != nil {
			// Report a failure once instead of on every refresh, so it never hides newer status.
			if sandboxes.statsFailed[message.id] {
				return sandboxes, nil
			}
			sandboxes.statsFailed[message.id] = true
			return sandboxes, func() tea.Msg { return errorMessage{message.err} }
		}
		delete(sandboxes.statsFailed, message.id)
		sandboxes.stats[message.id] = message.stats
	case tea.KeyPressMsg:
		switch message.String() {
		case "c":
			return sandboxes, sandboxes.openCreate(previous)
		case "enter":
			if previous.ID == "" {
				if sandboxes.appliedList != 0 {
					return sandboxes, sandboxes.openCreate(previous)
				}
				return sandboxes, nil
			}
			return sandboxes, sandboxes.openShell(previous.ID)
		case "/":
			return sandboxes, newFilterModal("Filter sandboxes by name, ID or profile", sandboxes.filter,
				func(query string) tea.Cmd {
					previous := sandboxes.selection()
					sandboxes.filter = query
					sandboxes.applyFilter(previous.ID)
					return sandboxes.refreshSelection(previous)
				})
		case "esc":
			sandboxes.filter = ""
			sandboxes.applyFilter(previous.ID)
			return sandboxes, sandboxes.refreshSelection(previous)
		}
		lastCard := len(sandboxes.visible)
		switch message.String() {
		case "left", "h", "right":
		case "up", "k":
			if sandboxes.selected > 0 {
				sandboxes.selected--
			}
		case "down", "j":
			if sandboxes.selected < lastCard {
				sandboxes.selected++
			}
		case "pgup", "pgdown", "pgdn":
			sandboxes.details.region, _ = sandboxes.details.region.Update(message)
		case "s":
			if sandboxes.lifecyclePendingID != "" {
				return sandboxes, nil
			}
			switch previous.Phase {
			case domain.PhaseRunning:
				sandboxes.lifecyclePendingID = previous.ID
				sandboxes.lifecyclePendingNotice = "Stopping " + safeText(sandboxTitle(previous)) + "…"
				return sandboxes, sandboxes.changePhase(previous.ID, sandboxes.service.Stop)
			case domain.PhaseStopped, domain.PhaseExited:
				sandboxes.lifecyclePendingID = previous.ID
				sandboxes.lifecyclePendingNotice = "Starting " + safeText(sandboxTitle(previous)) + "…"
				return sandboxes, sandboxes.resume(previous.ID)
			}
		case "x":
			if previous.ID != "" {
				return sandboxes, sandboxes.openShell(previous.ID)
			}
		case "a":
			if previous.ID == "" {
				return sandboxes, nil
			}
			if previous.Phase != domain.PhaseRunning {
				return sandboxes, func() tea.Msg { return errorMessage{agentLaunchNotRunningError(previous)} }
			}
			if previous.SessionPhase == agentSessionRunning {
				if sandboxes.launchExternal {
					return sandboxes, sandboxes.openExternalTerminalCommand(previous.ID, "attach", "agent")
				}
				return sandboxes, sandboxes.attachAgent(previous.ID)
			}
			return sandboxes, sandboxes.openAgentPicker(previous)
		case "i":
			if previous.ID != "" {
				return sandboxes, sandboxes.inspectSandbox(previous.ID)
			}
		case "l":
			if previous.ID != "" {
				return sandboxes, openSandboxLogs(sandboxes.ctx, previous, sandboxes.service.Logs)
			}
		case "g":
			if previous.ID != "" && sandboxes.credentials != nil {
				return sandboxes, openCredentialPanel(sandboxes.ctx, sandboxes.credentials, nil, previous, "Grant")
			}
		case "R":
			if len(previous.Credentials) == 0 || sandboxes.credentials == nil {
				return sandboxes, func() tea.Msg { return statusMessage("No credentials granted to this sandbox") }
			}
			return sandboxes, openCredentialPanel(sandboxes.ctx, sandboxes.credentials, nil, previous, "Revoke")
		case "r", "D":
			if previous.ID == "" || sandboxes.reviewingWorkspace {
				return sandboxes, nil
			}
			sandboxes.reviewingWorkspace = true
			reset := message.String() == "D"
			return sandboxes, func() tea.Msg {
				changes, err := sandboxes.workspaces.ReviewChanges(sandboxes.ctx, previous.ID)
				return sandboxWorkspaceReviewMessage{
					id: previous.ID, reset: reset, changed: len(changes.Changes), unsupported: len(changes.Unsupported), err: err,
				}
			}
		}
		return sandboxes, sandboxes.refreshSelection(previous)
	}
	return sandboxes, nil
}

// openCreate keeps the first sandbox selected when Create starts from the
// + New Sandbox card, so canceling the wizard does not strand the selection.
func (sandboxes *sandboxesTab) openCreate(previous app.SandboxView) tea.Cmd {
	if previous.ID == "" && len(sandboxes.visible) > 0 {
		sandboxes.selected = 0
		return tea.Batch(sandboxes.refreshSelection(previous), sandboxes.createWizard())
	}
	return sandboxes.createWizard()
}

func (sandboxes *sandboxesTab) createWizard() tea.Cmd {
	return openCreateWizard(sandboxes.ctx, sandboxes.config, sandboxes.credentials, sandboxes.agents,
		sandboxes.service.ValidateCreate, sandboxes.service.Create,
		func(id string) tea.Msg { return sandboxCreatedMessage{id} })
}

func (sandboxes *sandboxesTab) openShell(id string) tea.Cmd {
	if sandboxes.launchExternal {
		return sandboxes.openExternalShell(id)
	}
	shell := &sandboxShell{
		ctx: sandboxes.ctx, service: sandboxes.service,
		request: app.ExecRequest{SandboxID: id, Command: []string{"/bin/sh"}, TTY: true},
	}
	return execWithTerminalHandoff(shell, func(err error) tea.Msg {
		if err != nil {
			return errorMessage{err}
		}
		return statusMessage(fmt.Sprintf("Shell exited with status %d", shell.exitCode))
	})
}

func (sandboxes *sandboxesTab) openExternalShell(id string) tea.Cmd {
	return sandboxes.openExternalTerminalCommand(id, "shell", "shell")
}

func (sandboxes *sandboxesTab) openExternalTerminalCommand(id, subcommand, kind string) tea.Cmd {
	template, start := sandboxes.terminalArgv, sandboxes.startTerminal
	return func() tea.Msg {
		var argv []string
		if err := json.Unmarshal([]byte(template), &argv); err != nil || len(argv) == 0 || argv[0] == "" {
			return errorMessage{&domain.AppError{
				Code: "CONFIG_INVALID", Message: "external terminal is not configured",
				NextStep: "set tui.externalTerminal first", ExitCode: domain.ExitUsage,
			}}
		}
		path, err := exec.LookPath(argv[0])
		if err != nil {
			return errorMessage{&domain.AppError{
				Code: "EXTERNAL_TERMINAL_NOT_FOUND", Message: "configured terminal executable was not found",
				NextStep: "set tui.externalTerminal to an installed executable and its arguments", ExitCode: domain.ExitUsage,
			}}
		}
		beetle, err := os.Executable()
		if err != nil {
			return errorMessage{fmt.Errorf("locate beetle executable: %w", err)}
		}
		inspected, err := sandboxes.service.Inspect(sandboxes.ctx, id)
		if err != nil {
			return errorMessage{err}
		}
		if inspected.Phase != domain.PhaseRunning {
			reason, nextStep := "open a shell", "resume or start the sandbox before opening a shell"
			if kind == "agent" {
				reason, nextStep = "attach to an agent", "resume or start the sandbox before attaching to an agent"
			}
			return errorMessage{&domain.AppError{
				Code:     "SANDBOX_NOT_RUNNING",
				Message:  fmt.Sprintf("sandbox %q is %s (must be running to %s)", id, inspected.Phase, reason),
				NextStep: nextStep,
				ExitCode: domain.ExitRuntimeExecError,
			}}
		}
		if err := start(path, append(argv[1:], beetle, subcommand, id)...); err != nil {
			return errorMessage{&domain.AppError{
				Code: "EXTERNAL_TERMINAL_FAILED", Message: "could not start the configured terminal",
				NextStep: "check tui.externalTerminal", ExitCode: domain.ExitPrerequisiteError, Err: err,
			}}
		}
		if kind == "agent" {
			return successMessage("Opened agent in external terminal")
		}
		return successMessage("Opened shell in external terminal")
	}
}

func startExternalTerminal(path string, args ...string) error {
	command := exec.Command(path, args...)
	if err := command.Start(); err != nil {
		return err
	}
	go func() { _ = command.Wait() }()
	return nil
}

func (sandboxes *sandboxesTab) applyListSelection(previous app.SandboxView) tea.Cmd {
	selectedID := previous.ID
	if sandboxes.createdID != "" {
		selectedID = sandboxes.createdID
		if slices.ContainsFunc(sandboxes.sandboxes, func(sandbox app.SandboxView) bool { return sandbox.ID == selectedID }) {
			sandboxes.filter = ""
		}
	}
	if !sandboxes.applyFilter(selectedID) && sandboxes.createdID != "" {
		// A list started before Create finished may not include the new ID yet.
		sandboxes.applyFilter(previous.ID)
	}
	warning := sandboxes.showWarning()
	refresh := sandboxes.refreshSelection(previous)
	if sandboxes.selection().ID == previous.ID {
		refresh = sandboxes.refreshDetails()
	}
	if sandboxes.createdID != "" && sandboxes.selection().ID == sandboxes.createdID {
		sandboxes.createdID = ""
		if warning == nil {
			return tea.Sequence(refresh, func() tea.Msg { return successMessage("Created sandbox " + selectedID) })
		}
	}
	return tea.Batch(refresh, warning)
}

func (sandboxes *sandboxesTab) applyFilter(selectedID string) bool {
	keepNewCard := selectedID == "" && len(sandboxes.visible) > 0 && sandboxes.selected == len(sandboxes.visible)
	sandboxes.visible = sandboxes.sandboxes
	if query := strings.ToLower(sandboxes.filter); query != "" {
		sandboxes.visible = nil
		for _, sandbox := range sandboxes.sandboxes {
			if strings.Contains(strings.ToLower(sandbox.Name), query) ||
				strings.Contains(strings.ToLower(sandbox.ID), query) ||
				strings.Contains(strings.ToLower(sandbox.Profile), query) {
				sandboxes.visible = append(sandboxes.visible, sandbox)
			}
		}
	}
	index := slices.IndexFunc(sandboxes.visible, func(sandbox app.SandboxView) bool {
		return sandbox.ID == selectedID
	})
	if keepNewCard {
		sandboxes.selected = len(sandboxes.visible)
		return false
	}
	sandboxes.selected = max(index, 0)
	return index >= 0
}

func (sandboxes *sandboxesTab) clearLifecyclePending() {
	sandboxes.lifecyclePendingID, sandboxes.lifecyclePendingNotice = "", ""
}

func (sandboxes *sandboxesTab) pendingNotice() string {
	if sandboxes.lifecyclePendingID != "" {
		return sandboxes.lifecyclePendingNotice
	}
	if sandboxes.reviewingWorkspace {
		return "Checking workspace changes…"
	}
	return ""
}

func (sandboxes *sandboxesTab) changePhase(id string, change func(context.Context, string) (app.SandboxView, error)) tea.Cmd {
	return func() tea.Msg {
		sandbox, err := change(sandboxes.ctx, id)
		if err != nil {
			return sandboxLifecycleMessage{err: err}
		}
		return sandboxLifecycleMessage{sandbox: sandbox}
	}
}

func (sandboxes *sandboxesTab) resume(id string) tea.Cmd {
	palette := sandboxes.colors()
	return func() tea.Msg {
		sandbox, err := sandboxes.service.Resume(sandboxes.ctx, id)
		if err == nil {
			return sandboxLifecycleMessage{sandbox: sandbox}
		}
		var approval *app.DriftApprovalError
		if !errors.As(err, &approval) {
			return sandboxLifecycleMessage{err: err}
		}
		drift := approval.Drift
		summary := "narrows only"
		if drift.Widens {
			summary = palette.warning.Render("[WIDENS]")
		}
		lines := []string{"Approve profile revision for " + safeText(id) + "?", summary,
			"From: " + safeText(string(drift.FromHash)), "To: " + safeText(string(drift.ToHash))}
		if drift.PreviousUnknown {
			lines = append(lines, "Previous rules unknown; review the new rules before approving.")
		}
		if drift.FromRate != drift.ToRate {
			lines = append(lines, fmt.Sprintf("Rate limit: %d → %d/min", drift.FromRate, drift.ToRate))
		}
		for _, rule := range drift.Diff.Added {
			marker := "+ "
			if rule.Action == "allow" {
				marker += palette.warning.Render("[WIDENS]") + " "
			}
			lines = append(lines, marker+safeText(string(rule.Action))+" "+profileRuleText(rule))
		}
		for _, rule := range drift.Diff.Removed {
			marker := "- "
			if rule.Action == "block" {
				marker += palette.warning.Render("[WIDENS]") + " "
			}
			lines = append(lines, marker+safeText(string(rule.Action))+" "+profileRuleText(rule))
		}
		return sandboxApprovalPromptMessage{dialog: confirmModal{
			prompt: strings.Join(lines, "\n"),
			action: "Approve and resume",
			confirm: func() tea.Msg {
				sandbox, err := sandboxes.service.ResumeWithRequest(sandboxes.ctx, app.ResumeRequest{
					ID: id, ApproveRevision: string(drift.ToHash),
				})
				if err != nil {
					return sandboxLifecycleMessage{err: err}
				}
				return sandboxLifecycleMessage{sandbox: sandbox, status: "Resumed sandbox " + safeText(id)}
			},
		}}
	}
}

func (sandboxes *sandboxesTab) confirmWorkspaceAction(selected app.SandboxView, review sandboxWorkspaceReviewMessage) tea.Cmd {
	var reportError tea.Cmd
	if review.err != nil {
		reportError = func() tea.Msg { return errorMessage{review.err} }
	}
	if selected.ID != review.id {
		if reportError != nil {
			return reportError
		}
		return func() tea.Msg { return statusMessage(staleConfirmationNotice) }
	}

	label := selected.ID
	if selected.Name != "" {
		label = fmt.Sprintf("%q (%s)", selected.Name, selected.ID)
	}
	action := "Remove"
	if review.reset {
		action = "Reset"
	}
	prompt := action + " sandbox " + safeText(label) + "?\n"
	if review.err != nil {
		prompt += "Changed files could not be checked. Any unexported work will be lost.\n" + safeText(formatError(review.err)) + "\n"
	} else {
		if review.reset {
			prompt += fmt.Sprintf("%d changed files will be discarded.\n", review.changed)
		} else {
			prompt += fmt.Sprintf("%d changed files are not confirmed as exported.\n", review.changed)
		}
		if review.unsupported > 0 {
			prompt += fmt.Sprintf("%d additional paths could not be reviewed.\n", review.unsupported)
		}
	}
	if review.reset {
		prompt += "The sandbox workspace will return to its baseline; the host checkout and existing exports stay untouched."
		dialog := newTypedConfirmModal(prompt, sandboxTitle(selected), func() tea.Msg {
			if _, err := sandboxes.service.Reset(sandboxes.ctx, app.ResetSandboxRequest{ID: review.id, Force: true}); err != nil {
				return errorMessage{err}
			}
			return sandboxLifecycleMessage{status: "Reset sandbox " + review.id}
		})
		return tea.Batch(reportError, func() tea.Msg { return dialog })
	}
	prompt += "The sandbox workspace will be deleted; the host checkout and existing exports stay untouched."

	return tea.Batch(reportError, func() tea.Msg {
		return confirmModal{prompt: prompt, action: "Remove", destructive: true, confirm: func() tea.Msg {
			if err := sandboxes.service.Remove(sandboxes.ctx, app.RemoveSandboxRequest{ID: review.id, Force: true}); err != nil {
				return errorMessage{err}
			}
			return sandboxLifecycleMessage{removedID: review.id}
		}}
	})
}

func (sandboxes *sandboxesTab) selection() app.SandboxView {
	if sandboxes.selected >= len(sandboxes.visible) {
		return app.SandboxView{}
	}
	return sandboxes.visible[sandboxes.selected]
}

func (sandboxes *sandboxesTab) refreshSelection(previous app.SandboxView) tea.Cmd {
	selected := sandboxes.selection()
	if selected.ID != previous.ID {
		sandboxes.selectDetails(selected.ID)
		return func() tea.Msg { return sandboxSelectedMessage{id: selected.ID} }
	}
	return nil
}

func (sandboxes *sandboxesTab) selectDetails(id string) {
	pane := &sandboxes.details
	if pane.id != id {
		pane.id = id
		pane.generation++
		pane.pending = false
		pane.result = sandboxDetailsMessage{}
		pane.region.GotoTop()
	}
}

func (sandboxes *sandboxesTab) refreshDetails() tea.Cmd {
	pane := &sandboxes.details
	sandboxes.selectDetails(sandboxes.selection().ID)
	if pane.id == "" || !sandboxes.isSplit(sandboxes.bodyWidth()) || sandboxes.policy == nil {
		return nil
	}
	if pane.inFlight {
		pane.pending = true
		return nil
	}
	pane.pending = false
	pane.inFlight = true
	id, generation := pane.id, pane.generation
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(sandboxes.ctx, statsTimeout)
		defer cancel()
		policy, _ := sandboxes.policy.InspectEffective(ctx, id)
		activity, _ := sandboxes.service.Activity(ctx, id, 5)
		return sandboxDetailsMessage{id: id, generation: generation, policy: policy, activity: activity}
	}
}

func (sandboxes *sandboxesTab) isRunning(id string) bool {
	return slices.ContainsFunc(sandboxes.sandboxes, func(sandbox app.SandboxView) bool {
		return sandbox.ID == id && sandbox.Phase == domain.PhaseRunning
	})
}

func (sandboxes *sandboxesTab) refreshStats() []tea.Cmd {
	for id := range sandboxes.stats {
		if !sandboxes.isRunning(id) {
			delete(sandboxes.stats, id)
		}
	}
	for id := range sandboxes.statsFailed {
		if !sandboxes.isRunning(id) {
			delete(sandboxes.statsFailed, id)
		}
	}
	var commands []tea.Cmd
	for _, sandbox := range sandboxes.sandboxes {
		if sandbox.Phase != domain.PhaseRunning || sandboxes.statsInFlight[sandbox.ID] {
			continue
		}
		sandboxes.statsInFlight[sandbox.ID] = true
		commands = append(commands, func() tea.Msg {
			ctx, cancel := context.WithTimeout(sandboxes.ctx, statsTimeout)
			defer cancel()
			stats, err := sandboxes.service.Stats(ctx, sandbox.ID)
			return sandboxStatsMessage{id: sandbox.ID, stats: stats, err: err}
		})
	}
	return commands
}

func (sandboxes *sandboxesTab) showWarning() tea.Cmd {
	var warning string
	for _, sandbox := range sandboxes.sandboxes {
		if len(sandbox.Warnings) != 0 {
			warning = sandbox.Warnings[0]
			break
		}
	}
	if warning == sandboxes.warning {
		return nil
	}
	sandboxes.warning = warning
	if warning == "" {
		return nil
	}
	return func() tea.Msg { return statusMessage(warning) }
}

func (sandboxes *sandboxesTab) bodyWidth() int {
	if sandboxes.width == 0 {
		return 80 - sandboxes.colors().panel.GetHorizontalFrameSize()
	}
	return sandboxes.width
}

func sandboxColumns(width int) int {
	return max(1, (width+len(sandboxCardGap))/(sandboxCardWidth+len(sandboxCardGap)))
}

func (sandboxes *sandboxesTab) isSplit(width int) bool {
	return width+sandboxes.colors().panel.GetHorizontalFrameSize() >= sandboxSplitWidth
}

func (sandboxes *sandboxesTab) view(width, height int) string {
	sandboxes.cardHits = sandboxes.cardHits[:0]
	if sandboxes.appliedList == 0 {
		return "Loading sandboxes…"
	}
	if sandboxes.isSplit(width) {
		listWidth := min(sandboxCardWidth, width/3-2)
		list := sandboxes.viewCards(listWidth, height)
		return lipgloss.JoinHorizontal(lipgloss.Top, lipgloss.NewStyle().Width(listWidth).Render(list),
			sandboxCardGap, sandboxes.viewDetails(width-listWidth-len(sandboxCardGap), height))
	}
	if sandboxColumns(width) == 1 && (len(sandboxes.visible)+1)*sandboxes.cardHeight() <= height {
		return sandboxes.viewCards(width, height)
	}
	return sandboxes.viewCompact(width, height)
}

func (sandboxes *sandboxesTab) cardHeight() int {
	for _, sandbox := range sandboxes.visible {
		if hasAgentInfo(sandbox) {
			return sandboxCardHeight + 1
		}
	}
	return sandboxCardHeight
}

func (sandboxes *sandboxesTab) viewCards(width, height int) string {
	var rows []string
	filterRows := 0
	if notice := sandboxes.pendingNotice(); notice != "" {
		rows = append(rows, ansi.Truncate(notice, width, "…"))
		filterRows++
		height--
	}
	if sandboxes.filter != "" {
		rows = append(rows, ansi.Truncate("filter: "+safeText(sandboxes.filter), width, "…"))
		filterRows++
		height--
	}
	if len(sandboxes.visible) == 0 {
		empty := "No sandboxes. Press c to create a sandbox."
		if sandboxes.filter != "" {
			empty = "No sandboxes match the filter."
		}
		rows = append(rows, ansi.Truncate(empty, width, "…"))
		filterRows++
		height--
	}
	cardHeight := min(sandboxes.cardHeight(), max(3, height))
	rowCount := max(1, height/cardHeight)
	firstRow := max(0, sandboxes.selected-rowCount+1)
	cardWidth := min(width, sandboxCardWidth)
	cardCount := len(sandboxes.visible) + 1
	for index := firstRow; index < min(cardCount, firstRow+rowCount); index++ {
		top := (index - firstRow) * cardHeight
		selected := index == sandboxes.selected
		box := hitBox{0, top + filterRows, cardWidth, min(cardHeight, height-top)}
		if index == len(sandboxes.visible) {
			sandboxes.cardHits = append(sandboxes.cardHits, cardHit{box: box})
			surface, marker := sandboxCardStyle(sandboxes.colors(), selected)
			content := fitContent(marker+"+ New Sandbox\nenter or click to create",
				max(1, cardWidth-surface.GetHorizontalFrameSize()), max(1, cardHeight-surface.GetVerticalFrameSize()))
			rows = append(rows, surface.Width(cardWidth).Height(cardHeight).Render(content))
			continue
		}
		sandbox := sandboxes.visible[index]
		sandboxes.cardHits = append(sandboxes.cardHits, cardHit{id: sandbox.ID, box: box})
		var sample *app.ResourceStats
		if stats, ok := sandboxes.stats[sandbox.ID]; ok {
			sample = &stats
		}
		rows = append(rows, renderSandboxCardState(sandboxes.colors(), sandbox, selected, sample, sandboxes.statsFailed[sandbox.ID], cardWidth, cardHeight))
	}
	return lipgloss.JoinVertical(lipgloss.Left, rows...)
}

func (sandboxes *sandboxesTab) viewCompact(width, height int) string {
	header := sandboxes.compactHeader()
	if notice := sandboxes.pendingNotice(); notice != "" {
		header += " · " + notice
	}
	rows := []string{ansi.Truncate(header, width, "…")}
	if sandboxes.filter != "" {
		rows = append(rows, ansi.Truncate("filter: "+safeText(sandboxes.filter), width, "…"))
	}
	if len(sandboxes.visible) == 0 {
		empty := "No sandboxes. Press c to create a sandbox."
		if sandboxes.filter != "" {
			empty = "No sandboxes match the filter."
		}
		rows = append(rows, ansi.Truncate(empty, width, "…"))
	}
	headerRows := len(rows)
	available := max(1, height-headerRows)
	entries := len(sandboxes.visible) + 1
	firstRow := max(0, sandboxes.selected-available+1)
	if firstRow > max(0, entries-available) {
		firstRow = max(0, entries-available)
	}
	for index := firstRow; index < min(entries, firstRow+available); index++ {
		top := headerRows + index - firstRow
		box := hitBox{0, top, width, 1}
		if index == len(sandboxes.visible) {
			marker := "  "
			if index == sandboxes.selected {
				marker = "> "
			}
			line := marker + "+ New Sandbox"
			if width-lipgloss.Width(line) >= len("  enter or click to create") {
				line += "  enter or click to create"
			}
			sandboxes.cardHits = append(sandboxes.cardHits, cardHit{box: box})
			rows = append(rows, ansi.Truncate(line, width, "…"))
			continue
		}
		sandbox := sandboxes.visible[index]
		sandboxes.cardHits = append(sandboxes.cardHits, cardHit{id: sandbox.ID, box: box})
		var sample *app.ResourceStats
		if stats, ok := sandboxes.stats[sandbox.ID]; ok {
			sample = &stats
		}
		rows = append(rows, compactSandboxLine(sandboxes.colors(), sandbox, index == sandboxes.selected, sample, sandboxes.statsFailed[sandbox.ID], width))
	}
	return lipgloss.JoinVertical(lipgloss.Left, rows...)
}

func (sandboxes *sandboxesTab) compactHeader() string {
	total := len(sandboxes.visible)
	if total == 0 {
		return "Sandboxes 0 of 0"
	}
	if sandboxes.selected >= total {
		return fmt.Sprintf("Sandboxes + New · %d total", total)
	}
	return fmt.Sprintf("Sandboxes %d of %d", sandboxes.selected+1, total)
}

func compactSandboxLine(palette theme, sandbox app.SandboxView, selected bool, stats *app.ResourceStats, stale bool, width int) string {
	marker := "  "
	if selected {
		marker = "> "
	}
	prefix := marker + palette.phaseBadge(sandbox.Phase) + " "
	title := safeText(sandboxTitle(sandbox))
	var parts []string
	if sandbox.Drift {
		parts = append(parts, palette.driftBadge())
	}
	if badge := palette.agentBadge(sandbox); badge != "" {
		parts = append(parts, badge)
	}
	if sandbox.Phase == domain.PhaseRunning && stats != nil {
		suffix := ""
		if stale {
			suffix = " (stale)"
		}
		parts = append(parts, fmt.Sprintf("CPU: %.1f%%%s", stats.CPUPercent, suffix),
			fmt.Sprintf("Memory: %s / %s%s", formatBytes(stats.MemoryBytes), formatBytes(stats.MemoryLimitBytes), suffix))
	} else if sandbox.Phase == domain.PhaseRunning && stale {
		parts = append(parts, "Live resources: unavailable")
	}
	if sandbox.Profile != "" {
		parts = append(parts, safeText(sandbox.Profile))
	}
	if sandbox.Name != "" && sandbox.ID != "" {
		parts = append(parts, "ID: "+safeText(sandbox.ID))
	}
	prefixWidth := lipgloss.Width(prefix)
	minTitle := min(lipgloss.Width(title), max(1, width/3))
	for len(parts) > 0 {
		partsWidth := 0
		for _, part := range parts {
			partsWidth += len(" · ") + lipgloss.Width(part)
		}
		if prefixWidth+minTitle+partsWidth <= width {
			break
		}
		parts = parts[:len(parts)-1]
	}
	suffixWidth := 0
	for _, part := range parts {
		suffixWidth += len(" · ") + lipgloss.Width(part)
	}
	line := prefix + ansi.Truncate(title, max(1, width-prefixWidth-suffixWidth), "…")
	for _, part := range parts {
		line += " · " + part
	}
	return ansi.Truncate(line, width, "…")
}

func (sandboxes *sandboxesTab) viewDetails(width, height int) string {
	palette := sandboxes.colors()
	selected := sandboxes.selection()
	if selected.ID == "" {
		return palette.accent.Render("Sandbox details") + "\nSelect a sandbox to see details."
	}
	lines := []string{
		palette.accent.Render("Sandbox details"), "Name: " + safeText(sandboxTitle(selected)),
		"ID: " + safeText(selected.ID), "Phase: " + palette.phaseBadge(selected.Phase),
		"Profile and revision:", safeText(selected.Profile + "@" + string(selected.Revision)),
		"Image: " + safeText(selected.Image),
		"CPUs: " + formatCPUs(selected.CPUs),
		"Memory limit: " + formatMemoryMB(selected.MemoryMB),
	}
	if selected.Drift {
		lines = append(lines, palette.driftBadge()+" Profile revision changed.")
	}
	lines = append(lines, agentMetadataLines(selected, false)...)
	if stats, ok := sandboxes.stats[selected.ID]; ok && selected.Phase == domain.PhaseRunning {
		suffix := ""
		if sandboxes.statsFailed[selected.ID] {
			suffix = " (stale)"
		}
		lines = append(lines, fmt.Sprintf("CPU: %.1f%%%s", stats.CPUPercent, suffix),
			fmt.Sprintf("Memory: %s / %s%s", formatBytes(stats.MemoryBytes), formatBytes(stats.MemoryLimitBytes), suffix))
	} else {
		lines = append(lines, "Live CPU and memory: unavailable")
	}
	lines = append(lines, "Age: "+sandboxAge(selected.CreatedAt), "Repo: "+displayField(selected.SourceRepo), "Commit: "+safeText(selected.SnapshotCommit))
	result := sandboxes.details.result
	for _, name := range selected.Credentials {
		label := safeText(name)
		for _, route := range result.policy.GatewayRoutes {
			if route.Credential == name {
				label += " " + safeText(route.Path)
				break
			}
		}
		lines = append(lines, "Credentials: "+label+" → gateway (guest cannot read)")
	}
	if status := result.policy.ProxyStatus; status != nil {
		state := "stopped"
		if status.Running {
			state = fmt.Sprintf("running (PID %d)", status.PID)
		}
		lines = append(lines, "Proxy: "+state,
			fmt.Sprintf("Allowed: %d · Denied: %d · Rate-limited: %d", status.AllowedCount, status.DeniedCount, status.RateLimitedCount))
	} else {
		lines = append(lines, "Proxy: unavailable or disabled")
	}
	lines = append(lines, "", palette.accent.Render("Recent activity (UTC):"))
	for _, event := range result.activity {
		lines = append(lines, event.Timestamp.UTC().Format("15:04:05")+" "+palette.eventBadge(event.Level)+" "+
			safeText(event.Kind)+": "+safeText(event.Message))
	}
	if len(result.activity) == 0 {
		lines = append(lines, "No recent events.")
	}
	region := &sandboxes.details.region
	region.SetWidth(width)
	region.SetHeight(height)
	region.SetContentLines(lines)
	return region.View()
}

func sandboxAge(createdAt time.Time) string {
	if createdAt.IsZero() {
		return "unknown"
	}
	age := max(0, time.Since(createdAt))
	switch {
	case age >= 24*time.Hour:
		return fmt.Sprintf("%dd", age/(24*time.Hour))
	case age >= time.Hour:
		return fmt.Sprintf("%dh", age/time.Hour)
	default:
		return fmt.Sprintf("%dm", age/time.Minute)
	}
}

func sandboxTitle(sandbox app.SandboxView) string {
	if sandbox.Name == "" {
		return sandbox.ID
	}
	return sandbox.Name
}

func renderSandboxCard(palette theme, sandbox app.SandboxView, selected bool, stats *app.ResourceStats, width, height int) string {
	return renderSandboxCardState(palette, sandbox, selected, stats, false, width, height)
}

func renderSandboxCardState(palette theme, sandbox app.SandboxView, selected bool, stats *app.ResourceStats, stale bool, width, height int) string {
	border, marker := sandboxCardStyle(palette, selected)
	frame := border.GetHorizontalFrameSize()
	if width <= frame {
		return ansi.Truncate(marker+safeText(sandboxTitle(sandbox)), width, "")
	}
	contentWidth := width - frame
	path := safeText(sandbox.WorkspacePath)
	pathRoom := max(1, contentWidth-len("Workspace: "))
	if pathWidth := lipgloss.Width(path); pathWidth > pathRoom {
		path = ansi.TruncateLeft(path, pathWidth-pathRoom+1, "…")
	}
	lines := []string{
		marker + palette.phaseBadge(sandbox.Phase) + " " + safeText(sandboxTitle(sandbox)),
		"ID: " + safeText(sandbox.ID),
	}
	profile := "Profile: " + safeText(sandbox.Profile)
	if sandbox.Drift {
		profile = palette.driftBadge() + " " + profile
	}
	lines = append(lines, profile)
	if badge := palette.agentBadge(sandbox); badge != "" {
		lines = append(lines, badge)
	}
	lines = append(lines,
		"Age: "+sandboxAge(sandbox.CreatedAt)+"  Revision: "+safeText(string(sandbox.Revision)),
		"Image: "+safeText(sandbox.Image),
		"Workspace: "+path,
	)
	if sandbox.Phase == domain.PhaseRunning {
		switch {
		case stats != nil:
			suffix := ""
			if stale {
				suffix = " (stale)"
			}
			lines = append(lines, fmt.Sprintf("CPU: %.1f%%%s", stats.CPUPercent, suffix),
				fmt.Sprintf("Memory: %s / %s%s", formatBytes(stats.MemoryBytes), formatBytes(stats.MemoryLimitBytes), suffix))
		case stale:
			lines = append(lines, "Live resources: unavailable")
		}
	}
	for index, line := range lines {
		lines[index] = ansi.Truncate(line, contentWidth, "…")
	}
	lines = lines[:min(len(lines), max(1, height-border.GetVerticalFrameSize()))]
	return border.Width(width).Height(height).Render(strings.Join(lines, "\n"))
}

func sandboxCardStyle(palette theme, selected bool) (lipgloss.Style, string) {
	if selected {
		return palette.panel, "> "
	}
	return lipgloss.NewStyle().Border(lipgloss.RoundedBorder()), "  "
}

func (sandboxes *sandboxesTab) keyHelp() []keyHelp {
	selected := sandboxes.selection()
	if sandboxes.appliedList == 0 {
		return []keyHelp{{key: "c", description: "create"}}
	}
	if selected.ID == "" {
		help := []keyHelp{{key: "c", description: "create"}}
		if len(sandboxes.visible) > 0 {
			help = append(help, keyHelp{key: "↑/k", description: "last sandbox"})
		}
		if sandboxes.filter != "" {
			help = append(help, keyHelp{key: "/", description: "filter"}, keyHelp{key: "esc", description: "clear filter"})
		}
		return help
	}
	help := []keyHelp{{key: "c", description: "create"}}
	if sandboxes.lifecyclePendingID == "" {
		switch selected.Phase {
		case domain.PhaseRunning:
			help = append(help, keyHelp{key: "s", description: "stop"})
		case domain.PhaseStopped, domain.PhaseExited:
			help = append(help, keyHelp{key: "s", description: "start"})
		}
	}
	if selected.Phase == domain.PhaseRunning {
		help = append(help, keyHelp{key: "x/enter", description: "shell"})
	}
	help = append(help, keyHelp{key: "i", description: "inspect"}, keyHelp{key: "l", description: "logs"},
		keyHelp{key: "↑/↓ or j/k", description: "move"})
	if !sandboxes.reviewingWorkspace {
		help = append(help, keyHelp{key: "r", description: "remove"})
	}
	help = append(help, keyHelp{key: "g/R", description: "grant/revoke credential"})
	if !sandboxes.reviewingWorkspace {
		help = append(help, keyHelp{key: "D", description: "reset"})
	}
	help = append(help, keyHelp{key: "/", description: "filter"})
	if sandboxes.filter != "" {
		help = append(help, keyHelp{key: "esc", description: "clear filter"})
	}
	if sandboxes.isSplit(sandboxes.bodyWidth()) {
		help = append(help, keyHelp{key: "pgup/pgdn", description: "scroll details"})
	}
	if selected.Phase == domain.PhaseRunning {
		description := "run agent"
		if selected.SessionPhase == agentSessionRunning {
			description = "attach agent"
		}
		help = append(help, keyHelp{key: "a", description: description})
	}
	return help
}

func (shell *sandboxShell) Run() error {
	exitCode, err := shell.service.Exec(shell.ctx, shell.request)
	shell.exitCode = exitCode
	return err
}

func (shell *sandboxShell) SetStdin(input io.Reader)   { shell.request.Stdin = input }
func (shell *sandboxShell) SetStdout(output io.Writer) { shell.request.Stdout = output }
func (shell *sandboxShell) SetStderr(output io.Writer) { shell.request.Stderr = output }
