package tui

import (
	"fmt"
	"io"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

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
