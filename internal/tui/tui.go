package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
)

const refreshInterval = 2 * time.Second

// Run starts the interactive dashboard and blocks until it exits.
func Run(ctx context.Context, services *app.Services, options Options) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	programOptions := []tea.ProgramOption{tea.WithContext(ctx)}
	if options.In != nil {
		programOptions = append(programOptions, tea.WithInput(options.In))
	}
	if options.Out != nil {
		programOptions = append(programOptions, tea.WithOutput(options.Out))
	}
	_, err := tea.NewProgram(newModel(ctx, services), programOptions...).Run()
	return err
}

func newModel(ctx context.Context, services *app.Services) *model {
	return &model{
		tabs: [4]tab{
			newSandboxesTab(ctx, services.Sandbox, services.Workspace, services.Config),
			newPolicyTab(ctx, services.Policy, services.Sandbox),
			newChangesTab(ctx, services.Workspace),
			newDoctorTab(ctx, services.Doctor, services.Sandbox),
		},
		now: time.Now,
	}
}

func (dashboard *model) Init() tea.Cmd {
	return tea.Batch(dashboard.tabs[dashboard.activeTab].init(), refreshTick())
}

func (dashboard *model) Update(message tea.Msg) (tea.Model, tea.Cmd) {
	switch result := message.(type) {
	case dialogResult:
		if dialog, ok := result.message.(modal); ok {
			if result.context != dashboard.dialogContext || dashboard.topModal() != nil {
				return dashboard, dashboard.notify(notification{text: "Confirmation not shown: the dialog context changed. Retry the action."})
			} else {
				dashboard.openModal(dialog)
			}
			return dashboard, nil
		}
		return dashboard, scopeDialogResults(dashboard.updateTabs(result.message), result.context)
	}
	switch message := message.(type) {
	case tea.ColorProfileMsg:
		dashboard.colorProfile = message.Profile
		return dashboard, nil
	case tea.WindowSizeMsg:
		dashboard.width, dashboard.height = message.Width, message.Height
	case errorMessage:
		return dashboard, dashboard.notify(errorNotification(message.err))
	case statusMessage:
		return dashboard, dashboard.notify(notification{text: string(message)})
	case successMessage:
		return dashboard, dashboard.notify(notification{level: notificationSuccess, text: string(message)})
	case notificationExpiredMessage:
		dashboard.notifications.expire(dashboard.now())
		return dashboard, nil
	case modal:
		if dashboard.topModal() != nil {
			return dashboard, dashboard.notify(notification{text: "Confirmation not shown: another dialog is open. Retry the action."})
		} else {
			dashboard.openModal(message)
		}
		return dashboard, nil
	case sandboxSelectedMessage:
		dashboard.selectedSandboxID = message.id
	case tickMessage:
		var command tea.Cmd
		dashboard.tabs[dashboard.activeTab], command = dashboard.tabs[dashboard.activeTab].update(message)
		return dashboard, tea.Batch(refreshTick(), command)
	}

	if dialog := dashboard.topModal(); dialog != nil {
		next, command := dialog.update(message)
		top := len(dashboard.modals) - 1
		if next == nil {
			dashboard.modals[top] = nil
			dashboard.modals = dashboard.modals[:top]
			dashboard.dialogContext++
		} else {
			dashboard.modals[top] = next
		}
		switch message.(type) {
		case tea.KeyPressMsg, tea.KeyReleaseMsg, tea.PasteMsg:
			return dashboard, scopeDialogResults(command, dashboard.dialogContext)
		default:
			return dashboard, tea.Batch(command, dashboard.updateTabs(message))
		}
	}

	switch message := message.(type) {
	case tea.KeyPressMsg:
		dashboard.dialogContext++
		previous := dashboard.activeTab
		key := message.String()
		switch key {
		case "q", "ctrl+c":
			return dashboard, tea.Quit
		case "!":
			dashboard.openModal(dashboard.notifications.historyDialog())
			return dashboard, nil
		case "?":
			dashboard.showHelp = !dashboard.showHelp
			return dashboard, nil
		case "esc", "ctrl+d":
			if dashboard.showHelp {
				dashboard.showHelp = false
				return dashboard, nil
			}
			if key == "esc" {
				dashboard.notifications.dismissError()
			}
		}
		if dashboard.showHelp {
			return dashboard, nil
		}
		switch key {
		case "1", "2", "3", "4":
			dashboard.activeTab = int(key[0] - '1')
		case "tab":
			dashboard.activeTab = (previous + 1) % len(dashboard.tabs)
		case "shift+tab":
			dashboard.activeTab = (previous + len(dashboard.tabs) - 1) % len(dashboard.tabs)
		case "ctrl+r":
			return dashboard, dashboard.tabs[previous].init()
		default:
			var command tea.Cmd
			dashboard.tabs[previous], command = dashboard.tabs[previous].update(message)
			return dashboard, scopeDialogResults(command, dashboard.dialogContext)
		}
		if previous != dashboard.activeTab {
			return dashboard, dashboard.tabs[dashboard.activeTab].init()
		}
	case tea.KeyReleaseMsg, tea.PasteMsg:
		return dashboard, nil
	default:
		return dashboard, dashboard.updateTabs(message)
	}
	return dashboard, nil
}

