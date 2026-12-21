// The shell and tabs share one per-dashboard palette. setTheme is the entry
// point for live preferences; a blank mode follows the terminal background.
package tui

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

const (
	themeDark  themeMode = "dark"
	themeLight themeMode = "light"
	themeNone  themeMode = "none"
)

var dashboardTheme = newTheme(themeDark) // Default for tabs rendered in isolation.

func newTheme(mode themeMode) theme {
	border := lipgloss.NewStyle().Border(lipgloss.RoundedBorder())
	palette := theme{panel: border, dangerPanel: border}
	if mode == themeNone {
		return palette
	}
	info, warning, danger, inactive, unknown, accent := "2", "3", "1", "8", "5", "6"
	if mode == themeLight {
		info, warning, danger, inactive, unknown, accent = "22", "94", "88", "240", "90", "24"
	}
	palette.info = lipgloss.NewStyle().Foreground(lipgloss.Color(info))
	palette.warning = lipgloss.NewStyle().Foreground(lipgloss.Color(warning))
	palette.danger = lipgloss.NewStyle().Foreground(lipgloss.Color(danger))
	palette.inactive = lipgloss.NewStyle().Foreground(lipgloss.Color(inactive))
	palette.unknown = lipgloss.NewStyle().Foreground(lipgloss.Color(unknown))
	palette.accent = lipgloss.NewStyle().Foreground(lipgloss.Color(accent))
	palette.panel = border.BorderForeground(lipgloss.Color(accent))
	palette.dangerPanel = border.BorderForeground(lipgloss.Color(danger))
	return palette
}

func (dashboard *model) setTheme(mode themeMode) {
	dashboard.themePreference = mode
	if dashboard.colorProfile <= colorprofile.ASCII {
		mode = themeNone
	} else if mode == "" || mode == "auto" {
		mode = themeDark
		if dashboard.lightBackground {
			mode = themeLight
		}
	}
	dashboard.palette = newTheme(mode)
}

func (palette theme) settingSourceBadge(source string) string {
	badge := "[" + strings.ToUpper(source) + "]"
	if source == "env" || source == "file" {
		return palette.info.Render(badge)
	}
	return palette.inactive.Render(badge)
}

func (display *tabDisplay) attachTheme(palette *theme) {
	display.palette = palette
}

func (display *tabDisplay) setSize(width, height int) {
	display.width, display.height = width, height
}

func (display *tabDisplay) colors() theme {
	if display.palette == nil {
		return dashboardTheme
	}
	return *display.palette
}

func (palette theme) phaseBadge(phase domain.SandboxPhase) string {
	switch phase {
	case domain.PhasePreparing:
		return palette.warning.Render("◐ [PREP]")
	case domain.PhaseRunning:
		return palette.info.Render("● [RUN]")
	case domain.PhaseExited:
		return palette.inactive.Render("○ [EXIT]")
	case domain.PhaseStopped:
		return palette.inactive.Render("■ [STOP]")
	case domain.PhaseFailed:
		return palette.danger.Render("✖ [FAIL]")
	default:
		return palette.unknown.Render("? [UNKNOWN]")
	}
}

func (palette theme) ruleBadge(rule app.PolicyRule) string {
	if rule.Disabled {
		label := strings.ToUpper(string(rule.Action))
		if label == "" {
			label = "UNKNOWN"
		}
		return palette.inactive.Render("○ [" + label + " · DISABLED]")
	}
	switch rule.Action {
	case "allow":
		return palette.info.Render("● [ALLOW]")
	case "block":
		return palette.danger.Render("✖ [BLOCK]")
	default:
		return palette.unknown.Render("? [UNKNOWN]")
	}
}

func (theme theme) driftBadge() string {
	return theme.warning.Render("[DRIFT]")
}

func (palette theme) proxyBadge(sandbox app.SandboxView) string {
	switch {
	case sandbox.ProxySocket == "":
		return palette.inactive.Render("Proxy: offline profile")
	case sandbox.Phase != domain.PhaseRunning:
		return palette.inactive.Render("Proxy: sandbox not running")
	case sandbox.ProxyPID > 0:
		return palette.info.Render(fmt.Sprintf("[PROXY RUN] (PID %d)", sandbox.ProxyPID))
	default:
		return palette.danger.Render("[PROXY DOWN]") + " resume to restart the proxy"
	}
}

func (palette theme) changeBadge(change app.FileChange) string {
	switch change.Kind {
	case "added":
		return palette.info.Render("● [ADD]")
	case "modified":
		return palette.warning.Render("◐ [MOD]")
	case "deleted":
		return palette.danger.Render("✖ [DEL]")
	default:
		return palette.danger.Render("✖ [UNSUPPORTED]")
	}
}

func (palette theme) changedBadge(count int) string {
	return palette.warning.Render(fmt.Sprintf("◐ [CHANGED %d]", count))
}

func (palette theme) checkBadge(status string) string {
	switch strings.ToUpper(status) {
	case "OK":
		return palette.info.Render("● [OK]")
	case "WARN":
		return palette.warning.Render("◐ [WARN]")
	case "FAIL":
		return palette.danger.Render("✖ [FAIL]")
	default:
		return palette.unknown.Render("? [UNKNOWN]")
	}
}

func (palette theme) eventBadge(level string) string {
	switch strings.ToUpper(level) {
	case "INFO":
		return palette.info.Render("● [INFO]")
	case "WARN":
		return palette.warning.Render("◐ [WARN]")
	case "ERROR":
		return palette.danger.Render("✖ [ERROR]")
	default:
		return palette.unknown.Render("? [UNKNOWN]")
	}
}
