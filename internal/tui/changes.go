package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

const (
	changesGuestWorkspace = "/workspace"
	changesStoppedNotice  = "Resume the sandbox before exporting or copying files."
)

type changesTab struct {
	tabDisplay
	ctx       context.Context
	workspace *app.WorkspaceService
	sandboxID string

	review      app.ChangeSet
	loaded      bool
	loading     bool
	unavailable string
	request     uint64
	cursor      int
	marked      map[string]bool
	marksLost   bool
	detail      viewport.Model
	detailTitle string
	detailPath  string
	exporting   bool
	copying     bool
}

type changesReviewedMessage struct {
	request uint64
	review  app.ChangeSet
	err     error
}

type changesExportedMessage struct {
	request        app.ExportChangesRequest
	result         app.ExportResult
	err            error
	contextChanged bool
}

type changesExportRequestedMessage struct {
	request app.ExportChangesRequest
}

type changesCopiedMessage struct {
	sandboxID      string
	copyOut        app.CopyOutRequest
	result         app.CopyResult
	err            error
	contextChanged bool
}

func newChangesTab(ctx context.Context, workspace *app.WorkspaceService) tab {
	detail := viewport.New()
	detail.MouseWheelEnabled = false
	detail.SetHorizontalStep(4)
	return &changesTab{ctx: ctx, workspace: workspace, detail: detail}
}

func (changes *changesTab) title() string { return "Changes & Export" }

