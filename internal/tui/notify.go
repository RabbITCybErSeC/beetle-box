// Notifications retain sanitized display text only. Expiry and dismissal affect
// toasts, not the bounded history opened from the dashboard with !.
package tui

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

const (
	toastLifetime  = 4 * time.Second
	toastLimit     = 3
	toastLineLimit = 2
	historyLimit   = 50
)

type notificationLevel uint8

const (
	notificationInfo notificationLevel = iota
	notificationSuccess
	notificationError
)

type notification struct {
	level     notificationLevel
	text      string
	nextStep  string
	createdAt time.Time
}

type notificationLog struct {
	active    []notification
	history   []notification
	dismissed map[string]struct{}
}

type notificationExpiredMessage struct{}

func (dashboard *model) notify(entry notification) tea.Cmd {
	entry.text, entry.nextStep = safeText(collapseWhitespace(entry.text)), safeText(collapseWhitespace(entry.nextStep))
	entry.createdAt = dashboard.now()
	log := &dashboard.notifications
	log.expire(entry.createdAt)
	if entry.level == notificationError {
		signature := entry.signature()
		if _, dismissed := log.dismissed[signature]; dismissed {
			return nil
		}
		// A different error proves the previous failure is stale; allow it again.
		log.dismissed = nil
		for _, active := range log.active {
			if active.level == notificationError && active.signature() == signature {
				return nil
			}
		}
	} else {
		log.dismissed = nil
	}
	log.history = append(log.history, entry)
	if len(log.history) > historyLimit {
		log.history = slices.Delete(log.history, 0, len(log.history)-historyLimit)
	}
	// Repeated refresh errors should not stack copies of the same sticky toast.
	log.active = slices.DeleteFunc(log.active, func(active notification) bool {
		return active.level == entry.level && active.text == entry.text && active.nextStep == entry.nextStep
	})
	log.active = append(log.active, entry)
	if entry.level == notificationError {
		return nil
	}
	return tea.Tick(toastLifetime, func(time.Time) tea.Msg { return notificationExpiredMessage{} })
}

func collapseWhitespace(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

func errorNotification(err error) notification {
	entry := notification{level: notificationError}
	var appError *domain.AppError
	if errors.As(err, &appError) && appError != nil {
		entry.text = fmt.Sprintf("[ERROR %s] %s", appError.Code, appError.Message)
		entry.nextStep = appError.NextStep
		// Causes may carry implementation details. Preserve only the explicit redaction marker.
		const marker = "[REDACTED]"
		if appError.Err != nil && strings.Contains(appError.Err.Error(), marker) && !strings.Contains(entry.text, marker) {
			entry.text += " " + marker
		}
	} else {
		entry.text = fmt.Sprintf("[ERROR] %v", err)
	}
	return entry
}

func formatError(err error) string {
	return errorNotification(err).message()
}

func (entry notification) message() string {
	if entry.nextStep != "" {
		return entry.text + " — next: " + entry.nextStep
	}
	return entry.text
}

func (entry notification) expired(now time.Time) bool {
	return entry.level != notificationError && !now.Before(entry.createdAt.Add(toastLifetime))
}

func (entry notification) signature() string {
	return entry.text + "\x00" + entry.nextStep
}

func (log *notificationLog) expire(now time.Time) {
	log.active = slices.DeleteFunc(log.active, func(entry notification) bool { return entry.expired(now) })
}

func (log *notificationLog) dismissError() bool {
	for index := len(log.active) - 1; index >= 0; index-- {
		if log.active[index].level != notificationError {
			continue
		}
		if log.dismissed == nil {
			log.dismissed = make(map[string]struct{})
		}
		log.dismissed[log.active[index].signature()] = struct{}{}
		log.active = slices.Delete(log.active, index, index+1)
		return true
	}
	return false
}

func (log *notificationLog) clearErrors() {
	log.active = slices.DeleteFunc(log.active, func(entry notification) bool {
		return entry.level == notificationError
	})
	log.dismissed = nil
}

func (log *notificationLog) resetDismissed() {
	log.dismissed = nil
}

func (log *notificationLog) renderToasts(now time.Time, palette theme, width, room int) string {
	var toasts []string
	for index := len(log.active) - 1; index >= 0 && len(toasts) < toastLimit && room > 0; index-- {
		entry := log.active[index]
		if entry.expired(now) {
			continue
		}
		style, text := palette.accent, entry.message()
		switch entry.level {
		case notificationSuccess:
			style = palette.info
		case notificationError:
			style, text = palette.danger, "✖ "+text
		}
		wrapped := lipgloss.Wrap(text, max(1, width), "")
		lines := strings.Split(wrapped, "\n")
		limit := min(toastLineLimit, room)
		if len(lines) > limit {
			lines = lines[:limit]
			last := len(lines) - 1
			lines[last] = ansi.Truncate(lines[last], max(1, width-1), "") + "…"
		}
		wrapped = fitContent(strings.Join(lines, "\n"), width, room)
		room -= lipgloss.Height(wrapped)
		toasts = append(toasts, lipgloss.PlaceHorizontal(width, lipgloss.Right,
			style.Render(wrapped)))
	}
	return strings.Join(toasts, "\n")
}

func (log *notificationLog) historyDialog() *scrollModal {
	lines := make([]string, 0, len(log.history))
	for index := len(log.history) - 1; index >= 0; index-- {
		lines = append(lines, log.history[index].message())
	}
	if len(lines) == 0 {
		lines = append(lines, "No notifications yet")
	}
	region := viewport.New()
	region.SoftWrap = true
	region.SetContentLines(lines)
	return &scrollModal{title: "Notification history", region: region, closeKey: "!"}
}
