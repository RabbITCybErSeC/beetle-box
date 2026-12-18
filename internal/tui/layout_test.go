package tui

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"
	teatest "github.com/charmbracelet/x/exp/teatest/v2"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/app/apptest"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

func TestDashboardResponsiveLayout(t *testing.T) {
	tests := []struct{ width, height int }{{60, 16}, {80, 20}, {120, 24}, {200, 30}}
	for _, test := range tests {
		t.Run(fmt.Sprint(test.width), func(t *testing.T) {
			dashboard := newModel(t.Context(), apptest.NewHarness(t).Services)
			dashboard.Update(tea.WindowSizeMsg{Width: test.width, Height: test.height})
			dashboard.activeTab = 2
			changes := dashboard.tabs[2].(*changesTab)
			changes.sandboxID = "test-id"
			changes.openDetail("Diff", []string{"example.txt", "+content"})
			first := dashboard.View().Content
			if !strings.Contains(first, "❮ esc") || !strings.Contains(first, "? help") ||
				!strings.Contains(first, "ctrl+s settings") {
				t.Fatal("header lacks the breadcrumb, help, or settings hint")
			}
			footer := first[strings.LastIndex(first, "\n")+1:]
			if !strings.Contains(footer, "q quit") || !strings.Contains(footer, "ctrl+r refresh") {
				t.Fatal("footer dropped primary shortcuts before lower-priority hints")
			}

			dashboard.activeTab = 3
			doctor := dashboard.tabs[3].(*doctorTab)
			for index := range 40 {
				doctor.checks = append(doctor.checks, app.DoctorCheck{Status: "ok", Name: fmt.Sprintf("check %02d", index)})
			}
			top := dashboard.View().Content
			for range 50 {
				dashboard.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
			}
			bottom := dashboard.View().Content
			if !strings.Contains(top, "check 00") || strings.Contains(top, "check 39") ||
				!strings.Contains(bottom, "check 39") || strings.Contains(bottom, "check 00") {
				t.Fatal("Doctor did not scroll through its hidden rows")
			}
			for _, content := range []string{first, top, bottom} {
				assertDashboardFits(t, content, test.width, test.height)
			}
			lines := strings.Split(first+"\n\n"+top+"\n\n"+bottom+"\n", "\n")
			for index, line := range lines {
				lines[index] = strings.TrimRight(line, " ")
			}
			teatest.RequireEqualOutput(t, []byte(strings.Join(lines, "\n")))
		})
	}
}

func TestDashboardTooSmallStillAsksBeforeQuit(t *testing.T) {
	dashboard := newModel(t.Context(), apptest.NewHarness(t).Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 50, Height: 12})
	content := dashboard.View().Content
	if !strings.Contains(content, "Terminal too small (need 60×16)") || strings.Contains(content, "[1 Sandboxes]") {
		t.Fatal("undersized terminal did not show the size guard")
	}
	dashboard.Update(tea.KeyPressMsg{Code: 'q', Text: "q"})
	if !strings.Contains(dashboard.View().Content, "Quit Beetle Box? Sandboxes keep running.") {
		t.Fatal("q did not open quit confirmation below the size guard")
	}
	teatest.RequireEqualOutput(t, []byte(content+"\n"))
}

func TestSandboxCompactRowsClampHeightToBody(t *testing.T) {
	harness := apptest.NewHarness(t)
	current := newSandboxesTab(t.Context(), harness.Services.Sandbox, harness.Services.Workspace, harness.Services.Config)
	current.update(sandboxesListedMessage{request: 1, sandboxes: []app.SandboxView{
		{ID: "one", Name: "first", Phase: domain.PhaseStopped},
		{ID: "two", Name: "second", Phase: domain.PhaseStopped},
		{ID: "three", Name: "third", Phase: domain.PhaseStopped},
	}})
	for _, height := range []int{3, 7, 10} {
		view := ansi.Strip(current.view(90, height))
		if lipgloss.Height(view) > height || lipgloss.Width(view) > 90 {
			t.Errorf("height %d: view is %dx%d:\n%s", height, lipgloss.Width(view), lipgloss.Height(view), view)
		}
		if !strings.Contains(view, "> ■ [STOP] first") {
			t.Errorf("height %d: selected compact row scrolled out of view:\n%s", height, view)
		}
	}
}

func TestFitContentExpandsTabsBeforeTruncation(t *testing.T) {
	expanded := fitContent("ab\tcd", 10, 1)
	if expanded != "ab    cd" {
		t.Fatalf("expanded = %q; want tabs rendered as four spaces", expanded)
	}
	truncated := fitContent("ab\tcd", 6, 1)
	if strings.ContainsRune(truncated, '\t') || lipgloss.Width(truncated) > 6 {
		t.Fatalf("truncated = %q; want a tab-free line within 6 columns", truncated)
	}
}

func TestDashboardModalScrollFooterAppearsOnFirstFrame(t *testing.T) {
	dashboard := newModel(t.Context(), apptest.NewHarness(t).Services)
	dashboard.tabs[0] = dashboardTestTab{stubTab{label: "Sandboxes"}}
	dashboard.Update(tea.WindowSizeMsg{Width: 60, Height: 16})
	dashboard.Update(confirmModal{prompt: strings.Repeat("long modal line\n", 30)})
	content := dashboard.View().Content
	if dashboard.modalOverflow == 0 || !strings.Contains(content, "pgup/pgdn scroll") {
		t.Fatalf("first frame did not advertise modal scrolling:\n%s", content)
	}
}

func TestDashboardToastsLeaveRoomForSandboxCards(t *testing.T) {
	harness := apptest.NewHarness(t)
	sandbox := createDashboardSandbox(t, harness, "toast-room")
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 60, Height: 20})
	deliverDashboardCommand(dashboard, dashboard.tabs[0].init())
	sandboxes := dashboard.tabs[0].(*sandboxesTab)
	sandboxes.stats[sandbox.ID] = app.ResourceStats{CPUPercent: 1}
	for range 3 {
		dashboard.Update(errorMessage{errors.New(strings.Repeat("runtime detail ", 20))})
	}
	content := dashboard.View().Content
	headerRows := strings.Count(content[:strings.Index(content, "╭")], "\n")
	if headerRows > 7 {
		t.Fatalf("toasts occupy %d header rows; want at most four:\n%s", headerRows-3, content)
	}
	if !strings.Contains(content, "CPU: 1.0%") {
		t.Fatalf("multi-line toasts crushed the sandbox card:\n%s", content)
	}
}

