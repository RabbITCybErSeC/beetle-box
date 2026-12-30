package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/term"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

const credentialReadSize = 256

const (
	outsideEscape escapeState = iota
	afterEscape
	inControlSequence // ESC [ parameters, closed by one byte from '@' to '~'
	inSingleShift     // ESC O and one byte, sent by arrows in application cursor mode
)

var errCredentialCanceled = errors.New("credential entry canceled")

type escapeState int

type credentialPanel struct {
	ctx      context.Context
	service  *app.CredentialService
	sandbox  app.SandboxView
	action   string
	rows     []app.Credential
	selected int
	follow   bool
	form     *credentialForm
	confirm  *confirmModal
	busy     bool
	rotating bool
}

type credentialPrompt struct {
	input  io.Reader
	output io.Writer
	save   func(domain.SecretValue) error
}

func openCredentialPanel(ctx context.Context, service *app.CredentialService, parent modal, sandbox app.SandboxView, action string) tea.Cmd {
	return func() tea.Msg {
		rows, err := service.List(ctx)
		if err != nil && action != "Revoke" {
			return errorMessage{err}
		}
		panel := &credentialPanel{ctx: ctx, service: service, sandbox: sandbox, action: action, follow: true}
		switch action {
		case "Grant":
			panel.rows = slices.DeleteFunc(rows, func(row app.Credential) bool {
				return slices.Contains(sandbox.Credentials, row.Name)
			})
		case "Revoke":
			for _, name := range sandbox.Credentials {
				index := slices.IndexFunc(rows, func(row app.Credential) bool { return row.Name == name })
				if index < 0 {
					panel.rows = append(panel.rows, app.Credential{Name: name})
				} else {
					panel.rows = append(panel.rows, rows[index])
				}
			}
		default:
			panel.rows = rows
		}
		if parent != nil {
			return nestedModalMessage{parent: parent, child: panel}
		}
		return panel
	}
}

func (credentialPanel *credentialPanel) update(message tea.Msg) (modal, tea.Cmd) {
	switch message := message.(type) {
	case tea.WindowSizeMsg:
		credentialPanel.follow = true
		return credentialPanel, nil
	case credentialStoredMessage:
		wasRotating := credentialPanel.rotating
		credentialPanel.form = nil
		credentialPanel.rotating = false
		if message.err == nil {
			credentialPanel.busy = true
			notice := "Credential saved to Keychain"
			if wasRotating {
				notice = "Credential rotated in Keychain"
			}
			return credentialPanel, reloadCredentials(credentialPanel.ctx, credentialPanel.service, credentialPanel, notice)
		}
		return credentialPanel, reportCredentialError(message.err)
	case credentialRowsMessage:
		credentialPanel.busy = false
		if message.err == nil {
			credentialPanel.rows = message.rows
			credentialPanel.selected = max(0, min(credentialPanel.selected, len(message.rows)-1))
			credentialPanel.follow = true
		}
		return credentialPanel, credentialRowsNotice(message)
	}
	if credentialPanel.busy || credentialPanel.rotating {
		return credentialPanel, nil
	}
	if credentialPanel.form != nil {
		form, command := credentialPanel.form.update(message, credentialPanel.ctx, credentialPanel.service, credentialPanel)
		credentialPanel.form = form
		return credentialPanel, command
	}
	if credentialPanel.confirm != nil {
		next, command := credentialPanel.confirm.update(message)
		if next == nil {
			credentialPanel.confirm = nil
		}
		if command != nil {
			if credentialPanel.action != "" {
				return nil, command
			}
			credentialPanel.busy = true
		}
		return credentialPanel, command
	}
	if input, ok := message.(tea.KeyPressMsg); ok {
		switch input.String() {
		case "esc", "ctrl+c", "ctrl+d":
			return nil, nil
		case "n":
			if credentialPanel.action == "" {
				credentialPanel.form = newCredentialForm()
			}
		case "r":
			if credentialPanel.action == "" && len(credentialPanel.rows) != 0 {
				return credentialPanel, credentialPanel.startRotate()
			}
		case "up", "down", "j", "k":
			if len(credentialPanel.rows) != 0 {
				credentialPanel.selected = moveCursor(input.String(), credentialPanel.selected, len(credentialPanel.rows))
				credentialPanel.follow = true
			}
		case "d", "enter", "e":
			isDelete := credentialPanel.action == ""
			if len(credentialPanel.rows) != 0 && isDelete == (input.String() == "d") {
				credentialPanel.askConfirmation()
			}
		}
	}
	return credentialPanel, nil
}

