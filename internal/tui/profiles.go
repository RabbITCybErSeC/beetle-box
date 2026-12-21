package tui

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"charm.land/bubbles/v2/textinput"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
)

type profilesTab struct {
	tabDisplay
	ctx        context.Context
	config     *app.ConfigService
	sandbox    *app.SandboxService
	execEditor func(*exec.Cmd, tea.ExecCallback) tea.Cmd
	request    uint64
	loaded     profilesLoadedMessage
	name       string
	rule       int
	rulesFocus bool
	followRule bool
	list       viewport.Model
	details    viewport.Model
}

type profilesLoadedMessage struct {
	request  uint64
	profiles []app.ProfileSummary
	details  app.ProfileDetails
	drifted  []app.SandboxView
	err      error
}

type profileRuleModal struct {
	profile app.ProfileDetails
	inputs  [4]textinput.Model
	field   int
	saving  bool
	problem string
	save    func(app.PolicyRule) error
}

func newProfilesTab(ctx context.Context, config *app.ConfigService, sandbox *app.SandboxService) tab {
	list, details := viewport.New(), viewport.New()
	list.SoftWrap, details.SoftWrap = true, true
	return &profilesTab{ctx: ctx, config: config, sandbox: sandbox, execEditor: execProcessWithTerminalHandoff, list: list, details: details}
}

func (*profilesTab) title() string { return "Profiles" }

func (profilesTab *profilesTab) init() tea.Cmd {
	profilesTab.request++
	request, name := profilesTab.request, profilesTab.name
	return func() tea.Msg {
		result := profilesLoadedMessage{request: request}
		result.profiles, result.err = profilesTab.config.Profiles(profilesTab.ctx)
		if result.err != nil || len(result.profiles) == 0 {
			return result
		}
		index := slices.IndexFunc(result.profiles, func(profile app.ProfileSummary) bool { return profile.Name == name })
		selected := result.profiles[max(0, index)]
		result.details.ProfileSummary = selected
		if selected.Problem == "" {
			result.details, result.err = profilesTab.config.Profile(profilesTab.ctx, selected.Name)
			if result.err != nil {
				result.details.ProfileSummary = selected
				return result
			}
		}
		sandboxes, err := profilesTab.sandbox.List(profilesTab.ctx)
		result.err = err
		for _, sandbox := range sandboxes {
			if sandbox.Profile == selected.Name && sandbox.Drift {
				result.drifted = append(result.drifted, sandbox)
			}
		}
		return result
	}
}

func (profilesTab *profilesTab) update(message tea.Msg) (tab, tea.Cmd) {
	switch message := message.(type) {
	case profilesLoadedMessage:
		if message.request == profilesTab.request {
			profilesTab.loaded = message
			profilesTab.name = message.details.Name
			profilesTab.rule = min(profilesTab.rule, max(0, len(message.details.Rules)-1))
			if message.err != nil {
				return profilesTab, func() tea.Msg { return errorMessage{message.err} }
			}
		}
	case profilesChangedMessage:
		if message.name != "" && message.err == nil {
			profilesTab.name = message.name
		}
		var notify tea.Cmd
		if message.err != nil {
			notify = func() tea.Msg { return errorMessage{message.err} }
		} else if message.status != "" {
			notify = func() tea.Msg { return successMessage(message.status) }
		}
		return profilesTab, tea.Batch(profilesTab.init(), notify)
	case profileEditorReadyMessage:
		return profilesTab, profilesTab.openEditor(message)
	case tea.WindowSizeMsg:
		profilesTab.followRule = true
	case tea.KeyPressMsg:
		return profilesTab, profilesTab.handleKey(message)
	}
	return profilesTab, nil
}