func TestSandboxesWideningToSplitRefreshesDetails(t *testing.T) {
	harness := apptest.NewHarness(t)
	createDashboardSandbox(t, harness, "split")
	current := newSandboxesTab(t.Context(), harness.Services.Sandbox, harness.Services.Workspace, harness.Services.Config).(*sandboxesTab)
	current.policy = harness.Services.Policy
	current.update(tea.WindowSizeMsg{Width: 80, Height: 30})
	current.update(current.init()())
	_, command := current.update(tea.WindowSizeMsg{Width: 120, Height: 30})
	if command == nil {
		t.Fatal("widening into the split layout did not reload details")
	}
	if _, ok := command().(sandboxDetailsMessage); !ok {
		t.Fatalf("details refresh returned %T", command())
	}
}

func assertDashboardFits(t *testing.T, content string, width, height int) {
	t.Helper()
	if lipgloss.Width(content) > width || lipgloss.Height(content) > height {
		t.Fatalf("layout exceeds %dx%d:\n%s", width, height, content)
	}
}

var layoutSizes = []struct{ width, height int }{{60, 16}, {80, 24}, {120, 30}}

func layoutLongText() string {
	return "日本語-プロジェクト-🚀-" + strings.Repeat("長いパス/", 10)
}

func layoutDashboard(t *testing.T, harness *apptest.Harness, width, height int) *model {
	t.Helper()
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.Update(tea.WindowSizeMsg{Width: width, Height: height})
	return dashboard
}

func flatLayout(content string) string {
	return strings.Join(strings.Fields(layoutBorderReplacer.Replace(content)), " ")
}

var layoutBorderReplacer = strings.NewReplacer("│", " ", "╭", " ", "╮", " ", "╰", " ", "╯", " ", "─", " ")

func requireModalOverflowHint(t *testing.T, dashboard *model, content string) {
	t.Helper()
	if dashboard.modalOverflow == 0 {
		t.Fatalf("dialog did not overflow:\n%s", content)
	}
	footer := content[strings.LastIndex(content, "\n")+1:]
	if !strings.Contains(footer, "pgup/pgdn scroll") {
		t.Fatalf("overflow footer lacks scroll hint: %q", footer)
	}
}

func scrollModalToEnd(t *testing.T, dashboard *model) string {
	t.Helper()
	content := dashboard.View().Content
	for range 500 {
		if dashboard.modalOffset >= dashboard.modalOverflow {
			return content
		}
		before := dashboard.modalOffset
		dashboard.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
		content = dashboard.View().Content
		if dashboard.modalOffset <= before && dashboard.modalOffset < dashboard.modalOverflow {
			t.Fatalf("pgdown did not advance modal scroll: offset=%d overflow=%d", dashboard.modalOffset, dashboard.modalOverflow)
		}
	}
	t.Fatalf("dialog did not reach its end: offset=%d overflow=%d", dashboard.modalOffset, dashboard.modalOverflow)
	return content
}

func layoutWizard(step int) *wizard {
	dialog := &wizard{
		step: step, folderRows: 5,
		folderFilter: newCreateInput("Filter folders: ", ""),
		commit:       newCreateInput("Commit: ", "HEAD"),
	}
	for index, prompt := range [...]string{"Name: ", "Image: ", "CPUs: ", "Memory MB: ", "Exclude patterns: "} {
		dialog.options[index] = newCreateInput(prompt, "")
	}
	dialog.focus()
	return dialog
}

