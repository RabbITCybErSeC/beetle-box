package tui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

type settingsModal struct {
	ctx         context.Context
	config      *app.ConfigService
	credentials *app.CredentialService
	palette     *theme
	snapshot    app.SettingsSnapshot
	rows        []app.SettingEntry
	selected    int
	follow      bool
	busy        bool
	reload      bool
	editing     bool
	choices     []string
	choice      int
	input       textinput.Model
	err         error
}

type settingsResult struct {
	owner    *settingsModal
	snapshot app.SettingsSnapshot
	saved    bool
	err      error
}

func (dashboard *model) openSettings() tea.Cmd {
	ctx, config, credentials, palette := dashboard.ctx, dashboard.config, dashboard.credentials, &dashboard.palette
	return func() tea.Msg {
		snapshot, err := config.LoadSettingsSnapshot(ctx)
		if err != nil {
			return errorMessage{err}
		}
		dialog := &settingsModal{ctx: ctx, config: config, credentials: credentials, palette: palette}
		dialog.setSnapshot(snapshot)
		return dialog
	}
}

func (dashboard *model) applySettings(rows []app.SettingEntry) {
	sandboxes, _ := dashboard.tabs[0].(*sandboxesTab)
	for _, row := range rows {
		switch row.Key {
		case "tui.theme":
			dashboard.setTheme(themeMode(row.Value))
		case "tui.refreshSeconds":
			if seconds, err := strconv.Atoi(row.Value); err == nil && seconds >= 1 && seconds <= 60 {
				dashboard.refreshInterval = time.Duration(seconds) * time.Second
			}
		case "tui.launchMode":
			if sandboxes != nil {
				sandboxes.launchExternal = row.Value == "external"
			}
		case "tui.externalTerminal":
			if sandboxes != nil {
				sandboxes.terminalArgv = row.Value
			}
		}
	}
}

func (dashboard *model) updateSettings(rows []app.SettingEntry) tea.Cmd {
	previous := dashboard.refreshInterval
	dashboard.applySettings(rows)
	if previous != dashboard.refreshInterval {
		dashboard.refreshGeneration++
		return dashboard.refreshTick()
	}
	return nil
}

func (dashboard *model) finishSettings(result settingsResult) tea.Cmd {
	dialog := result.owner
	if !slices.Contains(dashboard.modals, modal(dialog)) {
		return nil
	}
	dialog.busy = false
	var saved tea.Cmd
	if result.saved {
		saved = dashboard.notify(notification{level: notificationSuccess, text: "Saved to settings.yaml"})
	}
	if result.err != nil {
		dialog.err = result.err
		var appError *domain.AppError
		dialog.reload = dialog.reload || result.saved || errors.As(result.err, &appError) && appError.Code == "CONFIG_CONFLICT"
		return tea.Batch(saved, dashboard.notify(errorNotification(result.err)))
	}
	dialog.setSnapshot(result.snapshot)
	return tea.Batch(saved, dashboard.updateSettings(dialog.rows))
}

func (settingsModal *settingsModal) setSnapshot(snapshot app.SettingsSnapshot) {
	settingsModal.snapshot = snapshot
	settingsModal.rows = settingsModal.rows[:0]
	for _, section := range []string{"General", "Appearance", "Terminal", "Paths"} {
		for _, row := range snapshot.Rows {
			if settingsSection(row.Key) == section {
				settingsModal.rows = append(settingsModal.rows, row)
			}
		}
	}
	settingsModal.editing, settingsModal.reload, settingsModal.follow = false, false, true
	settingsModal.err = nil
}