func (profilesTab *profilesTab) handleKey(message tea.KeyPressMsg) tea.Cmd {
	key := message.String()
	profile := profilesTab.loaded.details
	switch key {
	case "left":
		profilesTab.rulesFocus = false
	case "right":
		profilesTab.rulesFocus = true
		profilesTab.followRule = true
	case "up", "down", "j", "k", "home", "end":
		if profilesTab.rulesFocus {
			profilesTab.rule = moveCursor(key, profilesTab.rule, len(profile.Rules))
			profilesTab.followRule = true
		} else if len(profilesTab.loaded.profiles) > 0 {
			index := slices.IndexFunc(profilesTab.loaded.profiles, func(profile app.ProfileSummary) bool {
				return profile.Name == profilesTab.name
			})
			name := profilesTab.loaded.profiles[moveCursor(key, index, len(profilesTab.loaded.profiles))].Name
			if name != profilesTab.name {
				profilesTab.name, profilesTab.rule = name, 0
				profilesTab.details.GotoTop()
				return profilesTab.init()
			}
		}
	case "pgup", "pgdown", "pgdn":
		profilesTab.details, _ = profilesTab.details.Update(message)
	case "n", "a", "d", "e", "t", "space":
		if profile.Name == "" || profile.Name != profilesTab.name {
			return nil
		}
		if !profilesTab.rulesFocus && (key == "d" || key == "t" || key == "space") {
			return func() tea.Msg { return statusMessage("Press → to focus rules first.") }
		}
		if profile.Source == "builtin" && key != "n" {
			return func() tea.Msg { return statusMessage("Built-in profiles are read-only; press n to copy one.") }
		}
		switch key {
		case "n":
			if profile.Problem != "" {
				return func() tea.Msg { return statusMessage("Fix the invalid profile in the editor first.") }
			}
			return func() tea.Msg {
				return newPathInputModal("Copy profile "+safeText(profile.Name)+" to a new name:", func(input string) tea.Msg {
					name := strings.TrimSpace(input)
					err := profilesTab.config.CopyProfile(profilesTab.ctx, profile.Name, name)
					return profilesChangedMessage{name: name, status: "Copied profile " + safeText(name), err: err}
				})
			}
		case "a":
			if profile.Problem != "" {
				return func() tea.Msg { return statusMessage("Fix the invalid profile in the editor first.") }
			}
			return func() tea.Msg {
				return newProfileRuleModal(profile, func(rule app.PolicyRule) error {
					return profilesTab.config.AddRule(profilesTab.ctx, profile.Name, rule, profile.MtimeUnixNano)
				})
			}
		case "d":
			if index := profilesTab.rule; index < len(profile.Rules) {
				return func() tea.Msg {
					return confirmModal{
						prompt: fmt.Sprintf("Remove rule %d from %s?\n%s", index+1, safeText(profile.Name), profileRuleText(profile.Rules[index])),
						action: "Remove rule",
						confirm: func() tea.Msg {
							err := profilesTab.config.RemoveRule(profilesTab.ctx, profile.Name, index, profile.MtimeUnixNano)
							return profilesChangedMessage{name: profile.Name, status: "Removed rule", err: err}
						},
					}
				}
			}
		case "t", "space":
			if profile.Problem != "" {
				return func() tea.Msg { return statusMessage("Fix the invalid profile in the editor first.") }
			}
			if index := profilesTab.rule; index < len(profile.Rules) {
				rule := profile.Rules[index]
				return func() tea.Msg {
					disabled, err := profilesTab.config.ToggleRule(profilesTab.ctx, profile.Name, index, profile.MtimeUnixNano)
					verb := "Enabled "
					if disabled {
						verb = "Disabled "
					}
					return profilesChangedMessage{name: profile.Name, status: verb + safeText(rule.Host), err: err}
				}
			}
		case "e":
			return func() tea.Msg {
				path, err := profilesTab.config.ProfileEditorPath(profilesTab.ctx, profile.Name)
				if err != nil {
					return errorMessage{err}
				}
				return profileEditorReadyMessage{name: profile.Name, path: path}
			}
		}
	}
	return nil
}