func TestDashboardTabsFitSupportedSizesWithUnicode(t *testing.T) {
	harness := apptest.NewHarness(t)
	longUnicode := layoutLongText()
	longName := "日本語-プロジェクト-🚀-" + strings.Repeat("long-", 12)
	longPath := "/Users/someone/very/deep/" + strings.Repeat("ディレクトリ/", 10) + "file.go"
	for _, size := range layoutSizes {
		t.Run(fmt.Sprintf("%dx%d", size.width, size.height), func(t *testing.T) {
			dashboard := layoutDashboard(t, harness, size.width, size.height)
			dashboard.Update(errorMessage{errors.New("错误-" + strings.Repeat("runtime unavailable ", 20))})
			sandboxes := dashboard.tabs[0].(*sandboxesTab)
			sandboxes.update(sandboxesListedMessage{request: 1, sandboxes: []app.SandboxView{
				{ID: "one", Name: longName, Phase: domain.PhaseRunning, Profile: "agent-only", Image: "local/image:1", WorkspacePath: longPath, Revision: "abcdef012345"},
				{ID: "two", Phase: domain.PhaseStopped, Profile: "offline", Image: "alpine", WorkspacePath: longPath},
			}})
			content := dashboard.View().Content
			assertDashboardFits(t, content, size.width, size.height)
			if !strings.Contains(content, "[1 Sandboxes]") {
				t.Fatalf("active tab not identifiable:\n%s", content)
			}

			dashboard = layoutDashboard(t, harness, size.width, size.height)
			dashboard.activeTab = 1
			policy := dashboard.tabs[1].(*policyTab)
			policy.sandboxID = "sb-" + strings.Repeat("x", 40)
			policy.loaded = true
			policy.snapshot = policySnapshot{
				sandboxes: []app.SandboxView{{ID: policy.sandboxID, Phase: domain.PhaseRunning, ProxySocket: "/tmp/proxy.sock", ProxyPID: 42}},
				effective: &app.EffectivePolicy{Profile: "agent-only", Revision: "rev-中文", RateLimitPerMin: 60, Rules: []app.PolicyRule{
					{Action: "allow", Host: "日本語.example.com", Port: 443, Comment: longUnicode},
				}},
				connections: []policyConnection{{Connection: app.Connection{
					Host: "日本語-とても長いホスト名-" + strings.Repeat("a", 80) + ".example.com",
					Port: 443, Count: 99, Decision: "blocked", Reason: "no_matching_allow_" + longUnicode,
					LastSeen: time.Date(2026, 12, 1, 1, 2, 3, 0, time.UTC),
				}, sandboxID: policy.sandboxID}},
			}
			policy.filterRows(false)
			content = dashboard.View().Content
			assertDashboardFits(t, content, size.width, size.height)
			if !strings.Contains(content, "[2 Network & Policy]") {
				t.Fatalf("active tab not identifiable:\n%s", content)
			}

			dashboard = layoutDashboard(t, harness, size.width, size.height)
			dashboard.activeTab = 2
			changes := dashboard.tabs[2].(*changesTab)
			changes.sandboxID, changes.loaded = "sb-1", true
			changes.review = app.ChangeSet{Changes: []app.FileChange{
				{Path: longPath, Kind: "modified", UnifiedDiff: "+" + strings.Repeat("日本語", 120) + "\n-" + strings.Repeat("removed ", 40)},
			}}
			content = dashboard.View().Content
			assertDashboardFits(t, content, size.width, size.height)
			changes.openDiff()
			content = dashboard.View().Content
			assertDashboardFits(t, content, size.width, size.height)

			dashboard = layoutDashboard(t, harness, size.width, size.height)
			dashboard.activeTab = 3
			doctor := dashboard.tabs[3].(*doctorTab)
			doctor.checks = []app.DoctorCheck{{Status: "FAIL", Name: "日本語チェック-" + strings.Repeat("n", 80), Detail: "长细节-" + longUnicode, NextStep: "修复-" + strings.Repeat("s", 80)}}
			doctor.diskUsage = &app.DiskUsageSummary{ImagesBytes: 1 << 30, ContainersBytes: 1 << 20, VolumesBytes: 1 << 25, TotalBytes: 1 << 31, StoppedCount: 20, Warnings: []string{"警告-" + longUnicode}}
			content = dashboard.View().Content
			assertDashboardFits(t, content, size.width, size.height)

			dashboard = layoutDashboard(t, harness, size.width, size.height)
			dashboard.activeTab = 4
			profiles := dashboard.tabs[4].(*profilesTab)
			profiles.name = longName
			profiles.loaded = profilesLoadedMessage{
				profiles: []app.ProfileSummary{{Name: longName, Source: "user", InUse: 2, Problem: "规则问题-" + longUnicode}},
				details: app.ProfileDetails{
					ProfileSummary:  app.ProfileSummary{Name: longName, Source: "user", Problem: "规则问题-" + longUnicode, Revision: "rev-abc"},
					RateLimitPerMin: 60,
				},
			}
			content = dashboard.View().Content
			assertDashboardFits(t, content, size.width, size.height)
			profiles.loaded.details = app.ProfileDetails{
				ProfileSummary:  app.ProfileSummary{Name: longName, Source: "user", Revision: "rev-abcdef"},
				RateLimitPerMin: 60,
				Rules:           []app.PolicyRule{{Action: "allow", Host: "日本語.example.com", Port: 443, Comment: longUnicode}},
			}
			profiles.loaded.drifted = []app.SandboxView{{ID: "sb-" + strings.Repeat("d", 40), Name: "漂移-" + longUnicode}}
			content = dashboard.View().Content
			assertDashboardFits(t, content, size.width, size.height)
		})
	}
}

func TestSandboxDetailsPgDownReachesLastActivity(t *testing.T) {
	harness := apptest.NewHarness(t)
	dashboard := layoutDashboard(t, harness, 120, 30)
	longUnicode := layoutLongText()
	sandboxes := dashboard.tabs[0].(*sandboxesTab)
	sandboxes.update(sandboxesListedMessage{request: 1, sandboxes: []app.SandboxView{{ID: "one", Name: "box", Phase: domain.PhaseRunning}}})
	sandboxes.details.result = sandboxDetailsMessage{id: "one"}
	for index := range 40 {
		sandboxes.details.result.activity = append(sandboxes.details.result.activity, app.ActivityEvent{
			Timestamp: time.Now(), Level: "INFO", Kind: "activity", Message: fmt.Sprintf("activity-%02d %s", index, longUnicode),
		})
	}
	top := dashboard.View().Content
	assertDashboardFits(t, top, 120, 30)
	if !strings.Contains(top, "activity-00") {
		t.Fatalf("details did not start at the first activity:\n%s", top)
	}
	dashboard.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	next := dashboard.View().Content
	if next == top {
		t.Fatal("pgdown did not scroll sandbox details")
	}
	for range 100 {
		if strings.Contains(next, "activity-39") {
			break
		}
		dashboard.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
		next = dashboard.View().Content
	}
	if !strings.Contains(next, "activity-39") {
		t.Fatalf("sandbox details could not reach the last activity:\n%s", next)
	}
	assertDashboardFits(t, next, 120, 30)
}

func TestProfilesPgDownReachesLastRule(t *testing.T) {
	harness := apptest.NewHarness(t)
	longUnicode := layoutLongText()
	for _, size := range layoutSizes {
		t.Run(fmt.Sprintf("%dx%d", size.width, size.height), func(t *testing.T) {
			dashboard := layoutDashboard(t, harness, size.width, size.height)
			dashboard.activeTab = 4
			profiles := dashboard.tabs[4].(*profilesTab)
			rules := make([]app.PolicyRule, 40)
			for index := range rules {
				rules[index] = app.PolicyRule{Action: "allow", Host: fmt.Sprintf("host-%02d.example.com", index), Port: 443, Comment: longUnicode}
			}
			profiles.name = "p"
			profiles.loaded = profilesLoadedMessage{
				profiles: []app.ProfileSummary{{Name: "p", Source: "user"}},
				details: app.ProfileDetails{
					ProfileSummary: app.ProfileSummary{Name: "p", Source: "user"},
					Rules:          rules,
				},
			}
			top := dashboard.View().Content
			assertDashboardFits(t, top, size.width, size.height)
			if strings.Contains(top, "host-39.example.com") {
				t.Fatalf("all rules fit without scrolling at %dx%d", size.width, size.height)
			}
			dashboard.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
			next := dashboard.View().Content
			if next == top {
				t.Fatalf("pgdown did not scroll profile details at %dx%d:\n%s", size.width, size.height, top)
			}
			for range 200 {
				if strings.Contains(next, "host-39.example.com") {
					break
				}
				dashboard.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
				next = dashboard.View().Content
			}
			if !strings.Contains(next, "host-39.example.com") {
				t.Fatalf("profile details could not reach the last rule:\n%s", next)
			}
			assertDashboardFits(t, next, size.width, size.height)
		})
	}
}

