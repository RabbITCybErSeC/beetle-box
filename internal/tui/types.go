package tui

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"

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
	status            string
	modal             modal
}

type tab interface {
	title() string
	init() tea.Cmd
	update(message tea.Msg) (tab, tea.Cmd)
	view(width, height int) string
	keyHelp() []keyHelp
}

type stubTab struct{ label string }

type modal interface {
	update(message tea.Msg) (modal, tea.Cmd)
	view() string
}

type keyHelp struct {
	key         string
	description string
}

type errorMessage struct{ err error }
type statusMessage string
type tickMessage struct{}
type sandboxSelectedMessage struct{ id string }

func phaseBadge(phase domain.SandboxPhase) string {
	switch phase {
	case domain.PhasePreparing:
		return "[PREP]"
	case domain.PhaseRunning:
		return "[RUN]"
	case domain.PhaseExited:
		return "[EXIT]"
	case domain.PhaseStopped:
		return "[STOP]"
	case domain.PhaseFailed:
		return "[FAIL]"
	default:
		return "[UNKNOWN]"
	}
}

func ruleBadge(rule app.PolicyRule) string {
	switch rule.Action {
	case "allow":
		return "[ALLOW]"
	case "block":
		return "[BLOCK]"
	default:
		return "[UNKNOWN]"
	}
}

func changeBadge(change app.FileChange) string {
	switch change.Kind {
	case "added":
		return "[ADD]"
	case "modified":
		return "[MOD]"
	case "deleted":
		return "[DEL]"
	default:
		return "[UNSUPPORTED]"
	}
}

func changedBadge(count int) string {
	return fmt.Sprintf("[CHANGED %d]", count)
}

func checkBadge(status string) string {
	switch strings.ToUpper(status) {
	case "OK":
		return "[OK]"
	case "WARN":
		return "[WARN]"
	case "FAIL":
		return "[FAIL]"
	default:
		return "[UNKNOWN]"
	}
}

func eventBadge(level string) string {
	switch strings.ToUpper(level) {
	case "INFO":
		return "[INFO]"
	case "WARN":
		return "[WARN]"
	case "ERROR":
		return "[ERROR]"
	default:
		return "[UNKNOWN]"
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
