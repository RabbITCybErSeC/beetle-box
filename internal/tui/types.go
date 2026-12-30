package tui

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"charm.land/bubbles/v2/textinput"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
)

// Options controls the dashboard's input and output. Nil streams use the terminal defaults.
type Options struct {
	In  io.Reader
	Out io.Writer
}

type model struct {
	tabs              [5]tab
	activeTab         int
	selectedSandboxID string
	width             int
	height            int
	hasSize           bool
	modalOffset       int
	modalOverflow     int
	modalPage         int
	modals            modalStack
	dialogContext     uint64
	now               func() time.Time
	notifications     notificationLog
	colorProfile      colorprofile.Profile
	palette           theme
	themePreference   themeMode
	lightBackground   bool
	hits              viewHits
	lastCardClick     cardClick
	ctx               context.Context
	config            *app.ConfigService
	credentials       *app.CredentialService
	settingsError     error
	refreshInterval   time.Duration
	refreshGeneration uint64
}

type tab interface {
	title() string
	init() tea.Cmd
	update(message tea.Msg) (tab, tea.Cmd)
	view(width, height int) string
	keyHelp() []keyHelp
}

type tabDisplay struct {
	palette       *theme
	width, height int
}

type modal interface {
	update(message tea.Msg) (modal, tea.Cmd)
	view() string
}

// sectionedModal keeps a dialog's header and footer fixed while only its body scrolls.
type sectionedModal interface {
	modalSections(width int) (header, body, footer []string)
}

// modalSelection reports a selected body line and asks the view to follow it once.
type modalSelection interface {
	modalSelectionLine() (line int, follow bool)
}

type modalStack []modal // Top is the last dialog.

type scrollModal struct {
	title      string
	region     viewport.Model
	closeKey   string
	fullScreen bool
}

type sandboxInspectedMessage struct {
	sandbox app.SandboxView
	err     error
}

type agentStartedMessage struct {
	sandboxID string
	agent     string
	view      app.AgentSessionView
	err       error
}

type profilesChangedMessage struct {
	name   string
	status string
	err    error
}

type profileEditorReadyMessage struct {
	name, path string
}

type profileRuleSavedMessage struct {
	dialog *profileRuleModal
	err    error
}

type createFinishedMessage struct {
	wizard *wizard
	id     string
	err    error
}

type sourceFolder struct {
	name  string
	isGit bool
}

type sourceFoldersMessage struct {
	wizard    *wizard
	directory string
	folders   []sourceFolder
	err       error
}

type createValidatedMessage struct {
	wizard   *wizard
	problems map[string]string
	err      error
}

type credentialForm struct {
	name           textinput.Model
	providers      []app.ProviderSpec
	provider       int
	chooseProvider bool
	waiting        bool
}

type credentialStoredMessage struct {
	owner modal
	err   error
}

type credentialRowsMessage struct {
	owner   modal
	rows    []app.Credential
	err     error
	success string
}

type credentialGrantMessage struct {
	err     error
	success string
}

type nestedModalMessage struct {
	parent modal
	child  modal
}

type hitBox struct{ left, top, width, height int }

type viewHits struct {
	context uint64
	tab     int
	tabs    [5]hitBox
	body    hitBox
	cards   []cardHit
	dialog  hitBox
	buttons []buttonHit
}

type cardHit struct {
	id  string
	box hitBox
}

type cardClick struct {
	id string
	at time.Time
}

type buttonHit struct {
	key rune
	box hitBox
}

type renderedModal struct {
	content          string
	offset, overflow int
	page             int
	box              hitBox
	buttons          []buttonHit
}

type dialogResult struct {
	context uint64
	message tea.Msg
}

const staleConfirmationNotice = "Confirmation not shown: the dialog context changed. Retry the action."

type keyHelp struct {
	key         string
	description string
}

type errorMessage struct{ err error }
type statusMessage string
type successMessage string
type tickMessage struct{ generation uint64 }
type sandboxSelectedMessage struct{ id string }

type themeMode string

type theme struct {
	info, warning, danger, inactive, unknown lipgloss.Style
	accent, panel, dangerPanel               lipgloss.Style
}

func moveCursor(key string, index, count int) int {
	last := max(0, count-1)
	switch key {
	case "home":
		return 0
	case "end":
		return last
	case "up", "k":
		return max(0, index-1)
	default:
		return min(last, index+1)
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
