package tui

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

type changesTab struct {
	ctx       context.Context
	workspace *app.WorkspaceService
	sandboxID string

	review      app.ChangeSet
	loaded      bool
	loading     bool
	request     uint64
	cursor      int
	detail      viewport.Model
	detailTitle string
	exporting   bool
}

type changesReviewedMessage struct {
	request uint64
	review  app.ChangeSet
	err     error
}

type changesExportedMessage struct {
	request app.ExportChangesRequest
	result  app.ExportResult
	err     error
}

type changesExportRequestedMessage struct {
	request app.ExportChangesRequest
}

func newChangesTab(ctx context.Context, workspace *app.WorkspaceService) tab {
	detail := viewport.New()
	detail.MouseWheelEnabled = false
	detail.SetHorizontalStep(4)
	return &changesTab{ctx: ctx, workspace: workspace, detail: detail}
}

func (*changesTab) title() string { return "Changes & Export" }

func (changes *changesTab) init() tea.Cmd {
	if changes.sandboxID == "" || changes.loading {
		return nil
	}
	changes.loading = true
	changes.request++
	ctx, workspace, sandboxID, request := changes.ctx, changes.workspace, changes.sandboxID, changes.request
	return func() tea.Msg {
		review, err := workspace.ReviewChanges(ctx, sandboxID)
		return changesReviewedMessage{request: request, review: review, err: err}
	}
}

func (changes *changesTab) update(message tea.Msg) (tab, tea.Cmd) {
	switch message := message.(type) {
	case sandboxSelectedMessage:
		if message.id != changes.sandboxID {
			changes.sandboxID = message.id
			changes.request++
			changes.loading, changes.loaded = false, false
			changes.detailTitle = ""
			changes.cursor = 0
			changes.review = app.ChangeSet{}
			changes.detail.SetContent("")
		}
	case changesReviewedMessage:
		if message.request == changes.request {
			changes.loading = false
			if message.err == nil {
				changes.review = message.review
				changes.loaded = true
				changes.cursor = min(changes.cursor, max(0, changes.rowCount()-1))
			}
		}
		if message.err != nil {
			return changes, func() tea.Msg { return errorMessage{err: message.err} }
		}
	case changesExportedMessage:
		changes.exporting = false
		return changes, changes.finishExport(message)
	case tea.WindowSizeMsg:
		changes.detail.SetWidth(max(1, message.Width))
		changes.detail.SetHeight(max(1, message.Height-7))
	case tea.KeyPressMsg:
		if changes.detailTitle != "" {
			if message.String() == "esc" {
				changes.detailTitle = ""
			} else {
				var command tea.Cmd
				changes.detail, command = changes.detail.Update(message)
				return changes, command
			}
			return changes, nil
		}
		if message.String() == "e" && changes.sandboxID != "" && !changes.exporting {
			sandboxID := changes.sandboxID
			return changes, func() tea.Msg {
				return newPathInputModal("Export destination for "+escapeChangeLine(sandboxID), func(path string) tea.Msg {
					return changesExportRequestedMessage{request: app.ExportChangesRequest{SandboxID: sandboxID, DestPath: path}}
				})
			}
		}
		if changes.rowCount() == 0 {
			return changes, nil
		}
		switch message.String() {
		case "up", "k":
			changes.cursor = max(0, changes.cursor-1)
		case "down", "j":
			changes.cursor = min(changes.rowCount()-1, changes.cursor+1)
		case "enter":
			changes.openDiff()
		}
	case changesExportRequestedMessage:
		if message.request.SandboxID == changes.sandboxID && !changes.exporting {
			changes.exporting = true
			return changes, changes.export(message.request)
		}
	}
	return changes, nil
}

func (*changesTab) keyHelp() []keyHelp {
	return []keyHelp{
		{key: "up/down or k/j", description: "Move selection or scroll detail"},
		{key: "enter", description: "Open diff"},
		{key: "left/right", description: "Scroll detail horizontally"},
		{key: "e", description: "Export changes from the list"},
		{key: "esc", description: "Return to changes"},
	}
}

