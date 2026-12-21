package tui

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"
	teatest "github.com/charmbracelet/x/exp/teatest/v2"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/app/apptest"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

func TestPolicyRefreshSerializesSelectionAndScopeChanges(t *testing.T) {
	harness := apptest.NewHarness(t)
	id := createPolicySandbox(t, harness)
	appendPolicyEvent(t, harness, id, "egress_denied", "blocked.test", "no_matching_allow", 0)
	network := newPolicyTab(t.Context(), harness.Services.Policy, harness.Services.Sandbox, harness.Services.Config).(*policyTab)
	_, initial := network.update(sandboxSelectedMessage{id: "missing-sandbox"})
	if initial == nil {
		t.Fatal("initial refresh did not start")
	}
	for _, message := range []tea.Msg{sandboxSelectedMessage{id: id}, policyKey('s'), tickMessage{}} {
		if _, command := network.update(message); command != nil {
			t.Fatalf("%T started another refresh while one was in flight", message)
		}
	}
	if network.init() != nil {
		t.Fatal("manual refresh started another request")
	}
	_, next := network.update(initial())
	if next == nil {
		t.Fatal("stale result did not start the queued refresh")
	}
	network.update(next())
	if view := network.view(108, 24); !strings.Contains(view, "All running sandboxes") || !strings.Contains(view, "blocked.test") {
		t.Fatalf("queued refresh did not load the latest scope:\n%s", view)
	}
	_, next = network.update(policyKey('s'))
	if next == nil {
		t.Fatal("returning to selected scope did not refresh")
	}
	network.update(next())
	if view := network.view(108, 24); !strings.Contains(view, "Sandbox: "+id) || !strings.Contains(view, "blocked.test") {
		t.Fatalf("selected scope did not reload:\n%s", view)
	}
}

func TestPolicyTabAsksForSelection(t *testing.T) {
	harness := apptest.NewHarness(t)
	program := startPolicyTest(t, harness, "")
	waitForText(t, program, "Select a sandbox on the Sandboxes tab")
}