func (settingsModal *settingsModal) update(message tea.Msg) (modal, tea.Cmd) {
	if settingsModal.busy {
		return settingsModal, nil
	}
	if _, ok := message.(tea.WindowSizeMsg); ok {
		settingsModal.follow = true
	}
	if input, ok := message.(tea.KeyPressMsg); ok {
		if slices.Contains([]string{"esc", "ctrl+d", "ctrl+c"}, input.String()) {
			if settingsModal.editing && !settingsModal.reload {
				settingsModal.editing, settingsModal.follow = false, true
				settingsModal.err = nil
				return settingsModal, nil
			}
			return nil, nil
		}
		if settingsModal.reload {
			switch input.String() {
			case "y":
				settingsModal.busy = true
				return settingsModal, func() tea.Msg {
					snapshot, err := settingsModal.config.LoadSettingsSnapshot(settingsModal.ctx)
					return settingsResult{owner: settingsModal, snapshot: snapshot, err: err}
				}
			case "n":
				return nil, nil
			}
			return settingsModal, nil
		}

		row := settingsModal.rows[settingsModal.selected]
		if settingsModal.editing {
			switch input.String() {
			case "enter":
				value := settingsModal.input.Value()
				if len(settingsModal.choices) > 0 {
					value = settingsModal.choices[settingsModal.choice]
				}
				return settingsModal, settingsModal.save(row.Key, &value)
			case "up", "down":
				if len(settingsModal.choices) > 0 {
					settingsModal.choice = moveSetting(input.String(), settingsModal.choice, len(settingsModal.choices))
				}
			}
		} else {
			switch input.String() {
			case "g":
				if settingsModal.credentials != nil {
					return settingsModal, openCredentialPanel(settingsModal.ctx, settingsModal.credentials, settingsModal, app.SandboxView{}, "")
				}
			case "up", "down", "j", "k":
				settingsModal.selected = moveSetting(input.String(), settingsModal.selected, len(settingsModal.rows))
				settingsModal.follow, settingsModal.err = true, nil
			case "enter", "e":
				if row.Editable {
					settingsModal.editing, settingsModal.follow = true, true
					settingsModal.err = nil
					settingsModal.choices = nil
					switch row.Key {
					case "tui.theme":
						settingsModal.choices = []string{"auto", "dark", "light"}
					case "tui.launchMode":
						settingsModal.choices = []string{"here", "external"}
					}
					settingsModal.choice = max(0, slices.Index(settingsModal.choices, row.Value))
					settingsModal.input = newPromptInput()
					settingsModal.input.SetValue(row.Value)
					settingsModal.input.CursorEnd()
				}
			case "u":
				if row.Editable {
					return settingsModal, settingsModal.save(row.Key, nil)
				}
			}
			return settingsModal, nil
		}
	}
	if settingsModal.editing && !settingsModal.reload && len(settingsModal.choices) == 0 {
		var command tea.Cmd
		settingsModal.input, command = settingsModal.input.Update(message)
		return settingsModal, command
	}
	return settingsModal, nil
}

func (settingsModal *settingsModal) save(key string, value *string) tea.Cmd {
	settingsModal.busy = true
	snapshot := settingsModal.snapshot
	return func() tea.Msg {
		err := settingsModal.config.SaveSetting(settingsModal.ctx, snapshot, key, value)
		if err != nil {
			return settingsResult{owner: settingsModal, err: err}
		}
		snapshot, err := settingsModal.config.LoadSettingsSnapshot(settingsModal.ctx)
		return settingsResult{owner: settingsModal, snapshot: snapshot, saved: true, err: err}
	}
}

