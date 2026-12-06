package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"charm.land/bubbles/v2/spinner"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
)

const (
	newSandboxRepo = iota
	newSandboxCommit
	newSandboxProfile
	newSandboxSummary
)

const modalCancelHint = "esc / ctrl+d: cancel"
const buttonGap = "    "

type confirmModal struct {
	prompt      string
	action      string
	confirm     tea.Cmd
	destructive bool
}

type quitModal struct{ creating bool }

type modalButton struct {
	label string
	key   rune
}

type pathInputModal struct {
	prompt  string
	input   textinput.Model
	invalid bool
	confirm func(path string) tea.Msg
}

type typedConfirmModal struct {
	prompt   string
	expected string
	confirm  tea.Cmd
	input    textinput.Model
	invalid  bool
}

type filterModal struct {
	title string
	input textinput.Model
	apply func(query string) tea.Cmd
}

type newSandboxModal struct {
	ctx       context.Context
	create    func(context.Context, app.CreateSandboxRequest) (app.CreateSandboxResult, error)
	onCreated func(string) tea.Msg
	inputs    [2]textinput.Model
	defaults  [2]string
	profiles  []app.ProfileSummary
	step      int
	profile   int
	startedAt time.Time
	spinner   spinner.Model
	loadError error
	formError error
}

type newSandboxResult struct {
	id  string
	err error
}

func newPathInputModal(prompt string, confirm func(path string) tea.Msg) pathInputModal {
	return pathInputModal{prompt: prompt, input: newPromptInput(), confirm: confirm}
}

func newTypedConfirmModal(prompt, expected string, confirm tea.Cmd) typedConfirmModal {
	return typedConfirmModal{prompt: prompt, expected: expected, confirm: confirm, input: newPromptInput()}
}

func newPromptInput() textinput.Model {
	input := textinput.New()
	input.KeyMap.Paste.SetEnabled(false) // Terminal paste still arrives as tea.PasteMsg.
	input.Focus()
	return input
}

func renderModal(dialog modal, palette theme, width, height, offset int) renderedModal {
	border := palette.panel
	settings, isSettings := dialog.(*settingsModal)
	if isSettings {
		settings.input.SetWidth(max(1, width-border.GetHorizontalFrameSize()-2))
	}
	if scroll, ok := dialog.(*scrollModal); ok {
		scroll.region.SetWidth(max(1, width-border.GetHorizontalFrameSize()))
		scroll.region.SetHeight(max(1, height-border.GetVerticalFrameSize()-1))
	}
	content := dialog.view()
	switch dialog := dialog.(type) {
	case typedConfirmModal:
		border = palette.dangerPanel
	case confirmModal:
		if dialog.destructive {
			border = palette.dangerPanel
		}
	}
	borderSize := border.GetHorizontalFrameSize()
	if width <= borderSize {
		return renderedModal{content: fitContent(content, width, height)}
	}
	buttons := modalButtons(dialog)
	buttonLine := renderButtonLabels(buttons)
	dialogWidth := min(width, max(lipgloss.Width(content), lipgloss.Width(buttonLine))+borderSize)
	innerWidth := dialogWidth - borderSize
	innerHeight := max(1, height-border.GetVerticalFrameSize())
	if len(buttons) > 0 {
		innerHeight--
	}
	if isSettings {
		offset = settings.selectionOffset(content, innerWidth, innerHeight, offset)
	}
	lines := strings.Split(lipgloss.Wrap(content, innerWidth, ""), "\n")
	overflow := max(0, len(lines)-innerHeight)
	firstLine := min(max(0, offset), overflow)
	content = fitContent(strings.Join(lines[firstLine:], "\n"), innerWidth, innerHeight)
	if len(buttons) > 0 {
		content += "\n" + buttonLine
	}
	content = border.Width(dialogWidth).Render(content)
	dialogHeight := lipgloss.Height(content)
	left, top := max(0, (width-dialogWidth)/2), max(0, (height-dialogHeight)/2)
	rendered := renderedModal{
		content: lipgloss.Place(width, height, lipgloss.Center, lipgloss.Center, content),
		offset:  firstLine, overflow: overflow, box: hitBox{left, top, dialogWidth, dialogHeight},
	}
	column := left + border.GetBorderLeftSize()
	row := top + dialogHeight - border.GetBorderBottomSize() - 1
	for _, button := range buttons {
		buttonWidth := lipgloss.Width(button.label)
		if column+buttonWidth <= left+dialogWidth-border.GetBorderRightSize() {
			rendered.buttons = append(rendered.buttons, buttonHit{button.key, hitBox{column, row, buttonWidth, 1}})
		}
		column += buttonWidth + len(buttonGap)
	}
	return rendered
}

