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
	detail      viewport.Model
	detailTitle string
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
			changes.cursor = 0
			changes.marked = nil
			changes.review = app.ChangeSet{}
			changes.detail.SetContent("")
		}
	case changesReviewedMessage:
		if message.request == changes.request {
			changes.loading = false
			if message.err != nil {
				var appError *domain.AppError
				if errors.As(message.err, &appError) && appError.Code == "SANDBOX_NOT_RUNNING" {
					changes.loaded = false
					changes.review = app.ChangeSet{}
					changes.detailTitle = ""
					changes.cursor = 0
					changes.marked = nil
					changes.detail.SetContent("")
					changes.unavailable = "Sandbox is not running — resume it on the Sandboxes tab to review changes"
					return changes, nil
				}
				return changes, func() tea.Msg { return errorMessage{err: message.err} }
			}
			changes.unavailable = ""
			changes.review = message.review
			if len(changes.marked) > 0 {
				marked := make(map[string]bool, len(changes.marked))
				for _, change := range changes.review.Changes {
					if changes.marked[change.Path] && markRefusal(change) == "" {
						marked[change.Path] = true
					}
				}
				changes.marked = marked
			}
			changes.loaded = true
			changes.cursor = min(changes.cursor, max(0, changes.rowCount()-1))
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
			if message.String() == "esc" {
				changes.detailTitle = ""
			} else {
				var command tea.Cmd
				changes.detail, command = changes.detail.Update(message)
				return changes, command
			}
			return changes, nil
		}
		if changes.sandboxID != "" && message.String() == "e" && !changes.loaded {
			notice := "Workspace changes are not loaded yet."
			if changes.unavailable != "" {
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
		if message.String() == "e" && changes.sandboxID != "" && !changes.exporting {
			request := app.ExportChangesRequest{SandboxID: changes.sandboxID}
			for _, change := range changes.review.Changes {
				if changes.marked[change.Path] {
					request.Paths = append(request.Paths, change.Path)
				}
			}
			return changes, func() tea.Msg {
				return newPathInputModal("Export destination for "+request.SandboxID, func(path string) tea.Msg {
					request.DestPath = path
					return changesExportRequestedMessage{request: request}
				})
			}
		}
		if changes.sandboxID != "" && !changes.copying {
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
		if message.request.SandboxID == changes.sandboxID && !changes.exporting {
			changes.exporting = true
			return changes, changes.export(message.request)
		}
	}
	return changes, nil
}

func (changes *changesTab) keyHelp() []keyHelp {
	return []keyHelp{
		{key: "j/k", description: "move"},
		{key: "enter", description: "diff"},
		{key: "left/right", description: "scroll diff"},
		{key: "e", description: "export"},
		{key: "space", description: "mark"},
		{key: "A", description: "mark all/none"},
		{key: "c", description: "copy out"},
		{key: "C", description: "copy in"},
		{key: "esc", description: "back"},
	}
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
		return palette.accent.Render(changes.detailTitle) + " — esc: back\n\n" + changes.detail.View()
	case !changes.loaded && changes.loading:
		return "Reviewing workspace changes…"
	case !changes.loaded && changes.unavailable != "":
		return changes.unavailable
	case !changes.loaded:
		return "Workspace changes unavailable — ctrl+r: retry"
	}

	header := palette.changedBadge(len(changes.review.Changes)) + palette.accent.Render(
		fmt.Sprintf(" vs baseline  [MARKED %d of %d]", len(changes.marked), changes.markableCount()))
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
			if changes.marked[change.Path] {
				marker += palette.accent.Render("[x]") + " "
			}
			lines = append(lines, marker+palette.changeBadge(change)+" "+safeText(change.Path))
		} else {
			entry := changes.review.Unsupported[index-len(changes.review.Changes)]
			lines = append(lines, marker+palette.changeBadge(app.FileChange{})+" "+safeText(entry.Path)+" — "+safeText(entry.Reason))
		}
	}
	return strings.Join(lines, "\n")
}

func (changes *changesTab) rowCount() int {
	return len(changes.review.Changes) + len(changes.review.Unsupported)
}

func (changes *changesTab) toggleMark() tea.Cmd {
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

	lines := []string{safeText(path)}
	for line := range strings.SplitSeq(strings.TrimSuffix(content, "\n"), "\n") {
		lines = append(lines, safeText(line))
	}
	changes.detail.SoftWrap = false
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
		changes.openDetail("Copy result", lines)
	}
	return func() tea.Msg { return successMessage(summary) }
}

func (changes *changesTab) openDetail(title string, lines []string) {
	changes.detailTitle = title
	changes.detail.SetContentLines(lines)
	changes.detail.GotoTop()
	changes.detail.SetXOffset(0)
}
