// Package tui hosts the dashboard. View lays out tabs and records their bounds;
// Update routes input to the top dialog or active tab and scopes async results.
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

const (
	minimumWidth  = 60
	minimumHeight = 16
)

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
	dashboard := &model{
		tabs: [5]tab{
			newSandboxesTab(ctx, services.Sandbox, services.Workspace, services.Config),
			newPolicyTab(ctx, services.Policy, services.Sandbox, services.Config),
			newChangesTab(ctx, services.Workspace),
			newDoctorTab(ctx, services.Doctor, services.Sandbox),
			newProfilesTab(ctx, services.Config, services.Sandbox),
		},
		now: time.Now, ctx: ctx, config: services.Config, credentials: services.Credentials, refreshInterval: 2 * time.Second, refreshGeneration: 1,
	}
	dashboard.tabs[0].(*sandboxesTab).credentials = services.Credentials
	dashboard.tabs[0].(*sandboxesTab).agents = services.Agents
	dashboard.setTheme("")
	dashboard.tabs[0].(*sandboxesTab).policy = services.Policy
	rows, err := dashboard.config.Settings(ctx)
	dashboard.settingsError = err
	dashboard.applySettings(rows)
	for _, current := range dashboard.tabs {
		if display, ok := current.(interface{ attachTheme(*theme) }); ok {
			display.attachTheme(&dashboard.palette)
		}
	}
	return dashboard
}

func (dashboard *model) Init() tea.Cmd {
	var reportError tea.Cmd
	if err := dashboard.settingsError; err != nil {
		reportError = func() tea.Msg { return errorMessage{err} }
	}
	return tea.Batch(dashboard.tabs[dashboard.activeTab].init(), dashboard.refreshTick(), tea.RequestBackgroundColor, reportError)
}

