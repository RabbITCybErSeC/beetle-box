package tui

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"charm.land/bubbles/v2/spinner"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

const (
	createSource = iota
	createCommit
	createProfile
	createCredentials
	createOptions
	createReview
)

const (
	optionName = iota
	optionImage
	optionCPUs
	optionMemory
	optionExclude
)

var createOptionKeys = [...]string{"name", "image", "cpus", "memory", "exclude"}

type wizard struct {
	ctx         context.Context
	validate    func(context.Context, app.CreateSandboxRequest) (map[string]string, error)
	create      func(context.Context, app.CreateSandboxRequest) (app.CreateSandboxResult, error)
	onCreated   func(string) tea.Msg
	credentials *app.CredentialService

	step               int
	directory          string
	folders            []sourceFolder
	folderFilter       textinput.Model
	folderIndex        int
	folderRows         int
	repo               string
	commit             textinput.Model
	profiles           []app.ProfileSummary
	profileIndex       int
	agents             []app.AgentSpec
	agentIndex         int
	agentPickIndex     int
	choosingAgent      bool
	credentialRows     []app.Credential
	credentialIndex    int
	credentialForm     *credentialForm
	grants             map[string]bool
	loadingCredentials bool
	options            [len(createOptionKeys)]textinput.Model
	optionIndex        int
	suggestedName      string
	defaultImage       string
	profileNotice      string
	problem            string
	formError          error
	loadingFolders     bool
	validating         bool
	startedAt          time.Time
	spinner            spinner.Model
}

func openCreateWizard(ctx context.Context, config *app.ConfigService, credentials *app.CredentialService,
	agents *app.AgentService,
	validate func(context.Context, app.CreateSandboxRequest) (map[string]string, error),
	create func(context.Context, app.CreateSandboxRequest) (app.CreateSandboxResult, error),
	onCreated func(string) tea.Msg,
) tea.Cmd {
	return func() tea.Msg {
		settings, err := config.Settings(ctx)
		if err != nil {
			return errorMessage{err}
		}
		profiles, err := config.Profiles(ctx)
		if err != nil {
			return errorMessage{err}
		}
		if len(profiles) == 0 {
			return errorMessage{errors.New("no sandbox profiles available")}
		}
		directory, err := os.Getwd()
		if err != nil {
			return errorMessage{fmt.Errorf("read working directory: %w", err)}
		}
		folders, err := readSourceFolders(directory)
		if err != nil {
			return errorMessage{err}
		}
		dialog := &wizard{
			ctx: ctx, validate: validate, create: create, onCreated: onCreated, credentials: credentials, grants: make(map[string]bool),
			profiles: profiles, directory: directory, folders: folders, folderRows: 5,
			folderFilter: newCreateInput("Filter folders: ", ""), commit: newCreateInput("Commit: ", "HEAD"),
		}
		if agents != nil {
			dialog.agents = agents.ListAgents()
		}
		for index, prompt := range [...]string{"Name: ", "Image: ", "CPUs: ", "Memory MB: ", "Exclude patterns: "} {
			dialog.options[index] = newCreateInput(prompt, "")
		}
		for _, setting := range settings {
			switch setting.Key {
			case "defaults.image":
				dialog.defaultImage = setting.Value
				dialog.options[optionImage].SetValue(setting.Value)
			case "defaults.profile":
				if setting.Value == "" {
					continue
				}
				matched := false
				for index, profile := range profiles {
					if profile.Name == setting.Value {
						dialog.profileIndex = index
						matched = true
						break
					}
				}
				if !matched {
					dialog.profileNotice = "Configured default profile " + safeText(setting.Value) + " is unavailable; choose a profile."
				}
			}
		}
		dialog.focus()
		return dialog
	}
}