func (credentialPanel *credentialPanel) startRotate() tea.Cmd {
	name := credentialPanel.rows[credentialPanel.selected].Name
	ctx, service := credentialPanel.ctx, credentialPanel.service
	credentialPanel.rotating = true
	return execWithTerminalHandoff(&credentialPrompt{save: func(value domain.SecretValue) error {
		return service.Rotate(ctx, name, value)
	}}, func(err error) tea.Msg {
		return credentialStoredMessage{owner: credentialPanel, err: err}
	})
}

func (credentialPanel *credentialPanel) askConfirmation() {
	ctx, service := credentialPanel.ctx, credentialPanel.service
	name, sandbox := credentialPanel.rows[credentialPanel.selected].Name, credentialPanel.sandbox
	action := credentialPanel.action
	prompt := fmt.Sprintf("Delete credential %s from Keychain?", safeText(name))
	if action != "" {
		prompt = fmt.Sprintf("%s credential %s on sandbox %s?\nA running sandbox's gateway restarts; egress may pause briefly.",
			action, safeText(name), safeText(sandbox.ID))
	} else {
		action = "Delete"
	}
	credentialPanel.confirm = &confirmModal{
		action: action, prompt: prompt, destructive: action != "Grant",
		confirm: func() tea.Msg {
			switch action {
			case "Delete":
				if err := service.Remove(ctx, name); err != nil {
					return credentialRowsMessage{owner: credentialPanel, err: err}
				}
				return reloadCredentials(ctx, service, credentialPanel, "Credential deleted")()
			case "Grant":
				return credentialGrantMessage{err: service.Grant(ctx, sandbox.ID, []string{name}), success: "Credential granted"}
			default:
				return credentialGrantMessage{err: service.Revoke(ctx, sandbox.ID, name), success: "Credential revoked"}
			}
		},
	}
}

func (credentialPanel *credentialPanel) view() string {
	if credentialPanel.confirm != nil {
		return credentialPanel.confirm.view()
	}
	title := credentialPanel.title()
	if credentialPanel.form != nil {
		return title + "\n" + credentialPanel.form.view()
	}
	if credentialPanel.rotating {
		return title + "\nWaiting for the private terminal prompt…"
	}
	lines := []string{title}
	if credentialPanel.busy {
		return title + "\nWorking…"
	}
	lines = append(lines, credentialPanel.rowLines()...)
	return strings.Join(append(lines, credentialPanel.hint()), "\n")
}

func (credentialPanel *credentialPanel) title() string {
	if credentialPanel.action != "" {
		return credentialPanel.action + " credential"
	}
	return "Settings → Credentials"
}

func (credentialPanel *credentialPanel) rowLines() []string {
	if len(credentialPanel.rows) == 0 {
		return []string{"No credentials to show."}
	}
	lines := make([]string, 0, len(credentialPanel.rows))
	for index, row := range credentialPanel.rows {
		label := safeText(row.Name)
		if row.Provider != "" {
			label += " · " + safeText(row.Provider)
		}
		if credentialPanel.action == "" {
			label += fmt.Sprintf(" [GRANTED %d] · %s", len(row.GrantedTo), row.CreatedAt.UTC().Format("2006-01-02"))
		}
		lines = append(lines, selectionMarker(index == credentialPanel.selected)+label)
	}
	return lines
}

func (credentialPanel *credentialPanel) hint() string {
	if credentialPanel.action == "" {
		if len(credentialPanel.rows) != 0 {
			return "up/down: select · esc: back · r: rotate · n: add · d: delete"
		}
		return "up/down: select · esc: back · n: add"
	}
	return "up/down: select · esc: back"
}

func (credentialPanel *credentialPanel) modalSections(width int) (header, body, footer []string) {
	if credentialPanel.confirm != nil {
		return nil, strings.Split(credentialPanel.confirm.view(), "\n"), nil
	}
	header = []string{credentialPanel.title()}
	if credentialPanel.form != nil {
		form := *credentialPanel.form
		if !form.waiting && !form.chooseProvider {
			fitPromptInputWidth(&form.name, width, lipgloss.Width("Add credential · "))
		}
		return header, strings.Split(form.view(), "\n"), nil
	}
	if credentialPanel.rotating {
		return header, []string{"Waiting for the private terminal prompt…"}, nil
	}
	if credentialPanel.busy {
		return header, []string{"Working…"}, nil
	}
	return header, credentialPanel.rowLines(), []string{credentialPanel.hint()}
}

