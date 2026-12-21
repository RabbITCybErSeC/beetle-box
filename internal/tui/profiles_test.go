package tui

import (
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"charm.land/bubbles/v2/cursor"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	teatest "github.com/charmbracelet/x/exp/teatest/v2"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/app/apptest"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

func TestProfilesTabCopiesAndEditsRules(t *testing.T) {
	harness := apptest.NewHarness(t)
	program := startProfilesTest(t, newModel(t.Context(), harness.Services))
	waitForChangesText(t, program, "[5 Profiles]", "offline [BUILTIN] [IN USE 0]", "Revision:")
	program.Send(policyKey('n'))
	waitForText(t, program, "Copy profile")
	program.Type("my-offline")
	program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	waitForText(t, program, "my-offline [USER] [IN USE 0]")

	program.Send(policyKey('a'))
	waitForText(t, program, "Add rule to my-offline")
	program.Send(tea.KeyPressMsg{Code: tea.KeyTab})
	program.Type("*.")
	program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	waitForText(t, program, "rules[0].host")
	if details, err := harness.Services.Config.Profile(t.Context(), "my-offline"); err != nil || len(details.Rules) != 0 {
		t.Fatalf("invalid rule changed profile: %+v, %v", details.Rules, err)
	}
	program.Send(tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl})
	program.Type("example.test")
	program.Send(tea.KeyPressMsg{Code: tea.KeyTab})
	program.Type("443")
	program.Send(tea.KeyPressMsg{Code: tea.KeyTab})
	program.Type("approved host")
	program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	waitForChangesText(t, program, "example.test:443", "approved host")
	program.Send(tea.KeyPressMsg{Code: tea.KeyRight})

	for _, response := range []rune{'n', 'y'} {
		program.Send(policyKey('d'))
		waitForText(t, program, "Remove rule 1")
		program.Send(policyKey(response))
		if response == 'n' {
			waitForText(t, program, "example.test:443")
			details, err := harness.Services.Config.Profile(t.Context(), "my-offline")
			if err != nil || len(details.Rules) != 1 || details.Rules[0].Host != "example.test" ||
				details.Rules[0].Port != 443 || details.Rules[0].Comment != "approved host" {
				t.Fatalf("cancel changed profile or saved the wrong rule: %+v, %v", details.Rules, err)
			}
		}
	}
	waitForText(t, program, "No explicit rules.")
	if details, err := harness.Services.Config.Profile(t.Context(), "my-offline"); err != nil || len(details.Rules) != 0 {
		t.Fatalf("confirmed removal did not save: %+v, %v", details.Rules, err)
	}
}

func TestProfilesLayout(t *testing.T) {
	for _, width := range []int{80, 120} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			harness := apptest.NewHarness(t)
			if err := harness.Services.Config.CopyProfile(t.Context(), "agent-only", "user-agent"); err != nil {
				t.Fatal(err)
			}
			dashboard := newModel(t.Context(), harness.Services)
			dashboard.Update(tea.WindowSizeMsg{Width: width, Height: 20})
			profiles := dashboard.tabs[4].(*profilesTab)
			profiles.name = "user-agent"
			dashboard.Update(dashboard.activateTab(4)())
			content := dashboard.View().Content
			assertDashboardFits(t, content, width, 20)
			teatest.RequireEqualOutput(t, []byte(content+"\n"))
		})
	}
}