func (settingsModal *settingsModal) view() string {
	if settingsModal.busy {
		return "Settings\nWorking…"
	}
	var lines []string
	if settingsModal.err != nil {
		lines = append(lines, safeText(formatError(settingsModal.err)))
	}
	if settingsModal.reload {
		return strings.Join(append([]string{"Settings — reload settings.yaml?"}, lines...), "\n")
	}
	if settingsModal.editing {
		lines = append([]string{"Edit " + settingsModal.rows[settingsModal.selected].Key}, lines...)
		if len(settingsModal.choices) == 0 {
			lines = append(lines, safeInputView(settingsModal.input), "enter save · esc back")
		}
		for index, choice := range settingsModal.choices {
			if index == settingsModal.choice {
				choice = "> " + choice
			} else {
				choice = "  " + choice
			}
			lines = append(lines, choice)
		}
		return strings.Join(lines, "\n")
	}
	lines = append([]string{"Settings"}, lines...)
	if settingsModal.credentials != nil {
		lines[0] += "  [g] Credentials"
	}
	section := ""
	for index, row := range settingsModal.rows {
		if next := settingsSection(row.Key); next != section {
			lines = append(lines, "", next)
			section = next
		}
		marker := "  "
		if index == settingsModal.selected {
			marker = "> "
		}
		label := fmt.Sprintf("%s%s = %s  %s", marker, row.Key, safeText(row.Value), settingsModal.palette.settingSourceBadge(row.Source))
		if !row.Editable {
			label += " [LOCKED]"
		}
		lines = append(lines, label,
			fmt.Sprintf("  Default: %s · Applies: %s", safeText(row.Default), row.Applies),
			"  "+row.Description)
	}
	return strings.Join(lines, "\n")
}

func (settingsModal *settingsModal) selectionOffset(content string, width, height, offset int) int {
	if !settingsModal.follow {
		return offset
	}
	settingsModal.follow = false
	start := strings.Index(content, "\n> ")
	if start < 0 {
		return 0
	}
	selected := strings.SplitN(content[start+1:], "\n", 4)
	first := lipgloss.Height(lipgloss.Wrap(content[:start], width, ""))
	last := first + lipgloss.Height(lipgloss.Wrap(strings.Join(selected[:min(3, len(selected))], "\n"), width, "")) - 1
	return min(first, max(offset, last-height+1))
}

func settingsSection(key string) string {
	switch key {
	case "tui.theme", "NO_COLOR":
		return "Appearance"
	case "tui.launchMode", "tui.externalTerminal", "tui.refreshSeconds":
		return "Terminal"
	case "paths.data", "paths.config":
		return "Paths"
	default:
		return "General"
	}
}

func moveSetting(key string, selected, count int) int {
	if key == "up" || key == "k" {
		return max(0, selected-1)
	}
	return min(count-1, selected+1)
}

func (sandboxes *sandboxesTab) openExternalShell(id string) tea.Cmd {
	template, start := sandboxes.terminalArgv, sandboxes.startTerminal
	return func() tea.Msg {
		var argv []string
		if err := json.Unmarshal([]byte(template), &argv); err != nil || len(argv) == 0 || argv[0] == "" {
			return errorMessage{&domain.AppError{
				Code: "CONFIG_INVALID", Message: "external terminal is not configured",
				NextStep: "set tui.externalTerminal first", ExitCode: domain.ExitUsage,
			}}
		}
		path, err := exec.LookPath(argv[0])
		if err != nil {
			return errorMessage{&domain.AppError{
				Code: "EXTERNAL_TERMINAL_NOT_FOUND", Message: "configured terminal executable was not found",
				NextStep: "set tui.externalTerminal to an installed executable and its arguments", ExitCode: domain.ExitUsage,
			}}
		}
		beetle, err := os.Executable()
		if err != nil {
			return errorMessage{fmt.Errorf("locate beetle executable: %w", err)}
		}
		if _, err := sandboxes.service.Inspect(sandboxes.ctx, id); err != nil {
			return errorMessage{err}
		}
		if err := start(path, append(argv[1:], beetle, "shell", id)...); err != nil {
			return errorMessage{&domain.AppError{
				Code: "EXTERNAL_TERMINAL_FAILED", Message: "could not start the configured terminal",
				NextStep: "check tui.externalTerminal", ExitCode: domain.ExitPrerequisiteError, Err: err,
			}}
		}
		return successMessage("Opened shell in external terminal")
	}
}

func startExternalTerminal(path string, args ...string) error {
	command := exec.Command(path, args...)
	if err := command.Start(); err != nil {
		return err
	}
	go func() { _ = command.Wait() }()
	return nil
}
