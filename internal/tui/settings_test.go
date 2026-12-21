package tui

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	teatest "github.com/charmbracelet/x/exp/teatest/v2"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/app/apptest"
)

func TestSettingsExternalShellUsesExactArgv(t *testing.T) {
	harness := apptest.NewHarness(t)
	sandbox := createDashboardSandbox(t, harness, "external-shell")
	if err := harness.Services.Config.SetSetting(t.Context(), "tui.externalTerminal", `["/bin/echo","-e","$(literal)","two words"]`); err != nil {
		t.Fatal(err)
	}
	if err := harness.Services.Config.SetSetting(t.Context(), "tui.launchMode", "external"); err != nil {
		t.Fatal(err)
	}
	dashboard := newModel(t.Context(), harness.Services)
	sandboxes := dashboard.tabs[0].(*sandboxesTab)
	sandboxes.visible = []app.SandboxView{sandbox}
	beetle, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"/bin/echo", "-e", "$(literal)", "two words", beetle, "shell", sandbox.ID}
	for _, input := range []tea.KeyPressMsg{{Code: 'x', Text: "x"}, {Code: tea.KeyEnter}} {
		var got []string
		sandboxes.startTerminal = func(path string, args ...string) error {
			got = append([]string{path}, args...)
			return nil
		}
		settingsKeys(dashboard)(input)
		if !slices.Equal(got, want) {
			t.Fatalf("launch using %s got %q; want %q", input.String(), got, want)
		}
	}
}

func TestSettingsExternalShellRefusesBadTerminalOrSandbox(t *testing.T) {
	harness := apptest.NewHarness(t)
	sandbox := createDashboardSandbox(t, harness, "launch-refused")
	for _, test := range []struct {
		name, template, id, want string
	}{
		{"empty template", "[]", sandbox.ID, "set tui.externalTerminal first"},
		{"missing executable", `["/nonexistent/beetle-test-terminal","-e"]`, sandbox.ID, "EXTERNAL_TERMINAL_NOT_FOUND"},
		{"invalid sandbox", `["/bin/echo"]`, "--help", "INVALID_SANDBOX_ID"},
	} {
		t.Run(test.name, func(t *testing.T) {
			dashboard := newModel(t.Context(), harness.Services)
			dashboard.applySettings([]app.SettingEntry{
				{Key: "tui.launchMode", Value: "external"}, {Key: "tui.externalTerminal", Value: test.template},
			})
			sandboxes := dashboard.tabs[0].(*sandboxesTab)
			sandboxes.visible = []app.SandboxView{sandbox}
			sandboxes.visible[0].ID = test.id
			sandboxes.startTerminal = func(string, ...string) error {
				t.Fatal("terminal started for an invalid launch request")
				return nil
			}
			settingsKeys(dashboard)(tea.KeyPressMsg{Code: 'x', Text: "x"})
			if got := latestNotification(dashboard); !strings.Contains(got, test.want) {
				t.Fatalf("notification = %q; want %q", got, test.want)
			}
		})
	}
}

func TestSettingsOverlayShowsSectionsAndEditsTheme(t *testing.T) {
	harness := apptest.NewHarness(t)
	dashboard := newModel(t.Context(), harness.Services)
	program := teatest.NewTestModel(t, dashboard, teatest.WithInitialTermSize(110, 64),
		teatest.WithProgramOptions(tea.WithColorProfile(colorprofile.ANSI256)))
	t.Cleanup(func() { _ = program.Quit() })

	waitForText(t, program, "ctrl+s settings")
	program.Send(tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl})
	waitForText(t, program, "General")
	program.Send(tea.KeyPressMsg{Code: tea.KeyDown})
	program.Send(tea.KeyPressMsg{Code: tea.KeyDown})
	program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	waitForText(t, program, "light")
	program.Send(tea.KeyPressMsg{Code: tea.KeyDown})
	program.Send(tea.KeyPressMsg{Code: tea.KeyDown})
	program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	waitForText(t, program, "Saved to settings.yaml")
	if err := program.Quit(); err != nil {
		t.Fatal(err)
	}
	final := program.FinalModel(t, teatest.WithFinalTimeout(3*time.Second)).(*model)
	if final.themePreference != themeLight || final.palette.accent.GetForeground() != newTheme(themeLight).accent.GetForeground() {
		t.Fatal("theme did not change live")
	}
	content := final.View().Content
	for _, text := range []string{"General", "Appearance", "Terminal", "Paths", "[DEFAULT]", "[FILE]", "new sandboxes", "restart", "Terminal color theme"} {
		if !strings.Contains(content, text) {
			t.Errorf("overlay missing %q", text)
		}
	}
}

func TestSettingsValidatesTextAndResetsRefreshInterval(t *testing.T) {
	harness := apptest.NewHarness(t)
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 60, Height: 16})
	press := settingsKeys(dashboard)
	press(tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl})
	for range 6 {
		press(tea.KeyPressMsg{Code: tea.KeyDown})
		dashboard.View()
	}
	if content := dashboard.View().Content; !strings.Contains(content, "> tui.refreshSeconds") {
		t.Fatal("the selected row did not scroll into view")
	}
	press(tea.KeyPressMsg{Code: tea.KeyEnter})
	press(tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl})
	dashboard.Update(tea.PasteMsg{Content: "0"})
	press(tea.KeyPressMsg{Code: tea.KeyEnter})
	if content := dashboard.View().Content; !strings.Contains(content, "1–60") {
		t.Fatalf("validation did not stay visible in editor:\n%s", content)
	}
	if _, err := os.Stat(filepath.Join(harness.BaseDir, "config", "settings.yaml")); !os.IsNotExist(err) {
		t.Fatalf("invalid value wrote settings: %v", err)
	}
	press(tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl})
	dashboard.Update(tea.PasteMsg{Content: "1"})
	press(tea.KeyPressMsg{Code: tea.KeyEnter})
	started := time.Now()
	dashboard.refreshTick()()
	if elapsed := time.Since(started); elapsed < time.Second || elapsed >= 1900*time.Millisecond {
		t.Fatalf("refresh tick took %v; want one second", elapsed)
	}
	press(tea.KeyPressMsg{Code: 'u', Text: "u"})
	content := dashboard.View().Content
	if !strings.Contains(content, "[DEFAULT]") || dashboard.refreshInterval != 2*time.Second {
		t.Fatal("reset did not restore the default refresh")
	}
}