func TestProfilesTabRevalidatesAfterInjectedEditor(t *testing.T) {
	harness := apptest.NewHarness(t)
	t.Setenv("EDITOR", "test-editor --test-flag")
	dashboard := newModel(t.Context(), harness.Services)
	if err := harness.Services.Config.CopyProfile(t.Context(), "offline", "user-edit"); err != nil {
		t.Fatal(err)
	}
	profiles := dashboard.tabs[4].(*profilesTab)
	profiles.name = "user-edit"
	profiles.update(profiles.init()()) // Load the profile before the UI starts watching output.
	profiles.execEditor = func(command *exec.Cmd, done tea.ExecCallback) tea.Cmd {
		return func() tea.Msg {
			if len(command.Args) != 3 || command.Args[0] != "test-editor" || command.Args[1] != "--test-flag" ||
				!strings.HasSuffix(command.Args[2], "/profiles/user-edit.yaml") {
				return done(fmt.Errorf("wrong editor command: %v", command.Args))
			}
			return done(os.WriteFile(command.Args[2], []byte("name: user-edit\nrules:\n  - action: allow\n    host: '*.'\n"), 0o600))
		}
	}
	program := startProfilesTest(t, dashboard)
	program.Send(policyKey('e'))
	// The toast is rendered as one cell run, unlike the details header that is patched cell-by-cell.
	waitForText(t, program, "PROFILE_INVALID")
	confirmDashboardQuit(program)
	final := program.FinalModel(t, teatest.WithFinalTimeout(3*time.Second)).(*model)
	if view := final.View().Content; !strings.Contains(view, "user-edit [USER]") ||
		!strings.Contains(view, "[INVALID]") || !strings.Contains(view, "rules[0].host") {
		t.Fatalf("invalid profile did not remain visible:\n%s", view)
	}
}