func (dashboard *model) Update(message tea.Msg) (tea.Model, tea.Cmd) {
	if result, ok := message.(dialogResult); ok {
		stale := result.context != dashboard.dialogContext || dashboard.topModal() != nil
		switch scoped := result.message.(type) {
		case nestedModalMessage:
			settings, isSettings := scoped.parent.(*settingsModal)
			if result.context != dashboard.dialogContext || dashboard.topModal() != scoped.parent ||
				isSettings && (settings.editing || settings.reload || settings.busy) {
				return dashboard, dashboard.notify(notification{text: staleConfirmationNotice})
			}
			dashboard.openModal(scoped.child)
			return dashboard, nil
		case modal:
			if stale {
				return dashboard, dashboard.notify(notification{text: staleConfirmationNotice})
			}
			dashboard.openModal(scoped)
			if settings, ok := scoped.(*settingsModal); ok {
				return dashboard, dashboard.updateSettings(settings.rows)
			}
			return dashboard, nil
		case sandboxApprovalPromptMessage:
			if sandboxes, ok := dashboard.tabs[0].(*sandboxesTab); ok {
				sandboxes.clearLifecyclePending()
			}
			if stale {
				return dashboard, dashboard.notify(notification{text: staleConfirmationNotice})
			}
			dashboard.openModal(scoped.dialog)
			return dashboard, nil
		case agentStartedMessage:
			if scoped.err == nil && scoped.view.SessionPhase == agentSessionRunning && (stale || dashboard.activeTab != 0) {
				return dashboard, tea.Batch(
					dashboard.notify(notification{level: notificationSuccess, text: "Agent session started in background; press a to attach"}),
					dashboard.tabs[0].init(),
				)
			}
		case settingsResult:
			return dashboard, dashboard.finishSettings(scoped)
		case changesExportedMessage:
			scoped.contextChanged = stale
			result.message = scoped
		case app.CopyInRequest, app.CopyOutRequest, changesExportRequestedMessage, profileEditorReadyMessage:
			if stale {
				return dashboard, dashboard.notify(notification{text: staleConfirmationNotice})
			}
		case changesCopiedMessage:
			scoped.contextChanged = stale
			result.message = scoped
		}
		command := scopeDialogResults(dashboard.updateTabs(result.message), result.context)
		switch outcome := result.message.(type) {
		case changesExportedMessage:
			if outcome.err == nil && !outcome.contextChanged {
				dashboard.notifications.clearErrors()
			}
		case changesCopiedMessage:
			if outcome.err == nil && !outcome.contextChanged {
				dashboard.notifications.clearErrors()
			}
		}
		return dashboard, command
	}
	switch message := message.(type) {
	case terminalRestoredMessage:
		return dashboard, dashboard.restoreTerminal(message.inner)
	case tea.ResumeMsg:
		return dashboard, dashboard.restoreTerminal(nil)
	case tea.ColorProfileMsg:
		dashboard.colorProfile = message.Profile
		dashboard.setTheme(dashboard.themePreference)
		return dashboard, nil
	case tea.BackgroundColorMsg:
		dashboard.lightBackground = !message.IsDark()
		dashboard.setTheme(dashboard.themePreference)
		return dashboard, nil
	case tea.WindowSizeMsg:
		dashboard.width, dashboard.height = message.Width, message.Height
		dashboard.hasSize = true
		dashboard.hits = viewHits{}
		dashboard.lastCardClick = cardClick{}
		tabs := dashboard.updateTabs(message)
		if dashboard.topModal() == nil {
			return dashboard, tabs
		}
		modal := dashboard.updateModal(len(dashboard.modals)-1, message)
		return dashboard, tea.Batch(modal, tabs)
	case tea.MouseClickMsg:
		return dashboard, dashboard.click(message)
	case tea.MouseWheelMsg:
		return dashboard, dashboard.scroll(message)
	case tea.MouseMsg:
		return dashboard, nil
	case errorMessage:
		return dashboard, dashboard.notify(errorNotification(message.err))
	case changesExportedMessage:
		command := dashboard.updateTabs(message)
		if message.err == nil && !message.contextChanged {
			dashboard.notifications.clearErrors()
		}
		return dashboard, command
	case changesCopiedMessage:
		command := dashboard.updateTabs(message)
		if message.err == nil && !message.contextChanged {
			dashboard.notifications.clearErrors()
		}
		return dashboard, command
	case statusMessage:
		return dashboard, dashboard.notify(notification{text: string(message)})
	case successMessage:
		return dashboard, dashboard.notify(notification{level: notificationSuccess, text: string(message)})
	case notificationExpiredMessage:
		dashboard.notifications.expire(dashboard.now())
		return dashboard, nil
	case credentialStoredMessage:
		command, _ := dashboard.deliverModal(message.owner, message)
		return dashboard, command
	case credentialRowsMessage:
		command, delivered := dashboard.deliverModal(message.owner, message)
		if !delivered {
			return dashboard, credentialRowsNotice(message)
		}
		return dashboard, command
	case credentialGrantMessage:
		if message.err != nil {
			return dashboard, tea.Batch(dashboard.notify(errorNotification(message.err)), dashboard.tabs[0].init())
		}
		return dashboard, tea.Batch(dashboard.notify(notification{level: notificationSuccess, text: message.success}), dashboard.tabs[0].init())
	case profileRuleSavedMessage:
		command, _ := dashboard.deliverModal(message.dialog, message)
		return dashboard, command
	case logBatch:
		for _, dialog := range dashboard.modals {
			if logs, ok := dialog.(*logsModal); ok && logs.stream == message.stream {
				command, _ := dashboard.deliverModal(logs, message)
				return dashboard, command
			}
		}
		// Without a reader the producer would block on a full channel.
		message.stream.cancel()
		return dashboard, nil
	case sourceFoldersMessage:
		command, _ := dashboard.deliverModal(message.wizard, message)
		return dashboard, command
	case createValidatedMessage:
		command, _ := dashboard.deliverModal(message.wizard, message)
		return dashboard, command
	case createFinishedMessage:
		if command, delivered := dashboard.deliverModal(message.wizard, message); delivered {
			if quit, ok := dashboard.topModal().(quitModal); ok {
				quit.creating = false
				dashboard.modals[len(dashboard.modals)-1] = quit
			}
			return dashboard, command
		}
		if message.err != nil {
			return dashboard, dashboard.notify(errorNotification(message.err))
		}
		return dashboard, dashboard.notify(notification{level: notificationSuccess, text: "Created sandbox " + message.id})
	case sandboxLifecycleMessage:
		if message.err == nil {
			dashboard.notifications.clearErrors()
		}
		return dashboard, dashboard.updateTabs(message)
	case doctorChecksMessage, doctorDiskUsageMessage, doctorBundleResult, doctorPrunedMessage:
		command := dashboard.updateTabs(message)
		if doctorMessageSucceeded(message) {
			dashboard.notifications.clearErrors()
		}
		return dashboard, command
	case sandboxStatsMessage:
		sandboxes, ok := dashboard.tabs[0].(*sandboxesTab)
		recovered := ok && message.err == nil && sandboxes.isRunning(message.id) && sandboxes.statsFailed[message.id]
		command := dashboard.updateTabs(message)
		if recovered {
			dashboard.notifications.clearErrors()
		}
		return dashboard, command
	case spinner.TickMsg:
		if quit, ok := dashboard.topModal().(quitModal); ok && quit.creating {
			return dashboard, dashboard.updateModal(len(dashboard.modals)-2, message)
		}
	case modal:
		if dashboard.topModal() != nil {
			return dashboard, dashboard.notify(notification{text: "Confirmation not shown: another dialog is open. Retry the action."})
		}
		dashboard.openModal(message)
		return dashboard, nil
	case sandboxSelectedMessage:
		dashboard.selectedSandboxID = message.id
	case tickMessage:
		if message.generation != dashboard.refreshGeneration && message.generation != 0 {
			return dashboard, nil
		}
		if dashboard.topModal() != nil {
			if message.generation == 0 {
				return dashboard, nil
			}
			return dashboard, dashboard.refreshTick()
		}
		var command tea.Cmd
		dashboard.tabs[dashboard.activeTab], command = dashboard.tabs[dashboard.activeTab].update(message)
		if message.generation == 0 {
			return dashboard, command
		}
		return dashboard, tea.Batch(dashboard.refreshTick(), command)
	}

	if input, ok := message.(tea.KeyPressMsg); ok {
		dashboard.lastCardClick = cardClick{}
		dialog := dashboard.topModal()
		_, isQuit := dialog.(quitModal)
		switch input.String() {
		case "ctrl+z":
			return dashboard, tea.Suspend
		case "q", "ctrl+c":
			create, isWizard := dialog.(*wizard)
			_, isScroll := dialog.(*scrollModal)
			isCreating := isWizard && !create.startedAt.IsZero()
			if !isQuit && (dialog == nil || isScroll || isCreating || dashboard.tooSmall()) {
				dashboard.openModal(quitModal{creating: isCreating})
				return dashboard, nil
			}
		case "pgup", "pgdown", "pgdn":
			if dashboard.modalOverflow > 0 && !dashboard.tooSmall() {
				direction := 1
				if input.String() == "pgup" {
					direction = -1
				}
				dashboard.modalOffset = min(dashboard.modalOverflow, max(0, dashboard.modalOffset+direction*max(1, dashboard.modalPage)))
				return dashboard, nil
			}
		case "j", "k":
			if _, ok := dialog.(confirmModal); ok && dashboard.modalOverflow > 0 && !dashboard.tooSmall() {
				direction := 1
				if input.String() == "k" {
					direction = -1
				}
				dashboard.modalOffset = min(dashboard.modalOverflow, max(0, dashboard.modalOffset+direction))
				return dashboard, nil
			}
		}
		if dashboard.tooSmall() && !isQuit {
			return dashboard, nil
		}
	}
	if _, ok := message.(tea.PasteMsg); ok && dashboard.tooSmall() {
		return dashboard, nil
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
		pressed := message.String()
		switch pressed {
		case "ctrl+s":
			return dashboard, scopeDialogResults(dashboard.openSettings(), dashboard.dialogContext)
		case "!":
			dashboard.openModal(dashboard.notifications.historyDialog())
			return dashboard, nil
		case "?":
			dashboard.openModal(dashboard.helpDialog())
			return dashboard, nil
		case "esc":
			if dashboard.notifications.dismissError() {
				return dashboard, nil
			}
		}
		switch pressed {
		case "1", "2", "3", "4", "5":
			return dashboard, dashboard.activateTab(int(pressed[0] - '1'))
		case "tab":
			return dashboard, dashboard.activateTab((previous + 1) % len(dashboard.tabs))
		case "shift+tab":
			return dashboard, dashboard.activateTab((previous + len(dashboard.tabs) - 1) % len(dashboard.tabs))
		case "ctrl+r":
			dashboard.notifications.resetDismissed()
			return dashboard, dashboard.tabs[previous].init()
		default:
			var command tea.Cmd
			dashboard.tabs[previous], command = dashboard.tabs[previous].update(message)
			return dashboard, scopeDialogResults(command, dashboard.dialogContext)
		}
	case tea.KeyReleaseMsg, tea.PasteMsg:
		return dashboard, nil
	default:
		command := dashboard.updateTabs(message)
		if _, ok := message.(sandboxSelectedMessage); ok {
			if changes, ok := dashboard.tabs[dashboard.activeTab].(*changesTab); ok {
				return dashboard, tea.Batch(command, changes.init())
			}
		}
		return dashboard, command
	}
}