func (changes *changesTab) view(width, height int) string {
	switch {
	case changes.sandboxID == "":
		return "Select a sandbox on the Sandboxes tab"
	case changes.detailTitle != "":
		detail := changes.detail
		detail.SetWidth(max(1, width))
		detail.SetHeight(max(1, height-2))
		return changes.detailTitle + " — esc: back\n\n" + detail.View()
	case !changes.loaded && changes.loading:
		return "Reviewing workspace changes…"
	case !changes.loaded:
		return "Workspace changes unavailable — r: retry"
	}

	header := changedBadge(len(changes.review.Changes)) + " vs baseline"
	if changes.rowCount() == 0 {
		return header + "\nNo workspace changes"
	}

	visibleRows := max(1, height-1)
	start := max(0, changes.cursor-visibleRows+1)
	lines := []string{header}
	for index := start; index < min(start+visibleRows, changes.rowCount()); index++ {
		marker := "  "
		if index == changes.cursor {
			marker = "> "
		}
		if index < len(changes.review.Changes) {
			change := changes.review.Changes[index]
			lines = append(lines, marker+changeBadge(change)+" "+escapeChangeLine(change.Path))
		} else {
			entry := changes.review.Unsupported[index-len(changes.review.Changes)]
			lines = append(lines, marker+"[UNSUPPORTED] "+escapeChangeLine(entry.Path)+" — "+escapeChangeLine(entry.Reason))
		}
	}
	return strings.Join(lines, "\n")
}

func (changes *changesTab) rowCount() int {
	return len(changes.review.Changes) + len(changes.review.Unsupported)
}

func (changes *changesTab) openDiff() {
	var path, content string
	if changes.cursor < len(changes.review.Changes) {
		change := changes.review.Changes[changes.cursor]
		path, content = change.Path, change.UnifiedDiff
		if change.IsBinary {
			content = "binary file"
		}
	} else {
		entry := changes.review.Unsupported[changes.cursor-len(changes.review.Changes)]
		path, content = entry.Path, entry.Reason
		if entry.Reason == "binary_file_unsupported" {
			content = "binary file"
		}
	}

	lines := []string{escapeChangeLine(path)}
	for line := range strings.SplitSeq(strings.TrimSuffix(content, "\n"), "\n") {
		lines = append(lines, escapeChangeLine(line))
	}
	changes.openDetail("Diff", lines)
}

func (changes *changesTab) export(request app.ExportChangesRequest) tea.Cmd {
	ctx, workspace := changes.ctx, changes.workspace
	return func() tea.Msg {
		result, err := workspace.Export(ctx, request)
		return changesExportedMessage{request: request, result: result, err: err}
	}
}

func (changes *changesTab) finishExport(message changesExportedMessage) tea.Cmd {
	request := message.request
	if message.err != nil {
		reportError := func() tea.Msg { return errorMessage{err: message.err} }
		var appError *domain.AppError
		if request.SandboxID != changes.sandboxID || request.Overwrite ||
			!errors.As(message.err, &appError) || appError.Code != "OVERWRITE_REQUIRED" {
			return reportError
		}
		prompt := escapeChangeLine(appError.Message) + "\nAllow overwriting existing files in " +
			escapeChangeLine(request.DestPath) + "?"
		return tea.Batch(reportError, func() tea.Msg {
			return confirmModal{prompt: prompt, confirm: func() tea.Msg {
				retry := request
				retry.Overwrite = true
				return changesExportRequestedMessage{request: retry}
			}}
		})
	}
	if request.SandboxID != changes.sandboxID {
		return nil
	}

	lines := []string{"Destination: " + escapeChangeLine(request.DestPath)}
	for _, section := range []struct {
		label string
		paths []string
	}{{"Exported:", message.result.Exported}, {"Skipped:", message.result.Skipped}} {
		lines = append(lines, section.label)
		for _, path := range section.paths {
			lines = append(lines, "  "+escapeChangeLine(path))
		}
		if len(section.paths) == 0 {
			lines = append(lines, "  (none)")
		}
	}
	lines = append(lines, "Unsupported:")
	for _, entry := range message.result.Unsupported {
		lines = append(lines, "  "+escapeChangeLine(entry.Path)+" — "+escapeChangeLine(entry.Reason))
	}
	if len(message.result.Unsupported) == 0 {
		lines = append(lines, "  (none)")
	}
	changes.openDetail("Export result", lines)
	return func() tea.Msg { return statusMessage("Export results ready") }
}

func (changes *changesTab) openDetail(title string, lines []string) {
	changes.detailTitle = title
	changes.detail.SetContentLines(lines)
	changes.detail.GotoTop()
	changes.detail.SetXOffset(0)
}

func escapeChangeLine(line string) string {
	if !strings.ContainsFunc(line, func(symbol rune) bool { return !strconv.IsPrint(symbol) }) {
		return line
	}
	// Render guest-supplied controls as text, never as terminal instructions.
	var escaped strings.Builder
	for _, symbol := range line {
		if strconv.IsPrint(symbol) {
			escaped.WriteRune(symbol)
		} else {
			quoted := strconv.QuoteRune(symbol)
			escaped.WriteString(quoted[1 : len(quoted)-1])
		}
	}
	return escaped.String()
}