func TestProfilesEditorCommandHonorsQuotingWithoutShell(t *testing.T) {
	const app = "/Applications/Sublime Text.app/Contents/SharedSupport/bin/subl"
	for _, test := range []struct {
		name, editor string
		want         []string // nil means the editor must not start
	}{
		{"double quoted app path", `"` + app + `" --wait`, []string{app, "--wait"}},
		{"single quoted app path", `'` + app + `' --wait`, []string{app, "--wait"}},
		{"escaped spaces", `/Applications/Sublime\ Text.app/Contents/SharedSupport/bin/subl --wait`, []string{app, "--wait"}},
		{"escapes inside double quotes", `edit "a \"b\" \\ \n"`, []string{"edit", `a "b" \ \n`}},
		{"shell syntax stays literal", `edit $HOME;rm '' `, []string{"edit", "$HOME;rm", ""}},
		{"unterminated quote", `"` + app + ` --wait`, nil},
		{"trailing backslash", `edit \`, nil},
		{"blank", "  ", nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("EDITOR", test.editor)
			var started []string
			profiles := &profilesTab{ctx: t.Context(), execEditor: func(command *exec.Cmd, _ tea.ExecCallback) tea.Cmd {
				started = command.Args
				return nil
			}}
			command := profiles.openEditor(profileEditorReadyMessage{name: "mine", path: "/profiles/mine.yaml"})
			if test.want == nil {
				if started != nil || command == nil || !strings.Contains(string(command().(statusMessage)), "EDITOR") {
					t.Fatalf("started %q instead of explaining EDITOR", started)
				}
				return
			}
			if want := append(test.want, "/profiles/mine.yaml"); !slices.Equal(started, want) {
				t.Fatalf("argv = %q; want %q", started, want)
			}
		})
	}
}

func TestEditedProfileShowsDriftOnSandboxAndProfilesTab(t *testing.T) {
	harness := apptest.NewHarness(t)
	sandbox := createProfileTestSandbox(t, harness)
	profile, err := harness.Services.Config.Profile(t.Context(), sandbox.Profile)
	if err != nil {
		t.Fatal(err)
	}
	if err := harness.Services.Config.AddRule(t.Context(), profile.Name, app.PolicyRule{Action: "allow", Host: "extra.test", Port: 443}, profile.MtimeUnixNano); err != nil {
		t.Fatal(err)
	}
	dashboard := newModel(t.Context(), harness.Services)
	program := teatest.NewTestModel(t, dashboard, teatest.WithInitialTermSize(130, 32),
		teatest.WithProgramOptions(tea.WithColorProfile(colorprofile.ASCII)))
	t.Cleanup(func() { _ = program.Quit() })
	waitForText(t, program, "[DRIFT]")
	program.Send(policyKey('5'))
	waitForText(t, program, "[5 Profiles]")
	program.Send(tea.KeyPressMsg{Code: tea.KeyEnd})
	waitForChangesText(t, program, "[DRIFT]", sandbox.ID)
	confirmDashboardQuit(program)
	final := program.FinalModel(t, teatest.WithFinalTimeout(3*time.Second)).(*model)
	view := final.View().Content
	for _, want := range []string{"[IN USE 1]", "[DRIFT]", sandbox.ID} {
		if !strings.Contains(view, want) {
			t.Fatalf("profiles view missing %q:\n%s", want, view)
		}
	}
}

func TestNetworkProposesExactAllowWithoutChangingPinnedRevision(t *testing.T) {
	for _, builtIn := range []bool{false, true} {
		t.Run(fmt.Sprintf("builtin=%t", builtIn), func(t *testing.T) {
			harness := apptest.NewHarness(t)
			var id, source, target string
			if builtIn {
				id, source, target = createPolicySandbox(t, harness), "agent-only", "agent-copy"
			} else {
				sandbox := createProfileTestSandbox(t, harness)
				id, source, target = sandbox.ID, sandbox.Profile, sandbox.Profile
			}
			before, err := harness.Services.Policy.InspectEffective(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			if err := harness.Events.Append(t.Context(), app.ActivityEvent{
				ID: "proxy-custom-port", SandboxID: id, Timestamp: policyEventTime(0), Kind: "egress_denied", Source: "proxy",
				Fields: map[string]any{"host": "pypi.org", "port": 8443, "reason": "no_matching_allow"},
			}); err != nil {
				t.Fatal(err)
			}
			program := startPolicyTest(t, harness, id)
			waitForText(t, program, "pypi.org")
			program.Send(policyKey('a'))
			waitForText(t, program, "Propose allow pypi.org:8443")
			if builtIn {
				program.Type(target)
			}
			program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
			waitForText(t, program, "+ [WIDENS] allow pypi.org:8443")
			if builtIn {
				if _, err := harness.Services.Config.Profile(t.Context(), target); err == nil {
					t.Fatal("copy existed before confirming the diff")
				}
			}
			program.Send(policyKey('y'))
			waitForText(t, program, "keeps its old revision")
			profile, err := harness.Services.Config.Profile(t.Context(), target)
			if err != nil || !slices.ContainsFunc(profile.Rules, func(rule app.PolicyRule) bool {
				return rule.Action == "allow" && rule.Host == "pypi.org" && rule.Port == 8443
			}) {
				t.Fatalf("wrong profile rule: %+v, %v", profile.Rules, err)
			}
			if builtIn {
				original, err := harness.Services.Config.Profile(t.Context(), source)
				if err != nil || !slices.Equal(original.Rules, before.Rules) {
					t.Fatalf("built-in was modified: %+v, %v", original.Rules, err)
				}
			}
			pinned, err := harness.Services.Policy.InspectEffective(t.Context(), id)
			if err != nil || pinned.Revision != before.Revision || !slices.Equal(pinned.Rules, before.Rules) {
				t.Fatalf("running policy was modified: %+v, %v", pinned, err)
			}
		})
	}
}

func TestSandboxDriftRequiresExplicitResumeApproval(t *testing.T) {
	for _, approve := range []bool{false, true} {
		t.Run(fmt.Sprintf("approve=%t", approve), func(t *testing.T) {
			harness := apptest.NewHarness(t)
			sandbox := createProfileTestSandbox(t, harness)
			if _, err := harness.Services.Sandbox.Stop(t.Context(), sandbox.ID); err != nil {
				t.Fatal(err)
			}
			profile, err := harness.Services.Config.Profile(t.Context(), sandbox.Profile)
			if err != nil {
				t.Fatal(err)
			}
			if err := harness.Services.Config.AddRule(t.Context(), profile.Name, app.PolicyRule{Action: "allow", Host: "extra.test", Port: 443}, profile.MtimeUnixNano); err != nil {
				t.Fatal(err)
			}
			program := teatest.NewTestModel(t, newModel(t.Context(), harness.Services), teatest.WithInitialTermSize(130, 32),
				teatest.WithProgramOptions(tea.WithColorProfile(colorprofile.ASCII)))
			t.Cleanup(func() { _ = program.Quit() })
			waitForText(t, program, "[DRIFT]")
			program.Send(policyKey('s'))
			waitForChangesText(t, program, "Approve profile revision", "[WIDENS] allow extra.test:443")
			if approve {
				program.Send(policyKey('y'))
				waitForText(t, program, "Resumed sandbox")
			} else {
				program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
				waitForText(t, program, "Sandbox details")
			}
			confirmDashboardQuit(program)
			program.WaitFinished(t, teatest.WithFinalTimeout(3*time.Second))
			current, err := harness.Services.Sandbox.Inspect(t.Context(), sandbox.ID)
			if err != nil || (current.Phase == domain.PhaseRunning) != approve || (current.Revision != sandbox.Revision) != approve {
				t.Fatalf("wrong state after consent: %+v, %v", current, err)
			}
		})
	}
}

func TestProfilesTabTogglesRuleDisabledState(t *testing.T) {
	harness := apptest.NewHarness(t)
	if err := harness.Services.Config.CopyProfile(t.Context(), "agent-only", "my-agent"); err != nil {
		t.Fatal(err)
	}
	program := startProfilesTest(t, newModel(t.Context(), harness.Services))
	waitForChangesText(t, program, "Profiles", "my-agent [USER]")
	program.Send(tea.KeyPressMsg{Code: tea.KeyEnd})
	waitForText(t, program, "api.anthropic.com:443")
	program.Send(tea.KeyPressMsg{Code: tea.KeyRight})

	program.Send(policyKey('t'))
	waitForChangesText(t, program, "Disabled api.anthropic.com", "[ALLOW · DISABLED]")

	profile, err := harness.Services.Config.Profile(t.Context(), "my-agent")
	if err != nil || !profile.Rules[0].Disabled {
		t.Fatalf("after disable: profile=%+v err=%v", profile, err)
	}

	program.Send(tea.KeyPressMsg{Code: tea.KeySpace})
	waitForChangesText(t, program, "Enabled api.anthropic.com", "● [ALLOW]")

	profile, err = harness.Services.Config.Profile(t.Context(), "my-agent")
	if err != nil || profile.Rules[0].Disabled {
		t.Fatalf("after re-enable: profile=%+v err=%v", profile, err)
	}
}

func TestProfilesViewMarksFocusedPane(t *testing.T) {
	harness := apptest.NewHarness(t)
	profiles := newProfilesTab(t.Context(), harness.Services.Config, harness.Services.Sandbox).(*profilesTab)
	profiles.name = "agent-only"
	profiles.update(profiles.init()())
	view := profiles.view(100, 30)
	if !strings.Contains(view, "Profiles [ACTIVE]") || strings.Contains(view, "Rules [ACTIVE]") {
		t.Fatalf("profiles list was not marked active:\n%s", view)
	}
	profiles.update(tea.KeyPressMsg{Code: tea.KeyRight})
	view = profiles.view(100, 30)
	if strings.Contains(view, "Profiles [ACTIVE]") || !strings.Contains(view, "Rules [ACTIVE]") {
		t.Fatalf("rules pane was not marked active:\n%s", view)
	}
}

func TestProfilesRuleKeysRequireRulesFocus(t *testing.T) {
	harness := apptest.NewHarness(t)
	if err := harness.Services.Config.CopyProfile(t.Context(), "agent-only", "user-agent"); err != nil {
		t.Fatal(err)
	}
	profiles := newProfilesTab(t.Context(), harness.Services.Config, harness.Services.Sandbox).(*profilesTab)
	profiles.name = "user-agent"
	profiles.update(profiles.init()())
	for _, key := range []tea.KeyPressMsg{
		policyKey('t'), {Code: tea.KeySpace, Text: " "}, policyKey('d'),
	} {
		_, command := profiles.update(key)
		if command == nil {
			t.Fatalf("%q acted without rules focus", key.String())
		}
		notice, ok := command().(statusMessage)
		if !ok || !strings.Contains(string(notice), "Press → to focus rules first.") {
			t.Fatalf("%q guard = %#v; want the focus hint", key.String(), command())
		}
	}
}

func TestProfileRuleModalClearsProblemWhenEditing(t *testing.T) {
	dialog := newProfileRuleModal(app.ProfileDetails{Name: "mine"}, func(app.PolicyRule) error { return nil })
	dialog.inputs[2].SetValue("not-a-port")
	dialog.update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if dialog.problem == "" {
		t.Fatal("invalid port did not set a problem")
	}
	dialog.update(policyKey('x'))
	if dialog.problem != "" {
		t.Fatalf("editing an input kept the stale problem %q", dialog.problem)
	}

	dialog.inputs[2].SetValue("still-not-a-port")
	dialog.update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if dialog.problem == "" {
		t.Fatal("invalid port did not set a problem again")
	}
	dialog.update(tea.KeyPressMsg{Code: tea.KeyTab})
	if dialog.problem != "" {
		t.Fatalf("switching fields kept the stale problem %q", dialog.problem)
	}
}

func TestProfileRuleModalProblemSurvivesNonKeyMessages(t *testing.T) {
	dialog := newProfileRuleModal(app.ProfileDetails{Name: "mine"}, func(app.PolicyRule) error { return nil })
	dialog.inputs[2].SetValue("not-a-port")
	dialog.update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if dialog.problem == "" {
		t.Fatal("invalid port did not set a problem")
	}
	for _, message := range []tea.Msg{cursor.BlinkMsg{}, tea.KeyReleaseMsg{Code: 'x', Text: "x"}} {
		dialog.update(message)
		if dialog.problem == "" {
			t.Fatalf("%T cleared the validation problem", message)
		}
	}
	dialog.update(policyKey('x'))
	if dialog.problem != "" {
		t.Fatalf("editing an input kept the stale problem %q", dialog.problem)
	}
}

func TestProfilesCopyRequiresValidProfile(t *testing.T) {
	profiles := newProfilesTab(t.Context(), nil, nil).(*profilesTab)
	profiles.name = "broken"
	profiles.loaded.details = app.ProfileDetails{
		ProfileSummary: app.ProfileSummary{Name: "broken", Problem: "rules[0].host: invalid"},
	}
	_, command := profiles.update(policyKey('n'))
	if command == nil {
		t.Fatal("copying an invalid profile produced no guidance")
	}
	notice, ok := command().(statusMessage)
	if !ok || !strings.Contains(string(notice), "Fix the invalid profile in the editor first.") {
		t.Fatalf("copy guard = %#v; want the invalid-profile hint", command())
	}
}

func startProfilesTest(t *testing.T, dashboard *model) *teatest.TestModel {
	t.Helper()
	program := teatest.NewTestModel(t, dashboard, teatest.WithInitialTermSize(130, 32),
		teatest.WithProgramOptions(tea.WithColorProfile(colorprofile.ASCII)))
	t.Cleanup(func() { _ = program.Quit() })
	program.Send(policyKey('5'))
	return program
}

func createProfileTestSandbox(t *testing.T, harness *apptest.Harness) app.SandboxView {
	t.Helper()
	const name = "user-agent"
	if err := harness.Services.Config.CopyProfile(t.Context(), "agent-only", name); err != nil {
		t.Fatal(err)
	}
	repo, _ := apptest.InitGitRepo(t, map[string]string{"README": "profile test\n"})
	result, err := harness.Services.Sandbox.Create(t.Context(), app.CreateSandboxRequest{
		Name: "profile-test", RepoPath: repo, Profile: name,
	})
	if err != nil {
		t.Fatal(err)
	}
	return result.Sandbox
}