func (profilesTab *profilesTab) openEditor(message profileEditorReadyMessage) tea.Cmd {
	editor, err := splitCommandLine(os.Getenv("EDITOR"))
	if err != nil {
		return func() tea.Msg { return statusMessage("Fix the quoting in EDITOR first.") }
	}
	if len(editor) == 0 {
		return func() tea.Msg { return statusMessage("Set EDITOR to an installed editor first.") }
	}
	command := exec.CommandContext(profilesTab.ctx, editor[0], append(editor[1:], message.path)...)
	return profilesTab.execEditor(command, func(err error) tea.Msg {
		if err == nil {
			err = profilesTab.config.ValidateProfile(profilesTab.ctx, message.name)
		}
		return profilesChangedMessage{name: message.name, status: "Reloaded and validated " + safeText(message.name), err: err}
	})
}

// splitCommandLine applies shell quoting rules without running a shell, so nothing is expanded.
func splitCommandLine(line string) ([]string, error) {
	var words []string
	var word strings.Builder
	var quote rune
	inWord, escaped := false, false
	for _, symbol := range line {
		switch {
		case escaped:
			if quote == '"' && symbol != '"' && symbol != '\\' {
				word.WriteRune('\\')
			}
			word.WriteRune(symbol)
			escaped = false
		case symbol == '\\' && quote != '\'':
			escaped, inWord = true, true
		case symbol == quote:
			quote = 0
		case quote != 0:
			word.WriteRune(symbol)
		case symbol == '\'' || symbol == '"':
			quote, inWord = symbol, true
		case unicode.IsSpace(symbol):
			if inWord {
				words = append(words, word.String())
				word.Reset()
				inWord = false
			}
		default:
			word.WriteRune(symbol)
			inWord = true
		}
	}
	if quote != 0 || escaped {
		return nil, errors.New("unterminated quote or escape")
	}
	if inWord {
		words = append(words, word.String())
	}
	return words, nil
}

// paneTitle shows which profiles pane owns the arrow keys; colour is never the only signal.
func paneTitle(title string, active bool, palette theme) string {
	if active {
		return palette.accent.Render(title + " [ACTIVE]")
	}
	return title
}

func (profilesTab *profilesTab) view(width, height int) string {
	palette := profilesTab.colors()
	listWidth, detailsWidth := width, width
	listHeight, detailsHeight := min(4, height/2), height-min(4, height/2)-1
	if width >= 90 {
		listWidth, detailsWidth = width/3, width-width/3-2
		listHeight, detailsHeight = height, height
	}
	list := []string{paneTitle("Profiles", !profilesTab.rulesFocus, palette)}
	if len(profilesTab.loaded.profiles) == 0 {
		list = append(list, "No profiles loaded.")
	}
	listLine := 0
	for _, profile := range profilesTab.loaded.profiles {
		if profile.Name == profilesTab.name {
			listLine = len(list)
		}
		source := palette.info.Render("[USER]")
		if profile.Source == "builtin" {
			source = palette.inactive.Render("[BUILTIN]")
		}
		line := fmt.Sprintf("%s%s %s %s", selectionMarker(profile.Name == profilesTab.name), safeText(profile.Name), source,
			palette.accent.Render(fmt.Sprintf("[IN USE %d]", profile.InUse)))
		if profile.Problem != "" {
			line += " " + palette.danger.Render("[INVALID]")
		}
		list = append(list, ansi.Wrap(line, listWidth, ""))
	}
	listLine = strings.Count(strings.Join(list[:listLine], "\n"), "\n") + min(1, listLine)
	profilesTab.list.SetWidth(listWidth)
	profilesTab.list.SetHeight(listHeight)
	profilesTab.list.SetContentLines(list)
	profilesTab.list.SetYOffset(min(listLine, max(profilesTab.list.YOffset(), listLine-listHeight+1)))

	details := []string{"Select a profile."}
	ruleLine := -1
	if profile := profilesTab.loaded.details; profile.Name != "" && profile.Name == profilesTab.name {
		details = []string{palette.accent.Render("Profile: " + safeText(profile.Name))}
		if profile.Problem != "" {
			details = append(details, palette.danger.Render("[PROFILE_INVALID] Profile is unusable"), safeText(profile.Problem))
		} else {
			details = append(details, "Revision: "+safeText(string(profile.Revision)),
				fmt.Sprintf("Rate limit: %d/min", profile.RateLimitPerMin))
		}
		details = append(details, "", paneTitle("Rules", profilesTab.rulesFocus, palette))
		switch {
		case profile.Problem != "":
			details = append(details, "Fix the invalid profile in the editor first.")
		case len(profile.Rules) == 0:
			details = append(details, "No explicit rules.")
		default:
			for index, rule := range profile.Rules {
				if index == profilesTab.rule {
					ruleLine = len(details)
				}
				details = append(details, fmt.Sprintf("%s%d. %s %s", selectionMarker(index == profilesTab.rule), index+1, palette.ruleBadge(rule), profileRuleText(rule)))
			}
		}
		for _, sandbox := range profilesTab.loaded.drifted {
			details = append(details, palette.driftBadge()+" "+safeText(sandboxTitle(sandbox))+" ("+safeText(sandbox.ID)+")")
		}
	}
	for index, line := range details {
		details[index] = ansi.Wrap(line, detailsWidth, "")
	}
	profilesTab.details.SetWidth(detailsWidth)
	profilesTab.details.SetHeight(detailsHeight)
	profilesTab.details.SetContentLines(details)
	if profilesTab.followRule && ruleLine >= 0 {
		line := strings.Count(strings.Join(details[:ruleLine], "\n"), "\n") + 1
		profilesTab.details.SetYOffset(min(line, max(profilesTab.details.YOffset(), line-detailsHeight+1)))
	}
	profilesTab.followRule = false
	if listWidth == width {
		return profilesTab.list.View() + "\n\n" + profilesTab.details.View()
	}
	return lipgloss.JoinHorizontal(lipgloss.Top, profilesTab.list.View(), "  ", profilesTab.details.View())
}

