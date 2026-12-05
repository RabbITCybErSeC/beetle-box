package tui

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

// Options controls the dashboard's input and output. Nil streams use the terminal defaults.
type Options struct {
	In  io.Reader
	Out io.Writer
}

type model struct {
	tabs              [4]tab
	activeTab         int
	selectedSandboxID string
	width             int
	height            int
	showHelp          bool
	modals            modalStack
	dialogContext     uint64
	now               func() time.Time
	notifications     notificationLog
	colorProfile      colorprofile.Profile
}

type tab interface {
	title() string
	init() tea.Cmd
	update(message tea.Msg) (tab, tea.Cmd)
	view(width, height int) string
	keyHelp() []keyHelp
}

type modal interface {
	update(message tea.Msg) (modal, tea.Cmd)
	view() string
}

type modalStack []modal // Top is the last dialog.

type scrollModal struct {
	title    string
	region   viewport.Model
	closeKey string
}

type dialogResult struct {
	context uint64
	message tea.Msg
}

type keyHelp struct {
	key         string
	description string
}

type errorMessage struct{ err error }
type statusMessage string
type successMessage string
type tickMessage struct{}
type sandboxSelectedMessage struct{ id string }

type theme struct {
	info, warning, danger, inactive, unknown lipgloss.Style
	accent, panel, dangerPanel               lipgloss.Style
}

// The tab helpers and shell share one palette; Bubble Tea applies the terminal profile.
var dashboardTheme = theme{
	info:        lipgloss.NewStyle().Foreground(lipgloss.Color("2")),
	warning:     lipgloss.NewStyle().Foreground(lipgloss.Color("3")),
	danger:      lipgloss.NewStyle().Foreground(lipgloss.Color("1")),
	inactive:    lipgloss.NewStyle().Foreground(lipgloss.Color("8")),
	unknown:     lipgloss.NewStyle().Foreground(lipgloss.Color("5")),
	accent:      lipgloss.NewStyle().Foreground(lipgloss.Color("6")),
	panel:       lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("6")),
	dangerPanel: lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("1")),
}

func phaseBadge(phase domain.SandboxPhase) string {
	switch phase {
	case domain.PhasePreparing:
		return dashboardTheme.warning.Render("◐ [PREP]")
	case domain.PhaseRunning:
		return dashboardTheme.info.Render("● [RUN]")
	case domain.PhaseExited:
		return dashboardTheme.inactive.Render("○ [EXIT]")
	case domain.PhaseStopped:
		return dashboardTheme.inactive.Render("■ [STOP]")
	case domain.PhaseFailed:
		return dashboardTheme.danger.Render("✖ [FAIL]")
	default:
		return dashboardTheme.unknown.Render("? [UNKNOWN]")
	}
}

func ruleBadge(rule app.PolicyRule) string {
	switch rule.Action {
	case "allow":
		return dashboardTheme.info.Render("● [ALLOW]")
	case "block":
		return dashboardTheme.danger.Render("✖ [BLOCK]")
	default:
		return dashboardTheme.unknown.Render("? [UNKNOWN]")
	}
}

func changeBadge(change app.FileChange) string {
	switch change.Kind {
	case "added":
		return dashboardTheme.info.Render("● [ADD]")
	case "modified":
		return dashboardTheme.warning.Render("◐ [MOD]")
	case "deleted":
		return dashboardTheme.danger.Render("✖ [DEL]")
	default:
		return dashboardTheme.danger.Render("✖ [UNSUPPORTED]")
	}
}

func changedBadge(count int) string {
	return dashboardTheme.warning.Render(fmt.Sprintf("◐ [CHANGED %d]", count))
}

func checkBadge(status string) string {
	switch strings.ToUpper(status) {
	case "OK":
		return dashboardTheme.info.Render("● [OK]")
	case "WARN":
		return dashboardTheme.warning.Render("◐ [WARN]")
	case "FAIL":
		return dashboardTheme.danger.Render("✖ [FAIL]")
	default:
		return dashboardTheme.unknown.Render("? [UNKNOWN]")
	}
}

func eventBadge(level string) string {
	switch strings.ToUpper(level) {
	case "INFO":
		return dashboardTheme.info.Render("● [INFO]")
	case "WARN":
		return dashboardTheme.warning.Render("◐ [WARN]")
	case "ERROR":
		return dashboardTheme.danger.Render("✖ [ERROR]")
	default:
		return dashboardTheme.unknown.Render("? [UNKNOWN]")
	}
}

func safeText(text string) string {
	if utf8.ValidString(text) && !strings.ContainsFunc(text, func(symbol rune) bool { return !strconv.IsPrint(symbol) }) {
		return text
	}
	// Render controls as visible text, never as terminal instructions.
	var escaped strings.Builder
	for _, symbol := range text {
		if strconv.IsPrint(symbol) {
			escaped.WriteRune(symbol)
		} else {
			quoted := strconv.QuoteRune(symbol)
			escaped.WriteString(quoted[1 : len(quoted)-1])
		}
	}
	return escaped.String()
}

func formatBytes(bytes uint64) string {
	if bytes < 1024 {
		return fmt.Sprintf("%d B", bytes)
	}
	units := [...]string{"KiB", "MiB", "GiB", "TiB", "PiB", "EiB"}
	size := float64(bytes) / 1024
	unit := 0
	for size >= 1024 && unit < len(units)-1 {
		size /= 1024
		unit++
	}
	return fmt.Sprintf("%.1f %s", size, units[unit])
}