func (changes *changesTab) init() tea.Cmd {
	if changes.sandboxID == "" || changes.loading {
		return nil
	}
	changes.loading = true
	changes.unavailable = ""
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
			changes.unavailable = ""
			changes.detailTitle = ""
			changes.detailPath = ""
			changes.cursor = 0
			changes.marked = nil
			changes.marksLost = false
			changes.review = app.ChangeSet{}
			changes.detail.SetContent("")
		}
	case changesReviewedMessage:
		if message.request == changes.request {
			changes.loading = false
			if message.err != nil {
				changes.resetReview()
				var appError *domain.AppError
				if errors.As(message.err, &appError) && appError.Code == "SANDBOX_NOT_RUNNING" {
					changes.unavailable = "Sandbox is not running — resume it on the Sandboxes tab to review changes"
					return changes, nil
				}
				return changes, func() tea.Msg { return errorMessage{err: message.err} }
			}
			previousPath := changes.pathAtCursor()
			hadMarks, detailPath := len(changes.marked) > 0, changes.detailPath
			changes.unavailable = ""
			changes.review = message.review
			if hadMarks || changes.marksLost {
				marked := make(map[string]bool, len(changes.marked))
				for _, change := range changes.review.Changes {
					if changes.marked[change.Path] && markRefusal(change) == "" {
						marked[change.Path] = true
					}
				}
				changes.marked = marked
				// Never let a refresh that drops every mark silently turn a
				// marked export into an all-files export.
				changes.marksLost = len(marked) == 0
			}
			changes.loaded = true
			if index := changes.indexOfPath(previousPath); index >= 0 {
				changes.cursor = index
			} else {
				changes.cursor = min(changes.cursor, max(0, changes.rowCount()-1))
			}
			if detailPath != "" {
				if changes.openDiffForPath(detailPath) {
					return changes, nil
				}
				changes.detailTitle = ""
				changes.detailPath = ""
				changes.detail.SetContent("")
				return changes, func() tea.Msg {
					return statusMessage("Diff closed — that path changed in the refreshed review")
				}
			}
		}
	case changesExportedMessage:
		changes.exporting = false
		return changes, changes.finishExport(message)
	case changesCopiedMessage:
		changes.copying = false
		return changes, changes.finishCopy(message)
	case app.CopyInRequest:
		if message.SandboxID == changes.sandboxID && !changes.copying {
			changes.copying = true
			return changes, func() tea.Msg {
				result, err := changes.workspace.CopyIn(changes.ctx, message)
				return changesCopiedMessage{sandboxID: message.SandboxID, result: result, err: err}
			}
		}
	case app.CopyOutRequest:
		if message.SandboxID == changes.sandboxID && !changes.copying {
			changes.copying = true
			return changes, func() tea.Msg {
				result, err := changes.workspace.CopyOut(changes.ctx, message)
				return changesCopiedMessage{sandboxID: message.SandboxID, copyOut: message, result: result, err: err}
			}
		}
	case tea.KeyPressMsg:
		if changes.detailTitle != "" {
			switch message.String() {
			case "esc":
				changes.detailTitle = ""
				changes.detailPath = ""
			case "n", "]":
				changes.moveDetail(1)
			case "p", "[":
				changes.moveDetail(-1)
			default:
				var command tea.Cmd
				changes.detail, command = changes.detail.Update(message)
				return changes, command
			}
			return changes, nil
		}
		if changes.sandboxID != "" && message.String() == "e" && !changes.loaded {
			notice := "Workspace changes are not loaded yet."
			if changes.loading {
				notice = "Workspace changes are still loading."
			} else if changes.unavailable != "" {
				notice = changesStoppedNotice
			}
			return changes, func() tea.Msg { return statusMessage(notice) }
		}
		if changes.sandboxID != "" && changes.unavailable != "" {
			switch message.String() {
			case "c", "C":
				return changes, func() tea.Msg { return statusMessage(changesStoppedNotice) }
			}
		}
		if message.String() == "e" && changes.sandboxID != "" {
			if changes.exporting {
				return changes, func() tea.Msg { return statusMessage("Export is already running — wait for it to finish") }
			}
			if changes.copying {
				return changes, func() tea.Msg { return statusMessage("Copy is still running — wait for it to finish") }
			}
			if changes.loading {
				return changes, func() tea.Msg { return statusMessage("Workspace review is still updating — wait before exporting") }
			}
			if changes.marksLost {
				return changes, func() tea.Msg {
					return statusMessage("Your marked files changed in the refresh — mark files again or press A to export all")
				}
			}
			request := app.ExportChangesRequest{
				SandboxID:     changes.sandboxID,
				ReviewID:      changes.review.ReviewID,
				RequireReview: true,
			}
			for _, change := range changes.review.Changes {
				if changes.marked[change.Path] {
					request.Paths = append(request.Paths, change.Path)
				}
			}
			if len(request.Paths) == 0 && changes.markableCount() == 0 {
				return changes, func() tea.Msg {
					return statusMessage("No exportable files in this review")
				}
			}
			title := changes.exportPromptTitle(len(request.Paths))
			return changes, func() tea.Msg {
				return newPathInputModal(title, func(path string) tea.Msg {
					request.DestPath = path
					return changesExportRequestedMessage{request: request}
				})
			}
		}
		if changes.sandboxID != "" {
			switch message.String() {
			case "c", "C":
				if changes.copying {
					return changes, func() tea.Msg { return statusMessage("Copy is already running — wait for it to finish") }
				}
				if changes.exporting {
					return changes, func() tea.Msg { return statusMessage("Export is already running — wait for it to finish") }
				}
			}
		}
		if changes.sandboxID != "" && !changes.copying && !changes.exporting {
			switch message.String() {
			case "c":
				return changes, changes.promptCopyOut()
			case "C":
				return changes, changes.promptCopyIn()
			}
		}
		if changes.rowCount() == 0 {
			return changes, nil
		}
		switch message.String() {
		case "space":
			return changes, changes.toggleMark()
		case "A":
			changes.toggleAllMarks()
		case "up", "k":
			changes.cursor = max(0, changes.cursor-1)
		case "down", "j":
			changes.cursor = min(changes.rowCount()-1, changes.cursor+1)
		case "enter":
			changes.openDiff()
		}
	case changesExportRequestedMessage:
		if message.request.SandboxID == changes.sandboxID && !changes.exporting && changes.loaded && !changes.loading {
			if message.request.ReviewID != changes.review.ReviewID {
				return changes, func() tea.Msg {
					return statusMessage("Review changed before the export started — reopen export from the current review")
				}
			}
			changes.exporting = true
			return changes, changes.export(message.request)
		}
	}
	return changes, nil
}

