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

type sandboxesTab struct {
	ctx                        context.Context
	service                    *app.SandboxService
	workspaces                 *app.WorkspaceService
	config                     *app.ConfigService
	sandboxes                  []app.SandboxView
	selected                   int
	createdID                  string
	showDetail                 bool
	stats                      *app.ResourceStats
	listRequest, appliedList   uint64
	statsRequest, appliedStats uint64
	warning                    string
	reviewingRemove            bool
}

type sandboxesListedMessage struct {
	request   uint64
	sandboxes []app.SandboxView
}

type sandboxStatsMessage struct {
	request uint64
	id      string
	stats   app.ResourceStats
}

type sandboxLifecycleMessage struct{}

type sandboxCreatedMessage struct{ id string }

type sandboxRemoveReviewMessage struct {
	id          string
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
	return &sandboxesTab{ctx: ctx, service: service, workspaces: workspaces, config: config}
}

func (*sandboxesTab) title() string { return "Sandboxes" }

func (sandboxes *sandboxesTab) init() tea.Cmd {
	sandboxes.listRequest++
	request := sandboxes.listRequest
	return func() tea.Msg {
		listed, err := sandboxes.service.List(sandboxes.ctx)
		if err != nil {
			return errorMessage{err}
		}
		return sandboxesListedMessage{request, listed}
	}
}

func (sandboxes *sandboxesTab) update(message tea.Msg) (tab, tea.Cmd) {
	previous := sandboxes.selection()
	switch message := message.(type) {
	case tickMessage:
		return sandboxes, sandboxes.init()
	case sandboxLifecycleMessage:
		return sandboxes, sandboxes.init()
	case sandboxCreatedMessage:
		sandboxes.createdID = message.id
		return sandboxes, sandboxes.init()
	case sandboxRemoveReviewMessage:
		sandboxes.reviewingRemove = false
		return sandboxes, sandboxes.confirmRemove(previous, message)
	case sandboxesListedMessage:
		if message.request <= sandboxes.appliedList {
			return sandboxes, nil
		}
		sandboxes.appliedList = message.request
		sandboxes.sandboxes = message.sandboxes
		return sandboxes, sandboxes.applyListSelection(previous)
	case sandboxStatsMessage:
		if message.id == previous.ID && previous.Phase == domain.PhaseRunning && message.request > sandboxes.appliedStats {
			sandboxes.appliedStats = message.request
			sandboxes.stats = &message.stats
		}
	case tea.KeyPressMsg:
		if message.String() == "n" && !sandboxes.reviewingRemove {
			return sandboxes, openNewSandboxModal(sandboxes.ctx, sandboxes.config, sandboxes.service.Create,
				func(id string) tea.Msg {
					return sandboxCreatedMessage{id}
				})
		}
		if previous.ID == "" {
			return sandboxes, nil
		}
		switch message.String() {
		case "up", "k":
			sandboxes.selected = max(0, sandboxes.selected-1)
		case "down", "j":
			sandboxes.selected = min(len(sandboxes.sandboxes)-1, sandboxes.selected+1)
		case "enter":
			sandboxes.showDetail = !sandboxes.showDetail
		case "s":
			return sandboxes, sandboxes.changePhase(previous.ID, sandboxes.service.Stop)
		case "u":
			return sandboxes, sandboxes.changePhase(previous.ID, sandboxes.service.Resume)
		case "a":
			shell := &sandboxShell{
				ctx: sandboxes.ctx, service: sandboxes.service,
				request: app.ExecRequest{SandboxID: previous.ID, Command: []string{"/bin/sh"}, TTY: true},
			}
			return sandboxes, tea.Exec(shell, func(err error) tea.Msg {
				if err != nil {
					return errorMessage{err}
				}
				return statusMessage(fmt.Sprintf("Shell exited with status %d", shell.exitCode))
			})
		case "d":
			if !sandboxes.reviewingRemove {
				sandboxes.reviewingRemove = true
				return sandboxes, func() tea.Msg {
					changes, err := sandboxes.workspaces.ReviewChanges(sandboxes.ctx, previous.ID)
					return sandboxRemoveReviewMessage{
						id: previous.ID, changed: len(changes.Changes), unsupported: len(changes.Unsupported), err: err,
					}
				}
			}
		}
		if sandboxes.selection().ID != previous.ID {
			return sandboxes, sandboxes.refreshSelection(previous)
		}
	}
	return sandboxes, nil
}

func (sandboxes *sandboxesTab) applyListSelection(previous app.SandboxView) tea.Cmd {
	selectedID := previous.ID
	if sandboxes.createdID != "" {
		selectedID = sandboxes.createdID
	}
	index := slices.IndexFunc(sandboxes.sandboxes, func(sandbox app.SandboxView) bool {
		return sandbox.ID == selectedID
	})
	if index < 0 && sandboxes.createdID != "" {
		// A list started before Create finished may not include the new ID yet.
		index = slices.IndexFunc(sandboxes.sandboxes, func(sandbox app.SandboxView) bool {
			return sandbox.ID == previous.ID
		})
	}
	sandboxes.selected = max(index, 0)
	warning := sandboxes.showWarning()
	refresh := sandboxes.refreshSelection(previous)
	if sandboxes.createdID != "" && sandboxes.selection().ID == sandboxes.createdID {
		sandboxes.createdID = ""
		if warning == nil {
			return tea.Sequence(refresh, func() tea.Msg { return statusMessage("Created sandbox " + selectedID) })
		}
	}
	return tea.Batch(refresh, warning)
}