func doctorMessageSucceeded(message tea.Msg) bool {
	switch message := message.(type) {
	case doctorChecksMessage:
		return message.err == nil
	case doctorDiskUsageMessage:
		return message.err == nil
	case doctorBundleResult:
		return message.err == nil
	case doctorPrunedMessage:
		return message.err == nil
	}
	return false
}

func (dashboard *model) activateTab(index int) tea.Cmd {
	if dashboard.activeTab == index {
		return nil
	}
	if changes, ok := dashboard.tabs[dashboard.activeTab].(*changesTab); ok {
		// Invalidate any in-flight workspace review so tabbing past Changes never leaks an error toast.
		changes.request++
		changes.loading = false
	}
	dashboard.activeTab = index
	return dashboard.tabs[index].init()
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
	dashboard.modalOffset, dashboard.modalOverflow, dashboard.modalPage = 0, 0, 0
	dashboard.lastCardClick = cardClick{}
}

func (dashboard *model) updateModal(index int, message tea.Msg) tea.Cmd {
	next, command := dashboard.modals[index].update(message)
	if next == nil {
		copy(dashboard.modals[index:], dashboard.modals[index+1:])
		last := len(dashboard.modals) - 1
		dashboard.modals[last] = nil
		dashboard.modals = dashboard.modals[:last]
		dashboard.dialogContext++
		dashboard.modalOffset, dashboard.modalOverflow, dashboard.modalPage = 0, 0, 0
	} else {
		dashboard.modals[index] = next
	}
	return command
}

