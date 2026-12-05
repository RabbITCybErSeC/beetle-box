package tui

import (
	"errors"
	"image/color"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/app/apptest"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

func TestDashboardThemeFollowsBackgroundAndCanChangeLive(t *testing.T) {
	dashboard := newModel(t.Context(), apptest.NewHarness(t).Services)
	dashboard.Update(tea.ColorProfileMsg{Profile: colorprofile.ANSI256})
	dashboard.activeTab = 3
	diagnostics := dashboard.tabs[3].(*doctorTab)
	diagnostics.checks = []app.DoctorCheck{{Status: "ok", Name: "test check"}}
	dark := dashboard.View().Content
	dashboard.Update(tea.BackgroundColorMsg{Color: color.White})
	light := dashboard.View().Content
	if !strings.Contains(dark, "\x1b[32m● [OK]") || !strings.Contains(light, "\x1b[38;5;22m● [OK]") {
		t.Fatal("the Doctor tab did not follow dark and light palettes")
	}
	dashboard.setTheme(themeNone)
	if plain := dashboard.View().Content; strings.Contains(plain, "\x1b") || !strings.Contains(plain, "● [OK]") {
		t.Fatal("the none palette did not preserve the text badge without color")
	}
}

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
	palette := dashboardTheme
	tests := []struct{ badge, want string }{
		{palette.phaseBadge(domain.PhaseRunning), "● [RUN]"},
		{palette.phaseBadge(domain.PhaseStopped), "■ [STOP]"},
		{palette.phaseBadge(domain.PhasePreparing), "◐ [PREP]"},
		{palette.phaseBadge(domain.PhaseFailed), "✖ [FAIL]"},
		{palette.phaseBadge(domain.PhaseExited), "○ [EXIT]"},
		{palette.phaseBadge(domain.PhaseUnknown), "? [UNKNOWN]"},
		{palette.ruleBadge(app.PolicyRule{Action: "allow"}), "● [ALLOW]"},
		{palette.ruleBadge(app.PolicyRule{Action: "block"}), "✖ [BLOCK]"},
		{palette.changeBadge(app.FileChange{Kind: "added"}), "● [ADD]"},
		{palette.changeBadge(app.FileChange{Kind: "modified"}), "◐ [MOD]"},
		{palette.changeBadge(app.FileChange{Kind: "deleted"}), "✖ [DEL]"},
		{palette.changeBadge(app.FileChange{}), "✖ [UNSUPPORTED]"},
		{palette.changedBadge(3), "◐ [CHANGED 3]"},
		{palette.checkBadge("ok"), "● [OK]"},
		{palette.checkBadge("warn"), "◐ [WARN]"},
		{palette.checkBadge("fail"), "✖ [FAIL]"},
		{palette.eventBadge("info"), "● [INFO]"},
		{palette.eventBadge("warn"), "◐ [WARN]"},
		{palette.eventBadge("error"), "✖ [ERROR]"},
	}
	for _, test := range tests {
		if got := ansi.Strip(test.badge); got != test.want {
			t.Errorf("badge = %q; want %q", got, test.want)
		}
	}
}

func TestBadgeColorProfiles(t *testing.T) {
	const badges = "● [RUN]  ■ [STOP]  ◐ [PREP]  ✖ [FAIL]  ○ [EXIT]  ? [UNKNOWN]"
	palette := dashboardTheme
	styled := strings.Join([]string{
		palette.phaseBadge(domain.PhaseRunning), palette.phaseBadge(domain.PhaseStopped), palette.phaseBadge(domain.PhasePreparing),
		palette.phaseBadge(domain.PhaseFailed), palette.phaseBadge(domain.PhaseExited), palette.phaseBadge(domain.PhaseUnknown),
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
