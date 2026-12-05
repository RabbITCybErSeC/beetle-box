package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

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