func (dashboard *model) deliverModal(owner modal, message tea.Msg) (tea.Cmd, bool) {
	for index := len(dashboard.modals) - 1; index >= 0; index-- {
		if dashboard.modals[index] == owner {
			return dashboard.updateModal(index, message), true
		}
	}
	return nil, false
}

func (dashboard *model) helpDialog() *scrollModal {
	active := dashboard.tabs[dashboard.activeTab]
	helpView := newHelpView(theme{})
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

func newHelpView(palette theme) help.Model {
	helpView := help.New()
	helpView.ShortSeparator = "  "
	helpView.Styles = help.Styles{ShortKey: palette.accent, Ellipsis: palette.inactive}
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
		{"!", "notifications"}, {"ctrl+z", "suspend"}, {"1–5 / tab / shift+tab", "switch tabs"},
		{"ctrl+s", "settings"},
	})
}

func dialogBindings() []key.Binding {
	return helpBindings([]keyHelp{
		{"esc / ctrl+d:", "cancel"}, {"enter", "submit input or cancel confirmation"},
		{"y", "confirm"}, {"n", "cancel confirmation"}, {"pgup/pgdn", "scroll"},
		{"enter / u", "edit / reset setting"}, {"g", "credentials in Settings"},
		{"j/k", "select or scroll"},
	})
}

// restoreTerminal repaints after a child process returned the TTY. The clear-
// screen, window-size sync and inner outcome run before active-tab reload so
// shell status or errors are not delayed by slow runtime calls. The active tab
// reloads only when no dialog hides it and the inner result does not already
// refresh tabs (profilesChangedMessage calls profilesTab.init).
func (dashboard *model) restoreTerminal(inner tea.Msg) tea.Cmd {
	commands := []tea.Cmd{tea.ClearScreen, tea.RequestWindowSize}
	if inner != nil {
		commands = append(commands, forwardInner(inner))
	}
	if dashboard.topModal() == nil && !refreshesTabs(inner) {
		commands = append(commands, dashboard.tabs[dashboard.activeTab].init())
	}
	return tea.Sequence(commands...)
}

func refreshesTabs(message tea.Msg) bool {
	_, changed := message.(profilesChangedMessage)
	return changed
}

// Deliver an exec callback's message after the terminal redraw commands.
func forwardInner(message tea.Msg) tea.Cmd {
	if message == nil {
		return nil
	}
	return func() tea.Msg { return message }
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
		case modal, nestedModalMessage, sandboxApprovalPromptMessage, agentStartedMessage, settingsResult, sandboxWorkspaceReviewMessage, sandboxInspectedMessage, changesExportRequestedMessage, changesExportedMessage,
			app.CopyInRequest, app.CopyOutRequest, changesCopiedMessage, profileEditorReadyMessage:
			return dialogResult{context: context, message: result}
		default:
			return result
		}
	}
}