func (changes *changesTab) keyHelp() []keyHelp {
	if changes.detailTitle != "" {
		if changes.detailTitle == "Diff" {
			return []keyHelp{
				{key: "esc", description: "back"}, {key: "n/p", description: "next/prev"},
				{key: "left/right", description: "scroll diff"}, {key: "j/k", description: "scroll lines"},
			}
		}
		return []keyHelp{{key: "esc", description: "back"}}
	}
	if changes.sandboxID == "" || !changes.loaded || changes.unavailable != "" {
		return nil
	}
	var help []keyHelp
	if changes.rowCount() > 0 {
		help = append(help, keyHelp{key: "j/k", description: "move"})
		if changes.cursor < len(changes.review.Changes) && markRefusal(changes.review.Changes[changes.cursor]) == "" {
			help = append(help, keyHelp{key: "space", description: "mark"})
		}
		help = append(help, keyHelp{key: "enter", description: "diff"})
	}
	if changes.markableCount() > 0 && !changes.marksLost && !changes.exporting && !changes.loading && !changes.copying {
		help = append(help, keyHelp{key: "e", description: "export"})
	}
	if changes.markableCount() > 0 {
		help = append(help, keyHelp{key: "A", description: "mark all/none"})
	}
	if !changes.copying && !changes.exporting {
		help = append(help, keyHelp{key: "c", description: "copy out"}, keyHelp{key: "C", description: "copy in"})
	}
	return help
}

func (changes *changesTab) view(width, height int) string {
	palette := changes.colors()
	switch {
	case changes.sandboxID == "":
		return "Select a sandbox on the Sandboxes tab"
	case changes.detailTitle != "":
		// Scrolling in update uses the size the detail was last drawn at.
		changes.detail.SetWidth(max(1, width))
		changes.detail.SetHeight(max(1, height-2))
		title := changes.detailTitle
		if title == "Diff" && changes.rowCount() > 0 {
			title = fmt.Sprintf("%s %d of %d", title, min(changes.cursor, changes.rowCount()-1)+1, changes.rowCount())
		}
		if changes.exporting {
			title += " — exporting…"
		}
		if changes.copying {
			title += " — copying…"
		}
		return palette.accent.Render(title) + " — esc: back\n\n" + changes.detail.View()
	case !changes.loaded && changes.loading:
		return "Reviewing workspace changes…"
	case !changes.loaded && changes.unavailable != "":
		return changes.unavailable
	case !changes.loaded:
		return "Workspace changes unavailable — ctrl+r: retry"
	}

	header := changes.headerLines(width)
	if changes.rowCount() == 0 {
		return strings.Join(append(header, "No workspace changes"), "\n")
	}
	visibleRows := max(1, height-len(header))
	start := max(0, changes.cursor-visibleRows+1)
	lines := append([]string{}, header...)
	for index := start; index < min(start+visibleRows, changes.rowCount()); index++ {
		marker := "  "
		if index == changes.cursor {
			marker = "> "
		}
		if index < len(changes.review.Changes) {
			change := changes.review.Changes[index]
			if changes.marked[change.Path] {
				marker += palette.accent.Render("[x]") + " "
			}
			prefix := marker + palette.changeBadge(change) + " "
			path := clipPathTail(safeText(change.Path), max(1, width-lipgloss.Width(prefix)))
			lines = append(lines, ansi.Truncate(prefix+path, max(1, width), "…"))
		} else {
			entry := changes.review.Unsupported[index-len(changes.review.Changes)]
			prefix := marker + palette.changeBadge(app.FileChange{}) + " "
			suffix := " — " + safeText(entry.Reason)
			pathRoom := width - lipgloss.Width(prefix) - lipgloss.Width(suffix)
			if pathRoom < 8 {
				suffix = ansi.Truncate(suffix, max(0, width-lipgloss.Width(prefix)-8), "…")
				pathRoom = width - lipgloss.Width(prefix) - lipgloss.Width(suffix)
			}
			path := clipPathTail(safeText(entry.Path), max(1, pathRoom))
			lines = append(lines, ansi.Truncate(prefix+path+suffix, max(1, width), "…"))
		}
	}
	return strings.Join(lines, "\n")
}