func (wizard *wizard) update(message tea.Msg) (modal, tea.Cmd) {
	switch message := message.(type) {
	case credentialStoredMessage:
		wizard.credentialForm = nil
		if message.err == nil {
			wizard.loadingCredentials = true
			return wizard, reloadCredentials(wizard.ctx, wizard.credentials, wizard, "Credential saved to Keychain (not granted)")
		}
		return wizard, reportCredentialError(message.err)
	case credentialRowsMessage:
		wizard.loadingCredentials = false
		if message.err == nil {
			wizard.credentialRows = message.rows
			wizard.credentialIndex = min(wizard.credentialIndex, max(0, len(message.rows)-1))
		}
		return wizard, credentialRowsNotice(message)
	case createFinishedMessage:
		if message.wizard != wizard {
			return wizard, nil
		}
		if message.err == nil {
			return nil, func() tea.Msg { return wizard.onCreated(message.id) }
		}
		wizard.formError = message.err
		wizard.startedAt = time.Time{}
		return wizard, func() tea.Msg { return errorMessage{message.err} }
	case sourceFoldersMessage:
		if message.wizard != wizard {
			return wizard, nil
		}
		wizard.loadingFolders = false
		if message.err != nil {
			// Forget the failed filter path so "Use this folder" falls back to the
			// directory the wizard already has loaded.
			wizard.folderFilter.SetValue("")
			wizard.folderIndex = 0
			wizard.formError = message.err
			return wizard, func() tea.Msg { return errorMessage{message.err} }
		}
		wizard.directory, wizard.folders, wizard.folderIndex = message.directory, message.folders, 0
		wizard.folderFilter.SetValue("")
		return wizard, nil
	case createValidatedMessage:
		if message.wizard == wizard {
			return wizard, wizard.applyValidation(message)
		}
		return wizard, nil
	}
	if !wizard.startedAt.IsZero() {
		var command tea.Cmd
		wizard.spinner, command = wizard.spinner.Update(message)
		return wizard, command
	}
	if wizard.credentialForm != nil {
		form, command := wizard.credentialForm.update(message, wizard.ctx, wizard.credentials, wizard)
		wizard.credentialForm = form
		return wizard, command
	}
	if wizard.choosingAgent {
		if input, ok := message.(tea.KeyPressMsg); ok {
			switch input.String() {
			case "esc", "ctrl+c", "ctrl+d":
				wizard.choosingAgent = false
			case "up", "k":
				if wizard.agentPickIndex > 0 {
					wizard.agentPickIndex--
				}
			case "down", "j":
				if wizard.agentPickIndex < len(wizard.agents) {
					wizard.agentPickIndex++
				}
			case "enter":
				wizard.agentIndex = wizard.agentPickIndex
				wizard.choosingAgent = false
				wizard.problem, wizard.formError = "", nil
			}
		}
		return wizard, nil
	}
	if input, ok := message.(tea.KeyPressMsg); ok {
		switch input.String() {
		case "esc", "ctrl+c", "ctrl+d":
			return nil, nil
		}
	}
	if wizard.validating || wizard.loadingFolders {
		return wizard, nil
	}

	if input, ok := message.(tea.KeyPressMsg); ok {
		key := input.String()
		if key == "shift+tab" || key == "b" && (wizard.step == createProfile || wizard.step == createCredentials || wizard.step == createReview) {
			wizard.back()
			return wizard, nil
		}
		switch wizard.step {
		case createSource:
			switch key {
			case "up":
				wizard.folderIndex = max(0, wizard.folderIndex-1)
				return wizard, nil
			case "down":
				wizard.folderIndex = min(1+len(wizard.matchingFolders()), wizard.folderIndex+1)
				return wizard, nil
			case "left":
				if wizard.folderFilter.Value() == "" {
					return wizard, wizard.loadFolders(filepath.Dir(wizard.directory))
				}
			case "enter":
				if path := wizard.folderFilter.Value(); filepath.IsAbs(path) {
					return wizard, wizard.loadFolders(path)
				}
				switch wizard.folderIndex {
				case 0:
					return wizard, wizard.checkFields()
				case 1:
					return wizard, wizard.loadFolders(filepath.Dir(wizard.directory))
				default:
					folder := wizard.matchingFolders()[wizard.folderIndex-2]
					return wizard, wizard.loadFolders(filepath.Join(wizard.directory, folder.name))
				}
			case "space", " ":
				return wizard, wizard.checkFields()
			}
		case createCommit:
			if key == "enter" {
				return wizard, wizard.checkFields()
			}
		case createProfile:
			switch key {
			case "up", "k", "down", "j":
				previous := wizard.profileIndex
				if key == "up" || key == "k" {
					wizard.profileIndex = max(0, wizard.profileIndex-1)
				} else if len(wizard.profiles) != 0 {
					wizard.profileIndex = min(len(wizard.profiles)-1, wizard.profileIndex+1)
				}
				if wizard.profileIndex != previous {
					wizard.problem, wizard.formError, wizard.profileNotice = "", nil, ""
				}
			case "enter":
				if len(wizard.profiles) != 0 && wizard.profiles[wizard.profileIndex].Problem != "" {
					wizard.problem = "Choose another profile or fix it in Profiles."
					return wizard, nil
				}
				wizard.profileNotice = ""
				wizard.step = createCredentials
				wizard.focus()
				if wizard.credentials != nil && !wizard.loadingCredentials {
					wizard.loadingCredentials = true
					return wizard, reloadCredentials(wizard.ctx, wizard.credentials, wizard, "")
				}
			}
		case createCredentials:
			switch key {
			case "a":
				wizard.beginAgentChoice()
			case "up", "down", "j", "k":
				if len(wizard.credentialRows) != 0 {
					wizard.credentialIndex = moveCursor(key, wizard.credentialIndex, len(wizard.credentialRows))
				}
			case "space", " ":
				if !wizard.loadingCredentials && len(wizard.credentialRows) != 0 {
					name := wizard.credentialRows[wizard.credentialIndex].Name
					wizard.grants[name] = !wizard.grants[name]
				}
			case "n":
				if wizard.credentials != nil && !wizard.loadingCredentials {
					wizard.credentialForm = newCredentialForm()
				}
			case "enter":
				wizard.step, wizard.optionIndex = createOptions, optionName
				wizard.focus()
			}
		case createOptions:
			if key == "enter" || key == "tab" {
				return wizard, wizard.checkFields()
			}
		case createReview:
			switch key {
			case "n":
				return nil, nil
			case "enter", "y":
				return wizard, wizard.startCreate()
			}
		}
	}
	var command tea.Cmd
	switch wizard.step {
	case createSource:
		before := wizard.folderFilter.Value()
		wizard.folderFilter, command = wizard.folderFilter.Update(message)
		if wizard.folderFilter.Value() != before {
			wizard.problem, wizard.formError = "", nil
			wizard.folderIndex = 0
			if wizard.folderFilter.Value() != "" && len(wizard.matchingFolders()) > 0 {
				wizard.folderIndex = 2
			}
		}
	case createCommit:
		wizard.commit, command = wizard.commit.Update(message)
	case createOptions:
		wizard.options[wizard.optionIndex], command = wizard.options[wizard.optionIndex].Update(message)
	}
	return wizard, command
}

