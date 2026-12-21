package tui

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
	teatest "github.com/charmbracelet/x/exp/teatest/v2"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/app/apptest"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

func TestChangesShowsSelectionHint(t *testing.T) {
	program := startChangesDashboard(t, apptest.NewHarness(t))
	program.Type("3")
	waitForText(t, program, "[3 Changes & Export]")
	final := finishSandboxesTest(t, program)
	if !strings.Contains(final.View().Content, "Select a sandbox on the Sandboxes tab") {
		t.Fatal("Changes did not show the selection hint")
	}
}

func TestLateExportResultNotifiesWithoutOpeningDetail(t *testing.T) {
	dashboard := newModel(t.Context(), apptest.NewHarness(t).Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	dashboard.activeTab = 2
	changes := dashboard.tabs[2].(*changesTab)
	changes.sandboxID, changes.exporting = "test-id", true
	context := dashboard.dialogContext
	dashboard.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	dialog := newTypedConfirmModal("Reset sandbox?", "test-id", nil)
	dashboard.Update(dialog)
	_, rendered := dashboard.Update(dialogResult{context: context, message: changesExportedMessage{
		request: app.ExportChangesRequest{SandboxID: "test-id", DestPath: "/test-export"},
		result:  app.ExportResult{Exported: []string{"changed.txt"}},
	}})
	deliverDashboardCommand(dashboard, rendered)
	if changes.detailTitle != "" || changes.exporting {
		t.Fatal("abandoned export changed the active view or failed to finish")
	}
	if _, ok := dashboard.topModal().(typedConfirmModal); !ok ||
		!strings.Contains(dashboard.View().Content, "Export complete") {
		t.Fatal("late export did not preserve the open modal and report its outcome")
	}
}

func TestStaleExportRequestDoesNotExport(t *testing.T) {
	for _, covered := range []bool{false, true} {
		t.Run(fmt.Sprintf("covered=%t", covered), func(t *testing.T) {
			dashboard := newModel(t.Context(), apptest.NewHarness(t).Services)
			dashboard.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
			dashboard.activeTab = 2
			changes := dashboard.tabs[2].(*changesTab)
			changes.sandboxID = "test-id"
			context := dashboard.dialogContext
			if covered {
				dashboard.Update(newTypedConfirmModal("Reset sandbox?", "test-id", nil))
				context = dashboard.dialogContext
			} else {
				dashboard.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
			}
			_, command := dashboard.Update(dialogResult{context: context, message: changesExportRequestedMessage{
				request: app.ExportChangesRequest{SandboxID: "test-id", DestPath: "/test-export"},
			}})
			if changes.exporting {
				t.Fatal("a stale request started an export")
			}
			deliverDashboardCommand(dashboard, command)
			if !strings.Contains(latestNotification(dashboard), "Confirmation not shown") {
				t.Fatalf("stale export was dropped silently: %q", latestNotification(dashboard))
			}
		})
	}
}

func TestChangesReviewsWorkspaceAndOpensDiffs(t *testing.T) {
	harness, sandbox := changedWorkspace(t)
	program := startChangesDashboard(t, harness)
	program.Send(sandboxSelectedMessage{id: sandbox.ID})
	program.Type("3")
	waitForChangesText(t, program,
		"[CHANGED 3]", "[ADD] added.txt", "[DEL] deleted.txt", "[MOD] modified.txt",
		"✖ [UNSUPPORTED] unreadable.bin — binary_file_unsupported",
	)

	program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	waitForChangesText(t, program, "--- /dev/null", "+++ b/added.txt", "+added text")
	program.Send(tea.KeyPressMsg{Code: tea.KeyEscape})
	program.Type("jjj")
	program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	waitForText(t, program, "binary file")
}

func TestChangesReviewErrorAppearsInStatus(t *testing.T) {
	harness, sandbox := changedWorkspace(t)
	harness.SetExecExitCode("tar", 7)
	program := startChangesDashboard(t, harness)
	program.Send(sandboxSelectedMessage{id: sandbox.ID})
	program.Type("3")
	waitForText(t, program, "[ERROR GUEST_TAR_FAILED] guest tar exited with status 7")
}

func TestChangesStoppedSandboxShowsInlineNoticeWithoutErrorToast(t *testing.T) {
	harness, sandbox := changedWorkspace(t)
	if _, err := harness.Services.Sandbox.Stop(t.Context(), sandbox.ID); err != nil {
		t.Fatal(err)
	}
	program := startChangesDashboard(t, harness)
	program.Send(sandboxSelectedMessage{id: sandbox.ID})
	program.Type("3")
	waitForText(t, program, "is not running — resume it")
	confirmDashboardQuit(program)
	final := program.FinalModel(t, teatest.WithFinalTimeout(3*time.Second)).(*model)
	if !strings.Contains(final.tabs[2].view(100, 20), "Sandbox is not running") {
		t.Fatalf("changes tab did not render stopped notice: %q", final.tabs[2].view(100, 20))
	}
	if len(final.notifications.active) != 0 {
		t.Fatalf("expected no sticky error toast for stopped sandbox, got %+v", final.notifications.active)
	}
}

func TestChangesExportListsPathOutcomes(t *testing.T) {
	harness, sandbox := changedWorkspace(t)
	program := startChangesDashboard(t, harness)
	program.Send(sandboxSelectedMessage{id: sandbox.ID})
	program.Type("3")
	waitForText(t, program, "[CHANGED 3]")

	destination := filepath.Join(t.TempDir(), "new-export")
	enterChangesExportPath(t, program, destination)
	waitForChangesText(t, program,
		"Exported:", "added.txt", "modified.txt",
		"Skipped:", "deleted.txt",
		"Unsupported:", "unreadable.bin — binary_file_unsupported",
	)
	assertExportedFile(t, destination, "added.txt", "added text\n")
	assertExportedFile(t, destination, "modified.txt", "new text\n")
}

func TestChangesExportsOnlyMarkedFiles(t *testing.T) {
	harness, sandbox := changedWorkspace(t)
	program := startChangesDashboard(t, harness)
	program.Send(sandboxSelectedMessage{id: sandbox.ID})
	program.Type("3")
	waitForText(t, program, "[MARKED 0 of 2]")

	program.Send(tea.KeyPressMsg{Code: ' ', Text: " "})
	waitForText(t, program, "[x] ● [ADD] added.txt")
	destination := filepath.Join(t.TempDir(), "marked-export")
	enterChangesExportPath(t, program, destination)
	waitForText(t, program, "Export result")
	assertExportedFile(t, destination, "added.txt", "added text\n")
	if _, err := os.Stat(filepath.Join(destination, "modified.txt")); !os.IsNotExist(err) {
		t.Fatalf("unmarked modified.txt should be absent, stat error = %v", err)
	}
}

func TestChangesMarkAllAndDropUnavailableMarks(t *testing.T) {
	harness, sandbox := changedWorkspace(t)
	review, err := harness.Services.Workspace.ReviewChanges(t.Context(), sandbox.ID)
	if err != nil {
		t.Fatal(err)
	}
	changes := newChangesTab(t.Context(), nil).(*changesTab)
	changes.update(sandboxSelectedMessage{id: sandbox.ID})
	changes.update(changesReviewedMessage{request: changes.request, review: review})
	assertHeader := func(want string) {
		t.Helper()
		if view := changes.view(80, 20); !strings.Contains(view, want) {
			t.Fatalf("wanted %q, got:\n%s", want, view)
		}
	}
	changes.update(tea.KeyPressMsg{Code: 'A', Text: "A"})
	assertHeader("[MARKED 2 of 2]")
	changes.update(tea.KeyPressMsg{Code: ' ', Text: " "})
	assertHeader("[MARKED 1 of 2]")
	_, command := changes.update(tea.KeyPressMsg{Code: 'e', Text: "e"})
	request := command().(pathInputModal).confirm("export").(changesExportRequestedMessage).request
	if len(request.Paths) != 1 || request.Paths[0] != "modified.txt" {
		t.Fatalf("marked export Paths = %v; want [modified.txt]", request.Paths)
	}
	changes.update(tea.KeyPressMsg{Code: 'A', Text: "A"})
	changes.update(tea.KeyPressMsg{Code: 'A', Text: "A"})
	assertHeader("[MARKED 0 of 2]")
	_, command = changes.update(tea.KeyPressMsg{Code: 'e', Text: "e"})
	request = command().(pathInputModal).confirm("export").(changesExportRequestedMessage).request
	if request.Paths != nil {
		t.Fatalf("unmarked export Paths = %v; want nil", request.Paths)
	}

	changes.cursor = len(review.Changes)
	_, command = changes.update(tea.KeyPressMsg{Code: ' ', Text: " "})
	if command == nil || !strings.Contains(string(command().(statusMessage)), "binary_file_unsupported") {
		t.Fatal("marking an unsupported path must explain why it can't be marked")
	}
	assertHeader("[MARKED 0 of 2]")

	changes.update(tea.KeyPressMsg{Code: 'A', Text: "A"})
	review.Changes = review.Changes[1:]
	changes.update(changesReviewedMessage{request: changes.request, review: review})
	assertHeader("[MARKED 1 of 1]")
	changes.update(sandboxSelectedMessage{id: "second"})
	changes.update(changesReviewedMessage{request: changes.request, review: review})
	assertHeader("[MARKED 0 of 1]")
}

func TestChangesExportRequiresExplicitOverwrite(t *testing.T) {
	for _, test := range []struct {
		name        string
		key         tea.KeyPressMsg
		wantContent string
	}{
		{"cancel with n", tea.KeyPressMsg{Code: 'n', Text: "n"}, "existing\n"},
		{"cancel with escape", tea.KeyPressMsg{Code: tea.KeyEscape}, "existing\n"},
		{"cancel by default", tea.KeyPressMsg{Code: tea.KeyEnter}, "existing\n"},
		{"confirm with y", tea.KeyPressMsg{Code: 'y', Text: "y"}, "added text\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			harness, sandbox := changedWorkspace(t)
			destination := t.TempDir()
			if err := os.WriteFile(filepath.Join(destination, "added.txt"), []byte("existing\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			program := startChangesDashboard(t, harness)
			program.Send(sandboxSelectedMessage{id: sandbox.ID})
			program.Type("3")
			waitForText(t, program, "[CHANGED 3]")

			enterChangesExportPath(t, program, destination)
			waitForChangesText(t, program,
				`destination file "added.txt" already exists`,
				"[y] Overwrite", "cancel (default)", "[ERROR OVERWRITE_REQUIRED]",
			)
			assertExportedFile(t, destination, "added.txt", "existing\n")
			program.Send(test.key)
			if test.key.Code == 'y' {
				waitForText(t, program, "Exported:")
			} else {
				waitForText(t, program, "[CHANGED 3]")
				if _, err := os.Stat(filepath.Join(destination, "modified.txt")); !os.IsNotExist(err) {
					t.Fatalf("cancel should leave modified.txt absent; stat error = %v", err)
				}
			}
			assertExportedFile(t, destination, "added.txt", test.wantContent)
		})
	}
}

func TestChangesExportShowsOtherErrorsWithoutConfirmation(t *testing.T) {
	harness, sandbox := changedWorkspace(t)
	program := startChangesDashboard(t, harness)
	program.Send(sandboxSelectedMessage{id: sandbox.ID})
	program.Type("3")
	waitForText(t, program, "[CHANGED 3]")

	enterChangesExportPath(t, program, sandbox.WorkspacePath)
	waitForText(t, program, "[ERROR EXPORT_TARGET_REPO]")
	confirmDashboardQuit(program)
	final := program.FinalModel(t, teatest.WithFinalTimeout(3*time.Second)).(*model)
	if final.topModal() != nil {
		t.Fatal("export error must not offer overwrite confirmation")
	}
}

func TestChangesCopyOutRequiresExplicitOverwrite(t *testing.T) {
	for _, answer := range []string{"n", "y"} {
		t.Run(answer, func(t *testing.T) {
			harness, sandbox := changedWorkspace(t)
			directory := t.TempDir()
			destination := filepath.Join(directory, "renamed.txt")
			if err := os.WriteFile(destination, []byte("existing\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			program := startChangesDashboard(t, harness)
			program.Send(sandboxSelectedMessage{id: sandbox.ID})
			program.Type("3")
			waitForText(t, program, "[CHANGED 3]")
			program.Type("c")
			waitForChangesText(t, program, "Guest path to copy out", "/workspace/added.txt")
			program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
			waitForText(t, program, "Host destination")
			program.Send(tea.PasteMsg{Content: destination})
			program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
			waitForChangesText(t, program, "[ERROR OVERWRITE_REQUIRED]", "[y] Overwrite")
			assertExportedFile(t, directory, "renamed.txt", "existing\n")
			program.Type(answer)
			if answer == "n" {
				waitForText(t, program, "[CHANGED 3]")
				assertExportedFile(t, directory, "renamed.txt", "existing\n")
			} else {
				waitForChangesText(t, program, "Copied 1 file(s) (11 bytes)", "renamed.txt")
				assertExportedFile(t, directory, "renamed.txt", "added text\n")
			}
		})
	}
}

func TestChangesCopyInConfirmsSandboxOnly(t *testing.T) {
	harness, sandbox := changedWorkspace(t)
	sourceDir := t.TempDir()
	t.Setenv("HOME", sourceDir)
	if err := os.WriteFile(filepath.Join(sourceDir, "input.txt"), []byte("input\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	program := startChangesDashboard(t, harness)
	program.Send(sandboxSelectedMessage{id: sandbox.ID})
	program.Type("3")
	waitForText(t, program, "[CHANGED 3]")
	program.Type("C")
	waitForText(t, program, "Host file or folder")
	program.Send(tea.PasteMsg{Content: "~/input.txt"})
	program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	waitForChangesText(t, program, "Guest destination folder", "/workspace")
	program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	waitForText(t, program, "Copies into the sandbox only. Your checkout is not changed.")
	guestDir := harness.WorkspaceDir(sandbox.ContainerID)
	if _, err := os.Stat(filepath.Join(guestDir, "input.txt")); !os.IsNotExist(err) {
		t.Fatalf("guest file should not exist before confirmation, stat error = %v", err)
	}
	program.Type("y")
	waitForChangesText(t, program, "Copied 1 file(s) (6 bytes)", "input.txt")
	assertExportedFile(t, guestDir, "input.txt", "input\n")
	assertExportedFile(t, sourceDir, "input.txt", "input\n")
}

func TestChangesCopyRequestsPreserveSelectedPaths(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	workingDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	changes := newChangesTab(t.Context(), nil).(*changesTab)
	changes.update(sandboxSelectedMessage{id: "test-id"})
	changes.loaded = true

	_, command := changes.update(tea.KeyPressMsg{Code: 'c', Text: "c"})
	guestPrompt := command().(pathInputModal)
	hostPrompt := guestPrompt.confirm("/workspace/build/report.txt").(pathInputModal)
	out := hostPrompt.confirm("output/renamed.txt").(app.CopyOutRequest)
	if want := (app.CopyOutRequest{
		SandboxID: "test-id", GuestPath: "build/report.txt",
		HostRoot: filepath.Join(workingDir, "output"), HostRelPath: "renamed.txt", NoInput: true,
	}); out != want {
		t.Fatalf("CopyOutRequest = %+v; want %+v", out, want)
	}

	_, command = changes.update(tea.KeyPressMsg{Code: 'C', Text: "C"})
	hostPrompt = command().(pathInputModal)
	guestPrompt = hostPrompt.confirm("input/folder").(pathInputModal)
	confirm := guestPrompt.confirm("/workspace/data").(confirmModal)
	in := confirm.confirm().(app.CopyInRequest)
	if want := (app.CopyInRequest{
		SandboxID: "test-id", HostRoot: filepath.Join(workingDir, "input"),
		HostRelPath: "folder", GuestDestDir: "/workspace/data",
	}); in != want {
		t.Fatalf("CopyInRequest = %+v; want %+v", in, want)
	}
}

func TestLateCopyOutCollisionDoesNotReplaceOpenDialog(t *testing.T) {
	dashboard := newModel(t.Context(), apptest.NewHarness(t).Services)
	changes := dashboard.tabs[2].(*changesTab)
	changes.sandboxID, changes.copying = "test-id", true
	context := dashboard.dialogContext
	dashboard.Update(newTypedConfirmModal("Reset sandbox?", "test-id", nil))
	_, command := dashboard.Update(dialogResult{context: context, message: changesCopiedMessage{
		sandboxID: "test-id",
		copyOut:   app.CopyOutRequest{SandboxID: "test-id", HostRoot: "/destination", HostRelPath: "result.txt"},
		err:       &domain.AppError{Code: "OVERWRITE_REQUIRED", Message: "destination file already exists"},
	}})
	deliverDashboardCommand(dashboard, command)
	if _, ok := dashboard.topModal().(typedConfirmModal); !ok || changes.copying {
		t.Fatal("late collision interrupted the open dialog or failed to finish")
	}
	if history := dashboard.notifications.history; len(history) != 1 ||
		!strings.Contains(history[0].text, "[ERROR OVERWRITE_REQUIRED]") {
		t.Fatal("late collision was not reported as an error")
	}
}

func TestChangesCopyOutErrorsAreToasts(t *testing.T) {
	harness, sandbox := changedWorkspace(t)
	oversizedFile := filepath.Join(harness.WorkspaceDir(sandbox.ContainerID), "oversized.txt")
	if err := os.WriteFile(oversizedFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(oversizedFile, 64<<20+1); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name        string
		guest       string
		destination string
		wantToast   string
	}{
		{"guest traversal", "/workspace/../../invalid", "result.txt", "[ERROR PATH_TRAVERSAL]"},
		{"outside workspace", "/tmp/file.txt", "result.txt", "[ERROR PATH_TRAVERSAL]"},
		{"host traversal", "/workspace/added.txt", "nested/../result.txt", "[ERROR PATH_TRAVERSAL]"},
		{"file cap", "/workspace/oversized.txt", "result.txt", "64 MiB per file"},
	} {
		t.Run(test.name, func(t *testing.T) {
			directory := t.TempDir()
			dashboard := newModel(t.Context(), harness.Services)
			dashboard.activeTab = 2
			dashboard.Update(sandboxSelectedMessage{id: sandbox.ID})
			dashboard.tabs[2].(*changesTab).loaded = true
			_, command := dashboard.Update(tea.KeyPressMsg{Code: 'c', Text: "c"})
			deliverDashboardCommand(dashboard, command)
			submitChangesInput(t, dashboard, test.guest)
			submitChangesInput(t, dashboard, directory+"/"+test.destination)
			if history := dashboard.notifications.history; len(history) == 0 ||
				history[len(history)-1].level != notificationError ||
				!strings.Contains(history[len(history)-1].message(), test.wantToast) {
				t.Fatalf("missing error toast %q: %+v", test.wantToast, history)
			}
			if _, err := os.Stat(filepath.Join(directory, "result.txt")); !os.IsNotExist(err) {
				t.Fatalf("failed copy must not write a file, stat error = %v", err)
			}
		})
	}
}

func TestChangesExportCarriesReviewIdentityAndScope(t *testing.T) {
	harness, sandbox := changedWorkspace(t)
	review, err := harness.Services.Workspace.ReviewChanges(t.Context(), sandbox.ID)
	if err != nil {
		t.Fatal(err)
	}
	changes := newChangesTab(t.Context(), nil).(*changesTab)
	changes.update(sandboxSelectedMessage{id: sandbox.ID})
	changes.update(changesReviewedMessage{request: changes.request, review: review})

	_, command := changes.update(policyKey('e'))
	prompt := command().(pathInputModal)
	if !strings.Contains(prompt.prompt, "all 2 supported file(s)") ||
		!strings.Contains(prompt.prompt, shortCommit(review.Snapshot.Commit)) {
		t.Fatalf("export prompt missing scope or baseline: %q", prompt.prompt)
	}
	request := prompt.confirm(t.TempDir()).(changesExportRequestedMessage).request
	if request.ReviewID != review.ReviewID || !request.RequireReview || request.Paths != nil {
		t.Fatalf("export request = %+v; want review identity, required review and all files", request)
	}

	changes.update(policyKey(' '))
	_, command = changes.update(policyKey('e'))
	prompt = command().(pathInputModal)
	if !strings.Contains(prompt.prompt, "1 marked file(s)") {
		t.Fatalf("marked export prompt = %q; want marked scope", prompt.prompt)
	}
	request = prompt.confirm(t.TempDir()).(changesExportRequestedMessage).request
	if !slices.Equal(request.Paths, []string{"added.txt"}) || request.ReviewID != review.ReviewID || !request.RequireReview {
		t.Fatalf("marked export request = %+v; want added.txt with review identity", request)
	}
}

func TestChangesStartsReviewWhenSelectionArrivesWhileActive(t *testing.T) {
	harness, sandbox := changedWorkspace(t)
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	dashboard.tabs[0] = stubTab{label: "Sandboxes"}
	dashboard.activeTab = 2

	_, command := dashboard.Update(sandboxSelectedMessage{id: sandbox.ID})
	deliverDashboardCommand(dashboard, command)

	changes := dashboard.tabs[2].(*changesTab)
	if !changes.loaded || len(changes.review.Changes) != 3 {
		t.Fatalf("late selection did not start review: loaded=%t changes=%d", changes.loaded, len(changes.review.Changes))
	}
}

func TestChangesRefreshUpdatesOrClosesOpenDiff(t *testing.T) {
	changes := newChangesTab(t.Context(), nil).(*changesTab)
	changes.update(sandboxSelectedMessage{id: "test-id"})
	changes.update(changesReviewedMessage{request: changes.request, review: app.ChangeSet{
		ReviewID: "review-a",
		Changes:  []app.FileChange{{Path: "a.txt", UnifiedDiff: "+old line"}},
	}})
	changes.openDiff()
	if changes.detailTitle != "Diff" || changes.detailPath != "a.txt" ||
		!strings.Contains(changes.view(80, 20), "+old line") {
		t.Fatalf("diff detail did not open before refresh: title=%q path=%q", changes.detailTitle, changes.detailPath)
	}

	changes.update(changesReviewedMessage{request: changes.request, review: app.ChangeSet{
		ReviewID: "review-b",
		Changes:  []app.FileChange{{Path: "a.txt", UnifiedDiff: "+new line"}},
	}})
	view := changes.view(80, 20)
	if changes.detailTitle != "Diff" || !strings.Contains(view, "+new line") || strings.Contains(view, "+old line") {
		t.Fatalf("open diff kept stale contents after refresh:\n%s", view)
	}

	_, command := changes.update(changesReviewedMessage{request: changes.request, review: app.ChangeSet{
		ReviewID: "review-c",
		Changes:  []app.FileChange{{Path: "other.txt", UnifiedDiff: "+other"}},
	}})
	if changes.detailTitle != "" || changes.detailPath != "" {
		t.Fatalf("detail stayed open after its path changed: title=%q path=%q", changes.detailTitle, changes.detailPath)
	}
	notice, ok := command().(statusMessage)
	if !ok || !strings.Contains(string(notice), "Diff closed") {
		t.Fatalf("closed diff notice = %#v; want explanation", command())
	}
}

func TestChangesEscThenRefreshStaysOnFileList(t *testing.T) {
	changes := newChangesTab(t.Context(), nil).(*changesTab)
	changes.update(sandboxSelectedMessage{id: "test-id"})
	review := app.ChangeSet{
		ReviewID: "review-a",
		Changes: []app.FileChange{
			{Path: "a.txt", Kind: "modified", UnifiedDiff: "+old a"},
			{Path: "b.txt", Kind: "modified", UnifiedDiff: "+old b"},
		},
	}
	changes.update(changesReviewedMessage{request: changes.request, review: review})
	changes.update(tea.KeyPressMsg{Code: ' ', Text: " "})
	changes.update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	changes.update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if changes.detailTitle != "Diff" || changes.detailPath != "b.txt" {
		t.Fatalf("diff detail did not open: title=%q path=%q", changes.detailTitle, changes.detailPath)
	}
	changes.update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if changes.detailTitle != "" || changes.detailPath != "" {
		t.Fatalf("esc left diff detail state: title=%q path=%q", changes.detailTitle, changes.detailPath)
	}

	refreshed := review
	refreshed.ReviewID = "review-b"
	refreshed.Changes = []app.FileChange{
		{Path: "a.txt", Kind: "modified", UnifiedDiff: "+new a"},
		{Path: "b.txt", Kind: "modified", UnifiedDiff: "+new b"},
	}
	_, command := changes.update(changesReviewedMessage{request: changes.request, review: refreshed})
	if command != nil {
		t.Fatalf("refresh after esc produced %#v; want no command", command())
	}
	if changes.detailTitle != "" || changes.detailPath != "" {
		t.Fatalf("refresh reopened a closed diff: title=%q path=%q\n%s",
			changes.detailTitle, changes.detailPath, changes.view(80, 20))
	}
	if changes.cursor != 1 || !changes.marked["a.txt"] {
		t.Fatalf("refresh after esc lost cursor/marks: cursor=%d marked=%v", changes.cursor, changes.marked)
	}
	view := changes.view(80, 20)
	if !strings.Contains(view, "[x]") || !strings.Contains(view, "row 2 of 2") || strings.Contains(view, "+new b") {
		t.Fatalf("view is not the file list with preserved state:\n%s", view)
	}
}

func TestChangesEscThenRefreshRemovedPathEmitsNoClosedNotice(t *testing.T) {
	changes := newChangesTab(t.Context(), nil).(*changesTab)
	changes.update(sandboxSelectedMessage{id: "test-id"})
	review := app.ChangeSet{
		ReviewID: "review-a",
		Changes: []app.FileChange{
			{Path: "a.txt", Kind: "modified", UnifiedDiff: "+a"},
			{Path: "b.txt", Kind: "modified", UnifiedDiff: "+b"},
		},
	}
	changes.update(changesReviewedMessage{request: changes.request, review: review})
	changes.update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	changes.update(tea.KeyPressMsg{Code: ' ', Text: " "})
	changes.update(tea.KeyPressMsg{Code: 'k', Text: "k"})
	changes.update(tea.KeyPressMsg{Code: tea.KeyEnter})
	changes.update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if changes.detailTitle != "" || changes.detailPath != "" {
		t.Fatalf("esc left diff detail state: title=%q path=%q", changes.detailTitle, changes.detailPath)
	}

	_, command := changes.update(changesReviewedMessage{request: changes.request, review: app.ChangeSet{
		ReviewID: "review-b",
		Changes:  []app.FileChange{{Path: "b.txt", Kind: "modified", UnifiedDiff: "+b"}},
	}})
	if command != nil {
		if notice, ok := command().(statusMessage); ok && strings.Contains(string(notice), "Diff closed") {
			t.Fatalf("refresh after esc reported a closed diff: %q", notice)
		}
	}
	if changes.detailTitle != "" || changes.detailPath != "" {
		t.Fatalf("refresh reopened detail state: title=%q path=%q", changes.detailTitle, changes.detailPath)
	}
	if changes.cursor != 0 || !changes.marked["b.txt"] {
		t.Fatalf("refresh lost cursor/marks: cursor=%d marked=%v", changes.cursor, changes.marked)
	}
}

func TestChangesFailedRefreshBlocksExport(t *testing.T) {
	changes := newChangesTab(t.Context(), nil).(*changesTab)
	changes.update(sandboxSelectedMessage{id: "test-id"})
	changes.update(changesReviewedMessage{request: changes.request, review: app.ChangeSet{
		ReviewID: "review-a",
		Changes:  []app.FileChange{{Path: "a.txt", UnifiedDiff: "+a"}},
	}})
	changes.openDiff()

	_, command := changes.update(changesReviewedMessage{request: changes.request, err: &domain.AppError{Code: "GUEST_TAR_FAILED"}})
	if changes.loaded || changes.detailTitle != "" || len(changes.review.Changes) != 0 {
		t.Fatal("failed refresh left a stale review or diff usable")
	}
	if command == nil {
		t.Fatal("failed refresh did not report its error")
	}
	_, command = changes.update(policyKey('e'))
	notice, ok := command().(statusMessage)
	if !ok || !strings.Contains(string(notice), "not loaded") {
		t.Fatalf("export after failed refresh = %#v; want blocked notice", command())
	}
}

func TestChangesRefreshThatDropsAllMarksBlocksAllFilesExport(t *testing.T) {
	changes := newChangesTab(t.Context(), nil).(*changesTab)
	changes.update(sandboxSelectedMessage{id: "test-id"})
	changes.update(changesReviewedMessage{request: changes.request, review: app.ChangeSet{
		ReviewID: "review-a",
		Changes: []app.FileChange{
			{Path: "added.txt", Kind: "added"},
			{Path: "modified.txt", Kind: "modified"},
		},
	}})
	changes.update(policyKey(' '))
	if len(changes.marked) != 1 {
		t.Fatalf("marked = %v; want added.txt marked", changes.marked)
	}

	changes.update(changesReviewedMessage{request: changes.request, review: app.ChangeSet{
		ReviewID: "review-b",
		Changes:  []app.FileChange{{Path: "modified.txt", Kind: "modified"}},
	}})
	if !changes.marksLost || len(changes.marked) != 0 {
		t.Fatalf("marksLost=%t marked=%v; want lost marks detected", changes.marksLost, changes.marked)
	}
	_, command := changes.update(policyKey('e'))
	notice, ok := command().(statusMessage)
	if !ok || !strings.Contains(string(notice), "marked files changed") {
		t.Fatalf("export after losing all marks = %#v; want refusal instead of all-files export", command())
	}

	changes.update(policyKey(' '))
	if changes.marksLost || !changes.marked["modified.txt"] {
		t.Fatalf("re-marking did not clear lost state: lost=%t marked=%v", changes.marksLost, changes.marked)
	}
}

func TestChangesStaleDestinationPromptDoesNotExport(t *testing.T) {
	changes := newChangesTab(t.Context(), nil).(*changesTab)
	changes.update(sandboxSelectedMessage{id: "test-id"})
	changes.update(changesReviewedMessage{request: changes.request, review: app.ChangeSet{
		ReviewID: "review-current",
		Changes:  []app.FileChange{{Path: "a.txt", Kind: "modified"}},
	}})
	_, command := changes.update(changesExportRequestedMessage{request: app.ExportChangesRequest{
		SandboxID: "test-id", DestPath: t.TempDir(), ReviewID: "review-old", RequireReview: true,
	}})
	if changes.exporting {
		t.Fatal("a prompt from an older review started an export")
	}
	notice, ok := command().(statusMessage)
	if !ok || !strings.Contains(string(notice), "Review changed") {
		t.Fatalf("stale prompt result = %#v; want review-changed notice", command())
	}
}

func TestChangesOverwriteRetryPreservesReviewIdentity(t *testing.T) {
	changes := newChangesTab(t.Context(), nil).(*changesTab)
	changes.update(sandboxSelectedMessage{id: "test-id"})
	request := app.ExportChangesRequest{
		SandboxID: "test-id", DestPath: t.TempDir(), Paths: []string{"a.txt"},
		ReviewID: "review-1", RequireReview: true,
	}
	command := changes.finishExport(changesExportedMessage{
		request: request,
		err:     &domain.AppError{Code: "OVERWRITE_REQUIRED", Message: "exists", ExitCode: domain.ExitApprovalRequired},
	})
	batch, ok := command().(tea.BatchMsg)
	if !ok {
		t.Fatalf("overwrite error command = %T; want batch with error and confirmation", command())
	}
	var retry app.ExportChangesRequest
	found := false
	for _, child := range batch {
		message := child()
		confirm, ok := message.(confirmModal)
		if !ok {
			continue
		}
		event, ok := confirm.confirm().(changesExportRequestedMessage)
		if !ok {
			t.Fatalf("confirmation returned %T; want export retry", confirm.confirm())
		}
		retry, found = event.request, true
	}
	if !found {
		t.Fatal("overwrite error did not open a confirmation")
	}
	if !retry.Overwrite || retry.ReviewID != "review-1" || !retry.RequireReview || !slices.Equal(retry.Paths, []string{"a.txt"}) {
		t.Fatalf("overwrite retry = %+v; want overwrite consent bound to the same review", retry)
	}
}

func TestChangesKeyHelpMatchesListDetailAndBlockedStates(t *testing.T) {
	harness, sandbox := changedWorkspace(t)
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	dashboard.activeTab = 2
	footer := func() string {
		content := dashboard.View().Content
		return content[strings.LastIndex(content, "\n")+1:]
	}
	noSelectionFooter := footer()
	for _, unavailable := range []string{"j/k move", "e export", "space mark", "c copy out"} {
		if strings.Contains(noSelectionFooter, unavailable) {
			t.Fatalf("unselected Changes footer advertised %q: %q", unavailable, noSelectionFooter)
		}
	}
	_, selection := dashboard.Update(sandboxSelectedMessage{id: sandbox.ID})
	deliverDashboardCommand(dashboard, selection)
	changes := dashboard.tabs[2].(*changesTab)
	if !changes.loaded {
		t.Fatal("review did not load")
	}
	listFooter := footer()
	for _, want := range []string{"j/k move", "space mark", "enter diff", "e export", "A mark all/none", "c copy out", "C copy in"} {
		if !strings.Contains(listFooter, want) {
			t.Fatalf("list footer lost %q: %q", want, listFooter)
		}
	}
	for _, unavailable := range []string{"esc back", "left/right scroll diff"} {
		if strings.Contains(listFooter, unavailable) {
			t.Fatalf("list footer advertised %q: %q", unavailable, listFooter)
		}
	}
	changes.cursor = len(changes.review.Changes)
	unsupportedFooter := footer()
	if strings.Contains(unsupportedFooter, "space mark") {
		t.Fatalf("unsupported row footer advertised marking: %q", unsupportedFooter)
	}
	if !strings.Contains(unsupportedFooter, "A mark all/none") || !strings.Contains(unsupportedFooter, "enter diff") {
		t.Fatalf("unsupported row footer lost remaining actions: %q", unsupportedFooter)
	}
	dashboard.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if changes.detailTitle != "Diff" {
		t.Fatalf("detail title = %q; want Diff", changes.detailTitle)
	}
	detailFooter := footer()
	for _, want := range []string{"esc back", "left/right scroll diff"} {
		if !strings.Contains(detailFooter, want) {
			t.Fatalf("detail footer lost %q: %q", want, detailFooter)
		}
	}
	for _, unavailable := range []string{"e export", "space mark", "c copy out", "C copy in", "j/k move"} {
		if strings.Contains(detailFooter, unavailable) {
			t.Fatalf("detail footer advertised %q: %q", unavailable, detailFooter)
		}
	}
	dashboard.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	changes.loaded = false
	changes.unavailable = "Sandbox is not running — resume it on the Sandboxes tab"
	changes.detailTitle = ""
	blockedFooter := footer()
	for _, unavailable := range []string{"j/k move", "e export", "c copy out", "C copy in"} {
		if strings.Contains(blockedFooter, unavailable) {
			t.Fatalf("stopped Changes footer advertised %q: %q", unavailable, blockedFooter)
		}
	}
}

func deepChangesFixture(t *testing.T) (app.ChangeSet, string) {
	t.Helper()
	harness, sandbox := changedWorkspace(t)
	base, err := harness.Services.Workspace.ReviewChanges(t.Context(), sandbox.ID)
	if err != nil || len(base.Unsupported) == 0 {
		t.Fatalf("deep review fixture unsupported = %v, %v", base.Unsupported, err)
	}
	const prefix = "components/dashboard/features/review/deeply/nested/common/prefix/"
	changes := make([]app.FileChange, 0, 20)
	for index := range 20 {
		path := fmt.Sprintf("%sfile-%02d.txt", prefix, index)
		change := app.FileChange{Path: path, Kind: "modified", UnifiedDiff: fmt.Sprintf("--- a/%s\n+++ b/%s\n+added %02d\n-removed %02d", path, path, index, index)}
		switch index {
		case 0:
			change.Kind = "added"
			change.UnifiedDiff = fmt.Sprintf("--- /dev/null\n+++ b/%s\n+added %02d", path, index)
		case 18:
			change.Kind = "deleted"
			change.UnifiedDiff = fmt.Sprintf("--- a/%s\n+++ /dev/null\n-removed %02d", path, index)
		}
		changes = append(changes, change)
	}
	changes[1].Path = prefix + "control-\x1b[31mred\x07.txt"
	changes[1].UnifiedDiff = "--- a/control\n+++ b/control\n+clean\x1b[31mline\n-safe"
	changes[17].UnifiedDiff = "--- a/long\n+++ b/long\n+" + strings.Repeat("very-long-diff-line-", 20) + "\n-" + strings.Repeat("removed-", 20)
	var review app.ChangeSet
	review.ReviewID = "deep-review"
	review.Snapshot.Commit = "0123456789abcdef"
	review.Changes = changes
	entry := base.Unsupported[0]
	entry.Path = prefix + "assets/binary-\x1b[31mimage\x07.bin"
	entry.Reason = "binary_file_unsupported"
	review.Unsupported = append(review.Unsupported, entry)
	return review, prefix
}

func TestChangesDeepPathsShowContextCountsAndCursor(t *testing.T) {
	for _, size := range []struct{ width, height int }{{60, 16}, {80, 24}} {
		t.Run(fmt.Sprintf("%dx%d", size.width, size.height), func(t *testing.T) {
			harness := apptest.NewHarness(t)
			dashboard := newModel(t.Context(), harness.Services)
			dashboard.Update(tea.WindowSizeMsg{Width: size.width, Height: size.height})
			dashboard.activeTab = 2
			changes := dashboard.tabs[2].(*changesTab)
			review, _ := deepChangesFixture(t)
			changes.sandboxID, changes.loaded = "deep-sandbox", true
			changes.review = review
			changes.marked = map[string]bool{review.Changes[0].Path: true, review.Changes[17].Path: true}
			view := dashboard.View().Content
			assertDashboardFits(t, view, size.width, size.height)
			flat := flatLayout(view)
			for _, want := range []string{
				"Sandbox deep-sandbox", "baseline 0123456", "[ADD] 1", "[MOD] 18", "[DEL] 1",
				"[UNSUPPORTED] 1", "[MARKED 2 of 19]", "row 1 of 21",
			} {
				if !strings.Contains(flat, want) {
					t.Fatalf("deep review header lost %q:\n%s", want, view)
				}
			}
			if strings.ContainsRune(view, '\x1b') || strings.ContainsRune(view, '\x07') {
				t.Fatal("list leaked terminal controls")
			}
			for range 20 {
				changes.update(tea.KeyPressMsg{Code: 'j', Text: "j"})
			}
			selected := dashboard.View().Content
			assertDashboardFits(t, selected, size.width, size.height)
			if changes.cursor != 20 || !strings.Contains(flatLayout(selected), "row 21 of 21") {
				t.Fatalf("cursor=%d position missing after moving to last row:\n%s", changes.cursor, selected)
			}
			foundSelected := false
			for _, line := range strings.Split(selected, "\n") {
				if strings.HasPrefix(strings.TrimPrefix(line, "│"), "> ") &&
					strings.Contains(line, "[UNSUPPORTED]") && strings.Contains(line, "binary_file_unsupported") {
					foundSelected = true
				}
			}
			if !foundSelected {
				t.Fatalf("last unsupported row was not visible with cursor and reason:\n%s", selected)
			}
		})
	}
}

func TestChangesAdjacentDiffsPreserveMarksAndReturnPosition(t *testing.T) {
	harness := apptest.NewHarness(t)
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	dashboard.activeTab = 2
	changes := dashboard.tabs[2].(*changesTab)
	review, _ := deepChangesFixture(t)
	changes.sandboxID, changes.loaded = "deep-sandbox", true
	changes.review = review
	changes.marked = map[string]bool{review.Changes[0].Path: true, review.Changes[17].Path: true}
	for range 18 {
		changes.update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	}
	if changes.cursor != 18 {
		t.Fatalf("cursor = %d; want deletion row 18", changes.cursor)
	}
	list := dashboard.View().Content
	if !strings.Contains(flatLayout(list), "row 19 of 21") || !strings.Contains(list, "> ") ||
		!strings.Contains(list, "[DEL]") {
		t.Fatalf("deletion row was not selected/visible:\n%s", list)
	}
	changes.update(tea.KeyPressMsg{Code: tea.KeyEnter})
	detail := dashboard.View().Content
	if changes.detailTitle != "Diff" || changes.detailPath != review.Changes[18].Path {
		t.Fatalf("detail = %q path = %q; want deletion diff", changes.detailTitle, changes.detailPath)
	}
	for _, want := range []string{"Diff 19 of 21", review.Changes[18].Path, "-removed 18"} {
		if !strings.Contains(detail, want) {
			t.Fatalf("deletion detail lost %q:\n%s", want, detail)
		}
	}
	if !strings.Contains(changes.detail.GetContent(), "\n+") || !strings.Contains(changes.detail.GetContent(), "\n-") {
		t.Fatal("diff text lost explicit +/- markers")
	}
	changes.update(tea.KeyPressMsg{Code: 'n', Text: "n"})
	if changes.cursor != 19 || changes.detailPath != review.Changes[19].Path {
		t.Fatalf("first next cursor=%d path=%q; want file-19", changes.cursor, changes.detailPath)
	}
	changes.update(tea.KeyPressMsg{Code: 'n', Text: "n"})
	binary := dashboard.View().Content
	if changes.cursor != 20 || changes.detailPath != review.Unsupported[0].Path ||
		!strings.Contains(binary, "Diff 21 of 21") ||
		!strings.Contains(binary, safeText(review.Unsupported[0].Path)) ||
		!strings.Contains(binary, "binary_file_unsupported") || !strings.Contains(binary, "binary file") {
		t.Fatalf("next did not reach the unsupported binary with full path/reason:\n%s", binary)
	}
	if strings.ContainsRune(binary, '\x1b') || strings.ContainsRune(binary, '\x07') {
		t.Fatal("binary detail leaked terminal controls")
	}
	changes.update(tea.KeyPressMsg{Code: 'n', Text: "n"})
	if changes.cursor != 20 || changes.detailPath != review.Unsupported[0].Path {
		t.Fatal("next past the last row moved the cursor")
	}
	changes.update(tea.KeyPressMsg{Code: tea.KeyEscape})
	back := dashboard.View().Content
	if changes.detailTitle != "" || changes.cursor != 20 ||
		!strings.Contains(flatLayout(back), "row 21 of 21") || strings.Count(back, "[x]") != 2 {
		t.Fatalf("returning from detail lost position or marks:\n%s", back)
	}

	changes.update(tea.KeyPressMsg{Code: tea.KeyEnter})
	changes.update(tea.KeyPressMsg{Code: 'p', Text: "p"})
	changes.update(tea.KeyPressMsg{Code: 'p', Text: "p"})
	if changes.cursor != 18 || changes.detailPath != review.Changes[18].Path {
		t.Fatalf("previous from last row cursor=%d path=%q; want deletion", changes.cursor, changes.detailPath)
	}
	if len(changes.marked) != 2 {
		t.Fatalf("marks = %v; want two preserved", changes.marked)
	}
	changes.update(tea.KeyPressMsg{Code: tea.KeyEscape})
	previous := dashboard.View().Content
	if changes.cursor != 18 || !strings.Contains(flatLayout(previous), "row 19 of 21") ||
		strings.Count(previous, "[x]") != 2 {
		t.Fatalf("previous diff return lost position or marks:\n%s", previous)
	}

	changes.update(tea.KeyPressMsg{Code: tea.KeyUp})
	changes.update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if changes.detailPath != review.Changes[17].Path {
		t.Fatalf("long diff detail path = %q", changes.detailPath)
	}
	longView := dashboard.View().Content
	if strings.ContainsRune(longView, '\x1b') {
		t.Fatal("long detail leaked ANSI/controls in plain output")
	}
	if !strings.Contains(changes.detail.GetContent(), "+very-long-diff-line-") ||
		!strings.Contains(changes.detail.GetContent(), "-removed-removed-") {
		t.Fatal("long diff lost +/- markers")
	}
	beforeScroll := dashboard.View().Content
	for range 20 {
		changes.update(tea.KeyPressMsg{Code: tea.KeyRight})
	}
	if changes.detail.XOffset() <= 0 {
		t.Fatal("horizontal diff scrolling was unavailable")
	}
	if after := dashboard.View().Content; after == beforeScroll {
		t.Fatalf("horizontal scroll did not change the diff view:\n%s", after)
	}
}

func TestChangesPendingOperationsBlockRepeatsAndRecover(t *testing.T) {
	dashboard := newModel(t.Context(), apptest.NewHarness(t).Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	dashboard.activeTab = 2
	changes := dashboard.tabs[2].(*changesTab)
	changes.sandboxID, changes.loaded = "test-id", true
	changes.review = app.ChangeSet{ReviewID: "review-1", Changes: []app.FileChange{{Path: "a.txt", Kind: "modified"}}}
	changes.exporting = true
	exporting := dashboard.View().Content
	if !strings.Contains(exporting, "exporting…") {
		t.Fatalf("export work was not identified:\n%s", exporting)
	}
	exportingFooter := exporting[strings.LastIndex(exporting, "\n")+1:]
	if strings.Contains(exportingFooter, "e export") {
		t.Fatalf("exporting footer still advertised export: %q", exportingFooter)
	}
	_, blocked := changes.update(policyKey('e'))
	if blocked == nil || !strings.Contains(string(blocked().(statusMessage)), "Export is already running") {
		t.Fatalf("repeated export = %#v; want already running notice", blocked)
	}
	request := app.ExportChangesRequest{SandboxID: "test-id", DestPath: "/tmp/export", ReviewID: "review-1", RequireReview: true}
	_, report := changes.update(changesExportedMessage{request: request, err: &domain.AppError{Code: "GUEST_TAR_FAILED", Message: "export failed"}})
	if changes.exporting || report == nil {
		t.Fatalf("failed export left exporting=%t report=%v", changes.exporting, report != nil)
	}
	if _, ok := report().(errorMessage); !ok {
		t.Fatalf("failed export returned %T; want errorMessage", report())
	}
	if strings.Contains(dashboard.View().Content, "exporting…") {
		t.Fatal("failed export kept its pending text")
	}
	_, retry := changes.update(policyKey('e'))
	if retry == nil {
		t.Fatal("failed export blocked retry")
	}
	if _, ok := retry().(pathInputModal); !ok {
		t.Fatalf("retry export = %T; want destination prompt", retry())
	}

	changes.copying = true
	copying := dashboard.View().Content
	if !strings.Contains(copying, "copying…") {
		t.Fatalf("copy work was not identified:\n%s", copying)
	}
	copyingFooter := copying[strings.LastIndex(copying, "\n")+1:]
	if strings.Contains(copyingFooter, "c copy out") || strings.Contains(copyingFooter, "C copy in") {
		t.Fatalf("copying footer advertised copy: %q", copyingFooter)
	}
	_, duplicate := changes.update(policyKey('c'))
	if duplicate == nil || !strings.Contains(string(duplicate().(statusMessage)), "Copy is already running") {
		t.Fatalf("repeated c = %#v; want copy-running notice", duplicate)
	}
	_, copyReport := changes.update(changesCopiedMessage{
		sandboxID: "test-id", result: app.CopyResult{}, err: &domain.AppError{Code: "CAP_EXCEEDED", Message: "too big"},
	})
	if changes.copying || copyReport == nil {
		t.Fatalf("failed copy left copying=%t report=%v", changes.copying, copyReport != nil)
	}
	if strings.Contains(dashboard.View().Content, "copying…") {
		t.Fatal("failed copy kept its pending text")
	}
	_, retryCopy := changes.update(policyKey('c'))
	if retryCopy == nil {
		t.Fatal("failed copy blocked retry")
	}
	if _, ok := retryCopy().(pathInputModal); !ok {
		t.Fatalf("retry copy = %T; want guest path prompt", retryCopy())
	}
}

func TestChangesSuccessAfterFailurePreservesNotificationHistory(t *testing.T) {
	dashboard := newModel(t.Context(), apptest.NewHarness(t).Services)
	dashboard.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	dashboard.activeTab = 2
	changes := dashboard.tabs[2].(*changesTab)
	changes.sandboxID, changes.loaded = "test-id", true
	changes.review = app.ChangeSet{ReviewID: "review-1", Changes: []app.FileChange{{Path: "a.txt", Kind: "modified"}}}
	request := app.ExportChangesRequest{SandboxID: "test-id", DestPath: "/tmp/export", ReviewID: "review-1", RequireReview: true}
	_, failure := dashboard.Update(changesExportedMessage{request: request, err: &domain.AppError{Code: "GUEST_TAR_FAILED", Message: "export failed"}})
	deliverDashboardCommand(dashboard, failure)
	_, success := dashboard.Update(changesExportedMessage{request: request, result: app.ExportResult{Exported: []string{"a.txt"}}})
	deliverDashboardCommand(dashboard, success)
	history := dashboard.notifications.history
	if len(history) < 2 || !strings.Contains(history[len(history)-1].message(), "Export results ready") {
		t.Fatalf("later success not recorded distinctly: %+v", history)
	}
	foundFailure := false
	for _, entry := range history {
		if strings.Contains(entry.message(), "[ERROR GUEST_TAR_FAILED]") {
			foundFailure = true
		}
	}
	if !foundFailure {
		t.Fatalf("success discarded the earlier failure from history: %+v", history)
	}
	if strings.Contains(dashboard.View().Content, "GUEST_TAR_FAILED") {
		t.Fatalf("earlier failure still looks current after export success:\n%s", dashboard.View().Content)
	}
}

func submitChangesInput(t *testing.T, dashboard *model, value string) {
	t.Helper()
	dialog, ok := dashboard.topModal().(pathInputModal)
	if !ok {
		t.Fatalf("expected path prompt, got %T", dashboard.topModal())
	}
	dialog.input.SetValue(value)
	dashboard.modals[len(dashboard.modals)-1] = dialog
	_, command := dashboard.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	deliverDashboardCommand(dashboard, command)
}

func enterChangesExportPath(t *testing.T, program *teatest.TestModel, destination string) {
	t.Helper()
	program.Type("e")
	waitForText(t, program, "Export destination")
	program.Send(tea.PasteMsg{Content: destination})
	program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
}

func assertExportedFile(t *testing.T, destination, path, want string) {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(destination, path))
	if err != nil || string(content) != want {
		t.Fatalf("%s content = %q, err = %v; want %q", path, content, err, want)
	}
}

func startChangesDashboard(t *testing.T, harness *apptest.Harness) *teatest.TestModel {
	t.Helper()
	dashboard := newModel(t.Context(), harness.Services)
	dashboard.tabs[0] = stubTab{label: "Sandboxes"}
	program := teatest.NewTestModel(t, dashboard, teatest.WithInitialTermSize(110, 30),
		teatest.WithProgramOptions(tea.WithColorProfile(colorprofile.ASCII)))
	t.Cleanup(func() {
		_ = program.Quit()
		program.WaitFinished(t, teatest.WithFinalTimeout(3*time.Second))
	})
	return program
}

func waitForChangesText(t *testing.T, program *teatest.TestModel, texts ...string) {
	t.Helper()
	teatest.WaitFor(t, program.Output(), func(output []byte) bool {
		for _, text := range texts {
			if !bytes.Contains(output, []byte(text)) {
				return false
			}
		}
		return true
	}, teatest.WithDuration(3*time.Second))
}

func changedWorkspace(t *testing.T) (*apptest.Harness, app.SandboxView) {
	t.Helper()
	harness := apptest.NewHarness(t)
	repo, commit := apptest.InitGitRepo(t, map[string]string{
		"deleted.txt": "delete me\n", "modified.txt": "old text\n",
	})
	created, err := harness.Services.Sandbox.Create(t.Context(), app.CreateSandboxRequest{
		RepoPath: repo, Commit: commit, Profile: "offline",
	})
	if err != nil {
		t.Fatal(err)
	}
	sandbox := created.Sandbox
	harness.GuestFile(t, sandbox.ContainerID, "added.txt", "added text\n")
	harness.GuestFile(t, sandbox.ContainerID, "modified.txt", "new text\n")
	harness.GuestFile(t, sandbox.ContainerID, "unreadable.bin", "\x00\x01")
	if err := os.Remove(filepath.Join(harness.WorkspaceDir(sandbox.ContainerID), "deleted.txt")); err != nil {
		t.Fatal(err)
	}
	return harness, sandbox
}

func TestChangesDropsErrorsFromEarlierReviewsAndNamesRetryKey(t *testing.T) {
	harness := apptest.NewHarness(t)
	current := newChangesTab(t.Context(), harness.Services.Workspace).(*changesTab)
	current.update(sandboxSelectedMessage{id: "first"})
	stale := changesReviewedMessage{request: current.request, err: &domain.AppError{Code: "GUEST_TAR_FAILED"}}
	current.update(sandboxSelectedMessage{id: "second"})
	if _, report := current.update(stale); report != nil {
		t.Fatal("reported an error from the previously selected sandbox")
	}
	if view := current.view(80, 20); !strings.Contains(view, "ctrl+r: retry") {
		t.Fatalf("retry hint does not name a working key:\n%s", view)
	}
}

func TestChangesStoppedSandboxGuardsExportAndCopyKeys(t *testing.T) {
	changes := newChangesTab(t.Context(), nil).(*changesTab)
	changes.update(sandboxSelectedMessage{id: "test-id"})
	changes.unavailable = "Sandbox is not running — resume it on the Sandboxes tab to review changes"
	for _, key := range []tea.KeyPressMsg{policyKey('e'), policyKey('c'), policyKey('C')} {
		_, command := changes.update(key)
		if command == nil {
			t.Fatalf("%s produced no guard message", key.String())
		}
		notice, ok := command().(statusMessage)
		if !ok || !strings.Contains(string(notice), "Resume the sandbox before exporting or copying files.") {
			t.Fatalf("%s guard = %#v; want a resume notice", key.String(), command())
		}
		if changes.detailTitle != "" {
			t.Fatalf("%s opened the %q detail while the sandbox is stopped", key.String(), changes.detailTitle)
		}
	}
}

func TestChangesCopyOutHandlesWorkspaceRootAndExistingDirectory(t *testing.T) {
	changes := newChangesTab(t.Context(), nil).(*changesTab)
	changes.update(sandboxSelectedMessage{id: "test-id"})
	changes.loaded = true
	destination := t.TempDir()
	_, command := changes.update(policyKey('c'))
	guestPrompt := command().(pathInputModal)
	for _, root := range []string{changesGuestWorkspace, changesGuestWorkspace + "/"} {
		rejected, ok := guestPrompt.confirm(root).(errorMessage)
		var appError *domain.AppError
		if !ok || !errors.As(rejected.err, &appError) || appError.Code != "INVALID_PATH" ||
			!strings.Contains(appError.Message, "Use e (Export) to export the whole workspace") ||
			!strings.Contains(appError.Message, "inside /workspace") {
			t.Fatalf("copy out of %q = %#v; want INVALID_PATH guidance", root, rejected)
		}
	}

	_, command = changes.update(policyKey('c'))
	guestPrompt = command().(pathInputModal)
	hostPrompt := guestPrompt.confirm("/workspace/added.txt/").(pathInputModal)
	request := hostPrompt.confirm(destination).(app.CopyOutRequest)
	if request.GuestPath != "added.txt" || request.HostRoot != destination || request.HostRelPath != "" {
		t.Fatalf("existing destination dir = %+v; want added.txt into %q", request, destination)
	}

	renamed := filepath.Join(destination, "renamed.txt")
	_, command = changes.update(policyKey('c'))
	guestPrompt = command().(pathInputModal)
	hostPrompt = guestPrompt.confirm("/workspace/added.txt").(pathInputModal)
	request = hostPrompt.confirm(renamed).(app.CopyOutRequest)
	if request.GuestPath != "added.txt" || request.HostRoot != destination || request.HostRelPath != "renamed.txt" {
		t.Fatalf("new destination file = %+v; want added.txt into %s/renamed.txt", request, destination)
	}
}

func TestChangesClearsLoadedReviewWhenSandboxStops(t *testing.T) {
	changes := newChangesTab(t.Context(), nil).(*changesTab)
	changes.update(sandboxSelectedMessage{id: "test-id"})
	changes.update(changesReviewedMessage{
		request: changes.request,
		review:  app.ChangeSet{Changes: []app.FileChange{{Path: "added.txt"}}},
	})
	if !changes.loaded {
		t.Fatal("review did not load before the sandbox stopped")
	}
	changes.update(changesReviewedMessage{
		request: changes.request,
		err:     &domain.AppError{Code: "SANDBOX_NOT_RUNNING"},
	})
	if changes.loaded || len(changes.review.Changes) != 0 {
		t.Fatal("stopping the sandbox kept the stale review loaded")
	}
	view := changes.view(80, 20)
	if !strings.Contains(view, "Sandbox is not running") || strings.Contains(view, "added.txt") {
		t.Fatalf("stopped Changes view kept the stale review:\n%s", view)
	}
	for _, key := range []tea.KeyPressMsg{policyKey('e'), policyKey('c'), policyKey('C')} {
		_, command := changes.update(key)
		if command == nil {
			t.Fatalf("%s produced no guard message after the sandbox stopped", key.String())
		}
		notice, ok := command().(statusMessage)
		if !ok || !strings.Contains(string(notice), "Resume the sandbox before exporting or copying files.") {
			t.Fatalf("%s guard = %#v; want a resume notice", key.String(), command())
		}
	}
}

func TestChangesCapExceededStillAllowsCopyOut(t *testing.T) {
	changes := newChangesTab(t.Context(), nil).(*changesTab)
	changes.update(sandboxSelectedMessage{id: "test-id"})
	changes.update(changesReviewedMessage{
		request: changes.request,
		err:     &domain.AppError{Code: "CAP_EXCEEDED"},
	})
	_, command := changes.update(policyKey('c'))
	if _, ok := command().(pathInputModal); !ok {
		t.Fatalf("copy out after CAP_EXCEEDED = %#v; want the guest path prompt", command())
	}
}

func TestChangesResultDetailsSoftWrapButDiffsScroll(t *testing.T) {
	changes := newChangesTab(t.Context(), nil).(*changesTab)
	changes.update(sandboxSelectedMessage{id: "test-id"})
	destination := "/tmp/" + strings.Repeat("deep/", 12) + "export"
	changes.finishExport(changesExportedMessage{
		request: app.ExportChangesRequest{SandboxID: "test-id", DestPath: destination},
		result:  app.ExportResult{Exported: []string{strings.Repeat("nested/", 8) + "file.txt"}},
	})
	if !changes.detail.SoftWrap {
		t.Fatal("export results must soft-wrap long paths")
	}
	for _, line := range strings.Split(changes.view(60, 20), "\n") {
		if lipgloss.Width(line) > 60 {
			t.Fatalf("wrapped result line exceeds 60 columns: %q", line)
		}
	}

	changes.finishCopy(changesCopiedMessage{
		sandboxID: "test-id",
		result:    app.CopyResult{Files: []string{strings.Repeat("nested/", 8) + "file.txt"}},
	})
	if !changes.detail.SoftWrap {
		t.Fatal("copy results must soft-wrap long paths")
	}

	changes.review = app.ChangeSet{Changes: []app.FileChange{{Path: "a.txt", UnifiedDiff: "+line"}}}
	changes.openDiff()
	if changes.detail.SoftWrap {
		t.Fatal("code diffs must scroll horizontally instead of soft-wrapping")
	}
}