func (changes *changesTab) headerLines(width int) []string {
	palette := changes.colors()
	added, modified, deleted, unsupported := changes.reviewCounts()
	baseline := shortCommit(changes.review.Snapshot.Commit)
	if baseline == "" {
		baseline = "unknown"
	}
	context := fmt.Sprintf("%s  Sandbox %s · baseline %s",
		palette.changedBadge(len(changes.review.Changes)), safeText(changes.sandboxID), baseline)
	counts := fmt.Sprintf("%s %d  %s %d  %s %d  %s %d",
		palette.changeBadge(app.FileChange{Kind: "added"}), added,
		palette.changeBadge(app.FileChange{Kind: "modified"}), modified,
		palette.changeBadge(app.FileChange{Kind: "deleted"}), deleted,
		palette.changeBadge(app.FileChange{}), unsupported)
	position := fmt.Sprintf("[MARKED %d of %d]", len(changes.marked), changes.markableCount())
	if changes.rowCount() > 0 {
		position += fmt.Sprintf("  row %d of %d", min(changes.cursor, changes.rowCount()-1)+1, changes.rowCount())
	}
	if changes.loading {
		position += "  refreshing…"
	}
	if changes.exporting {
		position += "  exporting…"
	}
	if changes.copying {
		position += "  copying…"
	}
	width = max(1, width)
	lines := []string{
		ansi.Truncate(context, width, "…"),
		ansi.Truncate(counts, width, "…"),
		ansi.Truncate(position, width, "…"),
	}
	return lines
}

func (changes *changesTab) reviewCounts() (added, modified, deleted, unsupported int) {
	for _, change := range changes.review.Changes {
		switch change.Kind {
		case "added":
			added++
		case "modified":
			modified++
		case "deleted":
			deleted++
		}
	}
	return added, modified, deleted, len(changes.review.Unsupported)
}

func clipPathTail(path string, width int) string {
	if width <= 0 {
		return ""
	}
	if lipgloss.Width(path) <= width {
		return path
	}
	if width == 1 {
		return "…"
	}
	return ansi.TruncateLeft(path, lipgloss.Width(path)-width+1, "…")
}

func (changes *changesTab) moveDetail(delta int) {
	next := changes.cursor + delta
	if changes.detailTitle != "Diff" || next < 0 || next >= changes.rowCount() || next == changes.cursor {
		return
	}
	changes.cursor = next
	if path := changes.pathAtCursor(); path != "" {
		changes.openDiffForPath(path)
	}
}

func (changes *changesTab) rowCount() int {
	return len(changes.review.Changes) + len(changes.review.Unsupported)
}

func (changes *changesTab) toggleMark() tea.Cmd {
	changes.marksLost = false
	if changes.cursor >= len(changes.review.Changes) {
		entry := changes.review.Unsupported[changes.cursor-len(changes.review.Changes)]
		return func() tea.Msg { return statusMessage("Cannot mark " + entry.Path + ": " + entry.Reason) }
	}
	change := changes.review.Changes[changes.cursor]
	if reason := markRefusal(change); reason != "" {
		return func() tea.Msg { return statusMessage("Cannot mark " + change.Path + ": " + reason) }
	}
	if changes.marked[change.Path] {
		delete(changes.marked, change.Path)
	} else {
		if changes.marked == nil {
			changes.marked = make(map[string]bool)
		}
		changes.marked[change.Path] = true
	}
	return nil
}