func modalButtons(dialog modal) []modalButton {
	switch dialog := dialog.(type) {
	case *settingsModal:
		switch {
		case dialog.busy, dialog.editing && !dialog.reload:
			return nil
		case dialog.reload:
			return []modalButton{{"[y] Reload", 'y'}, {"[n] Close", 'n'}}
		case dialog.rows[dialog.selected].Editable:
			return []modalButton{{"[e] Edit", 'e'}, {"[u] Reset to default", 'u'}}
		default:
			return nil
		}
	case confirmModal:
		action := dialog.action
		if action == "" {
			action = "Confirm"
		}
		return []modalButton{{"[y] " + action, 'y'}, {"[n] cancel (default)", 'n'}}
	case quitModal:
		buttons := []modalButton{{"[enter/n] No (default)", 'n'}}
		if !dialog.creating {
			buttons = append(buttons, modalButton{"[y] Yes", 'y'})
		}
		return buttons
	default:
		return nil
	}
}

func renderButtonLabels(buttons []modalButton) string {
	var labels []string
	for _, button := range buttons {
		labels = append(labels, button.label)
	}
	return strings.Join(labels, buttonGap)
}

func (dialog *scrollModal) update(message tea.Msg) (modal, tea.Cmd) {
	if input, ok := message.(tea.KeyPressMsg); ok {
		switch input.String() {
		case "esc", "ctrl+d", dialog.closeKey:
			return nil, nil
		}
	}
	var command tea.Cmd
	dialog.region, command = dialog.region.Update(message)
	return dialog, command
}

func (dialog *scrollModal) view() string {
	return dialog.title + "\n" + dialog.region.View()
}

func openNewSandboxModal(ctx context.Context, config *app.ConfigService,
	create func(context.Context, app.CreateSandboxRequest) (app.CreateSandboxResult, error),
	onCreated func(string) tea.Msg,
) tea.Cmd {
	return func() tea.Msg {
		profiles, profilesError := config.Profiles(ctx)
		if profilesError == nil && len(profiles) == 0 {
			profilesError = errors.New("no profiles available")
		}
		directory, err := os.Getwd()
		if err != nil {
			err = fmt.Errorf("read working directory: %w", err)
		}
		dialog := newSandboxModal{
			ctx: ctx, create: create, onCreated: onCreated, profiles: profiles, loadError: profilesError,
			defaults: [2]string{directory, "HEAD"}, formError: err,
		}
		for index, prompt := range [2]string{"Repo path: ", "Commit: "} {
			input := newPromptInput()
			input.Prompt = prompt
			input.Placeholder = safeText(dialog.defaults[index])
			dialog.inputs[index] = input
		}
		dialog.inputs[newSandboxCommit].Blur()
		return dialog
	}
}

func (dialog confirmModal) update(message tea.Msg) (modal, tea.Cmd) {
	if key, ok := message.(tea.KeyPressMsg); ok {
		switch key.String() {
		case "y":
			return nil, dialog.confirm
		case "n", "esc", "enter", "ctrl+c", "ctrl+d":
			return nil, nil
		}
	}
	return dialog, nil
}

func (dialog confirmModal) view() string {
	return dialog.prompt
}

func (dialog quitModal) update(message tea.Msg) (modal, tea.Cmd) {
	if input, ok := message.(tea.KeyPressMsg); ok {
		switch input.String() {
		case "y":
			if !dialog.creating {
				return nil, tea.Quit
			}
		case "n", "enter", "esc", "ctrl+d", "ctrl+c":
			return nil, nil
		}
	}
	return dialog, nil
}

