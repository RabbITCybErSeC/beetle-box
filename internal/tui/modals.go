package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
)

const (
	newSandboxRepo = iota
	newSandboxCommit
	newSandboxProfile
	newSandboxSummary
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

type newSandboxModal struct {
	ctx       context.Context
	create    func(context.Context, app.CreateSandboxRequest) (app.CreateSandboxResult, error)
	onCreated func(string) tea.Msg
	inputs    [2]textinput.Model
	defaults  [2]string
	profiles  []app.ProfileSummary
	step      int
	profile   int
	creating  bool
	loadError error
	formError error
}

type newSandboxResult struct {
	id  string
	err error
}

func newPathInputModal(prompt string, confirm func(path string) tea.Msg) pathInputModal {
	input := textinput.New()
	input.KeyMap.Paste.SetEnabled(false) // Terminal paste still arrives as tea.PasteMsg.
	input.Focus()
	return pathInputModal{prompt: prompt, input: input, confirm: confirm}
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
			input := textinput.New()
			input.Prompt = prompt
			input.KeyMap.Paste.SetEnabled(false)
			input.Placeholder = safeText(dialog.defaults[index])
			dialog.inputs[index] = input
		}
		dialog.inputs[newSandboxRepo].Focus()
		return dialog
	}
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
	return safeText(dialog.prompt) + "\n" + safeInputView(dialog.input) + "\n" + hint
}

func (dialog newSandboxModal) update(message tea.Msg) (modal, tea.Cmd) {
	if result, ok := message.(newSandboxResult); ok {
		if result.err == nil {
			return nil, func() tea.Msg { return dialog.onCreated(result.id) }
		}
		dialog.formError = result.err
		dialog.creating = false
		return dialog, nil
	}
	if dialog.creating {
		return dialog, nil
	}

	if key, ok := message.(tea.KeyPressMsg); ok {
		switch key.String() {
		case "esc", "ctrl+c":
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
				dialog.creating = true
				dialog.formError = nil
				request := app.CreateSandboxRequest{
					RepoPath: dialog.value(newSandboxRepo),
					Commit:   dialog.value(newSandboxCommit),
					Profile:  dialog.profiles[dialog.profile].Name,
				}
				return dialog, func() tea.Msg {
					result, err := dialog.create(dialog.ctx, request)
					return newSandboxResult{id: result.Sandbox.ID, err: err}
				}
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
		return strings.Join(append(lines, safeText(formatError(dialog.loadError)), "esc: close"), "\n")
	}
	if dialog.formError != nil {
		lines = append(lines, safeText(formatError(dialog.formError)))
	}

	switch dialog.step {
	case newSandboxRepo, newSandboxCommit:
		lines = append(lines, safeInputView(dialog.inputs[dialog.step]), "enter: next / esc: cancel")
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
		lines = append(lines, "up/down: select / enter: review / b: back / esc: cancel")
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
		if dialog.creating {
			lines = append(lines, "Creating sandbox…")
		} else {
			lines = append(lines, "y: create / b: edit / n or esc: cancel")
		}
	}
	return strings.Join(lines, "\n")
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
