package tui

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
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