func (sandboxes *sandboxesTab) changePhase(id string, change func(context.Context, string) (app.SandboxView, error)) tea.Cmd {
	return func() tea.Msg {
		if _, err := change(sandboxes.ctx, id); err != nil {
			return errorMessage{err}
		}
		return sandboxLifecycleMessage{}
	}
}

func (sandboxes *sandboxesTab) confirmRemove(selected app.SandboxView, review sandboxRemoveReviewMessage) tea.Cmd {
	var reportError tea.Cmd
	if review.err != nil {
		reportError = func() tea.Msg { return errorMessage{review.err} }
	}
	if selected.ID != review.id {
		return reportError
	}

	prompt := safeText(fmt.Sprintf("Remove sandbox %q (%s)?", selected.Name, selected.ID)) + "\n"
	if review.err != nil {
		prompt += "Changed files could not be checked. Any unexported work will be lost.\n" + safeText(formatError(review.err)) + "\n"
	} else {
		prompt += fmt.Sprintf("%d changed files are not confirmed as exported.\n", review.changed)
		if review.unsupported > 0 {
			prompt += fmt.Sprintf("%d additional paths could not be reviewed.\n", review.unsupported)
		}
	}
	prompt += "The sandbox workspace will be deleted; the host checkout and existing exports stay untouched."

	return tea.Sequence(reportError, func() tea.Msg {
		return confirmModal{prompt: prompt, confirm: func() tea.Msg {
			if err := sandboxes.service.Remove(sandboxes.ctx, app.RemoveSandboxRequest{ID: review.id, Force: true}); err != nil {
				return errorMessage{err}
			}
			return sandboxLifecycleMessage{}
		}}
	})
}

func (sandboxes *sandboxesTab) selection() app.SandboxView {
	if len(sandboxes.sandboxes) == 0 {
		return app.SandboxView{}
	}
	return sandboxes.sandboxes[sandboxes.selected]
}

func (sandboxes *sandboxesTab) refreshSelection(previous app.SandboxView) tea.Cmd {
	selected := sandboxes.selection()
	var selection, stats tea.Cmd
	if selected.ID != previous.ID || selected.Phase != previous.Phase {
		sandboxes.stats = nil
		sandboxes.appliedStats = sandboxes.statsRequest
	}
	if selected.ID != previous.ID {
		selection = func() tea.Msg { return sandboxSelectedMessage{id: selected.ID} }
	}
	if selected.Phase == domain.PhaseRunning {
		sandboxes.statsRequest++
		request := sandboxes.statsRequest
		stats = func() tea.Msg {
			usage, err := sandboxes.service.Stats(sandboxes.ctx, selected.ID)
			if err != nil {
				return errorMessage{err}
			}
			return sandboxStatsMessage{request, selected.ID, usage}
		}
	}
	return tea.Batch(selection, stats)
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

func (sandboxes *sandboxesTab) view(_ int, height int) string {
	if sandboxes.appliedList == 0 {
		return "Loading sandboxes…"
	}
	if len(sandboxes.sandboxes) == 0 {
		return "No sandboxes. Press n to create a sandbox."
	}

	selected := sandboxes.selection()
	var detail []string
	if sandboxes.showDetail {
		detail = append(detail, "", "Details: "+safeText(selected.Name),
			"Workspace: "+safeText(selected.WorkspacePath), "Commit: "+safeText(selected.SnapshotCommit), "Image: "+safeText(selected.Image))
	}
	if stats := sandboxes.stats; stats != nil {
		detail = append(detail, fmt.Sprintf("CPU: %.1f%%  Memory: %s / %s",
			stats.CPUPercent, formatBytes(stats.MemoryBytes), formatBytes(stats.MemoryLimitBytes)))
	}

	rowCount := min(len(sandboxes.sandboxes), max(1, height-len(detail)))
	start := min(max(0, sandboxes.selected-rowCount+1), len(sandboxes.sandboxes)-rowCount)
	var lines []string
	for index, sandbox := range sandboxes.sandboxes[start : start+rowCount] {
		cursor := " "
		if index+start == sandboxes.selected {
			cursor = ">"
		}
		row := fmt.Sprintf("%s %s %s  %s  %s  %s",
			cursor, phaseBadge(sandbox.Phase), safeText(sandbox.ID), safeText(sandbox.Name),
			safeText(sandbox.Profile), safeText(string(sandbox.Revision)))
		if len(sandbox.Warnings) != 0 {
			row += "  Warning: " + safeText(strings.Join(sandbox.Warnings, "; "))
		}
		lines = append(lines, row)
	}
	return strings.Join(append(lines, detail...), "\n")
}

func (*sandboxesTab) keyHelp() []keyHelp {
	return []keyHelp{
		{key: "up/down or k/j", description: "Move selection"},
		{key: "enter", description: "Toggle sandbox details"},
		{key: "n", description: "Create a sandbox"},
		{key: "s", description: "Stop sandbox"},
		{key: "u", description: "Resume sandbox"},
		{key: "a", description: "Attach guest shell"},
		{key: "d", description: "Review and confirm removal"},
	}
}

func (shell *sandboxShell) Run() error {
	exitCode, err := shell.service.Exec(shell.ctx, shell.request)
	shell.exitCode = exitCode
	return err
}

func (shell *sandboxShell) SetStdin(input io.Reader)   { shell.request.Stdin = input }
func (shell *sandboxShell) SetStdout(output io.Writer) { shell.request.Stdout = output }
func (shell *sandboxShell) SetStderr(output io.Writer) { shell.request.Stderr = output }