func (dashboard *model) updateTabs(message tea.Msg) tea.Cmd {
	// A tab's asynchronous result can arrive after the user switches tabs.
	var commands [5]tea.Cmd
	for index, current := range dashboard.tabs {
		dashboard.tabs[index], commands[index] = current.update(message)
	}
	return tea.Batch(commands[:]...)
}

func (dashboard *model) tooSmall() bool {
	return dashboard.hasSize && (dashboard.width < minimumWidth || dashboard.height < minimumHeight)
}

func (dashboard *model) View() tea.View {
	dashboard.hits = viewHits{context: dashboard.dialogContext, tab: dashboard.activeTab}
	width, height := max(1, dashboard.width), max(1, dashboard.height)
	if !dashboard.hasSize {
		width, height = 80, 24
	}
	if dashboard.tooSmall() {
		content := "Terminal too small (need 60×16)"
		if quit, ok := dashboard.topModal().(quitModal); ok {
			content += "\n\n" + quit.view() + "\n" + renderButtonLabels(modalButtons(quit))
		}
		view := tea.NewView(fitContent(lipgloss.Wrap(content, width, ""), width, height))
		view.AltScreen = true
		return view
	}

	active := dashboard.tabs[dashboard.activeTab]
	header := dashboard.renderHeader(width)
	helpView := newHelpView(dashboard.palette)
	helpView.SetWidth(width)
	globals, dialogs := globalBindings(), dialogBindings()
	modal := dashboard.topModal()
	footerBindings := func(modalOverflow int) []key.Binding {
		bindings := append(globals[:3:3], helpBindings(active.keyHelp())...)
		bindings = append(bindings, globals[3:]...)
		if modal == nil {
			return bindings
		}
		if settings, ok := modal.(*settingsModal); ok {
			switch {
			case settings.busy:
				return helpBindings([]keyHelp{{key: "…", description: "saving settings — wait"}})
			case settings.editing:
				if len(settings.choices) > 0 {
					return helpBindings([]keyHelp{{key: "↑/↓", description: "choose value"}, {key: "enter", description: "save"}, {key: "esc / ctrl+d", description: "back"}})
				}
				return helpBindings([]keyHelp{{key: "enter", description: "save"}, {key: "esc / ctrl+d", description: "back"}})
			case settings.reload:
				return helpBindings([]keyHelp{{key: "y", description: "reload settings.yaml"}, {key: "n", description: "close"}, {key: "esc / ctrl+d", description: "cancel"}})
			}
			bindings := []key.Binding{dialogs[0]}
			if modalOverflow > 0 {
				bindings = append(bindings, dialogs[4])
			}
			bindings = append(bindings, helpBindings([]keyHelp{{key: "j/k", description: "select"}})...)
			if len(settings.rows) > 0 && settings.selected >= 0 && settings.selected < len(settings.rows) && settings.rows[settings.selected].Editable {
				bindings = append(bindings, dialogs[5])
			}
			if settings.credentials != nil {
				bindings = append(bindings, dialogs[6])
			}
			return bindings
		}
		if panel, ok := modal.(*credentialPanel); ok {
			if panel.busy {
				return helpBindings([]keyHelp{{key: "…", description: "working…"}})
			}
			if panel.rotating || (panel.form != nil && panel.form.waiting) {
				return helpBindings([]keyHelp{{key: "…", description: "waiting for private terminal prompt"}})
			}
		}
		if create, ok := modal.(*wizard); ok {
			if !create.startedAt.IsZero() {
				return helpBindings([]keyHelp{{key: "…", description: "creating sandbox — wait for completion"}})
			}
			if create.credentialForm != nil && create.credentialForm.waiting {
				return helpBindings([]keyHelp{{key: "…", description: "waiting for private terminal prompt"}})
			}
		}
		if _, ok := modal.(*scrollModal); ok || modalOverflow > 0 {
			return []key.Binding{dialogs[0], dialogs[4]}
		}
		return dialogs[:1]
	}
	frame := dashboard.palette.panel
	headerHeight := lipgloss.Height(header)
	var footer string
	layout := func(modalOverflow int) (int, int, string) {
		footer = helpView.ShortHelpView(footerBindings(modalOverflow))
		freeHeight := height - headerHeight - lipgloss.Height(footer) - frame.GetVerticalFrameSize()
		toasts := ""
		if dialog, ok := modal.(*scrollModal); !ok || dialog.closeKey != "!" {
			toasts = dashboard.notifications.renderToasts(dashboard.now(), dashboard.palette, width, min(4, max(0, freeHeight-10)))
		}
		if toasts != "" {
			freeHeight -= lipgloss.Height(toasts)
		}
		return width - frame.GetHorizontalFrameSize(), max(1, freeHeight), toasts
	}
	bodyWidth, bodyHeight, toasts := layout(0)
	var rendered renderedModal
	if modal != nil {
		rendered = renderModal(modal, dashboard.palette, bodyWidth, bodyHeight, dashboard.modalOffset)
		dashboard.modalOffset = rendered.offset
		if rendered.overflow > 0 {
			// The overflow footer has different keys and may wrap to another line.
			bodyWidth, bodyHeight, toasts = layout(rendered.overflow)
			rendered = renderModal(modal, dashboard.palette, bodyWidth, bodyHeight, dashboard.modalOffset)
		}
		dashboard.modalOffset, dashboard.modalOverflow, dashboard.modalPage = rendered.offset, rendered.overflow, rendered.page
	}
	if toasts != "" {
		header += "\n" + toasts
	}
	dashboard.hits.body = hitBox{frame.GetBorderLeftSize(), lipgloss.Height(header) + frame.GetBorderTopSize(), bodyWidth, bodyHeight}
	for _, current := range dashboard.tabs {
		if resizable, ok := current.(interface{ setSize(int, int) }); ok {
			resizable.setSize(bodyWidth, bodyHeight)
		}
	}
	var body string
	if modal != nil {
		body = rendered.content
		dashboard.hits.dialog = rendered.box.translated(dashboard.hits.body)
		for _, button := range rendered.buttons {
			button.box = button.box.translated(dashboard.hits.body)
			dashboard.hits.buttons = append(dashboard.hits.buttons, button)
		}
	} else {
		body = active.view(bodyWidth, bodyHeight)
		if sandboxes, ok := active.(*sandboxesTab); ok {
			for _, card := range sandboxes.cardHits {
				card.box = card.box.translated(dashboard.hits.body)
				dashboard.hits.cards = append(dashboard.hits.cards, card)
			}
		}
	}
	body = frame.Width(width).Height(bodyHeight + frame.GetVerticalFrameSize()).
		Render(fitContent(body, bodyWidth, bodyHeight))
	content := strings.Join([]string{header, body, footer}, "\n")
	if dashboard.colorProfile <= colorprofile.ASCII || dashboard.themePreference == themeNone {
		content = ansi.Strip(content)
	}
	view := tea.NewView(content)
	view.AltScreen = true
	view.MouseMode = tea.MouseModeCellMotion
	return view
}