func TestSettingsConflictOffersReloadAndDoesNotOverwrite(t *testing.T) {
	harness := apptest.NewHarness(t)
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 110, Height: 64})
	press := settingsKeys(dashboard)
	press(tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl})
	press(tea.KeyPressMsg{Code: tea.KeyDown})
	press(tea.KeyPressMsg{Code: tea.KeyEnter})
	if err := harness.Services.Config.SetSetting(t.Context(), "defaults.image", "local/external:1"); err != nil {
		t.Fatal(err)
	}
	press(tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl})
	dashboard.Update(tea.PasteMsg{Content: "local/overlay:1"})
	press(tea.KeyPressMsg{Code: tea.KeyEnter})
	if content := dashboard.View().Content; !strings.Contains(content, "CONFIG_CONFLICT") || !strings.Contains(content, "Reload") {
		t.Fatalf("missing conflict reload offer:\n%s", content)
	}
	document, err := os.ReadFile(filepath.Join(harness.BaseDir, "config", "settings.yaml"))
	if err != nil || !strings.Contains(string(document), "local/external:1") {
		t.Fatal("save overwrote the external edit")
	}
	press(tea.KeyPressMsg{Code: 'y', Text: "y"})
	if content := dashboard.View().Content; !strings.Contains(content, "local/external:1") {
		t.Fatalf("reload did not show external changes:\n%s", content)
	}
}

func TestSettingsLocksNoColor(t *testing.T) {
	harness := apptest.NewHarness(t)
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 110, Height: 64})
	rows := []app.SettingEntry{
		{Key: "tui.theme", Value: "none", Source: "env"},
		{Key: "NO_COLOR", Value: "true", Source: "env"},
	}
	dashboard.openModal(&settingsModal{rows: rows, palette: &dashboard.palette})
	press := settingsKeys(dashboard)
	for _, name := range []string{"tui.theme = none", "NO_COLOR = true"} {
		press(tea.KeyPressMsg{Code: tea.KeyEnter})
		press(tea.KeyPressMsg{Code: 'u', Text: "u"})
		content := dashboard.View().Content
		if !strings.Contains(content, name+"  [ENV]") || strings.Contains(content, "Edit ") {
			t.Fatalf("environment row was editable or unlabeled:\n%s", content)
		}
		press(tea.KeyPressMsg{Code: tea.KeyDown})
	}
}

func TestSettingsEditorEscapesTerminalSequencesInValue(t *testing.T) {
	harness := apptest.NewHarness(t)
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 110, Height: 64})
	const hostile = "img\x1b[31m\x1b]0;changed-title\a\u202egpj.exe"
	dashboard.openModal(&settingsModal{
		rows:    []app.SettingEntry{{Key: "defaults.image", Value: hostile, Editable: true}},
		palette: &dashboard.palette,
	})
	settingsKeys(dashboard)(tea.KeyPressMsg{Code: tea.KeyEnter})
	editor := dashboard.topModal().view()
	if strings.ContainsAny(editor, "\a\u202e") || strings.Contains(editor, "\x1b[31m") || strings.Contains(editor, "\x1b]0;") {
		t.Fatalf("editor passed terminal sequences through: %q", editor)
	}
	if !strings.Contains(editor, `\u202e`) {
		t.Fatalf("editor hid the unprintable rune instead of showing it: %q", editor)
	}
}

func TestSettingsSelectionSurvivesShrunkAndEmptyReloads(t *testing.T) {
	harness := apptest.NewHarness(t)
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 110, Height: 64})
	dialog := &settingsModal{palette: &dashboard.palette}
	dialog.setSnapshot(app.SettingsSnapshot{Rows: []app.SettingEntry{
		{Key: "defaults.image"}, {Key: "defaults.profile"}, {Key: "tui.theme"},
	}})
	dashboard.openModal(dialog)
	press := settingsKeys(dashboard)
	press(tea.KeyPressMsg{Code: tea.KeyDown})
	press(tea.KeyPressMsg{Code: tea.KeyDown})
	for _, rows := range [][]app.SettingEntry{{{Key: "defaults.image", Editable: true}}, nil} {
		dialog.setSnapshot(app.SettingsSnapshot{Rows: rows})
		dashboard.View()
		for _, key := range []rune{tea.KeyDown, tea.KeyUp, tea.KeyDown} {
			press(tea.KeyPressMsg{Code: key})
		}
		press(tea.KeyPressMsg{Code: tea.KeyEnter})
		dashboard.View()
		press(tea.KeyPressMsg{Code: tea.KeyEscape})
		if dialog.selected != 0 {
			t.Fatalf("selection = %d with %d rows; want 0", dialog.selected, len(rows))
		}
	}
}

func settingsKeys(dashboard *model) func(tea.KeyPressMsg) {
	return func(input tea.KeyPressMsg) {
		_, command := dashboard.Update(input)
		if command != nil {
			dashboard.Update(command())
		}
	}
}