func TestPolicyTabShowsEffectivePolicyAndGroupedConnections(t *testing.T) {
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
	appendPolicyEvent(t, harness, id, "egress_allowed", "allowed.test", "matched_rule", 1)
	appendPolicyEvent(t, harness, id, "egress_rate_limited", "limited.test", "rate_limit", 2)
	appendPolicyEvent(t, harness, id, "egress_denied", "denied.test", "explicit_block", 3)
	if err := harness.Events.Append(t.Context(), app.ActivityEvent{
		ID: "test-denial", SandboxID: id, Timestamp: policyEventTime(4),
		Level: "warn", Source: "proxy", Kind: "egress_denied",
		Fields: map[string]any{"host": "denied.test", "port": 443, "reason": "no_matching_allow", "credential": domain.NewSecret(secret)},
	}); err != nil {
		t.Fatal(err)
	}
	program := startPolicyTest(t, harness, id)
	waitForText(t, program, "4 total · ● 1 allowed · ● 2 blocked · 1 rate-limited")

	confirmDashboardQuit(program)
	final := program.FinalModel(t, teatest.WithFinalTimeout(3*time.Second)).(*model)
	view := final.View().Content
	expected := []string{
		"Profile: " + effective.Profile,
		"Revision: " + string(effective.Revision),
		fmt.Sprintf("Rate limit: %d/min", effective.RateLimitPerMin),
		"[PROXY RUN]",
		"Host", "Port", "Hits", "Decision: all", "Reason", "Last seen",
		"denied.test", "no_matching_allow", "09:15:24",
	}
	for _, line := range strings.Split(view, "\n") {
		if strings.Contains(line, "denied.test") && !slices.Contains(strings.Fields(line), "2") {
			t.Errorf("grouped row missing its hit count: %s", line)
		}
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

func TestPolicyTabSearchesConnections(t *testing.T) {
	tests := []struct {
		name        string
		query       string
		clear       bool
		cancelEdit  bool
		wantMatches bool
		wantOther   bool
	}{
		{name: "host or reason ignoring case", query: "mAtCh", wantMatches: true},
		{name: "escape restores all connections", query: "mAtCh", clear: true, wantMatches: true, wantOther: true},
		{name: "ctrl+d preserves the applied search", query: "mAtCh", cancelEdit: true, wantMatches: true},
		{name: "no matches with a global shortcut in the query", query: "q12"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			harness := apptest.NewHarness(t)
			id := createPolicySandbox(t, harness)
			appendPolicyEvent(t, harness, id, "egress_allowed", "match.test", "allowed", 0)
			appendPolicyEvent(t, harness, id, "egress_denied", "denied.test", "no_matching_allow", 1)
			appendPolicyEvent(t, harness, id, "egress_rate_limited", "other.test", "rate_limit", 2)
			program := startPolicyTest(t, harness, id)
			waitForText(t, program, "other.test")

			program.Type("/")
			waitForText(t, program, "Search connections")
			program.Type(test.query)
			program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
			if test.clear {
				program.Send(tea.KeyPressMsg{Code: tea.KeyEscape})
			}
			if test.cancelEdit {
				// Reopening within one frame redraws nothing, so wait for the applied filter first.
				waitForText(t, program, "search: "+test.query)
				program.Type("/")
				waitForText(t, program, "Search connections")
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
				{"/ search", true},
				{"Effective rules:", true},
				{"Decision: all", true},
				{"search: " + test.query, !test.clear},
				{"match.test", test.wantMatches},
				{"denied.test", test.wantMatches},
				{"other.test", test.wantOther},
				{"No matching connections.", !test.wantMatches},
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
		response    tea.KeyPressMsg
		shouldBlock bool
	}{
		{name: "confirm", response: policyKey('y'), shouldBlock: true},
		{name: "cancel", response: policyKey('n')},
		{name: "escape", response: tea.KeyPressMsg{Code: tea.KeyEscape}},
		{name: "default cancels", response: tea.KeyPressMsg{Code: tea.KeyEnter}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			harness := apptest.NewHarness(t)
			id := createPolicySandbox(t, harness)
			appendPolicyEvent(t, harness, id, "egress_allowed", "other.test", "allowed", 1)
			appendPolicyEvent(t, harness, id, "egress_denied", "example.com", "no_matching_allow", 0)
			before, err := harness.Services.Policy.InspectEffective(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			program := startPolicyTest(t, harness, id)
			waitForText(t, program, "example.com")
			program.Send(tea.KeyPressMsg{Code: tea.KeyDown})
			program.Send(policyKey('b'))
			waitForText(t, program, fmt.Sprintf("Block host %q for sandbox %s?", "example.com", id))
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
	appendPolicyEvent(t, harness, id, "egress_denied", "example.com", "no_matching_allow", 0)
	program := startPolicyTest(t, harness, id)
	waitForText(t, program, "example.com")
	program.Send(policyKey('b'))
	waitForText(t, program, fmt.Sprintf("Block host %q for sandbox %s?", "example.com", id))
	if err := harness.State.Delete(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	program.Send(policyKey('y'))
	waitForText(t, program, "[ERROR SANDBOX_NOT_FOUND]")
}

func TestPolicyTabFiltersDecisionsAndNeverWidens(t *testing.T) {
	harness := apptest.NewHarness(t)
	id := createPolicySandbox(t, harness)
	appendPolicyEvent(t, harness, id, "egress_denied", "denied.test", "no_matching_allow", 0)
	appendPolicyEvent(t, harness, id, "egress_allowed", "allowed.test", "allowed", 1)
	before, err := harness.Services.Policy.InspectEffective(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	program := startPolicyTest(t, harness, id)
	waitForText(t, program, "allowed.test")
	program.Send(policyKey('o'))
	waitForText(t, program, "blocked")
	program.Send(policyKey('a'))
	waitForText(t, program, "Propose allow")
	program.Send(tea.KeyPressMsg{Code: tea.KeyEscape})
	confirmDashboardQuit(program)
	final := program.FinalModel(t, teatest.WithFinalTimeout(3*time.Second)).(*model)
	view := final.View().Content
	if !strings.Contains(view, "Decision: blocked") || !strings.Contains(view, "denied.test") ||
		strings.Contains(view, "allowed.test") || !strings.Contains(view, "2 total · ● 1 allowed · ● 1 blocked") {
		t.Fatalf("blocked filter displayed the wrong rows:\n%s", view)
	}
	after, err := harness.Services.Policy.InspectEffective(t.Context(), id)
	if err != nil || !slices.Equal(after.Rules, before.Rules) || final.topModal() != nil {
		t.Fatalf("cancelled proposal changed rules or left a modal open: %+v, %v", after.Rules, err)
	}
}

func TestPolicyTabAllRunningTargetsRowSandbox(t *testing.T) {
	harness := apptest.NewHarness(t)
	selectedID := createPolicySandbox(t, harness)
	otherID := createNamedPolicySandbox(t, harness, "other")
	stoppedID := createNamedPolicySandbox(t, harness, "stopped")
	appendPolicyEvent(t, harness, selectedID, "egress_denied", "shared.test", "no_matching_allow", 0)
	appendPolicyEvent(t, harness, otherID, "egress_denied", "shared.test", "no_matching_allow", 1)
	appendPolicyEvent(t, harness, stoppedID, "egress_allowed", "stopped.test", "allowed", 2)
	if _, err := harness.Services.Sandbox.Stop(t.Context(), stoppedID); err != nil {
		t.Fatal(err)
	}
	program := startPolicyTest(t, harness, selectedID)
	waitForText(t, program, "shared.test")
	program.Send(policyKey('s'))
	waitForText(t, program, "Proxy status by sandbox:")
	program.Send(policyKey('b'))
	waitForText(t, program, fmt.Sprintf("Block host %q for sandbox %s?", "shared.test", otherID))
	program.Send(policyKey('y'))
	waitForText(t, program, "Blocked shared.test")
	confirmDashboardQuit(program)
	final := program.FinalModel(t, teatest.WithFinalTimeout(3*time.Second)).(*model)
	if view := final.View().Content; !strings.Contains(view, "2 total · ● 0 allowed · ● 2 blocked") ||
		strings.Count(view, "shared.test") < 2 || strings.Contains(view, "stopped.test") {
		t.Fatalf("all-running rows lost their origins or included a stopped sandbox:\n%s", view)
	}
	for _, id := range []string{selectedID, otherID} {
		effective, err := harness.Services.Policy.InspectEffective(t.Context(), id)
		hasBlock := slices.ContainsFunc(effective.Rules, func(rule app.PolicyRule) bool {
			return rule.Action == "block" && rule.Host == "shared.test"
		})
		if err != nil || hasBlock != (id == otherID) {
			t.Fatalf("wrong policy for %s: %+v, %v", id, effective.Rules, err)
		}
	}
}

func TestPolicyTabShowsProxyDownAndRecoveryStep(t *testing.T) {
	harness := apptest.NewHarness(t)
	id := createPolicySandbox(t, harness)
	if err := harness.Proxy.Stop(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	program := startPolicyTest(t, harness, id)
	waitForChangesText(t, program, "[PROXY DOWN]", "resume to restart the proxy")
}

func TestPolicyTabDecisionCycleFitsAndDoesNotActWithoutRows(t *testing.T) {
	harness := apptest.NewHarness(t)
	id := createPolicySandbox(t, harness)
	appendPolicyEvent(t, harness, id, "egress_rate_limited", "limit.test", "rate_limit", 0)
	tab := newPolicyTab(t.Context(), harness.Services.Policy, harness.Services.Sandbox, harness.Services.Config).(*policyTab)
	_, load := tab.update(sandboxSelectedMessage{id: id})
	tab.update(load())

	for _, step := range []struct {
		header string
		hasRow bool
	}{
		{header: "Decision: blocked"},
		{header: "Decision: allowed"},
		{header: "Decision: rate-", hasRow: true},
		{header: "Decision: all", hasRow: true},
	} {
		tab.update(policyKey('o'))
		const width, height = minimumWidth - 2, 10
		view := tab.view(width, height)
		for _, line := range strings.Split(view, "\n") {
			if ansi.StringWidth(line) > width {
				t.Fatalf("line exceeds %d columns: %q", width, line)
			}
		}
		if !strings.Contains(view, step.header) || strings.Contains(view, "No matching connections.") == step.hasRow {
			t.Fatalf("wrong filter for %q:\n%s", step.header, view)
		}
		if !step.hasRow {
			for _, symbol := range "ab" {
				if _, command := tab.update(policyKey(symbol)); command != nil {
					t.Fatalf("%c acted without a visible connection", symbol)
				}
			}
		}
	}
}

func TestPolicySnapshotErrorKeepsLastValidSnapshot(t *testing.T) {
	harness := apptest.NewHarness(t)
	id := createPolicySandbox(t, harness)
	appendPolicyEvent(t, harness, id, "egress_denied", "blocked.test", "no_matching_allow", 0)
	network := newPolicyTab(t.Context(), harness.Services.Policy, harness.Services.Sandbox, harness.Services.Config).(*policyTab)
	_, load := network.update(sandboxSelectedMessage{id: id})
	if load == nil {
		t.Fatal("initial refresh did not start")
	}
	network.update(load())
	if view := network.view(108, 24); !strings.Contains(view, "blocked.test") {
		t.Fatalf("valid snapshot did not load:\n%s", view)
	}

	_, report := network.update(policySnapshot{
		generation: network.generation,
		err:        &domain.AppError{Code: "RUNTIME_UNAVAILABLE", Message: "transient inspect failure"},
	})
	if report == nil {
		t.Fatal("snapshot error was not reported")
	}
	reported, ok := report().(errorMessage)
	if !ok || !strings.Contains(reported.err.Error(), "transient inspect failure") {
		t.Fatalf("snapshot error was not surfaced: %T", report())
	}
	if view := network.view(108, 24); !strings.Contains(view, "blocked.test") ||
		!strings.Contains(view, "Decision: all") {
		t.Fatalf("transient error blanked the last valid snapshot:\n%s", view)
	}

	_, refresh := network.update(sandboxSelectedMessage{id: "other-sandbox"})
	if refresh == nil {
		t.Fatal("scope change did not refresh")
	}
	_, report = network.update(policySnapshot{
		generation: network.generation,
		err:        &domain.AppError{Code: "RUNTIME_UNAVAILABLE", Message: "second failure"},
	})
	if report == nil {
		t.Fatal("snapshot error after a scope change was not reported")
	}
	if view := network.view(108, 24); strings.Contains(view, "blocked.test") {
		t.Fatalf("error kept rows from a stale scope:\n%s", view)
	}
}

func TestPolicyStateDistinguishesOfflineDownAndUnknown(t *testing.T) {
	t.Run("verified offline", func(t *testing.T) {
		harness := apptest.NewHarness(t)
		id := createPolicySandboxWithProfile(t, harness, "offline-box", "offline")
		const secret = "policy-secret-never-show"
		if err := harness.Events.Append(t.Context(), app.ActivityEvent{
			ID: "offline-denial", SandboxID: id, Timestamp: policyEventTime(0),
			Source: "proxy", Kind: "egress_denied",
			Fields: map[string]any{
				"host": "offline.test\x1b[31m", "port": 443, "reason": "no_matching_allow",
				"credential": domain.NewSecret(secret),
			},
		}); err != nil {
			t.Fatal(err)
		}
		tab := newTestPolicyTab(t, harness)
		tab.sandboxID = id
		loadPolicyTab(t, tab)
		view := ansi.Strip(tab.view(120, 30))
		if !strings.Contains(view, "Policy state: offline") || !strings.Contains(view, "not an outage") {
			t.Fatalf("verified offline state did not read as policy intent:\n%s", view)
		}
		if strings.Contains(view, "[PROXY DOWN]") || strings.Contains(view, "proxy down") {
			t.Fatalf("verified offline state read as an outage:\n%s", view)
		}
		if !strings.Contains(view, "offline.test\\x1b[31m") || !strings.Contains(view, "Decision: all") {
			t.Fatalf("offline row or filter header lost or unescaped:\n%s", view)
		}
		if strings.ContainsRune(view, '\x1b') || strings.ContainsRune(view, '\x07') || strings.Contains(view, secret) {
			t.Fatal("offline policy view leaked controls or credential fields")
		}
		if policyHelpHasKey(tab.keyHelp(), "b") {
			t.Fatalf("offline policy advertised an unavailable block shortcut: %+v", tab.keyHelp())
		}
		_, command := tab.update(policyKey('b'))
		if command != nil {
			notice := command()
			if _, ok := notice.(confirmModal); ok {
				t.Fatal("offline policy opened a block confirmation")
			}
			if status, ok := notice.(statusMessage); ok &&
				(!strings.Contains(string(status), "Offline") || strings.Contains(string(status), secret)) {
				t.Fatalf("unavailable block notice = %q; want offline explanation without credentials", status)
			}
		}
		if len(harness.Proxy.Narrowed[id]) != 0 {
			t.Fatal("offline block shortcut reached the proxy")
		}
		effective, err := harness.Services.Policy.InspectEffective(t.Context(), id)
		if err != nil || len(effective.Rules) != 0 {
			t.Fatalf("offline effective rules after block key = %+v, %v; want none", effective.Rules, err)
		}
	})

	t.Run("proxy down", func(t *testing.T) {
		harness := apptest.NewHarness(t)
		id := createPolicySandbox(t, harness)
		appendPolicyEvent(t, harness, id, "egress_denied", "down.test", "no_matching_allow", 0)
		if err := harness.Proxy.Stop(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		tab := newTestPolicyTab(t, harness)
		tab.sandboxID = id
		loadPolicyTab(t, tab)
		view := ansi.Strip(tab.view(120, 30))
		if !strings.Contains(view, "Policy state: proxy down") ||
			!strings.Contains(view, "[PROXY DOWN]") || !strings.Contains(view, "resume to restart the proxy") {
			t.Fatalf("proxy down state or recovery missing:\n%s", view)
		}
		if strings.Index(view, "Policy state: proxy down") > strings.Index(view, "Host") {
			t.Fatalf("proxy down state did not lead the connections table:\n%s", view)
		}
		if policyHelpHasKey(tab.keyHelp(), "b") {
			t.Fatalf("down proxy advertised an unavailable block shortcut: %+v", tab.keyHelp())
		}
		_, command := tab.update(policyKey('b'))
		if command != nil {
			if _, ok := command().(confirmModal); ok {
				t.Fatal("down proxy opened a block confirmation")
			}
		}
		if len(harness.Proxy.Narrowed[id]) != 0 {
			t.Fatal("down proxy block shortcut reached the proxy")
		}
	})

	t.Run("unknown runtime status", func(t *testing.T) {
		harness := apptest.NewHarness(t)
		id := createPolicySandbox(t, harness)
		appendPolicyEvent(t, harness, id, "egress_denied", "unknown.test", "no_matching_allow", 0)
		harness.Runtime.SetInspectError(errors.New("runtime unreachable"))
		tab := newTestPolicyTab(t, harness)
		tab.sandboxID = id
		loadPolicyTab(t, tab)
		view := ansi.Strip(tab.view(120, 30))
		if !strings.Contains(view, "Policy state: unknown") || !strings.Contains(view, "ctrl+r: retry") {
			t.Fatalf("unknown proxy status did not lead with a recovery step:\n%s", view)
		}
		if strings.Contains(view, "[PROXY DOWN]") || strings.Contains(view, "Proxy: sandbox not running") {
			t.Fatalf("unknown proxy status claimed a verified outage or stopped proxy:\n%s", view)
		}
		if policyHelpHasKey(tab.keyHelp(), "b") {
			t.Fatalf("unknown status advertised an unavailable block shortcut: %+v", tab.keyHelp())
		}
		_, command := tab.update(policyKey('b'))
		if command != nil {
			if _, ok := command().(confirmModal); ok {
				t.Fatal("unknown proxy status opened a block confirmation")
			}
		}
	})
}

func TestPolicyRefreshFailureNeverReadsAsHealthyAndRecovers(t *testing.T) {
	harness := apptest.NewHarness(t)
	id := createPolicySandbox(t, harness)
	appendPolicyEvent(t, harness, id, "egress_denied", "failure.test", "no_matching_allow", 0)
	tab := newTestPolicyTab(t, harness)
	_, initial := tab.update(sandboxSelectedMessage{id: id})
	if initial == nil {
		t.Fatal("initial policy refresh did not start")
	}
	pending := ansi.Strip(tab.view(120, 30))
	if strings.Contains(pending, "0 total") || strings.Contains(pending, "● 0 allowed") ||
		strings.Contains(pending, "No connections to show.") {
		t.Fatalf("pending policy looked like a verified empty state:\n%s", pending)
	}
	if !strings.Contains(pending, "checking") && !strings.Contains(pending, "loading") &&
		!strings.Contains(pending, "pending") {
		t.Fatalf("pending policy state was not identified:\n%s", pending)
	}

	_, report := tab.update(policySnapshot{
		generation: tab.generation,
		err:        &domain.AppError{Code: "RUNTIME_UNAVAILABLE", Message: "policy inspect failed", NextStep: "retry inspect"},
	})
	if report == nil {
		t.Fatal("initial policy failure was not reported")
	}
	failed := ansi.Strip(tab.view(120, 30))
	if !strings.Contains(failed, "Policy status unknown") || !strings.Contains(failed, "ctrl+r: retry") {
		t.Fatalf("failed initial policy did not read as unknown with retry:\n%s", failed)
	}
	if strings.Contains(failed, "0 total") || strings.Contains(failed, "0 blocked") ||
		strings.Contains(failed, "No connections to show.") {
		t.Fatalf("failed initial policy fabricated zero counts:\n%s", failed)
	}

	_, retry := tab.update(tickMessage{})
	if retry == nil {
		t.Fatal("failed initial policy did not allow retry")
	}
	tab.update(retry())
	loaded := ansi.Strip(tab.view(120, 30))
	if !strings.Contains(loaded, "failure.test") || !strings.Contains(loaded, "Policy state: enforced") ||
		strings.Contains(loaded, "Policy status unknown") {
		t.Fatalf("recovered policy did not show verified rows:\n%s", loaded)
	}

	_, staleReport := tab.update(policySnapshot{
		generation: tab.generation,
		err:        &domain.AppError{Code: "RUNTIME_UNAVAILABLE", Message: "transient policy failure"},
	})
	if staleReport == nil {
		t.Fatal("refresh failure was not reported")
	}
	stale := ansi.Strip(tab.view(120, 30))
	if !strings.Contains(stale, "failure.test") || !strings.Contains(stale, "Last refresh failed") ||
		!strings.Contains(stale, "showing stale policy") || !strings.Contains(stale, "ctrl+r: retry") {
		t.Fatalf("stale policy did not keep rows while marking the failed refresh:\n%s", stale)
	}
	_, fresh := tab.update(tickMessage{})
	if fresh == nil {
		t.Fatal("stale policy did not allow retry")
	}
	tab.update(fresh())
	if cleared := ansi.Strip(tab.view(120, 30)); strings.Contains(cleared, "Last refresh failed") ||
		!strings.Contains(cleared, "failure.test") {
		t.Fatalf("successful refresh did not clear stale state:\n%s", cleared)
	}
}

func TestPolicyAllRunningSurfacesProxyStateAcrossFilters(t *testing.T) {
	harness := apptest.NewHarness(t)
	selected := createPolicySandbox(t, harness)
	downID := createNamedPolicySandbox(t, harness, "down-box")
	offlineID := createPolicySandboxWithProfile(t, harness, "offline-box", "offline")
	stoppedID := createNamedPolicySandbox(t, harness, "stopped-box")
	if _, err := harness.Services.Sandbox.Stop(t.Context(), stoppedID); err != nil {
		t.Fatal(err)
	}
	if err := harness.Proxy.Stop(t.Context(), downID); err != nil {
		t.Fatal(err)
	}
	appendPolicyEvent(t, harness, selected, "egress_denied", "selected.test\x1b[31m", "no_matching_allow", 5)
	appendPolicyEvent(t, harness, downID, "egress_denied", "shared.test", "no_matching_allow", 4)
	appendPolicyEvent(t, harness, offlineID, "egress_denied", "offline.test", "no_matching_allow", 3)
	appendPolicyEvent(t, harness, stoppedID, "egress_allowed", "stopped.test", "allowed", 2)

	tab := newTestPolicyTab(t, harness)
	tab.sandboxID, tab.allRunning = selected, true
	loadPolicyTab(t, tab)
	view := ansi.Strip(tab.view(120, 35))
	if strings.Contains(view, "Policy state: unknown") {
		t.Fatalf("all-running scope was mislabeled as unknown policy:\n%s", view)
	}
	for _, want := range []string{"All running sandboxes", "Proxy status by sandbox:", downID, offlineID, "[PROXY DOWN]"} {
		if !strings.Contains(view, want) {
			t.Fatalf("all-running view missing %q:\n%s", want, view)
		}
	}
	if strings.Index(view, "Proxy status by sandbox:") > strings.Index(view, "Host / sandbox") {
		t.Fatalf("proxy status was buried after the connections table:\n%s", view)
	}
	if strings.Contains(view, stoppedID) || strings.Contains(view, "stopped.test") {
		t.Fatalf("all-running view included a stopped sandbox:\n%s", view)
	}
	if strings.ContainsRune(view, '\x1b') || !strings.Contains(view, "selected.test\\x1b[31m") {
		t.Fatalf("all-running view leaked controls or lost escaped host:\n%s", view)
	}

	tab.update(policyKey('o'))
	filtered := ansi.Strip(tab.view(120, 35))
	if !strings.Contains(filtered, "Decision: blocked") ||
		!strings.Contains(filtered, "3 total · ● 0 allowed · ● 3 blocked · 0 rate-limited") {
		t.Fatalf("decision filter lost scope totals:\n%s", filtered)
	}
	for _, host := range []string{"selected.test", "shared.test", "offline.test"} {
		if !strings.Contains(filtered, host) {
			t.Fatalf("blocked filter dropped %q:\n%s", host, filtered)
		}
	}
	if !strings.Contains(filtered, "Proxy status by sandbox:") {
		t.Fatalf("blocked filter hid proxy status:\n%s", filtered)
	}
	if !policyHelpHasKey(tab.keyHelp(), "b") {
		t.Fatalf("running proxy row did not advertise block: %+v", tab.keyHelp())
	}
	tab.update(tea.KeyPressMsg{Code: tea.KeyDown})
	if len(tab.visible) < 2 || !strings.Contains(tab.visible[tab.cursor].Host, "shared.test") {
		t.Fatalf("second filtered row = %+v; want down-proxy row", tab.visible)
	}
	if policyHelpHasKey(tab.keyHelp(), "b") {
		t.Fatalf("down proxy row advertised an unavailable block shortcut: %+v", tab.keyHelp())
	}
	_, command := tab.update(policyKey('b'))
	if command != nil {
		if _, ok := command().(confirmModal); ok {
			t.Fatal("down proxy row opened a block confirmation")
		}
	}
	tab.update(tea.KeyPressMsg{Code: tea.KeyDown})
	if len(tab.visible) < 3 || !strings.Contains(tab.visible[tab.cursor].Host, "offline.test") {
		t.Fatalf("third filtered row = %+v; want offline row", tab.visible)
	}
	if policyHelpHasKey(tab.keyHelp(), "b") {
		t.Fatalf("offline row advertised an unavailable block shortcut: %+v", tab.keyHelp())
	}
	_, command = tab.update(policyKey('b'))
	if command != nil {
		if _, ok := command().(confirmModal); ok {
			t.Fatal("offline row opened a block confirmation")
		}
	}
	if len(harness.Proxy.Narrowed[downID]) != 0 || len(harness.Proxy.Narrowed[offlineID]) != 0 {
		t.Fatal("unavailable all-running block shortcut reached the proxy")
	}

	tab.search = "shared"
	tab.filterRows(true)
	searched := ansi.Strip(tab.view(120, 35))
	if !strings.Contains(searched, "search: shared") || !strings.Contains(searched, "shared.test") ||
		strings.Contains(searched, "offline.test") || !strings.Contains(searched, "Proxy status by sandbox:") {
		t.Fatalf("search over all-running rows lost scope or proxy state:\n%s", searched)
	}

	emptyHarness := apptest.NewHarness(t)
	stoppedOnly := createNamedPolicySandbox(t, emptyHarness, "stopped-only")
	if _, err := emptyHarness.Services.Sandbox.Stop(t.Context(), stoppedOnly); err != nil {
		t.Fatal(err)
	}
	emptyTab := newTestPolicyTab(t, emptyHarness)
	emptyTab.allRunning = true
	loadPolicyTab(t, emptyTab)
	emptyView := ansi.Strip(emptyTab.view(100, 24))
	if !strings.Contains(emptyView, "No running sandboxes") {
		t.Fatalf("empty all-running scope was not identified:\n%s", emptyView)
	}
	if strings.Contains(emptyView, "0 total") || strings.Contains(emptyView, "No connections to show.") ||
		strings.Contains(emptyView, "Policy status unknown") {
		t.Fatalf("empty all-running scope fabricated a healthy or unknown status:\n%s", emptyView)
	}
}

func policyKey(symbol rune) tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: symbol, Text: string(symbol)}
}

func policyEventTime(second int) time.Time {
	return time.Date(2026, 12, 4, 9, 15, 20+second, 0, time.UTC)
}

func appendPolicyEvent(t *testing.T, harness *apptest.Harness, id, kind, host, reason string, second int) {
	t.Helper()
	if err := harness.Events.Append(t.Context(), app.ActivityEvent{
		ID: fmt.Sprintf("proxy-%d", second), SandboxID: id, Timestamp: policyEventTime(second),
		Source: "proxy", Kind: kind, Fields: map[string]any{"host": host, "port": 443, "reason": reason},
	}); err != nil {
		t.Fatal(err)
	}
}

func createPolicySandbox(t *testing.T, harness *apptest.Harness) string {
	t.Helper()
	return createNamedPolicySandbox(t, harness, "policy-test")
}

func createNamedPolicySandbox(t *testing.T, harness *apptest.Harness, name string) string {
	t.Helper()
	return createPolicySandboxWithProfile(t, harness, name, "agent-only")
}

func createPolicySandboxWithProfile(t *testing.T, harness *apptest.Harness, name, profile string) string {
	t.Helper()
	repo, _ := apptest.InitGitRepo(t, map[string]string{"README": "policy test\n"})
	result, err := harness.Services.Sandbox.Create(t.Context(), app.CreateSandboxRequest{
		Name: name, RepoPath: repo, Profile: profile,
	})
	if err != nil {
		t.Fatal(err)
	}
	return result.Sandbox.ID
}

func newTestPolicyTab(t *testing.T, harness *apptest.Harness) *policyTab {
	t.Helper()
	return newPolicyTab(t.Context(), harness.Services.Policy, harness.Services.Sandbox, harness.Services.Config).(*policyTab)
}

func loadPolicyTab(t *testing.T, tab *policyTab) {
	t.Helper()
	_, load := tab.update(tickMessage{})
	if load == nil {
		t.Fatal("policy refresh did not start")
	}
	tab.update(load())
}

func policyHelpHasKey(help []keyHelp, key string) bool {
	return slices.ContainsFunc(help, func(entry keyHelp) bool { return entry.key == key })
}

func startPolicyTest(t *testing.T, harness *apptest.Harness, id string) *teatest.TestModel {
	t.Helper()
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.activeTab = 1
	program := teatest.NewTestModel(t, dashboard, teatest.WithInitialTermSize(110, 30),
		teatest.WithProgramOptions(tea.WithColorProfile(colorprofile.ASCII)))
	t.Cleanup(func() { _ = program.Quit() })
	if id != "" {
		program.Send(sandboxSelectedMessage{id: id})
	}
	return program
}
