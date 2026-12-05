package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	teatest "github.com/charmbracelet/x/exp/teatest/v2"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/app/apptest"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

func TestPolicyRefreshWaitsForBothResponses(t *testing.T) {
	harness := apptest.NewHarness(t)
	network := newPolicyTab(t.Context(), harness.Services.Policy, harness.Services.Sandbox).(*policyTab)
	network.sandboxID = "missing-sandbox"
	initial := network.init()
	if initial == nil {
		t.Fatal("initial refresh did not start")
	}
	request := network.request
	_, tick := network.update(tickMessage{})
	if tick != nil {
		t.Fatal("tick started another request while the first was pending")
	}
	network.update(effectivePolicyMessage{request: request, effective: app.EffectivePolicy{Profile: "offline"}})
	if network.effective == nil || network.effective.Profile != "offline" {
		t.Fatal("slow effective policy was dropped")
	}
	if network.init() != nil {
		t.Fatal("manual refresh started while activity was pending")
	}
	// A real activity error must release the request too.
	activity := initial().(tea.BatchMsg)[1]
	network.update(activity())
	if network.init() == nil {
		t.Fatal("refresh did not resume after the activity error")
	}
}

func TestPolicyTabAsksForSelection(t *testing.T) {
	harness := apptest.NewHarness(t)
	program := startPolicyTest(t, harness, "")
	waitForText(t, program, "Select a sandbox on the Sandboxes tab")
}

func TestPolicyTabShowsEffectivePolicyAndRedactedActivity(t *testing.T) {
	harness := apptest.NewHarness(t)
	id := createPolicySandbox(t, harness)
	if err := harness.Services.Policy.Narrow(t.Context(), id, []string{"blocked.example"}); err != nil {
		t.Fatal(err)
	}
	effective, err := harness.Services.Policy.InspectEffective(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}

	const secret = "test-credential-never-show"
	timestamp := time.Date(2026, 12, 4, 9, 15, 20, 0, time.UTC)
	program := startPolicyTest(t, harness, id)
	waitForText(t, program, "[BLOCK] blocked.example")
	if err := harness.Events.Append(t.Context(), app.ActivityEvent{
		ID: "test-denial", SandboxID: id, Timestamp: timestamp,
		Level: "warn", Kind: "policy.denied", Message: "Egress denied",
		Fields: map[string]any{"credential": domain.NewSecret(secret)},
	}); err != nil {
		t.Fatal(err)
	}
	program.Send(tickMessage{})
	const denialLine = "09:15:20 ◐ [WARN] policy.denied: Egress denied"
	waitForText(t, program, denialLine)

	confirmDashboardQuit(program)
	final := program.FinalModel(t, teatest.WithFinalTimeout(3*time.Second)).(*model)
	view := final.View().Content
	expected := []string{
		"Profile: " + effective.Profile,
		"Revision: " + string(effective.Revision),
		fmt.Sprintf("Rate limit: %d/min", effective.RateLimitPerMin),
		fmt.Sprintf("Proxy: running (PID %d)", effective.ProxyStatus.PID),
		"[INFO] policy.narrowed: narrowed egress policy with 1 blocked host(s)",
		denialLine,
	}
	for _, rule := range effective.Rules {
		line := fmt.Sprintf("[%s] %s", strings.ToUpper(string(rule.Action)), rule.Host)
		if rule.Port == 0 {
			line += " (any port)"
		} else {
			line += fmt.Sprintf(":%d", rule.Port)
		}
		expected = append(expected, line)
	}
	for _, text := range expected {
		if !strings.Contains(view, text) {
			t.Errorf("missing %q in %q", text, view)
		}
	}
	if strings.Contains(view, secret) || strings.Contains(view, "credential") || final.topModal() != nil {
		t.Fatal("denial exposed event fields or opened a modal")
	}
}

func TestPolicyTabFiltersActivity(t *testing.T) {
	tests := []struct {
		name        string
		query       string
		clear       bool
		cancelEdit  bool
		wantMatches bool
		wantOther   bool
	}{
		{name: "kind or message ignoring case", query: "sToPpEd", wantMatches: true},
		{name: "escape restores all events", query: "sToPpEd", clear: true, wantMatches: true, wantOther: true},
		{name: "ctrl+d preserves the applied filter", query: "sToPpEd", cancelEdit: true, wantMatches: true},
		{name: "no matches with a global shortcut in the query", query: "q12"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			harness := apptest.NewHarness(t)
			id := createPolicySandbox(t, harness)
			events := []app.ActivityEvent{
				{ID: "filter-kind", Kind: "sandbox.stopped", Message: "Lifecycle update"},
				{ID: "filter-message", Kind: "runtime.notice", Message: "Guest STOPPED cleanly"},
				{ID: "filter-other", Kind: "sandbox.started", Message: "Guest started cleanly"},
			}
			for index, event := range events {
				event.SandboxID = id
				event.Level = "info"
				event.Timestamp = time.Now().Add(time.Duration(index) * time.Second)
				if err := harness.Events.Append(t.Context(), event); err != nil {
					t.Fatal(err)
				}
			}
			program := startPolicyTest(t, harness, id)
			waitForChangesText(t, program, "Effective rules:", "sandbox.started: Guest started cleanly")

			program.Type("/")
			waitForText(t, program, "Filter activity by kind or message")
			program.Type(test.query)
			program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
			if test.clear {
				program.Send(tea.KeyPressMsg{Code: tea.KeyEscape})
			}
			if test.cancelEdit {
				// Reopening within one frame redraws nothing, so wait for the applied filter first.
				waitForText(t, program, "filter: "+test.query)
				program.Type("/")
				waitForText(t, program, "Filter activity by kind or message")
				program.Send(tea.PasteMsg{Content: "different query"})
				program.Send(tea.KeyPressMsg{Code: 'd', Mod: tea.ModCtrl})
			}
			confirmDashboardQuit(program)
			final := program.FinalModel(t, teatest.WithFinalTimeout(3*time.Second)).(*model)
			view := final.View().Content
			for _, expected := range []struct {
				text    string
				visible bool
			}{
				{"/ filter activity", true},
				{"Effective rules:", true},
				{"Recent activity (UTC):", true},
				{"filter: " + test.query, !test.clear},
				{"sandbox.stopped: Lifecycle update", test.wantMatches},
				{"runtime.notice: Guest STOPPED cleanly", test.wantMatches},
				{"sandbox.started: Guest started cleanly", test.wantOther},
				{"No matching activity.", !test.wantMatches},
			} {
				if strings.Contains(view, expected.text) != expected.visible {
					t.Errorf("visibility of %q: want %t in\n%s", expected.text, expected.visible, view)
				}
			}
		})
	}
}