func (changes *changesTab) toggleAllMarks() {
	changes.marksLost = false
	if len(changes.marked) == changes.markableCount() {
		changes.marked = nil
		return
	}
	changes.marked = make(map[string]bool)
	for _, change := range changes.review.Changes {
		if markRefusal(change) == "" {
			changes.marked[change.Path] = true
		}
	}
}

func (changes *changesTab) markableCount() int {
	count := 0
	for _, change := range changes.review.Changes {
		if markRefusal(change) == "" {
			count++
		}
	}
	return count
}

func markRefusal(change app.FileChange) string {
	switch {
	case change.Kind == "deleted":
		return "deleted files cannot be exported"
	case change.IsBinary:
		return "binary changes cannot be exported"
	default:
		return ""
	}
}

func (changes *changesTab) openDiff() {
	if path := changes.pathAtCursor(); path != "" {
		changes.openDiffForPath(path)
	}
}

// openDiffForPath reopens the detail from the current review, so a refresh never
// keeps showing a diff computed from the previous review contents.
func (changes *changesTab) openDiffForPath(path string) bool {
	for _, change := range changes.review.Changes {
		if change.Path != path {
			continue
		}
		content := change.UnifiedDiff
		if change.IsBinary {
			content = "binary file — binary changes cannot be exported"
		}
		changes.detailPath = path
		changes.detail.SoftWrap = false
		changes.openDetail("Diff", detailLines(path, content))
		return true
	}
	for _, entry := range changes.review.Unsupported {
		if entry.Path != path {
			continue
		}
		content := entry.Reason
		if entry.Reason == "binary_file_unsupported" {
			content = "binary file — " + entry.Reason
		}
		changes.detailPath = path
		changes.detail.SoftWrap = false
		changes.openDetail("Diff", detailLines(path, content))
		return true
	}
	return false
}

func detailLines(path, content string) []string {
	lines := []string{safeText(path)}
	for line := range strings.SplitSeq(strings.TrimSuffix(content, "\n"), "\n") {
		lines = append(lines, safeText(line))
	}
	return lines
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
		if message.contextChanged || request.SandboxID != changes.sandboxID || request.Overwrite ||
			!errors.As(message.err, &appError) || appError.Code != "OVERWRITE_REQUIRED" {
			return reportError
		}
		prompt := safeText(appError.Message) + "\nAllow overwriting existing files in " +
			safeText(request.DestPath) + "?"
		return tea.Batch(reportError, func() tea.Msg {
			return confirmModal{prompt: prompt, action: "Overwrite", destructive: true, confirm: func() tea.Msg {
				retry := request
				retry.Overwrite = true
				return changesExportRequestedMessage{request: retry}
			}}
		})
	}
	if message.contextChanged || request.SandboxID != changes.sandboxID {
		return func() tea.Msg {
			return successMessage(fmt.Sprintf("Export complete: %d exported, %d skipped, %d unsupported — %s",
				len(message.result.Exported), len(message.result.Skipped), len(message.result.Unsupported), request.DestPath))
		}
	}

	lines := []string{"Destination: " + safeText(request.DestPath)}
	for _, section := range []struct {
		label string
		paths []string
	}{{"Exported:", message.result.Exported}, {"Skipped:", message.result.Skipped}} {
		lines = append(lines, section.label)
		for _, path := range section.paths {
			lines = append(lines, "  "+safeText(path))
		}
		if len(section.paths) == 0 {
			lines = append(lines, "  (none)")
		}
	}
	lines = append(lines, "Unsupported:")
	for _, entry := range message.result.Unsupported {
		lines = append(lines, "  "+safeText(entry.Path)+" — "+safeText(entry.Reason))
	}
	if len(message.result.Unsupported) == 0 {
		lines = append(lines, "  (none)")
	}
	changes.detail.SoftWrap = true
	changes.detailPath = ""
	changes.openDetail("Export result", lines)
	return func() tea.Msg { return successMessage("Export results ready") }
}

