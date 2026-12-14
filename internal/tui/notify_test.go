package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/app/apptest"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

func TestDashboardNotificationExpiryAndDismissal(t *testing.T) {
	dashboard := newModel(t.Context(), apptest.NewHarness(t).Services)
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	dashboard.now = func() time.Time { return now }
	dashboard.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	dashboard.Update(statusMessage("oldest info"))
	dashboard.Update(errorMessage{&domain.AppError{
		Code: "PROXY_UNSUPPORTED", Message: "proxy unavailable", NextStep: "choose offline",
	}})
	dashboard.Update(successMessage("saved successfully"))
	dashboard.Update(statusMessage("latest info"))

	screen := dashboard.View().Content
	if strings.Contains(screen, "oldest info") || strings.Index(screen, "latest info") >= strings.Index(screen, "saved successfully") {
		t.Fatal("toasts are not capped at three or newest-first")
	}
	now = now.Add(4 * time.Second)
	screen = dashboard.View().Content
	if strings.Contains(screen, "latest info") || strings.Contains(screen, "saved successfully") ||
		!strings.Contains(screen, "[ERROR PROXY_UNSUPPORTED] proxy unavailable — next: choose offline") {
		t.Fatal("transient toasts or sticky errors expired incorrectly")
	}
	now = now.Add(6 * time.Second)
	dashboard.Update(confirmModal{prompt: "Any dialog"})
	dashboard.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if !strings.Contains(dashboard.View().Content, "next: choose offline") {
		t.Fatal("closing a dialog dismissed the error toast")
	}
	dashboard.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if strings.Contains(dashboard.View().Content, "choose offline") {
		t.Fatal("esc did not dismiss the error toast")
	}
}

func TestDashboardNotificationsNormalizeWhitespaceAndCapToastLines(t *testing.T) {
	dashboard := newModel(t.Context(), apptest.NewHarness(t).Services)
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	dashboard.now = func() time.Time { return now }
	dashboard.Update(tea.WindowSizeMsg{Width: 80, Height: 30})
	dashboard.Update(statusMessage("first line\nsecond\tline"))
	if view := dashboard.View().Content; !strings.Contains(view, "first line second line") || strings.Contains(view, `first line\nsecond`) {
		t.Fatalf("multi-line notification was not normalized:\n%s", view)
	}

	long := strings.Repeat("narrow toast word ", 20)
	dashboard.Update(statusMessage(long))
	log := &notificationLog{active: []notification{{text: long, createdAt: now}}}
	toasts := log.renderToasts(now, dashboard.palette, 40, 10)
	if lines := strings.Count(toasts, "\n") + 1; lines > 2 {
		t.Fatalf("active toast rendered %d lines; want at most 2:\n%s", lines, toasts)
	}
	if !strings.Contains(toasts, "…") {
		t.Fatalf("truncated toast did not mark the cut line:\n%s", toasts)
	}
	history := dashboard.notifications.history[len(dashboard.notifications.history)-1].text
	if lipgloss.Width(history) <= 80 {
		t.Fatalf("history entry lost the full toast text: %q", history)
	}
}

func TestDashboardDuplicateErrorsDoNotSpamHistoryOrReturnAfterDismissal(t *testing.T) {
	dashboard := newModel(t.Context(), apptest.NewHarness(t).Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 80, Height: 20})
	first := &domain.AppError{Code: "RUNTIME_UNAVAILABLE", Message: "runtime is down"}
	dashboard.Update(errorMessage{first})
	dashboard.Update(errorMessage{first})
	if len(dashboard.notifications.history) != 1 || len(dashboard.notifications.active) != 1 {
		t.Fatalf("duplicate error appended history or toasts: history=%d active=%d",
			len(dashboard.notifications.history), len(dashboard.notifications.active))
	}

	dashboard.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	dashboard.Update(errorMessage{first})
	if len(dashboard.notifications.history) != 1 || len(dashboard.notifications.active) != 0 {
		t.Fatal("a dismissed error returned on the next poll")
	}

	second := &domain.AppError{Code: "PROXY_UNREACHABLE", Message: "proxy stopped"}
	dashboard.Update(errorMessage{second})
	if len(dashboard.notifications.active) != 1 {
		t.Fatal("a different error did not reset the dismissal guard")
	}
	dashboard.Update(errorMessage{first})
	if len(dashboard.notifications.active) != 2 {
		t.Fatal("the first error stayed dismissed after a different error arrived")
	}
}