func (dashboard *model) topModal() modal {
	if len(dashboard.modals) == 0 {
		return nil
	}
	return dashboard.modals[len(dashboard.modals)-1]
}

func (dashboard *model) openModal(dialog modal) {
	dashboard.modals = append(dashboard.modals, dialog)
	dashboard.dialogContext++
	dashboard.showHelp = false
}

// Keep the originating input context through commands that can lead to another dialog.
func scopeDialogResults(command tea.Cmd, context uint64) tea.Cmd {
	if command == nil {
		return nil
	}
	return func() tea.Msg {
		switch result := command().(type) {
		case tea.BatchMsg:
			for index, child := range result {
				result[index] = scopeDialogResults(child, context)
			}
			return result
		case modal, sandboxWorkspaceReviewMessage, changesExportRequestedMessage, changesExportedMessage:
			return dialogResult{context: context, message: result}
		default:
			return result
		}
	}
}

func (dashboard *model) updateTabs(message tea.Msg) tea.Cmd {
	// A tab's asynchronous result can arrive after the user switches tabs.
	var commands [4]tea.Cmd
	for index, current := range dashboard.tabs {
		dashboard.tabs[index], commands[index] = current.update(message)
	}
	return tea.Batch(commands[:]...)
}

func (dashboard *model) View() tea.View {
	width := max(3, dashboard.width)
	if dashboard.width == 0 {
		width = 80
	}

	labels := []string{dashboardTheme.accent.Render("Beetle Box")}
	for index, current := range dashboard.tabs {
		label := fmt.Sprintf("%d %s", index+1, current.title())
		if index == dashboard.activeTab {
			label = dashboardTheme.accent.Render("[" + label + "]")
		}
		labels = append(labels, label)
	}
	header := lipgloss.Wrap(strings.Join(labels, "  "), width, "")

	active := dashboard.tabs[dashboard.activeTab]
	bindings := active.keyHelp()
	hints := make([]string, 0, len(bindings)+3)
	if dashboard.topModal() != nil {
		// Keys go to the modal, so the tab's keys and q do nothing until it closes.
		hints = append(hints, modalCancelHint)
	} else {
		for _, binding := range bindings {
			hints = append(hints, binding.key+" "+binding.description)
		}
		hints = append(hints, "ctrl+r refresh", "? help", "q quit")
	}
	footer := lipgloss.Wrap(strings.Join(hints, "  "), width, "")

	toasts := ""
	if dialog, ok := dashboard.topModal().(*scrollModal); !ok || dialog.closeKey != "!" {
		toasts = dashboard.notifications.renderToasts(dashboard.now(), width)
	}
	if toasts != "" {
		header += "\n" + toasts
	}

	bodyWidth := width - dashboardTheme.panel.GetHorizontalFrameSize()
	bodyHeight := max(1, dashboard.height-lipgloss.Height(header)-
		lipgloss.Height(footer)-dashboardTheme.panel.GetVerticalFrameSize())
	var body string
	switch {
	case dashboard.topModal() != nil:
		body = renderModal(dashboard.topModal(), bodyWidth, bodyHeight)
	case dashboard.showHelp:
		lines := []string{"Help: " + active.title(), "1–4 / tab / shift+tab: switch tabs   ctrl+r: refresh   q / ctrl+c: quit   esc / ctrl+d: close help"}
		for _, binding := range bindings {
			lines = append(lines, binding.key+": "+binding.description)
		}
		body = strings.Join(lines, "\n")
	default:
		body = active.view(bodyWidth, bodyHeight)
	}
	body = dashboardTheme.panel.Width(width).Height(bodyHeight + dashboardTheme.panel.GetVerticalFrameSize()).Render(body)

	content := strings.Join([]string{header, body, footer}, "\n")
	if dashboard.colorProfile <= colorprofile.ASCII {
		content = ansi.Strip(content)
	}
	view := tea.NewView(content)
	view.AltScreen = true
	return view
}

func refreshTick() tea.Cmd {
	return tea.Tick(refreshInterval, func(time.Time) tea.Msg { return tickMessage{} })
}