func profileRuleText(rule app.PolicyRule) string {
	target := safeText(rule.Host)
	if rule.Port > 0 {
		target = safeText(net.JoinHostPort(rule.Host, strconv.Itoa(rule.Port)))
	}
	if rule.Comment != "" {
		target += " · " + safeText(rule.Comment)
	}
	return target
}

func (profilesTab *profilesTab) keyHelp() []keyHelp {
	help := []keyHelp{{key: "←/→", description: "focus profiles/rules"}, {key: "↑/↓ or j/k", description: "select"}}
	profile := profilesTab.loaded.details
	if profile.Name == "" || profile.Name != profilesTab.name {
		return help
	}
	if !profilesTab.rulesFocus {
		if profile.Problem == "" {
			help = append(help, keyHelp{key: "n", description: "copy"})
		}
		if profile.Source == "user" {
			help = append(help, keyHelp{key: "e", description: "edit file"})
		}
		return append(help, keyHelp{key: "pgup/pgdn", description: "scroll details"})
	}
	if profile.Problem != "" {
		if profile.Source == "user" {
			help = append(help, keyHelp{key: "e", description: "edit file"})
		}
		return append(help, keyHelp{key: "pgup/pgdn", description: "scroll details"})
	}
	help = append(help, keyHelp{key: "n", description: "copy"})
	if profile.Source != "builtin" {
		help = append(help, keyHelp{key: "a", description: "add rule"})
		if len(profile.Rules) > 0 {
			help = append(help, keyHelp{key: "t/space", description: "toggle rule"}, keyHelp{key: "d", description: "remove rule"})
		}
	}
	if profile.Source == "user" {
		help = append(help, keyHelp{key: "e", description: "edit file"})
	}
	return append(help, keyHelp{key: "pgup/pgdn", description: "scroll details"})
}

func newProfileRuleModal(profile app.ProfileDetails, save func(app.PolicyRule) error) *profileRuleModal {
	dialog := &profileRuleModal{profile: profile, save: save}
	for index := range dialog.inputs {
		dialog.inputs[index] = newPromptInput()
		dialog.inputs[index].Blur()
	}
	dialog.inputs[0].SetValue("allow")
	dialog.inputs[0].Focus()
	return dialog
}