func TestPolicyTabReportsUnknownSelection(t *testing.T) {
	harness := apptest.NewHarness(t)
	program := startPolicyTest(t, harness, "missing-sandbox")
	waitForText(t, program, "[ERROR SANDBOX_NOT_FOUND]")
}

func TestPolicyTabBlocksOnlyAfterExplicitConfirmation(t *testing.T) {
	tests := []struct {
		name        string
		host        string
		response    tea.KeyPressMsg
		shouldBlock bool
	}{
		{name: "confirm", host: "  example.com  ", response: tea.KeyPressMsg{Code: 'y', Text: "y"}, shouldBlock: true},
		{name: "cancel", host: "example.com", response: tea.KeyPressMsg{Code: 'n', Text: "n"}},
		{name: "escape", host: "example.com", response: tea.KeyPressMsg{Code: tea.KeyEscape}},
		{name: "default cancels", host: "example.com", response: tea.KeyPressMsg{Code: tea.KeyEnter}},
		{name: "blank host", host: "   ", response: tea.KeyPressMsg{Code: tea.KeyEscape}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			harness := apptest.NewHarness(t)
			id := createPolicySandbox(t, harness)
			before, err := harness.Services.Policy.InspectEffective(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			program := startPolicyTest(t, harness, id)
			waitForText(t, program, "Effective rules:")
			program.Send(tea.KeyPressMsg{Code: 'a', Text: "a"})
			program.Send(tea.KeyPressMsg{Code: 'b', Text: "b"})
			waitForText(t, program, "Host to block")
			program.Send(tea.PasteMsg{Content: test.host})
			program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})

			if strings.TrimSpace(test.host) == "" {
				waitForText(t, program, "Enter a nonblank path")
			} else {
				waitForText(t, program, fmt.Sprintf("Block host %q for sandbox %s?", "example.com", id))
			}
			pending, err := harness.Services.Policy.InspectEffective(t.Context(), id)
			if err != nil || !slices.Equal(pending.Rules, before.Rules) {
				t.Fatalf("rules changed before confirmation: %+v, %v", pending.Rules, err)
			}

			program.Send(test.response)
			visible := "Effective rules:"
			wantRules := before.Rules
			if test.shouldBlock {
				visible = "[BLOCK] example.com (any port)"
				wantRules = append(slices.Clone(wantRules), app.PolicyRule{
					Action: "block", Host: "example.com", Comment: "narrowed at runtime",
				})
			}
			waitForText(t, program, visible)
			confirmDashboardQuit(program)
			program.WaitFinished(t, teatest.WithFinalTimeout(3*time.Second))

			after, err := harness.Services.Policy.InspectEffective(t.Context(), id)
			if err != nil || !slices.Equal(after.Rules, wantRules) {
				t.Fatalf("effective rules = %+v, %v; want %+v", after.Rules, err, wantRules)
			}
		})
	}
}

func TestPolicyTabReportsFailedNarrowing(t *testing.T) {
	harness := apptest.NewHarness(t)
	id := createPolicySandbox(t, harness)
	program := startPolicyTest(t, harness, id)
	waitForText(t, program, "Effective rules:")
	program.Send(tea.KeyPressMsg{Code: 'b', Text: "b"})
	waitForText(t, program, "Host to block")
	program.Send(tea.PasteMsg{Content: "example.com"})
	program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	waitForText(t, program, fmt.Sprintf("Block host %q for sandbox %s?", "example.com", id))
	if err := harness.State.Delete(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	program.Send(tea.KeyPressMsg{Code: 'y', Text: "y"})
	waitForText(t, program, "[ERROR SANDBOX_NOT_FOUND]")
}

func createPolicySandbox(t *testing.T, harness *apptest.Harness) string {
	t.Helper()
	repo, _ := apptest.InitGitRepo(t, map[string]string{"README": "policy test\n"})
	result, err := harness.Services.Sandbox.Create(t.Context(), app.CreateSandboxRequest{
		Name: "policy-test", RepoPath: repo, Profile: "agent-only",
	})
	if err != nil {
		t.Fatal(err)
	}
	return result.Sandbox.ID
}

func startPolicyTest(t *testing.T, harness *apptest.Harness, id string) *teatest.TestModel {
	t.Helper()
	dashboard := newModel(t.Context(), harness.Services)
	program := teatest.NewTestModel(t, dashboard, teatest.WithInitialTermSize(110, 30),
		teatest.WithProgramOptions(tea.WithColorProfile(colorprofile.ASCII)))
	t.Cleanup(func() { _ = program.Quit() })
	if id != "" {
		program.Send(sandboxSelectedMessage{id: id})
	}
	program.Send(tea.KeyPressMsg{Code: '2', Text: "2"})
	return program
}