func (wizard *wizard) checkFields() tea.Cmd {
	request, problems := wizard.request()
	wizard.problem, wizard.formError = "", nil
	if wizard.step == createSource {
		request.RepoPath, request.Commit = wizard.directory, "HEAD"
	}
	wizard.validating = true
	return func() tea.Msg {
		appProblems, err := wizard.validate(wizard.ctx, request)
		for field, problem := range appProblems {
			if problems[field] == "" {
				problems[field] = problem
			}
		}
		return createValidatedMessage{wizard: wizard, problems: problems, err: err}
	}
}

func (wizard *wizard) applyValidation(result createValidatedMessage) tea.Cmd {
	wizard.validating = false
	if result.err != nil {
		wizard.formError = result.err
		if wizard.step >= createCredentials && wizardProfileRecovery(result.err) {
			wizard.step = createProfile
			wizard.problem = "Choose another profile or fix it in Profiles."
			wizard.focus()
		}
		return func() tea.Msg { return errorMessage{result.err} }
	}
	switch wizard.step {
	case createSource:
		if wizard.problem = result.problems["repo"]; wizard.problem != "" {
			return nil
		}
		if wizard.problem = result.problems["commit"]; wizard.problem != "" {
			return nil
		}
		wizard.repo = wizard.directory
		name := suggestedSandboxName(wizard.repo)
		if current := wizard.options[optionName].Value(); current == wizard.suggestedName {
			wizard.options[optionName].SetValue(name)
		}
		wizard.suggestedName, wizard.step = name, createCommit
	case createCommit:
		wizard.problem = result.problems["commit"]
		if wizard.problem == "" {
			wizard.problem = result.problems["repo"]
		}
		if wizard.problem == "" {
			wizard.step = createProfile
		}
	case createOptions:
		wizard.problem = result.problems[createOptionKeys[wizard.optionIndex]]
		if wizard.problem != "" {
			return nil
		}
		if wizard.optionIndex < optionExclude {
			wizard.optionIndex++
		} else {
			for index, field := range createOptionKeys {
				if problem := result.problems[field]; problem != "" {
					wizard.optionIndex, wizard.problem = index, problem
					wizard.focus()
					return nil
				}
			}
			for _, source := range []struct {
				field string
				step  int
			}{{"repo", createSource}, {"commit", createCommit}} {
				if problem := result.problems[source.field]; problem != "" {
					wizard.step, wizard.problem = source.step, problem
					wizard.focus()
					return nil
				}
			}
			wizard.step = createReview
		}
	}
	wizard.focus()
	return nil
}