func TestPolicyResizeKeepsSelectedRowVisible(t *testing.T) {
	harness := apptest.NewHarness(t)
	longUnicode := layoutLongText()
	dashboard := layoutDashboard(t, harness, 120, 30)
	dashboard.activeTab = 1
	policy := dashboard.tabs[1].(*policyTab)
	policy.sandboxID, policy.loaded = "sb", true
	connections := make([]policyConnection, 30)
	for index := range connections {
		connections[index] = policyConnection{Connection: app.Connection{
			Host: fmt.Sprintf("host-%02d.example.com", index), Port: 443, Decision: "blocked", Reason: longUnicode,
			LastSeen: time.Now(),
		}, sandboxID: "sb"}
	}
	policy.snapshot = policySnapshot{connections: connections, sandboxes: []app.SandboxView{{ID: "sb", Phase: domain.PhaseRunning}}}
	policy.filterRows(false)
	for range 25 {
		dashboard.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	}
	before := dashboard.View().Content
	if !strings.Contains(before, "> host-") || !strings.Contains(flatLayout(before), "25.exam") {
		t.Fatalf("selected policy row was not visible before resize:\n%s", before)
	}
	dashboard.Update(tea.WindowSizeMsg{Width: 60, Height: 16})
	after := dashboard.View().Content
	assertDashboardFits(t, after, 60, 16)
	if !strings.Contains(after, "> host-") || !strings.Contains(flatLayout(after), "25.exam") {
		t.Fatalf("resize hid the selected policy row:\n%s", after)
	}
}

func TestProfilesResizeKeepsFocusedRuleVisible(t *testing.T) {
	harness := apptest.NewHarness(t)
	longUnicode := layoutLongText()
	dashboard := layoutDashboard(t, harness, 120, 30)
	dashboard.activeTab = 4
	profiles := dashboard.tabs[4].(*profilesTab)
	rules := make([]app.PolicyRule, 30)
	for index := range rules {
		rules[index] = app.PolicyRule{Action: "allow", Host: fmt.Sprintf("host-%02d.example.com", index), Port: 443, Comment: longUnicode}
	}
	profiles.name = "p"
	profiles.loaded = profilesLoadedMessage{
		profiles: []app.ProfileSummary{{Name: "p", Source: "user"}},
		details: app.ProfileDetails{
			ProfileSummary: app.ProfileSummary{Name: "p", Source: "user"},
			Rules:          rules,
		},
	}
	profiles.rulesFocus = true
	for range 20 {
		dashboard.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	}
	before := dashboard.View().Content
	if !strings.Contains(before, "host-20.example.com") {
		t.Fatalf("focused rule was not visible before resize:\n%s", before)
	}
	dashboard.Update(tea.WindowSizeMsg{Width: 60, Height: 16})
	after := dashboard.View().Content
	assertDashboardFits(t, after, 60, 16)
	if !strings.Contains(after, "host-20.example.com") {
		t.Fatalf("resize hid the focused profile rule:\n%s", after)
	}
}

func TestSettingsResizeKeepsSelectedRowVisible(t *testing.T) {
	harness := apptest.NewHarness(t)
	longUnicode := layoutLongText()
	dashboard := layoutDashboard(t, harness, 120, 30)
	rows := make([]app.SettingEntry, 20)
	for index := range rows {
		rows[index] = app.SettingEntry{
			Key: fmt.Sprintf("setting-%02d", index), Value: longUnicode, Default: longUnicode,
			Description: longUnicode, Source: "file", Applies: "new sandboxes · restart", Editable: true,
		}
	}
	dashboard.openModal(&settingsModal{rows: rows, palette: &dashboard.palette})
	press := settingsKeys(dashboard)
	for range 15 {
		press(tea.KeyPressMsg{Code: tea.KeyDown})
		dashboard.View()
	}
	before := dashboard.View().Content
	if !strings.Contains(before, "setting-15") {
		t.Fatalf("selected setting was not visible before resize:\n%s", before)
	}
	dashboard.Update(tea.WindowSizeMsg{Width: 60, Height: 16})
	after := dashboard.View().Content
	assertDashboardFits(t, after, 60, 16)
	if !strings.Contains(after, "setting-15") {
		t.Fatalf("resize hid the selected setting row:\n%s", after)
	}
}

func TestPathModalKeepsInputAndHintWhileScrolling(t *testing.T) {
	harness := apptest.NewHarness(t)
	longUnicode := layoutLongText()
	for _, size := range layoutSizes {
		t.Run(fmt.Sprintf("%dx%d", size.width, size.height), func(t *testing.T) {
			dashboard := layoutDashboard(t, harness, size.width, size.height)
			prompt := "Select destination for " + strings.Repeat(longUnicode+"\n", 30) + "prompt-end"
			dialog := newPathInputModal(prompt, func(string) tea.Msg { return nil })
			dialog.input.SetValue("dest/" + strings.Repeat("ディレクトリ/", 20) + "end.go")
			dashboard.openModal(dialog)
			content := dashboard.View().Content
			assertDashboardFits(t, content, size.width, size.height)
			requireModalOverflowHint(t, dashboard, content)
			flat := flatLayout(content)
			for _, want := range []string{"Select destination", "end.go", "enter: confirm / esc / ctrl+d: cancel"} {
				if !strings.Contains(flat, want) {
					t.Fatalf("first frame lost %q:\n%s", want, content)
				}
			}
			dashboard.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
			typed := dashboard.View().Content
			if !strings.Contains(typed, "end.goj") {
				t.Fatalf("typing into the visible path input failed:\n%s", typed)
			}
			scrollModalToEnd(t, dashboard)
			bottom := dashboard.View().Content
			assertDashboardFits(t, bottom, size.width, size.height)
			bottomFlat := flatLayout(bottom)
			for _, want := range []string{"prompt-end", "end.goj", "enter: confirm / esc / ctrl+d: cancel"} {
				if !strings.Contains(bottomFlat, want) {
					t.Fatalf("last frame lost %q:\n%s", want, bottom)
				}
			}
		})
	}
}