func (dialog quitModal) view() string {
	const prompt = "Quit Beetle Box? Sandboxes keep running."
	if dialog.creating {
		return prompt + "\nA create is still running. Wait for it to finish before quitting."
	}
	return prompt
}

func (dialog pathInputModal) update(message tea.Msg) (modal, tea.Cmd) {
	if key, ok := message.(tea.KeyPressMsg); ok {
		switch key.String() {
		case "esc", "ctrl+c", "ctrl+d":
			return nil, nil
		case "enter":
			path := dialog.input.Value()
			if strings.TrimSpace(path) == "" {
				dialog.invalid = true
				return dialog, nil
			}
			return nil, func() tea.Msg { return dialog.confirm(path) }
		}
		dialog.invalid = false
	}
	var command tea.Cmd
	dialog.input, command = dialog.input.Update(message)
	return dialog, command
}

func (dialog pathInputModal) view() string {
	hint := "enter: confirm / " + modalCancelHint
	if dialog.invalid {
		hint = "Enter a nonblank path\n" + hint
	}
	return safeText(dialog.prompt) + "\n" + safeInputView(dialog.input) + "\n" + hint
}

func (dialog typedConfirmModal) update(message tea.Msg) (modal, tea.Cmd) {
	if key, ok := message.(tea.KeyPressMsg); ok {
		switch key.String() {
		case "esc", "ctrl+c", "ctrl+d":
			return nil, nil
		case "enter":
			if dialog.expected != "" && dialog.input.Value() == dialog.expected {
				return nil, dialog.confirm
			}
			dialog.invalid = true
			return dialog, nil
		}
	}
	var command tea.Cmd
	dialog.input, command = dialog.input.Update(message)
	return dialog, command
}

func (dialog typedConfirmModal) view() string {
	hint := "type " + safeText(dialog.expected) + " to confirm"
	if dialog.invalid {
		hint = "✖ " + hint
	}
	return strings.Join([]string{dialog.prompt, hint, safeInputView(dialog.input),
		"enter: submit / " + modalCancelHint}, "\n")
}

func (dialog newSandboxModal) update(message tea.Msg) (modal, tea.Cmd) {
	if result, ok := message.(newSandboxResult); ok {
		if result.err == nil {
			return nil, func() tea.Msg { return dialog.onCreated(result.id) }
		}
		dialog.formError = result.err
		dialog.startedAt = time.Time{}
		return dialog, nil
	}
	if !dialog.startedAt.IsZero() {
		var command tea.Cmd
		dialog.spinner, command = dialog.spinner.Update(message)
		return dialog, command
	}

	if key, ok := message.(tea.KeyPressMsg); ok {
		switch key.String() {
		case "esc", "ctrl+c", "ctrl+d":
			return nil, nil
		}
		if dialog.loadError != nil {
			return dialog, nil
		}
		switch dialog.step {
		case newSandboxRepo, newSandboxCommit:
			if key.String() == "enter" {
				dialog.formError = nil
				dialog.inputs[dialog.step].Blur()
				dialog.step++
				if dialog.step == newSandboxCommit {
					return dialog, dialog.inputs[newSandboxCommit].Focus()
				}
				return dialog, nil
			}
		case newSandboxProfile:
			switch key.String() {
			case "up", "k":
				dialog.profile = max(0, dialog.profile-1)
			case "down", "j":
				dialog.profile = min(len(dialog.profiles)-1, dialog.profile+1)
			case "enter":
				dialog.step = newSandboxSummary
			case "b":
				dialog.step = newSandboxCommit
				return dialog, dialog.inputs[newSandboxCommit].Focus()
			}
		case newSandboxSummary:
			switch key.String() {
			case "n":
				return nil, nil
			case "b":
				dialog.step = newSandboxRepo
				dialog.formError = nil
				return dialog, dialog.inputs[newSandboxRepo].Focus()
			case "y":
				dialog.startedAt = time.Now()
				dialog.spinner = spinner.New(spinner.WithSpinner(spinner.MiniDot))
				dialog.formError = nil
				request := app.CreateSandboxRequest{
					RepoPath: dialog.value(newSandboxRepo),
					Commit:   dialog.value(newSandboxCommit),
					Profile:  dialog.profiles[dialog.profile].Name,
				}
				create := func() tea.Msg {
					result, err := dialog.create(dialog.ctx, request)
					return newSandboxResult{id: result.Sandbox.ID, err: err}
				}
				return dialog, tea.Batch(create, dialog.spinner.Tick)
			}
		}
	}
	if dialog.loadError == nil && dialog.step <= newSandboxCommit {
		var command tea.Cmd
		dialog.inputs[dialog.step], command = dialog.inputs[dialog.step].Update(message)
		return dialog, command
	}
	return dialog, nil
}

