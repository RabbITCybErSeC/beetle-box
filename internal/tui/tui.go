package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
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
		status: "Ready",
	}
}

func (dashboard *model) Init() tea.Cmd {
	return tea.Batch(dashboard.tabs[dashboard.activeTab].init(), refreshTick())
}

func (dashboard *model) Update(message tea.Msg) (tea.Model, tea.Cmd) {
	switch message := message.(type) {
	case tea.WindowSizeMsg:
		dashboard.width, dashboard.height = message.Width, message.Height
	case errorMessage:
		dashboard.status = formatError(message.err)
		return dashboard, nil
	case statusMessage:
		dashboard.status = string(message)
		return dashboard, nil
	case modal:
		dashboard.modal = message
		dashboard.showHelp = false
		return dashboard, nil
	case sandboxSelectedMessage:
		dashboard.selectedSandboxID = message.id
	case tickMessage:
		var command tea.Cmd
		dashboard.tabs[dashboard.activeTab], command = dashboard.tabs[dashboard.activeTab].update(message)
		return dashboard, tea.Batch(refreshTick(), command)
	}

	if dashboard.modal != nil {
		var command tea.Cmd
		dashboard.modal, command = dashboard.modal.update(message)
		switch message.(type) {
		case tea.KeyPressMsg, tea.KeyReleaseMsg, tea.PasteMsg:
			return dashboard, command
		default:
			return dashboard, tea.Batch(command, dashboard.updateTabs(message))
		}
	}

	switch message := message.(type) {
	case tea.KeyPressMsg:
		previous := dashboard.activeTab
		key := message.String()
		switch key {
		case "q", "ctrl+c":
			return dashboard, tea.Quit
		case "?":
			dashboard.showHelp = !dashboard.showHelp
			return dashboard, nil
		case "esc":
			if dashboard.showHelp {
				dashboard.showHelp = false
				return dashboard, nil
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
		case "r":
			return dashboard, dashboard.tabs[previous].init()
		default:
			var command tea.Cmd
			dashboard.tabs[previous], command = dashboard.tabs[previous].update(message)
			return dashboard, command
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

func (dashboard *model) updateTabs(message tea.Msg) tea.Cmd {
	// A tab's asynchronous result can arrive after the user switches tabs.
	var commands [4]tea.Cmd
	for index, current := range dashboard.tabs {
		dashboard.tabs[index], commands[index] = current.update(message)
	}
	return tea.Batch(commands[:]...)
}

func (dashboard *model) View() tea.View {
	var labels [4]string
	for index, current := range dashboard.tabs {
		label := fmt.Sprintf("%d %s", index+1, current.title())
		if index == dashboard.activeTab {
			label = "[" + label + "]"
		}
		labels[index] = label
	}
	header := strings.Join(labels[:], "  ")
	if dashboard.width > 0 {
		header = lipgloss.NewStyle().Width(dashboard.width).Render(header)
	}

	var body string
	active := dashboard.tabs[dashboard.activeTab]
	switch {
	case dashboard.modal != nil:
		body = dashboard.modal.view()
	case dashboard.showHelp:
		lines := []string{"Help: " + active.title(), "1–4 / tab / shift+tab: switch tabs   r: refresh   q / ctrl+c: quit   esc: close help"}
		for _, binding := range active.keyHelp() {
			lines = append(lines, binding.key+": "+binding.description)
		}
		body = strings.Join(lines, "\n")
	default:
		body = active.view(dashboard.width, max(0, dashboard.height-lipgloss.Height(header)-4))
	}

	view := tea.NewView(header + "\n\n" + body + "\n\n" + safeText(dashboard.status) + "  ·  ? help")
	view.AltScreen = true
	return view
}

func refreshTick() tea.Cmd {
	return tea.Tick(refreshInterval, func(time.Time) tea.Msg { return tickMessage{} })
}

func formatError(err error) string {
	var appError *domain.AppError
	if errors.As(err, &appError) {
		message := fmt.Sprintf("[ERROR %s] %s", appError.Code, appError.Message)
		if appError.NextStep != "" {
			message += " — next: " + appError.NextStep
		}
		return message
	}
	return fmt.Sprintf("[ERROR] %v", err)
}

func (stub stubTab) title() string { return stub.label }
func (stubTab) init() tea.Cmd      { return nil }
func (stub stubTab) update(tea.Msg) (tab, tea.Cmd) {
	return stub, nil
}
func (stub stubTab) view(int, int) string { return stub.label + ": not implemented" }
func (stubTab) keyHelp() []keyHelp        { return nil }