func TestTypedConfirmModalKeepsHintAndInputWhileScrolling(t *testing.T) {
	harness := apptest.NewHarness(t)
	longUnicode := layoutLongText()
	for _, size := range layoutSizes {
		t.Run(fmt.Sprintf("%dx%d", size.width, size.height), func(t *testing.T) {
			dashboard := layoutDashboard(t, harness, size.width, size.height)
			prompt := "Reset sandbox " + strings.Repeat(longUnicode+"\n", 30) + "prompt-end"
			dashboard.openModal(newTypedConfirmModal(prompt, "api", func() tea.Msg { return nil }))
			content := dashboard.View().Content
			assertDashboardFits(t, content, size.width, size.height)
			requireModalOverflowHint(t, dashboard, content)
			flat := flatLayout(content)
			for _, want := range []string{"Reset sandbox", "type api to confirm", "enter: submit / esc / ctrl+d: cancel"} {
				if !strings.Contains(flat, want) {
					t.Fatalf("first frame lost %q:\n%s", want, content)
				}
			}
			dashboard.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
			dashboard.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
			invalid := dashboard.View().Content
			if !strings.Contains(flatLayout(invalid), "✖ type api to confirm") {
				t.Fatalf("invalid confirmation hint disappeared:\n%s", invalid)
			}
			scrollModalToEnd(t, dashboard)
			bottom := dashboard.View().Content
			assertDashboardFits(t, bottom, size.width, size.height)
			bottomFlat := flatLayout(bottom)
			for _, want := range []string{"prompt-end", "✖ type api to confirm", "enter: submit / esc / ctrl+d: cancel"} {
				if !strings.Contains(bottomFlat, want) {
					t.Fatalf("last frame lost %q:\n%s", want, bottom)
				}
			}
		})
	}
}

func TestFilterModalKeepsInputAndHintWhileScrolling(t *testing.T) {
	harness := apptest.NewHarness(t)
	longUnicode := layoutLongText()
	for _, size := range layoutSizes {
		t.Run(fmt.Sprintf("%dx%d", size.width, size.height), func(t *testing.T) {
			dashboard := layoutDashboard(t, harness, size.width, size.height)
			dialog := filterModal{title: "Filter " + strings.Repeat(longUnicode+"\n", 30) + "filter-end", input: newPromptInput()}
			dialog.input.SetValue("web")
			dashboard.openModal(dialog)
			content := dashboard.View().Content
			assertDashboardFits(t, content, size.width, size.height)
			requireModalOverflowHint(t, dashboard, content)
			flat := flatLayout(content)
			for _, want := range []string{"Filter", "web", "enter: apply / esc: clear / ctrl+d: cancel"} {
				if !strings.Contains(flat, want) {
					t.Fatalf("first frame lost %q:\n%s", want, content)
				}
			}
			dashboard.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
			typed := dashboard.View().Content
			if !strings.Contains(typed, "webj") {
				t.Fatalf("typing into the visible filter input failed:\n%s", typed)
			}
			scrollModalToEnd(t, dashboard)
			bottom := dashboard.View().Content
			assertDashboardFits(t, bottom, size.width, size.height)
			bottomFlat := flatLayout(bottom)
			for _, want := range []string{"filter-end", "webj", "enter: apply / esc: clear / ctrl+d: cancel"} {
				if !strings.Contains(bottomFlat, want) {
					t.Fatalf("last frame lost %q:\n%s", want, bottom)
				}
			}
		})
	}
}

func TestProfileRuleModalKeepsFieldsAndHintVisible(t *testing.T) {
	harness := apptest.NewHarness(t)
	longUnicode := layoutLongText()
	for _, size := range layoutSizes {
		t.Run(fmt.Sprintf("%dx%d", size.width, size.height), func(t *testing.T) {
			dashboard := layoutDashboard(t, harness, size.width, size.height)
			dialog := newProfileRuleModal(app.ProfileDetails{Name: strings.Repeat(longUnicode, 4)}, func(app.PolicyRule) error { return nil })
			dialog.problem = "Port must be a whole number (0–65535)."
			dashboard.openModal(dialog)
			content := dashboard.View().Content
			assertDashboardFits(t, content, size.width, size.height)
			flat := flatLayout(content)
			for _, want := range []string{
				"Action (allow/block):", "Host:", "Port (blank for any):", "Comment:",
				dialog.problem, "tab: next field / enter: save / esc / ctrl+d: cancel",
			} {
				if !strings.Contains(flat, want) {
					t.Fatalf("profile rule dialog lost %q:\n%s", want, content)
				}
			}
			if dashboard.modalOverflow > 0 {
				requireModalOverflowHint(t, dashboard, content)
				scrollModalToEnd(t, dashboard)
				bottom := dashboard.View().Content
				assertDashboardFits(t, bottom, size.width, size.height)
				if !strings.Contains(flatLayout(bottom), "tab: next field / enter: save / esc / ctrl+d: cancel") {
					t.Fatalf("profile rule hint scrolled away:\n%s", bottom)
				}
			}
		})
	}
}

func TestCredentialPanelKeepsFooterAndReachesLastRow(t *testing.T) {
	harness := apptest.NewHarness(t)
	longUnicode := layoutLongText()
	for _, size := range layoutSizes {
		t.Run(fmt.Sprintf("%dx%d", size.width, size.height), func(t *testing.T) {
			dashboard := layoutDashboard(t, harness, size.width, size.height)
			rows := make([]app.Credential, 20)
			for index := range rows {
				rows[index] = app.Credential{
					Name:     fmt.Sprintf("credential-%02d-%s", index, strings.Repeat(longUnicode, 2)),
					Provider: "anthropic", GrantedTo: []string{"a", "b"}, CreatedAt: time.Now(),
				}
			}
			dashboard.openModal(&credentialPanel{rows: rows, action: "Grant"})
			content := dashboard.View().Content
			assertDashboardFits(t, content, size.width, size.height)
			requireModalOverflowHint(t, dashboard, content)
			flat := flatLayout(content)
			for _, want := range []string{"Grant credential", "credential-00", "up/down: select · esc: back", "[e] Select"} {
				if !strings.Contains(flat, want) {
					t.Fatalf("credential panel first frame lost %q:\n%s", want, content)
				}
			}
			for range 19 {
				dashboard.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
				_ = dashboard.View()
			}
			bottom := dashboard.View().Content
			assertDashboardFits(t, bottom, size.width, size.height)
			bottomFlat := flatLayout(bottom)
			for _, want := range []string{"credential-19", "up/down: select · esc: back", "[e] Select"} {
				if !strings.Contains(bottomFlat, want) {
					t.Fatalf("credential panel lost %q after moving to the last row:\n%s", want, bottom)
				}
			}
		})
	}
}