func (wizard *wizard) request() (app.CreateSandboxRequest, map[string]string) {
	request := app.CreateSandboxRequest{
		RepoPath: wizard.repo, Commit: wizard.commit.Value(),
		Name: wizard.options[optionName].Value(), Image: wizard.options[optionImage].Value(),
	}
	if request.Commit == "" {
		request.Commit = "HEAD"
	}
	if len(wizard.profiles) != 0 {
		request.Profile = wizard.profiles[wizard.profileIndex].Name
	}
	request.Agent = wizard.selectedAgentID()
	for name, granted := range wizard.grants {
		if granted {
			request.Credentials = append(request.Credentials, name)
		}
	}
	slices.Sort(request.Credentials)
	problems := make(map[string]string)
	for _, field := range []struct {
		index int
		value *int
	}{{optionCPUs, &request.CPUs}, {optionMemory, &request.MemoryMB}} {
		if text := strings.TrimSpace(wizard.options[field.index].Value()); text != "" {
			value, err := strconv.ParseInt(text, 0, strconv.IntSize)
			if err != nil {
				problems[createOptionKeys[field.index]] = "Enter a whole number or leave blank for the runtime default."
			} else {
				*field.value = int(value)
			}
		}
	}
	if text := wizard.options[optionExclude].Value(); text != "" {
		patterns, err := csv.NewReader(strings.NewReader(text)).Read()
		if err != nil {
			problems["exclude"] = "Enter comma-separated patterns; quote any pattern that contains a comma."
		} else {
			request.ExcludePatterns = patterns
		}
	}
	return request, problems
}

func (wizard *wizard) startCreate() tea.Cmd {
	request, _ := wizard.request()
	wizard.startedAt = time.Now()
	wizard.formError = nil
	wizard.spinner = spinner.New(spinner.WithSpinner(spinner.MiniDot))
	return tea.Batch(func() tea.Msg {
		result, err := wizard.create(wizard.ctx, request)
		return createFinishedMessage{wizard: wizard, id: result.Sandbox.ID, err: err}
	}, wizard.spinner.Tick)
}

func (wizard *wizard) back() {
	if wizard.step == createReview && wizard.formError != nil {
		if step, option, ok := wizardRecoveryTarget(wizard.formError); ok {
			wizard.problem, wizard.formError = "", nil
			wizard.step, wizard.optionIndex = step, option
			wizard.focus()
			return
		}
	}
	wizard.problem, wizard.formError = "", nil
	if wizard.step == createOptions && wizard.optionIndex > 0 {
		wizard.optionIndex--
	} else if wizard.step > createSource {
		wizard.step--
	}
	wizard.focus()
}

func wizardErrorCode(err error) string {
	var appError *domain.AppError
	if errors.As(err, &appError) {
		return appError.Code
	}
	return ""
}

func wizardProfileIssue(code string) bool {
	switch code {
	case "PROFILE_NOT_FOUND", "PROFILE_INVALID", "PROFILE_READ_ONLY", "INVALID_POLICY",
		"GUEST_BINARY_REQUIRED", "PROXY_SOCKET_DIR_REQUIRED", "PROXY_UNSUPPORTED":
		return true
	}
	return false
}

func wizardProfileRecovery(err error) bool {
	return wizardProfileIssue(wizardErrorCode(err))
}