func (credentialPanel *credentialPanel) modalSelectionLine() (int, bool) {
	follow := credentialPanel.follow
	credentialPanel.follow = false
	if !follow || credentialPanel.confirm != nil || credentialPanel.form != nil || credentialPanel.busy || credentialPanel.rotating ||
		credentialPanel.selected < 0 || credentialPanel.selected >= len(credentialPanel.rows) {
		return -1, false
	}
	return credentialPanel.selected, true
}

func newCredentialForm() *credentialForm {
	input := newCreateInput("Name: ", "")
	input.CharLimit = 40
	input.Focus()
	return &credentialForm{name: input}
}

func (credentialForm *credentialForm) update(message tea.Msg, ctx context.Context, service *app.CredentialService, owner modal) (*credentialForm, tea.Cmd) {
	if credentialForm.waiting {
		return credentialForm, nil
	}
	if input, ok := message.(tea.KeyPressMsg); ok {
		switch input.String() {
		case "esc", "ctrl+c", "ctrl+d":
			return nil, nil
		case "enter":
			name := strings.TrimSpace(credentialForm.name.Value())
			if !credentialForm.chooseProvider {
				if name == "" {
					return credentialForm, func() tea.Msg { return statusMessage("Enter a credential name first.") }
				}
				credentialForm.name.SetValue(name)
				credentialForm.chooseProvider = true
				if service != nil {
					credentialForm.providers = service.Providers()
				}
				return credentialForm, nil
			}
			if len(credentialForm.providers) == 0 {
				return credentialForm, nil
			}
			provider := credentialForm.providers[credentialForm.provider].ID
			credentialForm.waiting = true
			return credentialForm, execWithTerminalHandoff(&credentialPrompt{save: func(value domain.SecretValue) error {
				return service.Set(ctx, name, provider, value)
			}}, func(err error) tea.Msg { return credentialStoredMessage{owner: owner, err: err} })
		case "up", "down", "j", "k":
			if credentialForm.chooseProvider {
				credentialForm.provider = moveCursor(input.String(), credentialForm.provider, len(credentialForm.providers))
				return credentialForm, nil
			}
		}
	}
	if !credentialForm.chooseProvider {
		var command tea.Cmd
		credentialForm.name, command = credentialForm.name.Update(message)
		return credentialForm, command
	}
	return credentialForm, nil
}

func (credentialForm *credentialForm) view() string {
	if credentialForm.waiting {
		return "Waiting for the private terminal prompt…"
	}
	if !credentialForm.chooseProvider {
		return "Add credential · " + safeInputView(credentialForm.name) + "\nEnter the credential name, not the key."
	}
	lines := []string{"Provider:"}
	for index, provider := range credentialForm.providers {
		lines = append(lines, selectionMarker(index == credentialForm.provider)+provider.ID)
	}
	return strings.Join(append(lines, "enter: open private API key prompt · esc: cancel"), "\n")
}

func reloadCredentials(ctx context.Context, service *app.CredentialService, owner modal, success string) tea.Cmd {
	return func() tea.Msg {
		rows, err := service.List(ctx)
		return credentialRowsMessage{owner: owner, rows: rows, err: err, success: success}
	}
}

func credentialRowsNotice(result credentialRowsMessage) tea.Cmd {
	var success tea.Cmd
	if result.success != "" {
		success = func() tea.Msg { return successMessage(result.success) }
	}
	return tea.Batch(success, reportCredentialError(result.err))
}

func reportCredentialError(err error) tea.Cmd {
	if err == nil || errors.Is(err, errCredentialCanceled) {
		return nil
	}
	return func() tea.Msg { return errorMessage{err} }
}

func (credentialPrompt *credentialPrompt) SetStdin(input io.Reader) { credentialPrompt.input = input }
func (credentialPrompt *credentialPrompt) SetStdout(output io.Writer) {
	credentialPrompt.output = output
}
func (*credentialPrompt) SetStderr(io.Writer) {}