func TestSettingsModalOverflowAdvertisesScroll(t *testing.T) {
	harness := apptest.NewHarness(t)
	longUnicode := layoutLongText()
	for _, size := range layoutSizes {
		t.Run(fmt.Sprintf("%dx%d", size.width, size.height), func(t *testing.T) {
			dashboard := layoutDashboard(t, harness, size.width, size.height)
			rows := make([]app.SettingEntry, 20)
			for index := range rows {
				rows[index] = app.SettingEntry{
					Key: fmt.Sprintf("setting-%02d", index), Value: strings.Repeat(longUnicode, 3), Default: longUnicode,
					Description: longUnicode, Source: "file", Applies: "new sandboxes · restart", Editable: true,
				}
			}
			dashboard.openModal(&settingsModal{rows: rows, palette: &dashboard.palette})
			content := dashboard.View().Content
			assertDashboardFits(t, content, size.width, size.height)
			requireModalOverflowHint(t, dashboard, content)
			flat := flatLayout(content)
			for _, want := range []string{"Settings", "setting-00", "[e] Edit"} {
				if !strings.Contains(flat, want) {
					t.Fatalf("settings first frame lost %q:\n%s", want, content)
				}
			}
			press := settingsKeys(dashboard)
			for range 15 {
				press(tea.KeyPressMsg{Code: tea.KeyDown})
				dashboard.View()
			}
			selected := dashboard.View().Content
			if !strings.Contains(selected, "setting-15") {
				t.Fatalf("selected settings row was not visible:\n%s", selected)
			}
			before := dashboard.modalOffset
			dashboard.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
			scrolled := dashboard.View().Content
			assertDashboardFits(t, scrolled, size.width, size.height)
			if dashboard.modalOffset <= before && before < dashboard.modalOverflow {
				t.Fatalf("pgdown did not scroll settings: offset=%d overflow=%d", dashboard.modalOffset, dashboard.modalOverflow)
			}
			requireModalOverflowHint(t, dashboard, scrolled)
			seenLast := false
			for range 100 {
				current := dashboard.View().Content
				assertDashboardFits(t, current, size.width, size.height)
				if strings.Contains(current, "setting-19") {
					seenLast = true
				}
				if dashboard.modalOffset >= dashboard.modalOverflow {
					break
				}
				dashboard.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
			}
			if !seenLast {
				t.Fatalf("settings could not reach the last row:\n%s", dashboard.View().Content)
			}
		})
	}
}

func TestWizardReviewPinsCreateControls(t *testing.T) {
	harness := apptest.NewHarness(t)
	longUnicode := layoutLongText()
	for _, size := range layoutSizes {
		t.Run(fmt.Sprintf("%dx%d", size.width, size.height), func(t *testing.T) {
			dashboard := layoutDashboard(t, harness, size.width, size.height)
			dialog := layoutWizard(createReview)
			dialog.repo = "/tmp/" + strings.Repeat(longUnicode, 20)
			dialog.options[optionName].SetValue("api")
			dialog.options[optionImage].SetValue("local/dev:1")
			dialog.profiles = []app.ProfileSummary{{Name: "offline", Offline: true}}
			dialog.formError = &domain.AppError{
				Code: "IMAGE_PULL_FAILED", Message: strings.Repeat("network timeout while pulling image: ", 3) + "request rejected",
				NextStep: "check the registry and retry",
			}
			dashboard.openModal(dialog)
			content := dashboard.View().Content
			assertDashboardFits(t, content, size.width, size.height)
			requireModalOverflowHint(t, dashboard, content)
			flat := flatLayout(content)
			for _, want := range []string{"Step 6/6 · Review", "IMAGE_PULL_FAILED", "retry", "[ Create ↵ ] / y: create / b: back / n or esc: cancel"} {
				if !strings.Contains(flat, want) {
					t.Fatalf("wizard review first frame lost %q:\n%s", want, content)
				}
			}
			scrollModalToEnd(t, dashboard)
			bottom := dashboard.View().Content
			assertDashboardFits(t, bottom, size.width, size.height)
			bottomFlat := flatLayout(bottom)
			for _, want := range []string{"No live host writes", "IMAGE_PULL_FAILED", "retry", "[ Create ↵ ] / y: create / b: back / n or esc: cancel"} {
				if !strings.Contains(bottomFlat, want) {
					t.Fatalf("wizard review last frame lost %q:\n%s", want, bottom)
				}
			}
		})
	}
}

func TestWizardSourceKeepsFilterAndHintVisible(t *testing.T) {
	harness := apptest.NewHarness(t)
	longUnicode := layoutLongText()
	for _, size := range layoutSizes {
		t.Run(fmt.Sprintf("%dx%d", size.width, size.height), func(t *testing.T) {
			dashboard := layoutDashboard(t, harness, size.width, size.height)
			dialog := layoutWizard(createSource)
			dialog.directory = "/tmp/" + strings.Repeat(longUnicode, 20)
			dialog.folders = []sourceFolder{{name: "alpha"}, {name: "beta", isGit: true}, {name: "gamma"}}
			dashboard.openModal(dialog)
			content := dashboard.View().Content
			assertDashboardFits(t, content, size.width, size.height)
			requireModalOverflowHint(t, dashboard, content)
			flat := flatLayout(content)
			for _, want := range []string{"Step 1/6 · Source", "Filter folders:", "type: filter / enter: open or use / space: use this folder"} {
				if !strings.Contains(flat, want) {
					t.Fatalf("wizard source first frame lost %q:\n%s", want, content)
				}
			}
			scrollModalToEnd(t, dashboard)
			bottom := dashboard.View().Content
			assertDashboardFits(t, bottom, size.width, size.height)
			bottomFlat := flatLayout(bottom)
			for _, want := range []string{"Use this folder", "Filter folders:", "type: filter / enter: open or use / space: use this folder"} {
				if !strings.Contains(bottomFlat, want) {
					t.Fatalf("wizard source last frame lost %q:\n%s", want, bottom)
				}
			}
		})
	}
}