func wizardRecoveryTarget(err error) (step, option int, ok bool) {
	code := wizardErrorCode(err)
	switch code {
	case "IMAGE_PULL_FAILED":
		return createOptions, optionImage, true
	case "RUNTIME_COMMAND_FAILED":
		message := strings.ToLower(formatError(err))
		if strings.Contains(message, "image") || strings.Contains(message, "pull") {
			return createOptions, optionImage, true
		}
	}
	if wizardProfileIssue(code) {
		return createProfile, 0, true
	}
	return 0, 0, false
}

func wizardErrorMessage(err error) string {
	message := safeText(formatError(err))
	var appError *domain.AppError
	if !errors.As(err, &appError) || appError.NextStep != "" {
		return message
	}
	next := ""
	switch appError.Code {
	case "GUEST_BINARY_REQUIRED", "PROXY_SOCKET_DIR_REQUIRED", "PROXY_UNSUPPORTED":
		next = "choose a supported profile such as offline or fix the host prerequisite"
	case "PROFILE_NOT_FOUND", "PROFILE_INVALID", "INVALID_POLICY", "PROFILE_READ_ONLY":
		next = "choose another profile or fix it in Profiles"
	case "IMAGE_PULL_FAILED":
		next = "use an available local image"
	}
	if next != "" {
		message += " — next: " + next
	}
	return message
}

func (wizard *wizard) focus() {
	wizard.folderFilter.Blur()
	wizard.commit.Blur()
	for index := range wizard.options {
		wizard.options[index].Blur()
	}
	switch wizard.step {
	case createSource:
		wizard.folderFilter.Focus()
	case createCommit:
		wizard.commit.Focus()
	case createOptions:
		wizard.options[wizard.optionIndex].Focus()
	}
}

func (wizard *wizard) view() string {
	header, body, footer := wizard.viewParts()
	lines := make([]string, 0, len(header)+len(body)+len(footer))
	lines = append(lines, header...)
	lines = append(lines, body...)
	lines = append(lines, footer...)
	return strings.Join(lines, "\n")
}

func (wizard *wizard) modalSections(width int) (header, body, footer []string) {
	switch wizard.step {
	case createSource:
		fitPromptInput(&wizard.folderFilter, width)
	case createCommit:
		fitPromptInput(&wizard.commit, width)
	case createOptions:
		for index := range wizard.options {
			fitPromptInput(&wizard.options[index], width)
		}
	case createCredentials:
		if wizard.credentialForm != nil && !wizard.credentialForm.waiting && !wizard.credentialForm.chooseProvider {
			fitPromptInputWidth(&wizard.credentialForm.name, width, lipgloss.Width("Add credential · "))
		}
	}
	return wizard.viewParts()
}

func (wizard *wizard) viewParts() (header, body, footer []string) {
	steps := [...]string{"Source", "Commit", "Profile", "Credentials", "Options", "Review"}
	header = []string{fmt.Sprintf("New sandbox · Step %d/%d · %s", wizard.step+1, len(steps), steps[wizard.step])}
	if wizard.formError != nil {
		header = append(header, wizardErrorMessage(wizard.formError))
	}
	if wizard.problem != "" {
		header = append(header, "✖ "+safeText(wizard.problem))
	}
	if wizard.choosingAgent {
		header = append(header, "Choose agent preset")
		body = wizard.agentChoiceLines()
		footer = []string{"up/down: select · enter: choose · esc: cancel"}
		if wizard.validating {
			footer = append(footer, "Validating…")
		}
		return header, body, footer
	}
	switch wizard.step {
	case createSource:
		body = wizard.sourceChoiceLines()
		footer = []string{safeInputView(wizard.folderFilter), "type: filter / enter: open or use / space: use this folder"}
	case createCommit:
		footer = []string{safeInputView(wizard.commit), "enter: next / shift+tab: back"}
	case createProfile:
		body = wizard.profileLines()
		footer = []string{"up/down: select / enter: next / b: back"}
	case createCredentials:
		if wizard.credentialForm != nil {
			body = strings.Split(wizard.credentialForm.view(), "\n")
			break
		}
		body = []string{"The guest gets a sandbox token, not your key.", wizard.agentLine(true)}
		if wizard.loadingCredentials {
			body = append(body, "Loading Keychain metadata…")
		} else if len(wizard.credentialRows) == 0 {
			body = append(body, "No stored credentials.")
		}
		visible := max(1, wizard.folderRows)
		first := max(0, wizard.credentialIndex-visible+1)
		for index := first; index < min(len(wizard.credentialRows), first+visible); index++ {
			row := wizard.credentialRows[index]
			tick := "[ ]"
			if wizard.grants[row.Name] {
				tick = "[x]"
			}
			line := selectionMarker(index == wizard.credentialIndex) + tick + " ✓ set · " + safeText(row.Name) + " · " + safeText(row.Provider)
			if wizard.credentialMatchesAgent(row) {
				line += " · [MATCH " + safeText(wizard.selectedAgentID()) + "]"
			}
			body = append(body, line)
		}
		footer = []string{"space: toggle · n: add · enter: next · b: back"}
	case createOptions:
		header = append(header, "> "+safeInputView(wizard.options[wizard.optionIndex]))
		for index, input := range wizard.options {
			if index != wizard.optionIndex {
				body = append(body, "  "+safeInputView(input))
			}
		}
		body = append(body, "  "+wizard.agentLine(false))
		footer = []string{"Blank CPUs or memory uses the runtime default.", "enter/tab: next field / shift+tab: back"}
	case createReview:
		body, footer = wizard.reviewParts()
	}
	if wizard.validating {
		footer = append(footer, "Validating…")
	}
	return header, body, footer
}

