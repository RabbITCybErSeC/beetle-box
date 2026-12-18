package tui

import (
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

const modalCancelHint = "esc / ctrl+d: cancel"
const buttonGap = "    "

type confirmModal struct {
	prompt      string
	items       []string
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
	if create, ok := dialog.(*wizard); ok {
		create.folderRows = max(1, min(10, height-7))
	}
	if credentials, ok := dialog.(*credentialPanel); ok {
		credentials.pageSize = max(1, (height-5)/2)
	}
	if full, ok := dialog.(interface{ fullView(int, int) string }); ok {
		return renderedModal{content: full.fullView(width, height), box: hitBox{width: width, height: height}}
	}
	border := palette.panel
	settings, isSettings := dialog.(*settingsModal)
	if isSettings {
		settings.input.SetWidth(max(1, width-border.GetHorizontalFrameSize()-2))
	}
	if scroll, ok := dialog.(*scrollModal); ok {
		if scroll.fullScreen {
			scroll.region.SetWidth(width)
			scroll.region.SetHeight(max(1, height-1))
			return renderedModal{content: scroll.view(), box: hitBox{width: width, height: height}}
		}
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
	content, firstLine, overflow, page := modalBody(dialog, content, innerWidth, innerHeight, offset)
	if len(buttons) > 0 {
		content += "\n" + buttonLine
	}
	content = border.Width(dialogWidth).Render(content)
	dialogHeight := lipgloss.Height(content)
	left, top := max(0, (width-dialogWidth)/2), max(0, (height-dialogHeight)/2)
	rendered := renderedModal{
		content: lipgloss.Place(width, height, lipgloss.Center, lipgloss.Center, content),
		offset:  firstLine, overflow: overflow, page: page, box: hitBox{left, top, dialogWidth, dialogHeight},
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

func modalBody(dialog modal, content string, innerWidth, innerHeight, offset int) (string, int, int, int) {
	if confirm, ok := dialog.(confirmModal); ok && len(confirm.items) > 0 {
		// Keep the count, consequence and buttons fixed while only the target list scrolls.
		header := lipgloss.Wrap(confirm.prompt, innerWidth, "")
		lines := strings.Split(lipgloss.Wrap(strings.Join(confirm.items, "\n"), innerWidth, ""), "\n")
		listRows := innerHeight - lipgloss.Height(header)
		if listRows <= 0 {
			return fitContent(header, innerWidth, innerHeight), 0, len(lines), 1
		}
		overflow := max(0, len(lines)-listRows)
		firstLine := min(max(0, offset), overflow)
		body := fitContent(strings.Join(lines[firstLine:], "\n"), innerWidth, listRows)
		return header + "\n" + body, firstLine, overflow, listRows
	}
	lines := strings.Split(lipgloss.Wrap(content, innerWidth, ""), "\n")
	overflow := max(0, len(lines)-innerHeight)
	firstLine := min(max(0, offset), overflow)
	return fitContent(strings.Join(lines[firstLine:], "\n"), innerWidth, innerHeight), firstLine, overflow, 3
}

func modalButtons(dialog modal) []modalButton {
	switch dialog := dialog.(type) {
	case *credentialPanel:
		switch {
		case dialog.confirm != nil:
			return modalButtons(*dialog.confirm)
		case dialog.form != nil || dialog.busy:
			return nil
		case dialog.action == "":
			return []modalButton{{"[n] Add", 'n'}, {"[d] Delete", 'd'}}
		default:
			return []modalButton{{"[e] Select", 'e'}}
		}
	case *settingsModal:
		var buttons []modalButton
		if dialog.credentials != nil {
			buttons = []modalButton{{"[g] Credentials", 'g'}}
		}
		switch {
		case dialog.busy, dialog.editing && !dialog.reload:
			return nil
		case dialog.reload:
			return []modalButton{{"[y] Reload", 'y'}, {"[n] Close", 'n'}}
		case len(dialog.rows) > 0 && dialog.rows[dialog.selected].Editable:
			return append(buttons, modalButton{"[e] Edit", 'e'}, modalButton{"[u] Reset to default", 'u'})
		default:
			return buttons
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
	if len(dialog.items) == 0 {
		return dialog.prompt
	}
	return dialog.prompt + "\n" + strings.Join(dialog.items, "\n")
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
