package tui

import (
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/app/apptest"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

type badgeTestTab struct {
	stubTab
	badges string
}

func (testTab badgeTestTab) view(int, int) string { return testTab.badges }
func (testTab badgeTestTab) update(tea.Msg) (tab, tea.Cmd) {
	return testTab, nil
}

func TestSafeText(t *testing.T) {
	for _, test := range []struct {
		name  string
		input string
		want  string
	}{
		{name: "empty"},
		{name: "printable", input: `café "箱" \ path`, want: `café "箱" \ path`},
		{name: "terminal escape", input: "name\x1b[31m", want: `name\x1b[31m`},
		{name: "line controls", input: "one\n\ttwo\r", want: `one\n\ttwo\r`},
		{name: "unicode controls", input: "name\u009b\u202e", want: `name\u009b\u202e`},
		{name: "malformed UTF-8", input: "name\x9b", want: "name\ufffd"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := safeText(test.input); got != test.want {
				t.Errorf("safeText(%q) = %q; want %q", test.input, got, test.want)
			}
		})
	}
}

func TestBadgeIconsAndLabels(t *testing.T) {
	tests := []struct{ badge, want string }{
		{phaseBadge(domain.PhaseRunning), "● [RUN]"},
		{phaseBadge(domain.PhaseStopped), "■ [STOP]"},
		{phaseBadge(domain.PhasePreparing), "◐ [PREP]"},
		{phaseBadge(domain.PhaseFailed), "✖ [FAIL]"},
		{phaseBadge(domain.PhaseExited), "○ [EXIT]"},
		{phaseBadge(domain.PhaseUnknown), "? [UNKNOWN]"},
		{ruleBadge(app.PolicyRule{Action: "allow"}), "● [ALLOW]"},
		{ruleBadge(app.PolicyRule{Action: "block"}), "✖ [BLOCK]"},
		{changeBadge(app.FileChange{Kind: "added"}), "● [ADD]"},
		{changeBadge(app.FileChange{Kind: "modified"}), "◐ [MOD]"},
		{changeBadge(app.FileChange{Kind: "deleted"}), "✖ [DEL]"},
		{changeBadge(app.FileChange{}), "✖ [UNSUPPORTED]"},
		{changedBadge(3), "◐ [CHANGED 3]"},
		{checkBadge("ok"), "● [OK]"},
		{checkBadge("warn"), "◐ [WARN]"},
		{checkBadge("fail"), "✖ [FAIL]"},
		{eventBadge("info"), "● [INFO]"},
		{eventBadge("warn"), "◐ [WARN]"},
		{eventBadge("error"), "✖ [ERROR]"},
	}
	for _, test := range tests {
		if got := ansi.Strip(test.badge); got != test.want {
			t.Errorf("badge = %q; want %q", got, test.want)
		}
	}
}

func TestBadgeColorProfiles(t *testing.T) {
	const badges = "● [RUN]  ■ [STOP]  ◐ [PREP]  ✖ [FAIL]  ○ [EXIT]  ? [UNKNOWN]"
	styled := strings.Join([]string{
		phaseBadge(domain.PhaseRunning), phaseBadge(domain.PhaseStopped), phaseBadge(domain.PhasePreparing),
		phaseBadge(domain.PhaseFailed), phaseBadge(domain.PhaseExited), phaseBadge(domain.PhaseUnknown),
	}, "  ")
	harness := apptest.NewHarness(t)
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.tabs[0] = badgeTestTab{stubTab: stubTab{label: "Sandboxes"}, badges: styled}
	dashboard.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	dashboard.Update(tea.ColorProfileMsg{Profile: colorprofile.ANSI})
	dashboard.Update(statusMessage("Informational notice"))
	output := dashboard.View().Content
	for _, badge := range []string{"\x1b[32m● [RUN]", "\x1b[90m■ [STOP]", "\x1b[33m◐ [PREP]",
		"\x1b[31m✖ [FAIL]", "\x1b[90m○ [EXIT]", "\x1b[35m? [UNKNOWN]"} {
		if !strings.Contains(output, badge) {
			t.Errorf("ANSI output missing %q", badge)
		}
	}
	if !strings.Contains(output, "\x1b[36m[1 Sandboxes]") || !strings.Contains(output, "\x1b[36mInformational notice") {
		t.Error("active tab or informational status did not use its theme color")
	}
	dashboard.Update(errorMessage{err: errors.New("unavailable")})
	if !strings.Contains(dashboard.View().Content, "\x1b[31m✖ [ERROR] unavailable") {
		t.Error("error status did not use its severity color")
	}
	for _, test := range []struct {
		name    string
		profile colorprofile.Profile
	}{
		{"ASCII", colorprofile.ASCII},
		{"NO_COLOR", colorprofile.Env([]string{"TERM=xterm-256color", "NO_COLOR=1"})},
	} {
		t.Run(test.name, func(t *testing.T) {
			dashboard.Update(tea.ColorProfileMsg{Profile: test.profile})
			if got := dashboard.View().Content; strings.Contains(got, "\x1b") || !strings.Contains(got, badges) {
				t.Errorf("plain output should include %q with no escapes: %q", badges, got)
			}
		})
	}
}