func (changes *changesTab) promptCopyOut() tea.Cmd {
	sandboxID := changes.sandboxID
	var selectedPath string
	switch {
	case changes.cursor < len(changes.review.Changes):
		selectedPath = changes.review.Changes[changes.cursor].Path
	case changes.cursor < changes.rowCount():
		selectedPath = changes.review.Unsupported[changes.cursor-len(changes.review.Changes)].Path
	}
	return func() tea.Msg {
		dialog := newPathInputModal("Guest path to copy out from "+sandboxID, func(guestPath string) tea.Msg {
			guest := changesGuestPath(guestPath)
			if guest == "" {
				return errorMessage{&domain.AppError{
					Code:    "INVALID_PATH",
					Message: "Use e (Export) to export the whole workspace; Copy out requires a file or subdirectory inside /workspace.",
				}}
			}
			return newPathInputModal("Host destination", func(hostPath string) tea.Msg {
				root, relative, err := splitCopyOutDestination(hostPath)
				if err != nil {
					return errorMessage{err: err}
				}
				return app.CopyOutRequest{
					SandboxID:   sandboxID,
					GuestPath:   guest,
					HostRoot:    root,
					HostRelPath: relative,
					NoInput:     true,
				}
			})
		})
		if selectedPath != "" && safeText(selectedPath) == selectedPath {
			dialog.input.SetValue(changesGuestWorkspace + "/" + selectedPath)
		}
		return dialog
	}
}

// changesGuestPath trims trailing slashes and strips the guest workspace prefix.
// The bare root maps to empty so copy-out can refuse it instead of copying the
// whole workspace.
func changesGuestPath(raw string) string {
	guestPath := strings.TrimRight(raw, "/")
	if guestPath == changesGuestWorkspace {
		return ""
	}
	return strings.TrimPrefix(guestPath, changesGuestWorkspace+"/")
}

func (changes *changesTab) promptCopyIn() tea.Cmd {
	sandboxID := changes.sandboxID
	return func() tea.Msg {
		return newPathInputModal("Host file or folder to copy in", func(hostPath string) tea.Msg {
			root, relative, err := splitChangesHostPath(hostPath)
			if err != nil {
				return errorMessage{err: err}
			}
			dialog := newPathInputModal("Guest destination folder in "+sandboxID, func(guestPath string) tea.Msg {
				return confirmModal{
					prompt: fmt.Sprintf("Copy %s to %s:%s?\nCopies into the sandbox only. Your checkout is not changed.",
						safeText(hostPath), safeText(sandboxID), safeText(guestPath)),
					action: "Copy in",
					confirm: func() tea.Msg {
						return app.CopyInRequest{
							SandboxID: sandboxID, HostRoot: root, HostRelPath: relative, GuestDestDir: guestPath,
						}
					},
				}
			})
			dialog.input.SetValue(changesGuestWorkspace)
			return dialog
		})
	}
}

func splitChangesHostPath(raw string) (string, string, error) {
	if raw == "~" || strings.HasPrefix(raw, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", "", err
		}
		raw = home + strings.TrimPrefix(raw, "~")
	}
	// Keep traversal intact so the app rejects it rather than copying to a cleaned target.
	if slices.Contains(strings.Split(strings.ReplaceAll(raw, "\\", "/"), "/"), "..") {
		root, err := os.Getwd()
		return root, raw, err
	}
	absolute, err := filepath.Abs(raw)
	if err != nil {
		return "", "", err
	}
	return filepath.Dir(absolute), filepath.Base(absolute), nil
}