func TestWizardOptionsKeepsFocusedFieldAndHintVisible(t *testing.T) {
	harness := apptest.NewHarness(t)
	for _, size := range layoutSizes {
		t.Run(fmt.Sprintf("%dx%d", size.width, size.height), func(t *testing.T) {
			dashboard := layoutDashboard(t, harness, size.width, size.height)
			dialog := layoutWizard(createOptions)
			dialog.optionIndex = optionCPUs
			dialog.problem = "Enter a whole number or leave blank for the runtime default."
			dashboard.openModal(dialog)
			content := dashboard.View().Content
			assertDashboardFits(t, content, size.width, size.height)
			flat := flatLayout(content)
			for _, want := range []string{
				"> CPUs:", "Blank CPUs or memory uses the runtime default.",
				"enter/tab: next field / shift+tab: back", dialog.problem,
			} {
				if !strings.Contains(flat, want) {
					t.Fatalf("wizard options lost %q:\n%s", want, content)
				}
			}
		})
	}
}

func TestLogsFullViewKeepsHeaderBoundedAndReachesEntries(t *testing.T) {
	harness := apptest.NewHarness(t)
	longUnicode := layoutLongText()
	for _, size := range layoutSizes {
		t.Run(fmt.Sprintf("%dx%d", size.width, size.height), func(t *testing.T) {
			dashboard := layoutDashboard(t, harness, size.width, size.height)
			region := viewport.New()
			region.SoftWrap = true
			logs := &logsModal{
				sandbox: app.SandboxView{ID: "sb", Name: strings.Repeat(longUnicode, 3)},
				region:  region, history: logHistory{limit: 100}, dirty: true, atEnd: true,
			}
			for index := range 30 {
				logs.history.append(fmt.Sprintf("logline-%02d %s", index, longUnicode))
			}
			dashboard.openModal(logs)
			content := dashboard.View().Content
			assertDashboardFits(t, content, size.width, size.height)
			flat := flatLayout(content)
			for _, want := range []string{"Logs:", "logline-29", "f follow", "pgup/pgdn scroll"} {
				if !strings.Contains(flat, want) {
					t.Fatalf("logs first frame lost %q:\n%s", want, content)
				}
			}
			dashboard.Update(tea.KeyPressMsg{Code: 'g', Text: "g"})
			top := dashboard.View().Content
			assertDashboardFits(t, top, size.width, size.height)
			if !strings.Contains(top, "logline-00") || strings.Contains(top, "logline-29") {
				t.Fatalf("g did not jump to the first log line:\n%s", top)
			}
			for range 100 {
				if strings.Contains(top, "logline-29") {
					break
				}
				dashboard.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
				top = dashboard.View().Content
			}
			if !strings.Contains(top, "logline-29") {
				t.Fatalf("logs could not scroll to the last entry:\n%s", top)
			}
			final := dashboard.View().Content
			assertDashboardFits(t, final, size.width, size.height)
			finalFlat := flatLayout(final)
			for _, want := range []string{"Logs:", "f follow", "pgup/pgdn scroll"} {
				if !strings.Contains(finalFlat, want) {
					t.Fatalf("logs lost %q after scrolling:\n%s", want, final)
				}
			}
		})
	}
}

func TestDashboardHelpAndHistoryReachFinalEntryAtMinimumSize(t *testing.T) {
	harness := apptest.NewHarness(t)
	longUnicode := layoutLongText()
	t.Run("help", func(t *testing.T) {
		dashboard := layoutDashboard(t, harness, 60, 16)
		dashboard.openModal(dashboard.helpDialog())
		sawDialogs := false
		var content string
		for range 40 {
			content = dashboard.View().Content
			assertDashboardFits(t, content, 60, 16)
			if strings.Contains(content, "Dialogs") {
				sawDialogs = true
			}
			region := &dashboard.topModal().(*scrollModal).region
			if region.AtBottom() {
				break
			}
			dashboard.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
		}
		final := dashboard.View().Content
		if !sawDialogs || !strings.Contains(flatLayout(final), "credentials in Settings") {
			t.Fatalf("help did not reach the dialog hints:\n%s", final)
		}
		if !strings.Contains(final, "Help:") || !strings.Contains(final[strings.LastIndex(final, "\n")+1:], "pgup/pgdn scroll") {
			t.Fatalf("help lost its title or scroll hint:\n%s", final)
		}
	})
	t.Run("history", func(t *testing.T) {
		dashboard := layoutDashboard(t, harness, 60, 16)
		for index := 1; index <= 50; index++ {
			dashboard.Update(statusMessage(fmt.Sprintf("notice %02d %s", index, longUnicode)))
		}
		dashboard.Update(tea.KeyPressMsg{Code: '!', Text: "!"})
		initial := dashboard.View().Content
		for range 40 {
			content := dashboard.View().Content
			assertDashboardFits(t, content, 60, 16)
			region := &dashboard.topModal().(*scrollModal).region
			if region.AtBottom() {
				break
			}
			dashboard.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
		}
		final := dashboard.View().Content
		if !strings.Contains(initial, "notice 50") || !strings.Contains(final, "notice 01") {
			t.Fatalf("history did not reach its oldest entry:\n%s", final)
		}
		if !strings.Contains(final, "Notification history") || !strings.Contains(final[strings.LastIndex(final, "\n")+1:], "pgup/pgdn scroll") {
			t.Fatalf("history lost its title or scroll hint:\n%s", final)
		}
	})
}