func (wizard *wizard) sourceChoiceLines() []string {
	lines := []string{"Repo path: " + safeText(wizard.directory)}
	if wizard.loadingFolders {
		return append(lines, "Reading folders…")
	}
	choices := []string{"Use this folder ↵", ".."}
	for _, folder := range wizard.matchingFolders() {
		label := safeText(folder.name)
		if folder.isGit {
			label = "[GIT] " + label
		}
		choices = append(choices, label)
	}
	visible := max(1, wizard.folderRows)
	first := max(0, wizard.folderIndex-visible+1)
	for index := first; index < min(len(choices), first+visible); index++ {
		lines = append(lines, selectionMarker(index == wizard.folderIndex)+choices[index])
	}
	return lines
}

func (wizard *wizard) profileLines() []string {
	var lines []string
	if wizard.profileNotice != "" {
		lines = append(lines, wizard.profileNotice)
	}
	visible := max(1, wizard.folderRows)
	first := max(0, wizard.profileIndex-visible+1)
	for index := first; index < min(len(wizard.profiles), first+visible); index++ {
		profile := wizard.profiles[index]
		badge := "[NETWORK]"
		switch {
		case profile.Problem != "":
			badge = "[INVALID]"
		case profile.Offline:
			badge = "[OFFLINE]"
		}
		lines = append(lines, selectionMarker(index == wizard.profileIndex)+badge+" "+safeText(profile.Name))
		if profile.Problem != "" && index == wizard.profileIndex {
			lines = append(lines, "✖ "+safeText(profile.Problem))
		}
	}
	return lines
}

func (wizard *wizard) effectiveImage() string {
	if image := wizard.options[optionImage].Value(); image != "" {
		return image
	}
	return wizard.defaultImage
}

func (wizard *wizard) selectedAgent() *app.AgentSpec {
	if wizard.agentIndex <= 0 || wizard.agentIndex > len(wizard.agents) {
		return nil
	}
	return &wizard.agents[wizard.agentIndex-1]
}

func (wizard *wizard) selectedAgentID() string {
	if spec := wizard.selectedAgent(); spec != nil {
		return spec.ID
	}
	return ""
}

func (wizard *wizard) beginAgentChoice() {
	if len(wizard.agents) == 0 {
		return
	}
	wizard.agentPickIndex = wizard.agentIndex
	wizard.choosingAgent = true
}

func (wizard *wizard) agentChoiceLines() []string {
	lines := make([]string, 0, len(wizard.agents)+1)
	for index := 0; index <= len(wizard.agents); index++ {
		marker := selectionMarker(index == wizard.agentPickIndex)
		if index == 0 {
			lines = append(lines, marker+"(none)")
			continue
		}
		spec := wizard.agents[index-1]
		label := safeText(spec.ID) + " · " + safeText(spec.Name)
		if len(spec.Providers) > 0 {
			label += " · " + safeText(strings.Join(spec.Providers, ", "))
		}
		lines = append(lines, marker+"[AGENT] "+label)
	}
	return lines
}

