package tui

import (
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
)

type confirmModal struct {
	prompt  string
	confirm tea.Cmd
}

type pathInputModal struct {
	prompt  string
	input   textinput.Model
	invalid bool
	confirm func(path string) tea.Msg
}

func newPathInputModal(prompt string, confirm func(path string) tea.Msg) pathInputModal {
	input := textinput.New()
	input.KeyMap.Paste.SetEnabled(false) // Terminal paste still arrives as tea.PasteMsg.
	input.Focus()
	return pathInputModal{prompt: prompt, input: input, confirm: confirm}
}

func (dialog confirmModal) update(message tea.Msg) (modal, tea.Cmd) {
	if key, ok := message.(tea.KeyPressMsg); ok {
		switch key.String() {
		case "y":
			return nil, dialog.confirm
		case "n", "esc", "enter", "ctrl+c":
			return nil, nil
		}
	}
	return dialog, nil
}

func (dialog confirmModal) view() string {
	return dialog.prompt + "\ny: confirm / n or esc: cancel (default)"
}

func (dialog pathInputModal) update(message tea.Msg) (modal, tea.Cmd) {
	if key, ok := message.(tea.KeyPressMsg); ok {
		switch key.String() {
		case "esc", "ctrl+c":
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
	hint := "enter: confirm / esc: cancel"
	if dialog.invalid {
		hint = "Enter a nonblank path\n" + hint
	}
	return dialog.prompt + "\n" + dialog.input.View() + "\n" + hint
}
