// Mouse routing uses terminal-cell bounds from the last rendered frame. It
// sends the same actions as the keyboard and never targets a covered view.
package tui

import (
	"slices"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
)

const doubleClickInterval = 450 * time.Millisecond

func (box hitBox) contains(mouse tea.Mouse) bool {
	return mouse.X >= box.left && mouse.X < box.left+box.width &&
		mouse.Y >= box.top && mouse.Y < box.top+box.height
}

func (box hitBox) translated(origin hitBox) hitBox {
	box.left += origin.left
	box.top += origin.top
	return box
}

func (dashboard *model) click(mouse tea.MouseClickMsg) tea.Cmd {
	previousClick := dashboard.lastCardClick
	dashboard.lastCardClick = cardClick{}
	hits := dashboard.hits
	if mouse.Button != tea.MouseLeft || dashboard.tooSmall() || hits.context != dashboard.dialogContext {
		return nil
	}
	if dashboard.topModal() != nil {
		for _, button := range hits.buttons {
			if button.box.contains(mouse.Mouse()) {
				_, command := dashboard.Update(tea.KeyPressMsg{Code: button.key, Text: string(button.key)})
				return command
			}
		}
		return nil
	}
	for index, area := range hits.tabs {
		if area.contains(mouse.Mouse()) {
			dashboard.dialogContext++
			return dashboard.activateTab(index)
		}
	}
	if hits.tab != dashboard.activeTab || !hits.body.contains(mouse.Mouse()) {
		return nil
	}
	sandboxes, ok := dashboard.tabs[dashboard.activeTab].(*sandboxesTab)
	if !ok {
		return nil
	}
	for _, card := range hits.cards {
		if !card.box.contains(mouse.Mouse()) {
			continue
		}
		if card.id == "" {
			previous := sandboxes.selection()
			sandboxes.selected = len(sandboxes.visible)
			dashboard.dialogContext++
			return tea.Batch(sandboxes.refreshSelection(previous),
				scopeDialogResults(sandboxes.openCreate(), dashboard.dialogContext))
		}
		index := slices.IndexFunc(sandboxes.visible, func(sandbox app.SandboxView) bool { return sandbox.ID == card.id })
		if index < 0 {
			return nil
		}
		previous := sandboxes.selection()
		if sandboxes.selected != index {
			dashboard.dialogContext++
			sandboxes.selected = index
		}
		selection := sandboxes.refreshSelection(previous)
		now := dashboard.now()
		if elapsed := now.Sub(previousClick.at); previousClick.id == card.id && elapsed >= 0 && elapsed <= doubleClickInterval {
			return tea.Batch(selection, sandboxes.openShell(card.id))
		}
		dashboard.lastCardClick = cardClick{id: card.id, at: now}
		return selection
	}
	return nil
}

func (dashboard *model) scroll(mouse tea.MouseWheelMsg) tea.Cmd {
	dashboard.lastCardClick = cardClick{}
	hits := dashboard.hits
	if dashboard.tooSmall() || hits.context != dashboard.dialogContext || !hits.body.contains(mouse.Mouse()) {
		return nil
	}
	direction := 1
	switch mouse.Button {
	case tea.MouseWheelUp:
		direction = -1
	case tea.MouseWheelDown:
	default:
		return nil
	}
	if dialog := dashboard.topModal(); dialog != nil {
		if !hits.dialog.contains(mouse.Mouse()) {
			return nil
		}
		switch dialog.(type) {
		case *scrollModal, *logsModal:
			return dashboard.updateModal(len(dashboard.modals)-1, mouse)
		}
		dashboard.modalOffset = min(dashboard.modalOverflow, max(0, dashboard.modalOffset+3*direction))
		return nil
	}
	if dashboard.activeTab != hits.tab {
		return nil
	}
	move := 'j'
	if direction < 0 {
		move = 'k'
	}
	_, command := dashboard.Update(tea.KeyPressMsg{Code: move, Text: string(move)})
	return command
}
