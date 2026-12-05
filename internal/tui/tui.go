package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/spinner"
	"charm.land/bubbles/v2/viewport"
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
	case newSandboxResult:
		for index := len(dashboard.modals) - 1; index >= 0; index-- {
			if _, ok := dashboard.modals[index].(newSandboxModal); ok {
				command := dashboard.updateModal(index, message)
				if quit, ok := dashboard.topModal().(quitModal); ok {
					quit.creating = false
					dashboard.modals[len(dashboard.modals)-1] = quit
				}
				return dashboard, command
			}
		}
		if message.err != nil {
			return dashboard, dashboard.notify(errorNotification(message.err))
		}
		return dashboard, dashboard.notify(notification{level: notificationSuccess, text: "Created sandbox " + message.id})
	case spinner.TickMsg:
		if quit, ok := dashboard.topModal().(quitModal); ok && quit.creating {
			return dashboard, dashboard.updateModal(len(dashboard.modals)-2, message)
		}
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

	if input, ok := message.(tea.KeyPressMsg); ok {
		dialog := dashboard.topModal()
		switch input.String() {
		case "ctrl+z":
			return dashboard, tea.Suspend
		case "q", "ctrl+c":
			wizard, isWizard := dialog.(newSandboxModal)
			_, isScroll := dialog.(*scrollModal)
			isCreating := isWizard && !wizard.startedAt.IsZero()
			if dialog == nil || isScroll || isCreating {
				dashboard.openModal(quitModal{creating: isCreating})
				return dashboard, nil
			}
		}
	}

	if dialog := dashboard.topModal(); dialog != nil {
		command := dashboard.updateModal(len(dashboard.modals)-1, message)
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
		case "!":
			dashboard.openModal(dashboard.notifications.historyDialog())
			return dashboard, nil
		case "?":
			dashboard.openModal(dashboard.helpDialog())
			return dashboard, nil
		case "esc":
			dashboard.notifications.dismissError()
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
}

func (dashboard *model) updateModal(index int, message tea.Msg) tea.Cmd {
	next, command := dashboard.modals[index].update(message)
	if next == nil {
		copy(dashboard.modals[index:], dashboard.modals[index+1:])
		last := len(dashboard.modals) - 1
		dashboard.modals[last] = nil
		dashboard.modals = dashboard.modals[:last]
		dashboard.dialogContext++
	} else {
		dashboard.modals[index] = next
	}
	return command
}

func (dashboard *model) helpDialog() *scrollModal {
	active := dashboard.tabs[dashboard.activeTab]
	helpView := newHelpView()
	var lines []string
	for _, section := range []struct {
		title    string
		bindings []key.Binding
	}{
		{"Global", globalBindings()},
		{"This tab", helpBindings(active.keyHelp())},
		{"Dialogs", dialogBindings()},
	} {
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, section.title)
		for _, binding := range section.bindings {
			lines = append(lines, helpView.ShortHelpView([]key.Binding{binding}))
		}
	}
	region := viewport.New()
	region.SoftWrap = true
	region.SetContentLines(lines)
	return &scrollModal{title: "Help: " + active.title(), region: region, closeKey: "?"}
}

func newHelpView() help.Model {
	helpView := help.New()
	helpView.ShortSeparator = "  "
	return helpView
}

func helpBindings(entries []keyHelp) []key.Binding {
	bindings := make([]key.Binding, 0, len(entries))
	for _, entry := range entries {
		bindings = append(bindings, key.NewBinding(key.WithKeys(entry.key), key.WithHelp(entry.key, entry.description)))
	}
	return bindings
}

func globalBindings() []key.Binding {
	return helpBindings([]keyHelp{
		{"ctrl+r", "refresh"}, {"?", "help"}, {"q", "quit"}, {"ctrl+c", "quit"},
		{"!", "notifications"}, {"ctrl+z", "suspend"}, {"1–4 / tab / shift+tab", "switch tabs"},
	})
}

func dialogBindings() []key.Binding {
	return helpBindings([]keyHelp{
		{"esc / ctrl+d:", "cancel"}, {"enter", "submit input or cancel confirmation"},
		{"y", "confirm"}, {"n", "cancel confirmation"}, {"j/k / pgup/pgdn", "scroll"},
	})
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
	width, height := max(3, dashboard.width), dashboard.height
	if dashboard.width == 0 {
		width, height = 80, 24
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
	helpView := newHelpView()
	bindings := helpBindings(active.keyHelp())
	if dashboard.topModal() != nil {
		bindings = dialogBindings()[:1]
	} else {
		bindings = append(bindings, globalBindings()...)
	}
	footer := lipgloss.Wrap(helpView.ShortHelpView(bindings), width, "")

	toasts := ""
	if dialog, ok := dashboard.topModal().(*scrollModal); !ok || dialog.closeKey != "!" {
		toasts = dashboard.notifications.renderToasts(dashboard.now(), width)
	}
	if toasts != "" {
		header += "\n" + toasts
	}

	bodyWidth := width - dashboardTheme.panel.GetHorizontalFrameSize()
	bodyHeight := max(1, height-lipgloss.Height(header)-
		lipgloss.Height(footer)-dashboardTheme.panel.GetVerticalFrameSize())
	var body string
	switch {
	case dashboard.topModal() != nil:
		body = renderModal(dashboard.topModal(), bodyWidth, bodyHeight)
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