func (wizard *wizard) agentLine(interactive bool) string {
	spec := wizard.selectedAgent()
	if spec == nil {
		if interactive && len(wizard.agents) > 0 {
			return "Agent: (none) · press a to choose"
		}
		return "Agent: (none)"
	}
	line := "Agent: " + safeText(spec.ID)
	if len(spec.Providers) > 0 {
		line += " · providers: " + safeText(strings.Join(spec.Providers, ", "))
	}
	if interactive {
		line += " · press a to change"
	}
	return line
}

func (wizard *wizard) credentialMatchesAgent(row app.Credential) bool {
	spec := wizard.selectedAgent()
	return spec != nil && slices.Contains(spec.Providers, row.Provider)
}

func (wizard *wizard) reviewParts() (fields, status []string) {
	request, _ := wizard.request()
	network := "policy-controlled (requires the egress proxy)"
	if len(wizard.profiles) != 0 && wizard.profiles[wizard.profileIndex].Offline {
		network = "none"
	}
	agent := request.Agent
	if agent == "" {
		agent = "(none)"
	}
	fields = []string{"Source path: " + safeText(request.RepoPath), "Commit: " + safeText(request.Commit),
		"Profile: " + safeText(request.Profile), "Network access: " + network,
		"Name: " + safeText(request.Name), "Image: " + safeText(wizard.effectiveImage()),
		"Agent: " + safeText(agent),
		fmt.Sprintf("CPUs: %s · Memory MB: %s", createLimit(request.CPUs), createLimit(request.MemoryMB)),
		"Exclude patterns: " + safeText(wizard.options[optionExclude].Value()),
		"No live host writes to the source checkout; the sandbox uses a committed snapshot.",
	}
	if len(request.Credentials) > 0 {
		fields = append(fields, "Credential grants: "+safeText(strings.Join(request.Credentials, ", ")))
	}
	if !wizard.startedAt.IsZero() {
		elapsed := time.Since(wizard.startedAt) / time.Second
		return fields, []string{fmt.Sprintf("%s Creating sandbox… (%ds elapsed)", wizard.spinner.View(), elapsed),
			"First image pull can take a while."}
	}
	return fields, []string{"[ Create ↵ ] / y: create / b: back / n or esc: cancel"}
}

func (wizard *wizard) loadFolders(directory string) tea.Cmd {
	wizard.loadingFolders = true
	wizard.problem, wizard.formError = "", nil
	return func() tea.Msg {
		folders, err := readSourceFolders(directory)
		return sourceFoldersMessage{wizard: wizard, directory: directory, folders: folders, err: err}
	}
}

func (wizard *wizard) matchingFolders() []sourceFolder {
	query := strings.ToLower(wizard.folderFilter.Value())
	if query == "" {
		return wizard.folders
	}
	var matches []sourceFolder
	for _, folder := range wizard.folders {
		if strings.Contains(strings.ToLower(folder.name), query) {
			matches = append(matches, folder)
		}
	}
	return matches
}

func readSourceFolders(directory string) ([]sourceFolder, error) {
	entries, err := os.ReadDir(directory)
	if err != nil {
		return nil, fmt.Errorf("read source folders: %w", err)
	}
	var folders []sourceFolder
	for _, entry := range entries {
		if entry.IsDir() && !strings.HasPrefix(entry.Name(), ".") {
			_, err := os.Stat(filepath.Join(directory, entry.Name(), ".git"))
			folders = append(folders, sourceFolder{name: entry.Name(), isGit: err == nil})
		}
	}
	return folders, nil
}

func suggestedSandboxName(path string) string {
	fields := strings.FieldsFunc(strings.ToLower(filepath.Base(path)), func(letter rune) bool {
		return !(letter >= 'a' && letter <= 'z' || letter >= '0' && letter <= '9' || letter == '_' || letter == '-' || letter == '.')
	})
	if name := strings.Trim(strings.Join(fields, "-"), "-_."); name != "" {
		return name
	}
	return "sandbox"
}

func newCreateInput(prompt, value string) textinput.Model {
	input := newPromptInput()
	input.Prompt = prompt
	input.SetValue(value)
	return input
}

func selectionMarker(selected bool) string {
	if selected {
		return "> "
	}
	return "  "
}

func createLimit(value int) string {
	if value == 0 {
		return "runtime default"
	}
	return strconv.Itoa(value)
}