func TestDashboardConfirmWithItemsAndNotificationsFitsAndScrolls(t *testing.T) {
	harness := apptest.NewHarness(t)
	longUnicode := layoutLongText()
	for _, size := range layoutSizes {
		t.Run(fmt.Sprintf("%dx%d", size.width, size.height), func(t *testing.T) {
			dashboard := layoutDashboard(t, harness, size.width, size.height)
			dashboard.Update(errorMessage{errors.New("错误-" + strings.Repeat("runtime unavailable ", 20))})
			items := make([]string, 20)
			for index := range items {
				items[index] = fmt.Sprintf("- sandbox-%02d %s", index, longUnicode)
			}
			dashboard.openModal(confirmModal{
				prompt: "Prune 20 stopped sandbox(es)?\nReclaims stopped-sandbox state, including sandbox changes.\nOnly the sandboxes listed below that are still stopped will be pruned:",
				items:  items,
				action: "Prune", destructive: true,
				confirm: func() tea.Msg { return nil },
			})
			content := dashboard.View().Content
			assertDashboardFits(t, content, size.width, size.height)
			requireModalOverflowHint(t, dashboard, content)
			seen := make(map[int]bool)
			for range 300 {
				flat := flatLayout(content)
				for _, want := range []string{"Prune 20 stopped sandbox(es)?", "[y] Prune", "[n] cancel (default)"} {
					if !strings.Contains(flat, want) {
						t.Fatalf("pinned confirmation text %q scrolled away:\n%s", want, content)
					}
				}
				for index := range items {
					if strings.Contains(flat, fmt.Sprintf("sandbox-%02d", index)) {
						seen[index] = true
					}
				}
				if dashboard.modalOffset >= dashboard.modalOverflow {
					break
				}
				before := dashboard.modalOffset
				dashboard.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
				content = dashboard.View().Content
				if dashboard.modalOffset <= before && dashboard.modalOffset < dashboard.modalOverflow {
					t.Fatalf("pgdown did not advance prune preview from offset %d", before)
				}
			}
			for index := range items {
				if !seen[index] {
					t.Fatalf("candidate sandbox-%02d was unreachable at %dx%d", index, size.width, size.height)
				}
			}
		})
	}
}

func TestDashboardNoColorKeepsControlsVisibleAndFits(t *testing.T) {
	harness := apptest.NewHarness(t)
	longUnicode := layoutLongText()
	for _, size := range layoutSizes {
		t.Run(fmt.Sprintf("%dx%d", size.width, size.height), func(t *testing.T) {
			dashboard := newModel(t.Context(), harness.Services)
			dashboard.Update(tea.ColorProfileMsg{Profile: colorprofile.ASCII})
			dashboard.Update(tea.WindowSizeMsg{Width: size.width, Height: size.height})
			dashboard.Update(errorMessage{errors.New("错误-" + strings.Repeat("runtime unavailable ", 20))})
			prompt := "Destination for " + strings.Repeat(longUnicode+"\n", 30) + "prompt-end"
			dialog := newPathInputModal(prompt, func(string) tea.Msg { return nil })
			dialog.input.SetValue("dest.go")
			dashboard.openModal(dialog)
			content := dashboard.View().Content
			assertDashboardFits(t, content, size.width, size.height)
			if strings.ContainsRune(content, '\x1b') {
				t.Fatal("NO_COLOR frame contains ANSI escapes")
			}
			requireModalOverflowHint(t, dashboard, content)
			flat := flatLayout(content)
			for _, want := range []string{"dest.go", "enter: confirm / esc / ctrl+d: cancel"} {
				if !strings.Contains(flat, want) {
					t.Fatalf("NO_COLOR frame lost %q:\n%s", want, content)
				}
			}
			dashboard.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
			typed := dashboard.View().Content
			if !strings.Contains(typed, "dest.goj") {
				t.Fatalf("typing failed without color:\n%s", typed)
			}
			before := dashboard.modalOffset
			dashboard.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
			after := dashboard.View().Content
			assertDashboardFits(t, after, size.width, size.height)
			if dashboard.modalOffset <= before && before < dashboard.modalOverflow {
				t.Fatalf("scrolling failed without color: offset=%d overflow=%d", dashboard.modalOffset, dashboard.modalOverflow)
			}
			if strings.ContainsRune(after, '\x1b') {
				t.Fatal("scrolled NO_COLOR frame contains ANSI escapes")
			}
		})
	}
}

func TestDashboardTooSmallBlocksHiddenConfirmation(t *testing.T) {
	harness := apptest.NewHarness(t)
	for _, test := range []struct {
		name  string
		modal func() modal
	}{
		{"confirm", func() modal {
			return confirmModal{
				prompt: "Delete hidden sandbox?", action: "Delete", destructive: true,
				confirm: func() tea.Msg { return statusMessage("hidden confirm fired") },
			}
		}},
		{"typed", func() modal {
			return newTypedConfirmModal("Reset hidden sandbox?", "hidden", func() tea.Msg {
				return statusMessage("hidden typed confirmation fired")
			})
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			dashboard := newModel(t.Context(), harness.Services)
			dashboard.Update(tea.WindowSizeMsg{Width: 40, Height: 12})
			dashboard.openModal(test.modal())
			initial := dashboard.View().Content
			if !strings.Contains(initial, "Terminal too small (need 60×16)") || strings.Contains(initial, "hidden") {
				t.Fatalf("size guard did not hide the pending confirmation:\n%s", initial)
			}
			_, command := dashboard.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
			if command != nil {
				t.Fatalf("hidden confirmation produced command: %T", command())
			}
			after := dashboard.View().Content
			if !strings.Contains(after, "Terminal too small (need 60×16)") || dashboard.topModal() == nil {
				t.Fatalf("hidden confirmation changed state:\n%s", after)
			}
			dashboard.Update(tea.KeyPressMsg{Code: 'q', Text: "q"})
			quitView := dashboard.View().Content
			if !strings.Contains(quitView, "Quit Beetle Box? Sandboxes keep running.") ||
				!strings.Contains(quitView, "Terminal too small (need 60×16)") {
				t.Fatalf("safe quit path missing below minimum size:\n%s", quitView)
			}
			_, quit := dashboard.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
			if quit == nil {
				t.Fatal("q then y did not quit below minimum size")
			}
			if _, ok := quit().(tea.QuitMsg); !ok {
				t.Fatalf("quit command = %T; want tea.QuitMsg", quit())
			}
		})
	}
}