func (credentialPrompt *credentialPrompt) Run() error {
	input, ok := credentialPrompt.input.(*os.File)
	output, hasTTYOutput := credentialPrompt.output.(*os.File)
	if !ok || !hasTTYOutput || !term.IsTerminal(input.Fd()) || !term.IsTerminal(output.Fd()) {
		return errors.New("credential input requires a terminal")
	}
	state, err := term.MakeRaw(input.Fd())
	if err != nil {
		return errors.New("could not disable terminal echo for credential input")
	}
	defer term.Restore(input.Fd(), state)
	if _, err := fmt.Fprint(output, "\x1b[?2004hAPI key (masked; Enter saves, Ctrl+C cancels): "); err != nil {
		return errors.New("could not display the private credential prompt")
	}
	defer fmt.Fprint(output, "\x1b[?2004l\r\n")
	return storeMaskedCredential(input, output, credentialPrompt.save)
}

func storeMaskedCredential(input io.Reader, output io.Writer, save func(domain.SecretValue) error) error {
	// No Bubble Tea message or model ever receives these bytes.
	var value [4096]byte
	defer clear(value[:])
	var chunk [credentialReadSize]byte
	defer clear(chunk[:])
	length, overflow, invalid, pasted, pastedNewline := 0, 0, false, false, false
	escape := outsideEscape
	var parameters []byte
	for {
		count, readError := input.Read(chunk[:])
		for _, symbol := range chunk[:count] {
			switch escape {
			case afterEscape:
				switch {
				case symbol == '[':
					escape, parameters = inControlSequence, parameters[:0]
				case symbol == 'O':
					escape = inSingleShift
				case !pasted:
					return errCredentialCanceled
				default:
					invalid = true
					if symbol != '\x1b' {
						escape = outsideEscape
					}
				}
				continue
			case inControlSequence, inSingleShift:
				// A control byte such as Ctrl+C ends a broken sequence and still counts as a key.
				if symbol < ' ' {
					invalid, escape = true, outsideEscape
					break
				}
				if escape == inControlSequence && symbol < '@' {
					if len(parameters) <= len("200") {
						parameters = append(parameters, symbol)
					}
					continue
				}
				switch {
				case escape == inControlSequence && symbol == '~' && string(parameters) == "200":
					pasted = true
				case escape == inControlSequence && symbol == '~' && string(parameters) == "201":
					pasted, pastedNewline = false, false
				default:
					invalid = true
				}
				escape = outsideEscape
				continue
			}
			if symbol == '\x1b' {
				escape = afterEscape
				continue
			}
			if pasted {
				// Copied keys often end in a newline; only one inside the key is an error.
				if symbol == '\r' || symbol == '\n' {
					pastedNewline = true
					continue
				}
				invalid = invalid || pastedNewline
			} else {
				switch symbol {
				case '\x03', '\x04':
					return errCredentialCanceled
				case '\r', '\n':
					if invalid || overflow > 0 || !validCredentialValue(value[:length]) {
						return errors.New("enter one nonempty API key of at most 4096 bytes")
					}
					err := save(domain.NewSecret(string(value[:length])))
					var appError *domain.AppError
					if errors.As(err, &appError) {
						message := appError.Message
						if message == "" {
							message = "could not save the credential to Keychain"
						}
						return &domain.AppError{
							Code: appError.Code, Message: message,
							NextStep: appError.NextStep, ExitCode: appError.ExitCode,
						}
					}
					if err != nil {
						return errors.New("could not save the credential to Keychain")
					}
					return nil
				case '\x7f', '\b':
					if overflow > 0 {
						// Discarded bytes were never displayed, so consume them first.
						overflow--
					} else if length > 0 {
						length--
						value[length] = 0
						if length < 16 {
							_, _ = io.WriteString(output, "\b \b")
						}
					}
					if length == 0 && overflow == 0 {
						invalid = false
					}
					continue
				}
			}
			if length == len(value) {
				overflow++
				continue
			}
			value[length] = symbol
			length++
			if length <= 16 {
				_, _ = io.WriteString(output, "•")
			}
		}
		// A terminal writes a whole sequence at once, so an ESC that ends a short read is the Esc key.
		if escape == afterEscape && !pasted && count < len(chunk) {
			return errCredentialCanceled
		}
		if readError != nil {
			return errors.New("could not read the API key")
		}
	}
}

// validCredentialValue judges the final edited buffer, so a forbidden byte that was
// backspaced away does not poison an otherwise valid key.
func validCredentialValue(raw []byte) bool {
	if len(raw) == 0 {
		return false
	}
	for _, symbol := range raw {
		if symbol <= ' ' || symbol == 0x7f {
			return false
		}
	}
	return true
}