func (profileRuleModal *profileRuleModal) update(message tea.Msg) (modal, tea.Cmd) {
	switch message := message.(type) {
	case profileRuleSavedMessage:
		if message.dialog != profileRuleModal {
			return profileRuleModal, nil
		}
		profileRuleModal.saving = false
		if message.err != nil {
			profileRuleModal.problem = safeText(formatError(message.err))
			return profileRuleModal, nil
		}
		return nil, func() tea.Msg {
			return profilesChangedMessage{name: profileRuleModal.profile.Name, status: "Added rule"}
		}
	case tea.KeyPressMsg:
		if profileRuleModal.saving {
			return profileRuleModal, nil
		}
		switch message.String() {
		case "esc", "ctrl+d", "ctrl+c":
			return nil, nil
		case "tab", "shift+tab":
			profileRuleModal.problem = ""
			profileRuleModal.inputs[profileRuleModal.field].Blur()
			count := len(profileRuleModal.inputs)
			step := 1
			if message.String() == "shift+tab" {
				step = count - 1
			}
			profileRuleModal.field = (profileRuleModal.field + step) % count
			return profileRuleModal, profileRuleModal.inputs[profileRuleModal.field].Focus()
		case "enter":
			var port int
			if text := strings.TrimSpace(profileRuleModal.inputs[2].Value()); text != "" {
				var err error
				port, err = strconv.Atoi(text)
				if err != nil {
					profileRuleModal.problem = "Port must be a whole number (0–65535)."
					return profileRuleModal, nil
				}
			}
			rule := app.PolicyRule{
				Action: app.PolicyAction(strings.ToLower(strings.TrimSpace(profileRuleModal.inputs[0].Value()))),
				Host:   strings.TrimSpace(profileRuleModal.inputs[1].Value()), Port: port,
				Comment: strings.TrimSpace(profileRuleModal.inputs[3].Value()),
			}
			profileRuleModal.saving = true
			return profileRuleModal, func() tea.Msg {
				return profileRuleSavedMessage{dialog: profileRuleModal, err: profileRuleModal.save(rule)}
			}
		}
		profileRuleModal.problem = ""
	}
	if profileRuleModal.saving {
		return profileRuleModal, nil
	}
	var command tea.Cmd
	input := &profileRuleModal.inputs[profileRuleModal.field]
	*input, command = input.Update(message)
	return profileRuleModal, command
}

func (profileRuleModal *profileRuleModal) view() string {
	lines := []string{"Add rule to " + safeText(profileRuleModal.profile.Name)}
	for index, label := range []string{"Action (allow/block)", "Host", "Port (blank for any)", "Comment"} {
		lines = append(lines, label+": "+safeInputView(profileRuleModal.inputs[index]))
	}
	if profileRuleModal.problem != "" {
		lines = append(lines, profileRuleModal.problem)
	}
	if profileRuleModal.saving {
		return strings.Join(append(lines, "Saving…"), "\n")
	}
	return strings.Join(append(lines, "tab: next field / enter: save / "+modalCancelHint), "\n")
}

func (dialog *profileRuleModal) modalSections(width int) (header, body, footer []string) {
	labels := [...]string{"Action (allow/block)", "Host", "Port (blank for any)", "Comment"}
	for index, label := range labels {
		fitPromptInputWidth(&dialog.inputs[index], width, lipgloss.Width(label+": "))
		footer = append(footer, label+": "+safeInputView(dialog.inputs[index]))
	}
	if dialog.problem != "" {
		footer = append(footer, dialog.problem)
	}
	if dialog.saving {
		footer = append(footer, "Saving…")
	} else {
		footer = append(footer, "tab: next field / enter: save / "+modalCancelHint)
	}
	return nil, []string{"Add rule to " + safeText(dialog.profile.Name)}, footer
}