func TestDashboardDismissedErrorSurvivesKeysAndManualRefreshRestoresIt(t *testing.T) {
	dashboard := newModel(t.Context(), apptest.NewHarness(t).Services)
	dashboard.tabs[0] = dashboardTestTab{stubTab{label: "Sandboxes"}}
	dashboard.Update(tea.WindowSizeMsg{Width: 80, Height: 20})
	failure := &domain.AppError{Code: "RUNTIME_UNAVAILABLE", Message: "runtime is down"}
	dashboard.Update(errorMessage{failure})
	dashboard.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if len(dashboard.notifications.active) != 0 {
		t.Fatal("esc did not dismiss the poll error")
	}
	for _, pressed := range []tea.KeyPressMsg{
		{Code: 'j', Text: "j"},
		{Code: tea.KeyTab},
	} {
		dashboard.Update(pressed)
		dashboard.Update(errorMessage{failure})
		if len(dashboard.notifications.active) != 0 {
			t.Fatalf("%s resurrected the dismissed poll error", pressed.String())
		}
	}
	dashboard.Update(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
	dashboard.Update(errorMessage{failure})
	if len(dashboard.notifications.active) != 1 {
		t.Fatal("ctrl+r did not re-enable reporting for the dismissed error")
	}
}

func TestRenderToastsKeepsEllipsisWhenOnlyOneLineFits(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	text := strings.Repeat("a", 15) + " " + strings.Repeat("b", 15) + " " + strings.Repeat("c", 15)
	log := &notificationLog{active: []notification{{text: text, createdAt: now}}}
	for room, wantLines := range map[int]int{1: 1, 2: 2} {
		toasts := log.renderToasts(now, dashboardTheme, 20, room)
		if lines := len(strings.Split(toasts, "\n")); lines != wantLines {
			t.Fatalf("room %d rendered %d lines; want %d:\n%s", room, lines, wantLines, toasts)
		}
		if !strings.Contains(toasts, "…") {
			t.Fatalf("room %d dropped the truncation marker:\n%s", room, toasts)
		}
	}
}

func TestDashboardTickPausesTabPollingWhileModalOpen(t *testing.T) {
	dashboard := newModel(t.Context(), apptest.NewHarness(t).Services)
	dashboard.tabs[0] = dashboardTestTab{stubTab{label: "Sandboxes"}}
	dashboard.refreshInterval = time.Nanosecond
	dashboard.Update(confirmModal{prompt: "dialog"})
	_, command := dashboard.Update(tickMessage{generation: dashboard.refreshGeneration})
	if command == nil {
		t.Fatal("tick stopped rescheduling while a modal was open")
	}
	if result := command(); result != (tickMessage{generation: dashboard.refreshGeneration}) {
		t.Fatalf("tick commands = %#v; want only the next refresh timer", result)
	}
}

func TestDashboardEscDismissesToastBeforeClearingFilter(t *testing.T) {
	dashboard := newModel(t.Context(), apptest.NewHarness(t).Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 80, Height: 20})
	sandboxes := dashboard.tabs[0].(*sandboxesTab)
	sandboxes.filter = "api"
	dashboard.Update(errorMessage{&domain.AppError{Code: "RUNTIME_UNAVAILABLE", Message: "runtime is down"}})
	dashboard.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if len(dashboard.notifications.active) != 0 || sandboxes.filter != "api" {
		t.Fatalf("first esc dismissed=%t filter=%q; want toast gone and filter kept",
			len(dashboard.notifications.active) == 0, sandboxes.filter)
	}
	dashboard.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if sandboxes.filter != "" {
		t.Fatalf("second esc left filter %q; want it cleared", sandboxes.filter)
	}
}

func TestDashboardResumeClearsActiveErrors(t *testing.T) {
	dashboard := newModel(t.Context(), apptest.NewHarness(t).Services)
	dashboard.Update(errorMessage{&domain.AppError{Code: "RUNTIME_UNAVAILABLE", Message: "runtime is down"}})
	_, event := dashboard.Update(sandboxLifecycleMessage{sandbox: app.SandboxView{ID: "api", Phase: domain.PhaseRunning}})
	if len(dashboard.notifications.active) != 0 {
		t.Fatal("successful resume left the stale error toast active")
	}
	if event == nil {
		t.Fatal("resume event was consumed instead of reaching the tabs")
	}
}

func TestDashboardNotificationHistoryIsBoundedScrollableAndRedacted(t *testing.T) {
	dashboard := newModel(t.Context(), apptest.NewHarness(t).Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 80, Height: 20})
	for index := 1; index <= 50; index++ {
		dashboard.Update(statusMessage(fmt.Sprintf("notice %02d", index)))
	}
	const secret = "test-value-not-for-display"
	dashboard.Update(errorMessage{&domain.AppError{
		Code: "TEST_ERROR", Message: "Operation failed",
		Err: fmt.Errorf("private cause: %v", domain.NewSecret(secret)),
	}})
	assertRedacted := func() {
		t.Helper()
		view := dashboard.View().Content
		if !strings.Contains(view, "[REDACTED]") || strings.Contains(view, secret) || strings.Contains(view, "private cause") {
			t.Fatal("notification did not show only the redaction marker for the private cause")
		}
	}
	assertRedacted()
	dashboard.Update(tea.KeyPressMsg{Code: '!', Text: "!"})
	if !strings.Contains(dashboard.View().Content, "Notification history") {
		t.Fatal("! did not open notification history")
	}
	dashboard.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	dashboard.Update(tea.KeyPressMsg{Code: '!'})
	assertRedacted()
	for range 10 {
		dashboard.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	}
	screen := dashboard.View().Content
	if !strings.Contains(screen, "notice 02") || strings.Contains(screen, "notice 01") {
		t.Fatal("history did not scroll through exactly the latest 50 items")
	}
}