// splitCopyOutDestination treats an existing directory as the destination root, so
// copy-out keeps the source name inside it instead of replacing the directory itself.
func splitCopyOutDestination(raw string) (string, string, error) {
	root, relative, err := splitChangesHostPath(raw)
	if err != nil || relative == "" {
		return root, relative, err
	}
	absolute := filepath.Join(root, relative)
	if info, statErr := os.Stat(absolute); statErr == nil && info.IsDir() {
		return absolute, "", nil
	}
	return root, relative, nil
}

func (changes *changesTab) finishCopy(message changesCopiedMessage) tea.Cmd {
	stale := message.contextChanged || message.sandboxID != changes.sandboxID
	if message.err != nil {
		var appError *domain.AppError
		if errors.As(message.err, &appError) && appError.Code == "CAP_EXCEEDED" {
			withLimits := *appError
			withLimits.NextStep = "Copy limits: 50,000 entries, 64 MiB per file, 512 MiB total"
			message.err = &withLimits
		}
		reportError := func() tea.Msg { return errorMessage{err: message.err} }
		request := message.copyOut
		if stale || request.SandboxID == "" || request.Overwrite ||
			appError == nil || appError.Code != "OVERWRITE_REQUIRED" {
			return reportError
		}
		prompt := safeText(appError.Message) + "\nAllow overwriting existing files at " +
			safeText(filepath.Join(request.HostRoot, request.HostRelPath)) + "?"
		return tea.Batch(reportError, func() tea.Msg {
			return confirmModal{prompt: prompt, action: "Overwrite", destructive: true, confirm: func() tea.Msg {
				request.Overwrite = true
				return request
			}}
		})
	}
	summary := fmt.Sprintf("Copied %d file(s) (%d bytes)", len(message.result.Files), message.result.Bytes)
	if !stale {
		lines := make([]string, 1, len(message.result.Files)+1)
		lines[0] = summary
		for _, path := range message.result.Files {
			lines = append(lines, safeText(path))
		}
		changes.detail.SoftWrap = true
		changes.detailPath = ""
		changes.openDetail("Copy result", lines)
	}
	return func() tea.Msg { return successMessage(summary) }
}

func (changes *changesTab) resetReview() {
	changes.loaded = false
	changes.unavailable = ""
	changes.review = app.ChangeSet{}
	changes.detailTitle = ""
	changes.detailPath = ""
	changes.detail.SetContent("")
	changes.cursor = 0
	changes.marked = nil
	changes.marksLost = false
}

func (changes *changesTab) pathAtCursor() string {
	if changes.cursor < len(changes.review.Changes) {
		return changes.review.Changes[changes.cursor].Path
	}
	index := changes.cursor - len(changes.review.Changes)
	if index >= 0 && index < len(changes.review.Unsupported) {
		return changes.review.Unsupported[index].Path
	}
	return ""
}

func (changes *changesTab) indexOfPath(path string) int {
	if path == "" {
		return -1
	}
	for index, change := range changes.review.Changes {
		if change.Path == path {
			return index
		}
	}
	for index, entry := range changes.review.Unsupported {
		if entry.Path == path {
			return len(changes.review.Changes) + index
		}
	}
	return -1
}

func (changes *changesTab) exportPromptTitle(markedFiles int) string {
	scope := fmt.Sprintf("all %d supported file(s)", changes.markableCount())
	if markedFiles > 0 {
		scope = fmt.Sprintf("%d marked file(s)", markedFiles)
	}
	baseline := shortCommit(changes.review.Snapshot.Commit)
	if baseline == "" {
		baseline = "baseline"
	}
	return fmt.Sprintf("Export destination: %s from %s @ %s", scope, changes.sandboxID, baseline)
}

func shortCommit(commit string) string {
	if len(commit) > 7 {
		return commit[:7]
	}
	return commit
}

func (changes *changesTab) openDetail(title string, lines []string) {
	changes.detailTitle = title
	changes.detail.SetContentLines(lines)
	changes.detail.GotoTop()
	changes.detail.SetXOffset(0)
}