func (dashboard *model) renderHeader(width int) string {
	const helpHint = "? help  ctrl+s settings"
	brand := dashboard.palette.accent.Render("Beetle Box")
	if changes, ok := dashboard.tabs[dashboard.activeTab].(*changesTab); dashboard.topModal() != nil || ok && changes.detailTitle != "" {
		brand += "  ❮ esc"
	}
	lines := []string{brand}
	for index, current := range dashboard.tabs {
		label := fmt.Sprintf("%d %s", index+1, current.title())
		if index == dashboard.activeTab {
			label = dashboard.palette.accent.Render("[" + label + "]")
		}
		row := len(lines) - 1
		available := width
		if row == 0 {
			available -= len(helpHint) + 2
		}
		if lipgloss.Width(lines[row])+2+lipgloss.Width(label) > available {
			dashboard.hits.tabs[index] = hitBox{0, row + 1, lipgloss.Width(label), 1}
			lines = append(lines, label)
		} else {
			dashboard.hits.tabs[index] = hitBox{lipgloss.Width(lines[row]) + 2, row, lipgloss.Width(label), 1}
			lines[row] += "  " + label
		}
	}
	lines[0] += strings.Repeat(" ", width-lipgloss.Width(lines[0])-len(helpHint)) + helpHint
	return strings.Join(lines, "\n")
}

func fitContent(content string, width, height int) string {
	lines := strings.Split(content, "\n")
	lines = lines[:min(len(lines), height)]
	for index, line := range lines {
		// lipgloss expands tabs later, which would push a truncated line past the panel.
		line = strings.ReplaceAll(line, "\t", "    ")
		lines[index] = ansi.Truncate(line, width, "…")
	}
	return strings.Join(lines, "\n")
}

func (dashboard *model) refreshTick() tea.Cmd {
	generation := dashboard.refreshGeneration
	return tea.Tick(dashboard.refreshInterval, func(time.Time) tea.Msg { return tickMessage{generation} })
}