func (dialog newSandboxModal) value(index int) string {
	if value := dialog.inputs[index].Value(); value != "" {
		return value
	}
	return dialog.defaults[index]
}

func (dialog newSandboxModal) view() string {
	lines := []string{"New Sandbox"}
	if dialog.loadError != nil {
		return strings.Join(append(lines, safeText(formatError(dialog.loadError)), modalCancelHint), "\n")
	}
	if dialog.formError != nil {
		lines = append(lines, safeText(formatError(dialog.formError)))
	}

	switch dialog.step {
	case newSandboxRepo, newSandboxCommit:
		hint := "enter: next"
		if dialog.inputs[dialog.step].Value() == "" && dialog.defaults[dialog.step] != "" {
			hint = "enter: use default"
		}
		lines = append(lines, safeInputView(dialog.inputs[dialog.step]), hint+" / "+modalCancelHint)
	case newSandboxProfile:
		lines = append(lines, "Choose a profile:")
		for index, profile := range dialog.profiles {
			marker, badge := "  ", "[NETWORK]"
			if index == dialog.profile {
				marker = "> "
			}
			if profile.Offline {
				badge = "[OFFLINE]"
			}
			lines = append(lines, marker+badge+" "+safeText(profile.Name))
		}
		lines = append(lines, "up/down: select / enter: review / b: back / "+modalCancelHint)
	case newSandboxSummary:
		profile := dialog.profiles[dialog.profile]
		network := "policy-controlled (requires the egress proxy)"
		if profile.Offline {
			network = "none"
		}
		lines = append(lines,
			"Source path: "+safeText(dialog.value(newSandboxRepo)),
			"Commit: "+safeText(dialog.value(newSandboxCommit)),
			"Profile: "+safeText(profile.Name),
			"Network access: "+network,
			"No live host writes to the source checkout; the sandbox uses a committed snapshot.",
		)
		if !dialog.startedAt.IsZero() {
			elapsed := time.Since(dialog.startedAt) / time.Second
			lines = append(lines, fmt.Sprintf("%s Creating sandbox… (%ds elapsed)", dialog.spinner.View(), elapsed),
				"First image pull can take a while.")
		} else {
			lines = append(lines, "y: create / b: edit / n, esc or ctrl+d: cancel")
		}
	}
	return strings.Join(lines, "\n")
}

func (dialog filterModal) update(message tea.Msg) (modal, tea.Cmd) {
	if key, ok := message.(tea.KeyPressMsg); ok {
		switch key.String() {
		case "ctrl+c", "ctrl+d":
			return nil, nil
		case "esc":
			return nil, dialog.apply("")
		case "enter":
			return nil, dialog.apply(dialog.input.Value())
		}
	}
	var command tea.Cmd
	dialog.input, command = dialog.input.Update(message)
	return dialog, command
}

func (dialog filterModal) view() string {
	return dialog.title + "\n" + safeInputView(dialog.input) + "\nenter: apply / esc: clear / ctrl+d: cancel"
}

// The filter applies synchronously so a quick esc after enter cannot be reordered.
func newFilterModal(title, query string, apply func(query string) tea.Cmd) tea.Cmd {
	input := newPromptInput()
	input.SetValue(query)
	return func() tea.Msg { return filterModal{title: title, input: input, apply: apply} }
}

func safeInputView(input textinput.Model) string {
	value := input.Value()
	if escaped := safeText(value); escaped != value {
		// Escape the display copy without changing the value sent to the app.
		prefix := string([]rune(value)[:input.Position()])
		input.SetValue(escaped)
		input.SetCursor(len([]rune(safeText(prefix))))
	}
	return input.View()
}
