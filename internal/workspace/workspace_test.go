package workspace_test

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/workspace"
)

type tarEntrySpec struct {
	Name     string
	Typeflag byte
	Body     []byte
	Linkname string
	Mode     int64
	ModTime  time.Time
}

func buildTarBytes(t *testing.T, entries []tarEntrySpec) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, entry := range entries {
		mode := entry.Mode
		if mode == 0 {
			switch entry.Typeflag {
			case tar.TypeDir:
				mode = 0o755
			case tar.TypeSymlink:
				mode = 0o777
			default:
				mode = 0o644
			}
		}
		hdr := &tar.Header{
			Name:     entry.Name,
			Typeflag: entry.Typeflag,
			Size:     int64(len(entry.Body)),
			Linkname: entry.Linkname,
			Mode:     mode,
			ModTime:  entry.ModTime,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("write tar header %q: %v", entry.Name, err)
		}
		if len(entry.Body) > 0 {
			if _, err := tw.Write(entry.Body); err != nil {
				t.Fatalf("write tar body %q: %v", entry.Name, err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar writer: %v", err)
	}
	return buf.Bytes()
}

func runGit(t *testing.T, repoDir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", repoDir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func initTestRepo(t *testing.T) string {
	t.Helper()
	repoDir := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatalf("mkdir repo: %v", err)
	}
	runGit(t, repoDir, "init")
	runGit(t, repoDir, "config", "user.email", "test@example.com")
	runGit(t, repoDir, "config", "user.name", "Test User")

	writeHostFile(t, filepath.Join(repoDir, "main.go"), "package main\n\nfunc main() {\n\tprintln(\"committed\")\n}\n")
	writeHostFile(t, filepath.Join(repoDir, "old.txt"), "to be deleted\n")
	writeHostFile(t, filepath.Join(repoDir, "docs", "notes.txt"), "secret design notes\n")
	writeHostFile(t, filepath.Join(repoDir, ".gitignore"), ".env\n")

	runGit(t, repoDir, "add", ".")
	runGit(t, repoDir, "commit", "-m", "initial commit")

	// Add untracked, gitignored, and unstaged modifications after commit.
	writeHostFile(t, filepath.Join(repoDir, "scratch.txt"), "untracked scratch\n")
	writeHostFile(t, filepath.Join(repoDir, ".env"), "API_KEY=dummy-secret-value\n")
	writeHostFile(t, filepath.Join(repoDir, "main.go"), "package main\n\nfunc main() {\n\tprintln(\"unstaged edit\")\n}\n")
	return repoDir
}

func writeHostFile(t *testing.T, path string, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func assertAppErrorExit(t *testing.T, err error, wantExit int) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected *domain.AppError with exit %d, got nil", wantExit)
	}
	var appErr *domain.AppError
	if !errors.As(err, &appErr) {
		t.Fatalf("expected *domain.AppError, got %T: %v", err, err)
	}
	if appErr.ExitCode != wantExit {
		t.Fatalf("expected exit code %d, got %d (%v)", wantExit, appErr.ExitCode, appErr)
	}
}

func assertAppErrorCode(t *testing.T, err error, wantCode string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected *domain.AppError with code %q, got nil", wantCode)
	}
	var appErr *domain.AppError
	if !errors.As(err, &appErr) {
		t.Fatalf("expected *domain.AppError, got %T: %v", err, err)
	}
	if appErr.Code != wantCode {
		t.Fatalf("expected code %q, got %q (%v)", wantCode, appErr.Code, appErr)
	}
}

func TestValidateCopyPath(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(filepath.Join(root, "out"), 0o755); err != nil {
		t.Fatalf("mkdir root/out: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(root, "inside"), 0o755); err != nil {
		t.Fatalf("mkdir root/inside: %v", err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatalf("mkdir outside: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Fatalf("symlink escape: %v", err)
	}
	if err := os.Symlink(filepath.Join(root, "inside"), filepath.Join(root, "safe-link")); err != nil {
		t.Fatalf("symlink safe-link: %v", err)
	}
	if err := os.Symlink(filepath.Join(outside, "pwned.txt"), filepath.Join(root, "dangling-file")); err != nil {
		t.Fatalf("symlink dangling-file: %v", err)
	}
	if err := os.Symlink(filepath.Join(outside, "nodir"), filepath.Join(root, "dangling-dir")); err != nil {
		t.Fatalf("symlink dangling-dir: %v", err)
	}

	canonicalRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatalf("eval symlinks root: %v", err)
	}
	canonicalOutside, err := filepath.EvalSymlinks(outside)
	if err != nil {
		t.Fatalf("eval symlinks outside: %v", err)
	}

	mgr := workspace.NewLocalManager(t.TempDir())

	tests := []struct {
		name               string
		relPath            string
		allowSymlinkEscape bool
		wantPath           string
		wantExit           int
	}{
		{
			name:     "valid nested non-existent path",
			relPath:  "reports/result.json",
			wantPath: filepath.Join(canonicalRoot, "reports", "result.json"),
		},
		{
			name:     "valid existing dir path",
			relPath:  "out/data.txt",
			wantPath: filepath.Join(canonicalRoot, "out", "data.txt"),
		},
		{
			name:     "valid symlink staying inside root",
			relPath:  "safe-link/file.txt",
			wantPath: filepath.Join(canonicalRoot, "inside", "file.txt"),
		},
		{
			name:     "empty path rejected",
			relPath:  "",
			wantExit: domain.ExitPolicyDenied,
		},
		{
			name:     "nul byte rejected",
			relPath:  "bad\x00name.txt",
			wantExit: domain.ExitPolicyDenied,
		},
		{
			name:     "absolute path rejected",
			relPath:  "/etc/passwd",
			wantExit: domain.ExitPolicyDenied,
		},
		{
			name:     "parent traversal rejected",
			relPath:  "../outside.txt",
			wantExit: domain.ExitPolicyDenied,
		},
		{
			name:     "nested parent traversal rejected",
			relPath:  "sub/../../outside.txt",
			wantExit: domain.ExitPolicyDenied,
		},
		{
			name:     "escaping symlink denied when disallowed",
			relPath:  "escape/secret.txt",
			wantExit: domain.ExitPolicyDenied,
		},
		{
			name:     "non-existent nested path under escaping symlink denied",
			relPath:  "escape/nested/deep/secret.txt",
			wantExit: domain.ExitPolicyDenied,
		},
		{
			name:               "escaping symlink allowed when explicitly permitted",
			relPath:            "escape/secret.txt",
			allowSymlinkEscape: true,
			wantPath:           filepath.Join(canonicalOutside, "secret.txt"),
		},
		{
			name:     "dangling symlink pointing outside root rejected",
			relPath:  "dangling-file",
			wantExit: domain.ExitPolicyDenied,
		},
		{
			name:     "path under dangling symlink dir rejected",
			relPath:  "dangling-dir/x.txt",
			wantExit: domain.ExitPolicyDenied,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := mgr.ValidateCopyPath(root, tc.relPath, tc.allowSymlinkEscape)
			if tc.wantExit != 0 {
				assertAppErrorExit(t, err, tc.wantExit)
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.wantPath {
				t.Fatalf("got %q, want %q", got, tc.wantPath)
			}
		})
	}
}

func TestPrepareSnapshotAndArchiveStream(t *testing.T) {
	ctx := context.Background()
	repoDir := initTestRepo(t)
	mgr := workspace.NewLocalManager(t.TempDir())

	snap, err := mgr.PrepareSnapshot(ctx, workspace.SnapshotRequest{
		SandboxID:       "sbx-1",
		RepoPath:        repoDir,
		Commit:          "HEAD",
		ExcludePatterns: []string{"docs/*"},
	})
	if err != nil {
		t.Fatalf("PrepareSnapshot failed: %v", err)
	}

	// Committed main.go must have committed content, not unstaged edit.
	mainBytes, err := os.ReadFile(filepath.Join(snap.SnapshotDir, "main.go"))
	if err != nil {
		t.Fatalf("read snapshot main.go: %v", err)
	}
	if !strings.Contains(string(mainBytes), `println("committed")`) {
		t.Fatalf("snapshot main.go did not contain committed content: %s", string(mainBytes))
	}

	// Excluded, untracked, gitignored, and .git files must be absent.
	for _, absent := range []string{".env", "scratch.txt", "docs/notes.txt", ".git"} {
		if _, err := os.Lstat(filepath.Join(snap.SnapshotDir, absent)); !os.IsNotExist(err) {
			t.Fatalf("expected %q to be absent from snapshot, got err=%v", absent, err)
		}
	}

	// Source checkout must remain untouched (unstaged edit still present).
	hostMain, err := os.ReadFile(filepath.Join(repoDir, "main.go"))
	if err != nil {
		t.Fatalf("read host main.go: %v", err)
	}
	if !strings.Contains(string(hostMain), `println("unstaged edit")`) {
		t.Fatalf("host checkout was unexpectedly modified")
	}

	// ArchiveStream must emit exact relative regular files with no .git or traversal.
	rc, err := mgr.ArchiveStream(ctx, snap)
	if err != nil {
		t.Fatalf("ArchiveStream failed: %v", err)
	}
	defer rc.Close()

	var archived []string
	tr := tar.NewReader(rc)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("read ArchiveStream tar: %v", err)
		}
		if strings.HasPrefix(hdr.Name, "/") || strings.Contains(hdr.Name, "..") || hdr.Name == ".git" || strings.HasPrefix(hdr.Name, ".git/") {
			t.Fatalf("unsafe tar entry in ArchiveStream: %q", hdr.Name)
		}
		if hdr.Typeflag == tar.TypeReg {
			archived = append(archived, hdr.Name)
		}
	}
	slices.Sort(archived)
	wantArchived := []string{".gitignore", "main.go", "old.txt"}
	if !slices.Equal(archived, wantArchived) {
		t.Fatalf("archived files = %v, want %v", archived, wantArchived)
	}
}

func TestPrepareSnapshotErrors(t *testing.T) {
	ctx := context.Background()
	repoDir := initTestRepo(t)
	nonRepo := t.TempDir()
	mgr := workspace.NewLocalManager(t.TempDir())

	tests := []struct {
		name string
		req  workspace.SnapshotRequest
	}{
		{
			name: "non-git directory",
			req:  workspace.SnapshotRequest{SandboxID: "sbx", RepoPath: nonRepo},
		},
		{
			name: "unknown commit",
			req:  workspace.SnapshotRequest{SandboxID: "sbx", RepoPath: repoDir, Commit: "deadbeefdeadbeef"},
		},
		{
			name: "traversal exclude pattern",
			req:  workspace.SnapshotRequest{SandboxID: "sbx", RepoPath: repoDir, ExcludePatterns: []string{"../secret"}},
		},
		{
			name: "absolute exclude pattern",
			req:  workspace.SnapshotRequest{SandboxID: "sbx", RepoPath: repoDir, ExcludePatterns: []string{"/etc/passwd"}},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := mgr.PrepareSnapshot(ctx, tc.req)
			if err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
			var appErr *domain.AppError
			if !errors.As(err, &appErr) {
				t.Fatalf("expected *domain.AppError, got %T: %v", err, err)
			}
		})
	}
}

func TestComputeDiff(t *testing.T) {
	ctx := context.Background()
	repoDir := initTestRepo(t)
	mgr := workspace.NewLocalManager(t.TempDir())

	snap, err := mgr.PrepareSnapshot(ctx, workspace.SnapshotRequest{
		SandboxID:       "sbx-diff",
		RepoPath:        repoDir,
		ExcludePatterns: []string{"docs/*"},
	})
	if err != nil {
		t.Fatalf("PrepareSnapshot failed: %v", err)
	}

	t.Run("text changes and tampered guest .git ignored", func(t *testing.T) {
		guestTar := buildTarBytes(t, []tarEntrySpec{
			{Name: ".gitignore", Typeflag: tar.TypeReg, Body: []byte(".env\n")},
			{Name: "main.go", Typeflag: tar.TypeReg, Body: []byte("package main\n\nfunc main() {\n\tprintln(\"guest\")\n}\n")},
			{Name: "new_test.go", Typeflag: tar.TypeReg, Body: []byte("package main\n")},
			// Adversarial guest .git trying to hide changes:
			{Name: ".git", Typeflag: tar.TypeDir},
			{Name: ".git/HEAD", Typeflag: tar.TypeReg, Body: []byte("ref: refs/heads/fake\n")},
			{Name: ".git/index", Typeflag: tar.TypeReg, Body: []byte("fake clean index")},
		})

		cs, err := mgr.ComputeDiff(ctx, snap, bytes.NewReader(guestTar))
		if err != nil {
			t.Fatalf("ComputeDiff failed: %v", err)
		}
		if cs.StagingDir != "" {
			t.Fatalf("StagingDir = %q after ComputeDiff, want empty", cs.StagingDir)
		}
		if len(cs.Unsupported) != 0 {
			t.Fatalf("expected no unsupported entries, got %+v", cs.Unsupported)
		}

		gotKinds := make(map[string]workspace.ChangeKind)
		for _, ch := range cs.Changes {
			gotKinds[ch.Path] = ch.Kind
			if ch.UnifiedDiff == "" {
				t.Fatalf("expected non-empty UnifiedDiff for %s", ch.Path)
			}
		}
		wantKinds := map[string]workspace.ChangeKind{
			"main.go":     workspace.ChangeModified,
			"new_test.go": workspace.ChangeAdded,
			"old.txt":     workspace.ChangeDeleted,
		}
		if len(gotKinds) != len(wantKinds) {
			t.Fatalf("changes = %+v, want %+v", gotKinds, wantKinds)
		}
		for path, wantKind := range wantKinds {
			if gotKinds[path] != wantKind {
				t.Fatalf("change %s = %q, want %q", path, gotKinds[path], wantKind)
			}
		}
	})

	t.Run("binary and special files flagged as unsupported and never created", func(t *testing.T) {
		guestTar := buildTarBytes(t, []tarEntrySpec{
			{Name: ".gitignore", Typeflag: tar.TypeReg, Body: []byte(".env\n")},
			{Name: "main.go", Typeflag: tar.TypeReg, Body: []byte("package main\n\nfunc main() {\n\tprintln(\"committed\")\n}\n")},
			{Name: "old.txt", Typeflag: tar.TypeReg, Body: []byte("to be deleted\n")},
			{Name: "app.bin", Typeflag: tar.TypeReg, Body: []byte{0x7f, 'E', 'L', 'F', 0x00, 0x01}},
			{Name: "link", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"},
			{Name: "hard", Typeflag: tar.TypeLink, Linkname: "main.go"},
			{Name: "pipe", Typeflag: tar.TypeFifo},
			{Name: "dev", Typeflag: tar.TypeChar},
		})

		cs, err := mgr.ComputeDiff(ctx, snap, bytes.NewReader(guestTar))
		if err != nil {
			t.Fatalf("ComputeDiff failed: %v", err)
		}

		unsupportedPaths := make(map[string]string)
		for _, u := range cs.Unsupported {
			unsupportedPaths[u.Path] = u.Reason
		}
		for _, path := range []string{"app.bin", "link", "hard", "pipe", "dev"} {
			if reason, ok := unsupportedPaths[path]; !ok || reason == "" {
				t.Fatalf("expected %q in Unsupported with non-empty reason, got %+v", path, cs.Unsupported)
			}
		}

		// Ensure symlink/hardlink/fifo/device were never created in StagingDir.
		for _, path := range []string{"link", "hard", "pipe", "dev"} {
			if _, err := os.Lstat(filepath.Join(cs.StagingDir, path)); !os.IsNotExist(err) {
				t.Fatalf("non-regular entry %q was created on host staging dir", path)
			}
		}
	})

	t.Run("traversal and absolute tar paths rejected", func(t *testing.T) {
		for _, badPath := range []string{"../../etc/evil", "/tmp/evil", "sub/../../evil"} {
			guestTar := buildTarBytes(t, []tarEntrySpec{
				{Name: badPath, Typeflag: tar.TypeReg, Body: []byte("evil")},
			})
			_, err := mgr.ComputeDiff(ctx, snap, bytes.NewReader(guestTar))
			assertAppErrorExit(t, err, domain.ExitPolicyDenied)
		}
	})

	t.Run("tar size and file count caps enforced", func(t *testing.T) {
		smallMgr := workspace.NewLocalManager(
			t.TempDir(),
			workspace.WithMaxFiles(2),
			workspace.WithMaxFileBytes(10),
			workspace.WithMaxTotalBytes(15),
		)

		tooManyFiles := buildTarBytes(t, []tarEntrySpec{
			{Name: "a.txt", Typeflag: tar.TypeReg, Body: []byte("1")},
			{Name: "b.txt", Typeflag: tar.TypeReg, Body: []byte("2")},
			{Name: "c.txt", Typeflag: tar.TypeReg, Body: []byte("3")},
		})
		if _, err := smallMgr.ComputeDiff(ctx, snap, bytes.NewReader(tooManyFiles)); err == nil {
			t.Fatalf("expected error when exceeding MaxFiles")
		}

		tooBigFile := buildTarBytes(t, []tarEntrySpec{
			{Name: "big.txt", Typeflag: tar.TypeReg, Body: []byte("0123456789abcdef")},
		})
		if _, err := smallMgr.ComputeDiff(ctx, snap, bytes.NewReader(tooBigFile)); err == nil {
			t.Fatalf("expected error when exceeding MaxFileBytes")
		}

		tooBigTotal := buildTarBytes(t, []tarEntrySpec{
			{Name: "a.txt", Typeflag: tar.TypeReg, Body: []byte("01234567")},
			{Name: "b.txt", Typeflag: tar.TypeReg, Body: []byte("01234567")},
		})
		if _, err := smallMgr.ComputeDiff(ctx, snap, bytes.NewReader(tooBigTotal)); err == nil {
			t.Fatalf("expected error when exceeding MaxTotalBytes")
		}
	})
}

func TestExport(t *testing.T) {
	ctx := context.Background()
	repoDir := initTestRepo(t)
	mgr := workspace.NewLocalManager(t.TempDir())

	snap, err := mgr.PrepareSnapshot(ctx, workspace.SnapshotRequest{
		SandboxID:       "sbx-export",
		RepoPath:        repoDir,
		ExcludePatterns: []string{"docs/*"},
	})
	if err != nil {
		t.Fatalf("PrepareSnapshot failed: %v", err)
	}

	guestTar := buildTarBytes(t, []tarEntrySpec{
		{Name: ".gitignore", Typeflag: tar.TypeReg, Body: []byte(".env\n")},
		{Name: "main.go", Typeflag: tar.TypeReg, Body: []byte("package main\n\nfunc main() {\n\tprintln(\"exported\")\n}\n")},
		{Name: "new_test.go", Typeflag: tar.TypeReg, Body: []byte("package main\n")},
		{Name: "link", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"},
	})

	t.Run("exports reviewed changes to fresh destination without touching repo", func(t *testing.T) {
		dest := filepath.Join(t.TempDir(), "export-out")
		res, err := mgr.ExportDiff(ctx, snap, bytes.NewReader(guestTar), workspace.ExportRequest{
			DestPath: dest,
			Paths:    []string{"main.go", "new_test.go"},
		})
		if err != nil {
			t.Fatalf("Export failed: %v", err)
		}
		if !slices.Equal(res.Exported, []string{"main.go", "new_test.go"}) {
			t.Fatalf("Exported = %v, want [main.go new_test.go]", res.Exported)
		}
		if len(res.Unsupported) != 1 || res.Unsupported[0].Path != "link" {
			t.Fatalf("expected unsupported link preserved, got %+v", res.Unsupported)
		}

		gotMain, err := os.ReadFile(filepath.Join(dest, "main.go"))
		if err != nil || !strings.Contains(string(gotMain), `println("exported")`) {
			t.Fatalf("exported main.go mismatch: err=%v content=%q", err, string(gotMain))
		}
		// Original checkout must remain untouched (still has unstaged edit).
		hostMain, err := os.ReadFile(filepath.Join(repoDir, "main.go"))
		if err != nil || !strings.Contains(string(hostMain), `println("unstaged edit")`) {
			t.Fatalf("original RepoPath was modified")
		}
	})

	t.Run("refuses overwrite without consent and writes zero partial files", func(t *testing.T) {
		dest := filepath.Join(t.TempDir(), "export-existing")
		writeHostFile(t, filepath.Join(dest, "main.go"), "existing-content")

		_, err := mgr.ExportDiff(ctx, snap, bytes.NewReader(guestTar), workspace.ExportRequest{
			DestPath:  dest,
			Paths:     []string{"new_test.go", "main.go"},
			Overwrite: false,
		})
		assertAppErrorExit(t, err, domain.ExitApprovalRequired)

		// Existing file preserved and new_test.go was NOT written (atomic pre-check).
		gotExisting, err := os.ReadFile(filepath.Join(dest, "main.go"))
		if err != nil || string(gotExisting) != "existing-content" {
			t.Fatalf("existing file was modified: %q err=%v", string(gotExisting), err)
		}
		if _, err := os.Stat(filepath.Join(dest, "new_test.go")); !os.IsNotExist(err) {
			t.Fatalf("expected atomic refusal (new_test.go should not be written)")
		}

		// With Overwrite: true, export succeeds.
		res, err := mgr.ExportDiff(ctx, snap, bytes.NewReader(guestTar), workspace.ExportRequest{
			DestPath:  dest,
			Paths:     []string{"new_test.go", "main.go"},
			Overwrite: true,
		})
		if err != nil {
			t.Fatalf("Export with Overwrite=true failed: %v", err)
		}
		if len(res.Exported) != 2 {
			t.Fatalf("expected 2 exported files, got %v", res.Exported)
		}
	})

	t.Run("refuses export targeting RepoPath or subdirectory", func(t *testing.T) {
		for _, target := range []string{repoDir, filepath.Join(repoDir, "sub")} {
			_, err := mgr.ExportDiff(ctx, snap, bytes.NewReader(guestTar), workspace.ExportRequest{
				DestPath:  target,
				Overwrite: true,
			})
			assertAppErrorExit(t, err, domain.ExitPolicyDenied)
		}
	})

	t.Run("export with empty Paths exports all non-deleted and skips deleted", func(t *testing.T) {
		// old.txt is absent from guestTar -> ChangeDeleted.
		dest := filepath.Join(t.TempDir(), "export-all")
		res, err := mgr.ExportDiff(ctx, snap, bytes.NewReader(guestTar), workspace.ExportRequest{
			DestPath: dest,
		})
		if err != nil {
			t.Fatalf("Export failed: %v", err)
		}
		if !slices.Equal(res.Exported, []string{"main.go", "new_test.go"}) {
			t.Fatalf("Exported = %v, want [main.go new_test.go]", res.Exported)
		}
		if !slices.Equal(res.Skipped, []string{"old.txt"}) {
			t.Fatalf("Skipped = %v, want [old.txt]", res.Skipped)
		}
	})
}

func TestReviewedExportRejectsStaleContents(t *testing.T) {
	ctx := context.Background()
	repoDir := initTestRepo(t)
	mgr := workspace.NewLocalManager(t.TempDir())
	snap, err := mgr.PrepareSnapshot(ctx, workspace.SnapshotRequest{
		SandboxID: "sbx-reviewed",
		RepoPath:  repoDir,
	})
	if err != nil {
		t.Fatalf("PrepareSnapshot: %v", err)
	}

	reviewedTar := buildTarBytes(t, []tarEntrySpec{
		{Name: ".gitignore", Typeflag: tar.TypeReg, Body: []byte(".env\n")},
		{Name: "main.go", Typeflag: tar.TypeReg, Body: []byte("package main\n\nfunc main() {\n\tprintln(\"reviewed\")\n}\n")},
		{Name: "new.txt", Typeflag: tar.TypeReg, Body: []byte("new file\n")},
	})
	review, err := mgr.ComputeDiff(ctx, snap, bytes.NewReader(reviewedTar))
	if err != nil {
		t.Fatalf("ComputeDiff: %v", err)
	}
	if review.ReviewID == "" {
		t.Fatal("ComputeDiff returned an empty ReviewID")
	}

	latePathTar := buildTarBytes(t, []tarEntrySpec{
		{Name: ".gitignore", Typeflag: tar.TypeReg, Body: []byte(".env\n")},
		{Name: "main.go", Typeflag: tar.TypeReg, Body: []byte("package main\n\nfunc main() {\n\tprintln(\"reviewed\")\n}\n")},
		{Name: "new.txt", Typeflag: tar.TypeReg, Body: []byte("new file\n")},
		{Name: "late.txt", Typeflag: tar.TypeReg, Body: []byte("late\n")},
	})
	sameLengthEditTar := buildTarBytes(t, []tarEntrySpec{
		{Name: ".gitignore", Typeflag: tar.TypeReg, Body: []byte(".env\n")},
		{Name: "main.go", Typeflag: tar.TypeReg, Body: []byte("package main\n\nfunc main() {\n\tprintln(\"reviewex\")\n}\n")},
		{Name: "new.txt", Typeflag: tar.TypeReg, Body: []byte("new file\n")},
	})
	modeChangeTar := buildTarBytes(t, []tarEntrySpec{
		{Name: ".gitignore", Typeflag: tar.TypeReg, Body: []byte(".env\n")},
		{Name: "main.go", Typeflag: tar.TypeReg, Mode: 0o755, Body: []byte("package main\n\nfunc main() {\n\tprintln(\"reviewed\")\n}\n")},
		{Name: "new.txt", Typeflag: tar.TypeReg, Body: []byte("new file\n")},
	})
	wrongBaseline := snap
	wrongBaseline.Commit = "0000000000000000000000000000000000000000"

	tests := []struct {
		name     string
		snap     workspace.Snapshot
		tar      []byte
		reviewID string
		require  bool
	}{
		{"late path", snap, latePathTar, review.ReviewID, true},
		{"same-length edit", snap, sameLengthEditTar, review.ReviewID, true},
		{"mode change", snap, modeChangeTar, review.ReviewID, true},
		{"wrong baseline", wrongBaseline, reviewedTar, review.ReviewID, true},
		{"missing identity", snap, reviewedTar, "", true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			dest := filepath.Join(t.TempDir(), "out")
			_, err := mgr.ExportDiff(ctx, test.snap, bytes.NewReader(test.tar), workspace.ExportRequest{
				DestPath:      dest,
				Paths:         []string{"main.go"},
				Overwrite:     true,
				ReviewID:      test.reviewID,
				RequireReview: test.require,
			})
			assertAppErrorCode(t, err, "REVIEW_STALE")
			entries, readErr := os.ReadDir(dest)
			if readErr != nil && !os.IsNotExist(readErr) {
				t.Fatalf("read destination: %v", readErr)
			}
			if len(entries) != 0 {
				t.Fatalf("destination was written despite a stale review: %v", entries)
			}
		})
	}

	// A matching review still exports the requested files.
	dest := filepath.Join(t.TempDir(), "out")
	result, err := mgr.ExportDiff(ctx, snap, bytes.NewReader(reviewedTar), workspace.ExportRequest{
		DestPath:      dest,
		Paths:         []string{"main.go", "new.txt"},
		ReviewID:      review.ReviewID,
		RequireReview: true,
	})
	if err != nil {
		t.Fatalf("matching reviewed export: %v", err)
	}
	if !slices.Equal(result.Exported, []string{"main.go", "new.txt"}) {
		t.Fatalf("Exported = %v, want [main.go new.txt]", result.Exported)
	}
}

func TestReviewedExportRechecksOverwriteRetry(t *testing.T) {
	ctx := context.Background()
	repoDir := initTestRepo(t)
	mgr := workspace.NewLocalManager(t.TempDir())
	snap, err := mgr.PrepareSnapshot(ctx, workspace.SnapshotRequest{
		SandboxID: "sbx-retry",
		RepoPath:  repoDir,
	})
	if err != nil {
		t.Fatalf("PrepareSnapshot: %v", err)
	}

	reviewedTar := buildTarBytes(t, []tarEntrySpec{
		{Name: "main.go", Typeflag: tar.TypeReg, Body: []byte("package main\n\nfunc main() {\n\tprintln(\"reviewed\")\n}\n")},
	})
	review, err := mgr.ComputeDiff(ctx, snap, bytes.NewReader(reviewedTar))
	if err != nil {
		t.Fatalf("ComputeDiff: %v", err)
	}

	dest := t.TempDir()
	writeHostFile(t, filepath.Join(dest, "main.go"), "existing-content")
	_, err = mgr.ExportDiff(ctx, snap, bytes.NewReader(reviewedTar), workspace.ExportRequest{
		DestPath:      dest,
		Paths:         []string{"main.go"},
		ReviewID:      review.ReviewID,
		RequireReview: true,
	})
	assertAppErrorExit(t, err, domain.ExitApprovalRequired)

	changedTar := buildTarBytes(t, []tarEntrySpec{
		{Name: "main.go", Typeflag: tar.TypeReg, Body: []byte("package main\n\nfunc main() {\n\tprintln(\"changed!\")\n}\n")},
	})
	_, err = mgr.ExportDiff(ctx, snap, bytes.NewReader(changedTar), workspace.ExportRequest{
		DestPath:      dest,
		Paths:         []string{"main.go"},
		Overwrite:     true,
		ReviewID:      review.ReviewID,
		RequireReview: true,
	})
	assertAppErrorCode(t, err, "REVIEW_STALE")

	existing, readErr := os.ReadFile(filepath.Join(dest, "main.go"))
	if readErr != nil || string(existing) != "existing-content" {
		t.Fatalf("existing file changed after stale retry: %q (%v)", existing, readErr)
	}
}

func TestReviewIDIgnoresArchiveOrderAndTimestamps(t *testing.T) {
	ctx := context.Background()
	repoDir := initTestRepo(t)
	mgr := workspace.NewLocalManager(t.TempDir())
	snap, err := mgr.PrepareSnapshot(ctx, workspace.SnapshotRequest{
		SandboxID: "sbx-stable",
		RepoPath:  repoDir,
	})
	if err != nil {
		t.Fatalf("PrepareSnapshot: %v", err)
	}

	firstTar := buildTarBytes(t, []tarEntrySpec{
		{Name: "main.go", Typeflag: tar.TypeReg, ModTime: time.Unix(1_700_000_000, 0), Body: []byte("package main\n\nfunc main() {\n\tprintln(\"reviewed\")\n}\n")},
		{Name: "new.txt", Typeflag: tar.TypeReg, ModTime: time.Unix(1_700_000_100, 0), Body: []byte("new file\n")},
	})
	secondTar := buildTarBytes(t, []tarEntrySpec{
		{Name: "new.txt", Typeflag: tar.TypeReg, ModTime: time.Unix(1_800_000_000, 0), Body: []byte("new file\n")},
		{Name: "main.go", Typeflag: tar.TypeReg, ModTime: time.Unix(1_800_000_100, 0), Body: []byte("package main\n\nfunc main() {\n\tprintln(\"reviewed\")\n}\n")},
	})

	first, err := mgr.ComputeDiff(ctx, snap, bytes.NewReader(firstTar))
	if err != nil {
		t.Fatalf("ComputeDiff first: %v", err)
	}
	second, err := mgr.ComputeDiff(ctx, snap, bytes.NewReader(secondTar))
	if err != nil {
		t.Fatalf("ComputeDiff second: %v", err)
	}
	if first.ReviewID != second.ReviewID {
		t.Fatalf("ReviewID changed with archive order or timestamps: %q != %q", first.ReviewID, second.ReviewID)
	}

	changed, err := mgr.ComputeDiff(ctx, snap, bytes.NewReader(buildTarBytes(t, []tarEntrySpec{
		{Name: "main.go", Typeflag: tar.TypeReg, Body: []byte("package main\n\nfunc main() {\n\tprintln(\"different\")\n}\n")},
		{Name: "new.txt", Typeflag: tar.TypeReg, Body: []byte("new file\n")},
	})))
	if err != nil {
		t.Fatalf("ComputeDiff changed: %v", err)
	}
	if changed.ReviewID == first.ReviewID {
		t.Fatal("ReviewID did not change with file contents")
	}
}

func TestWorkspaceEdgeCases(t *testing.T) {
	ctx := context.Background()
	repoDir := initTestRepo(t)
	mgr := workspace.NewLocalManager(t.TempDir())

	// ValidateCopyPath edge cases: empty root, Windows drive prefix.
	if _, err := mgr.ValidateCopyPath("", "a.txt", false); err == nil {
		t.Fatalf("expected error for empty root")
	}
	if _, err := mgr.ValidateCopyPath(t.TempDir(), "C:evil.txt", false); err == nil {
		t.Fatalf("expected error for drive prefix")
	}

	// PrepareSnapshot edge cases: empty RepoPath, flag-like commit, empty exclude pattern.
	if _, err := mgr.PrepareSnapshot(ctx, workspace.SnapshotRequest{}); err == nil {
		t.Fatalf("expected error for empty RepoPath")
	}
	if _, err := mgr.PrepareSnapshot(ctx, workspace.SnapshotRequest{RepoPath: repoDir, Commit: "--exec=evil"}); err == nil {
		t.Fatalf("expected error for flag-like commit")
	}
	if _, err := mgr.PrepareSnapshot(ctx, workspace.SnapshotRequest{RepoPath: repoDir, ExcludePatterns: []string{""}}); err == nil {
		t.Fatalf("expected error for empty exclude pattern")
	}

	// PrepareSnapshot cap enforcement.
	cappedMgr := workspace.NewLocalManager(t.TempDir(), workspace.WithMaxFiles(1))
	if _, err := cappedMgr.PrepareSnapshot(ctx, workspace.SnapshotRequest{RepoPath: repoDir}); err == nil {
		t.Fatalf("expected error when snapshot exceeds MaxFiles")
	}

	// ArchiveStream error on empty/missing SnapshotDir.
	if _, err := mgr.ArchiveStream(ctx, workspace.Snapshot{}); err == nil {
		t.Fatalf("expected error for empty SnapshotDir")
	}
	if _, err := mgr.ArchiveStream(ctx, workspace.Snapshot{SnapshotDir: filepath.Join(t.TempDir(), "missing")}); err == nil {
		t.Fatalf("expected error for missing SnapshotDir")
	}

	// ComputeDiff error on empty SnapshotDir, nil tar, and invalid tar stream.
	if _, err := mgr.ComputeDiff(ctx, workspace.Snapshot{}, bytes.NewReader(nil)); err == nil {
		t.Fatalf("expected error for empty SnapshotDir")
	}
	snap, err := mgr.PrepareSnapshot(ctx, workspace.SnapshotRequest{RepoPath: repoDir})
	if err != nil {
		t.Fatalf("PrepareSnapshot failed: %v", err)
	}
	if _, err := mgr.ComputeDiff(ctx, snap, nil); err == nil {
		t.Fatalf("expected error for nil tar stream")
	}
	if _, err := mgr.ComputeDiff(ctx, snap, strings.NewReader("not-a-valid-tar")); err == nil {
		t.Fatalf("expected error for invalid tar stream")
	}

	// Export errors for an empty destination plus skipping unknown paths.
	exportTar := buildTarBytes(t, []tarEntrySpec{
		{Name: "main.go", Typeflag: tar.TypeReg, Body: []byte("package main\n")},
	})
	if _, err := mgr.ExportDiff(ctx, snap, bytes.NewReader(exportTar), workspace.ExportRequest{}); err == nil {
		t.Fatalf("expected error for empty DestPath")
	}

	// Binary added & modified & deleted in ComputeDiff, plus Export skipping unknown path.
	binTar := buildTarBytes(t, []tarEntrySpec{
		{Name: ".gitignore", Typeflag: tar.TypeReg, Body: []byte(".env\n")},
		{Name: "main.go", Typeflag: tar.TypeReg, Body: []byte{0x00, 0x01, 0x02}},
		{Name: "added.bin", Typeflag: tar.TypeReg, Body: []byte{0xff, 0xfe, 0x00}},
		{Name: "dir_only", Typeflag: tar.TypeDir},
	})
	binCS, err := mgr.ComputeDiff(ctx, snap, bytes.NewReader(binTar))
	if err != nil {
		t.Fatalf("ComputeDiff binary failed: %v", err)
	}
	if len(binCS.Unsupported) != 2 {
		t.Fatalf("expected 2 unsupported binary entries, got %+v", binCS.Unsupported)
	}
	res, err := mgr.ExportDiff(ctx, snap, bytes.NewReader(binTar), workspace.ExportRequest{
		DestPath: t.TempDir(),
		Paths:    []string{"does-not-exist.txt"},
	})
	if err != nil {
		t.Fatalf("Export skip unknown failed: %v", err)
	}
	if !slices.Equal(res.Skipped, []string{"does-not-exist.txt"}) {
		t.Fatalf("Skipped = %v, want [does-not-exist.txt]", res.Skipped)
	}
}

func TestComputeDiffRemovesStagingOnSuccessAndError(t *testing.T) {
	ctx := context.Background()
	repoDir := initTestRepo(t)
	baseDir := t.TempDir()
	mgr := workspace.NewLocalManager(baseDir)
	snap, err := mgr.PrepareSnapshot(ctx, workspace.SnapshotRequest{SandboxID: "sbx-clean", RepoPath: repoDir})
	if err != nil {
		t.Fatalf("PrepareSnapshot: %v", err)
	}
	stagingRoot := filepath.Join(baseDir, "staging")

	assertNoStaging := func(t *testing.T) {
		t.Helper()
		entries, err := os.ReadDir(stagingRoot)
		if err != nil && !os.IsNotExist(err) {
			t.Fatalf("read staging root: %v", err)
		}
		if len(entries) != 0 {
			t.Fatalf("staging root still holds %d entries: %v", len(entries), entries)
		}
	}

	t.Run("success", func(t *testing.T) {
		guestTar := buildTarBytes(t, []tarEntrySpec{
			{Name: "main.go", Typeflag: tar.TypeReg, Body: []byte("package main\n")},
		})
		changes, err := mgr.ComputeDiff(ctx, snap, bytes.NewReader(guestTar))
		if err != nil {
			t.Fatalf("ComputeDiff: %v", err)
		}
		if changes.StagingDir != "" {
			t.Fatalf("StagingDir = %q after ComputeDiff, want empty", changes.StagingDir)
		}
		payload, err := json.Marshal(changes)
		if err != nil {
			t.Fatalf("marshal changes: %v", err)
		}
		if strings.Contains(string(payload), "StagingDir") || strings.Contains(string(payload), stagingRoot) {
			t.Fatalf("serialized changes leaked deleted staging path: %s", payload)
		}
		assertNoStaging(t)
	})

	t.Run("error", func(t *testing.T) {
		guestTar := buildTarBytes(t, []tarEntrySpec{
			{Name: "../../escape.txt", Typeflag: tar.TypeReg, Body: []byte("evil")},
		})
		if _, err := mgr.ComputeDiff(ctx, snap, bytes.NewReader(guestTar)); err == nil {
			t.Fatal("expected traversal rejection")
		}
		assertNoStaging(t)
	})
}

func TestExportDiffExportsAndCleansStaging(t *testing.T) {
	ctx := context.Background()
	repoDir := initTestRepo(t)
	baseDir := t.TempDir()
	mgr := workspace.NewLocalManager(baseDir)
	snap, err := mgr.PrepareSnapshot(ctx, workspace.SnapshotRequest{SandboxID: "sbx-export", RepoPath: repoDir})
	if err != nil {
		t.Fatalf("PrepareSnapshot: %v", err)
	}
	guestTar := buildTarBytes(t, []tarEntrySpec{
		{Name: "main.go", Typeflag: tar.TypeReg, Body: []byte("package main\n\nfunc main() {}\n")},
	})
	destDir := t.TempDir()
	result, err := mgr.ExportDiff(ctx, snap, bytes.NewReader(guestTar), workspace.ExportRequest{
		DestPath: destDir,
		Paths:    []string{"main.go"},
	})
	if err != nil {
		t.Fatalf("ExportDiff: %v", err)
	}
	if !slices.Equal(result.Exported, []string{"main.go"}) {
		t.Fatalf("Exported = %v, want [main.go]", result.Exported)
	}
	exported, err := os.ReadFile(filepath.Join(destDir, "main.go"))
	if err != nil || !strings.Contains(string(exported), "func main()") {
		t.Fatalf("exported main.go = %q (%v)", exported, err)
	}
	entries, readErr := os.ReadDir(filepath.Join(baseDir, "staging"))
	if readErr != nil && !os.IsNotExist(readErr) {
		t.Fatalf("read staging root: %v", readErr)
	}
	if len(entries) != 0 {
		t.Fatalf("staging root still holds %d entries after ExportDiff", len(entries))
	}
}

func TestWorkspaceReviewRegressions(t *testing.T) {
	ctx := context.Background()
	repoDir := initTestRepo(t)
	mgr := workspace.NewLocalManager(t.TempDir())

	snap, err := mgr.PrepareSnapshot(ctx, workspace.SnapshotRequest{
		SandboxID: "sbx-reg",
		RepoPath:  repoDir,
	})
	if err != nil {
		t.Fatalf("PrepareSnapshot failed: %v", err)
	}

	t.Run("B1 case-insensitive and nested .git suppressed in ComputeDiff and refused in Export", func(t *testing.T) {
		guestTar := buildTarBytes(t, []tarEntrySpec{
			{Name: ".gitignore", Typeflag: tar.TypeReg, Body: []byte(".env\n")},
			{Name: "main.go", Typeflag: tar.TypeReg, Body: []byte("package main\n\nfunc main() {\n\tprintln(\"committed\")\n}\n")},
			{Name: "old.txt", Typeflag: tar.TypeReg, Body: []byte("to be deleted\n")},
			{Name: "docs/notes.txt", Typeflag: tar.TypeReg, Body: []byte("secret design notes\n")},
			{Name: ".GIT/hooks/pre-commit", Typeflag: tar.TypeReg, Body: []byte("#!/bin/sh\necho pwn\n"), Mode: 0o755},
			{Name: "sub/.git/config", Typeflag: tar.TypeReg, Body: []byte("[core]\n\tfsmonitor = evil\n")},
		})
		cs, err := mgr.ComputeDiff(ctx, snap, bytes.NewReader(guestTar))
		if err != nil {
			t.Fatalf("ComputeDiff failed: %v", err)
		}
		if len(cs.Changes) != 0 {
			t.Fatalf("expected 0 changes when only .GIT/ and sub/.git/ differ, got %+v", cs.Changes)
		}
	})

	t.Run("H3 PrepareSnapshot does not hang when cap exceeded on large repo", func(t *testing.T) {
		bigRepo := filepath.Join(t.TempDir(), "big-repo")
		if err := os.MkdirAll(bigRepo, 0o755); err != nil {
			t.Fatalf("mkdir big-repo: %v", err)
		}
		runGit(t, bigRepo, "init")
		runGit(t, bigRepo, "config", "user.email", "test@example.com")
		runGit(t, bigRepo, "config", "user.name", "Test User")
		payload := strings.Repeat("A", 200*1024)
		for i := range 20 {
			writeHostFile(t, filepath.Join(bigRepo, fmt.Sprintf("f%02d.txt", i)), payload)
		}
		runGit(t, bigRepo, "add", ".")
		runGit(t, bigRepo, "commit", "-m", "big")

		cappedMgr := workspace.NewLocalManager(t.TempDir(), workspace.WithMaxFiles(1))
		done := make(chan error, 1)
		go func() {
			_, err := cappedMgr.PrepareSnapshot(ctx, workspace.SnapshotRequest{
				SandboxID: "sbx-big",
				RepoPath:  bigRepo,
			})
			done <- err
		}()
		select {
		case err := <-done:
			assertAppErrorExit(t, err, domain.ExitPolicyDenied)
		case <-time.After(2 * time.Second):
			t.Fatalf("PrepareSnapshot hung on pipe when capped early")
		}
	})

	t.Run("M1 Export refuses case-variant RepoPath overlap on APFS", func(t *testing.T) {
		// Create a case-variant path if the filesystem is case-insensitive.
		upperRepo := filepath.Join(filepath.Dir(repoDir), strings.ToUpper(filepath.Base(repoDir)))
		if _, err := os.Stat(upperRepo); err == nil {
			guestTar := buildTarBytes(t, []tarEntrySpec{
				{Name: "x.txt", Typeflag: tar.TypeReg, Body: []byte("x\n")},
			})
			_, err := mgr.ExportDiff(ctx, snap, bytes.NewReader(guestTar), workspace.ExportRequest{
				DestPath: filepath.Join(upperRepo, "out"),
			})
			assertAppErrorExit(t, err, domain.ExitPolicyDenied)
		}
	})

	t.Run("M2 ExcludePatterns match nested basenames and double-star globs", func(t *testing.T) {
		nestedRepo := filepath.Join(t.TempDir(), "nested-repo")
		if err := os.MkdirAll(nestedRepo, 0o755); err != nil {
			t.Fatalf("mkdir nested-repo: %v", err)
		}
		runGit(t, nestedRepo, "init")
		runGit(t, nestedRepo, "config", "user.email", "test@example.com")
		runGit(t, nestedRepo, "config", "user.name", "Test User")
		writeHostFile(t, filepath.Join(nestedRepo, "app.go"), "package app\n")
		writeHostFile(t, filepath.Join(nestedRepo, "config", ".env"), "SECRET=1\n")
		writeHostFile(t, filepath.Join(nestedRepo, "config", "prod.env"), "SECRET=2\n")
		writeHostFile(t, filepath.Join(nestedRepo, "a", "b", "secret.key"), "key\n")
		runGit(t, nestedRepo, "add", ".")
		runGit(t, nestedRepo, "commit", "-m", "nested")

		nestedSnap, err := mgr.PrepareSnapshot(ctx, workspace.SnapshotRequest{
			SandboxID:       "sbx-nested",
			RepoPath:        nestedRepo,
			ExcludePatterns: []string{".env", "*.env", "**/*.key"},
		})
		if err != nil {
			t.Fatalf("PrepareSnapshot failed: %v", err)
		}
		for _, excluded := range []string{"config/.env", "config/prod.env", "a/b/secret.key"} {
			if _, err := os.Lstat(filepath.Join(nestedSnap.SnapshotDir, excluded)); !os.IsNotExist(err) {
				t.Fatalf("expected nested %q to be excluded", excluded)
			}
		}
		if _, err := os.Stat(filepath.Join(nestedSnap.SnapshotDir, "app.go")); err != nil {
			t.Fatalf("expected app.go in snapshot: %v", err)
		}
	})

	t.Run("M3 control characters in tar names rejected", func(t *testing.T) {
		for _, badName := range []string{"evil\n+++ b/fake", "tab\tname", "esc\x1b[31m", "del\x7fname"} {
			guestTar := buildTarBytes(t, []tarEntrySpec{
				{Name: badName, Typeflag: tar.TypeReg, Body: []byte("evil")},
			})
			_, err := mgr.ComputeDiff(ctx, snap, bytes.NewReader(guestTar))
			assertAppErrorExit(t, err, domain.ExitPolicyDenied)
		}
	})

	t.Run("M4 duplicate tar entries rejected", func(t *testing.T) {
		guestTar := buildTarBytes(t, []tarEntrySpec{
			{Name: "dup.txt", Typeflag: tar.TypeReg, Body: []byte("hello")},
			{Name: "dup.txt", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"},
		})
		_, err := mgr.ComputeDiff(ctx, snap, bytes.NewReader(guestTar))
		assertAppErrorExit(t, err, domain.ExitPolicyDenied)
	})

	t.Run("M5 snapshot dir is 0700, files are 0600, and staging is removed", func(t *testing.T) {
		info, err := os.Stat(snap.SnapshotDir)
		if err != nil {
			t.Fatalf("stat snapshotDir: %v", err)
		}
		if perm := info.Mode().Perm(); perm != 0o700 {
			t.Fatalf("snapshotDir perm = %o, want 0700", perm)
		}
		fileInfo, err := os.Stat(filepath.Join(snap.SnapshotDir, "main.go"))
		if err != nil {
			t.Fatalf("stat snapshot main.go: %v", err)
		}
		if perm := fileInfo.Mode().Perm(); perm != 0o600 {
			t.Fatalf("snapshot file perm = %o, want 0600", perm)
		}

		guestTar := buildTarBytes(t, []tarEntrySpec{
			{Name: "staged.txt", Typeflag: tar.TypeReg, Body: []byte("hi")},
		})
		cs, err := mgr.ComputeDiff(ctx, snap, bytes.NewReader(guestTar))
		if err != nil {
			t.Fatalf("ComputeDiff failed: %v", err)
		}
		if _, err := os.Stat(cs.StagingDir); !os.IsNotExist(err) {
			t.Fatalf("staging dir should be removed after ComputeDiff: %v", err)
		}
	})

	t.Run("M6 non-regular tar headers count toward maxFiles cap", func(t *testing.T) {
		smallMgr := workspace.NewLocalManager(t.TempDir(), workspace.WithMaxFiles(2))
		guestTar := buildTarBytes(t, []tarEntrySpec{
			{Name: "d1", Typeflag: tar.TypeDir},
			{Name: "d2", Typeflag: tar.TypeDir},
			{Name: "s3", Typeflag: tar.TypeSymlink, Linkname: "d1"},
		})
		_, err := smallMgr.ComputeDiff(ctx, snap, bytes.NewReader(guestTar))
		assertAppErrorExit(t, err, domain.ExitPolicyDenied)
	})

	t.Run("Low unified diff handles trailing newline change and ArchiveStream closes cleanly", func(t *testing.T) {
		nlRepo := filepath.Join(t.TempDir(), "nl-repo")
		if err := os.MkdirAll(nlRepo, 0o755); err != nil {
			t.Fatalf("mkdir nl-repo: %v", err)
		}
		runGit(t, nlRepo, "init")
		runGit(t, nlRepo, "config", "user.email", "test@example.com")
		runGit(t, nlRepo, "config", "user.name", "Test User")
		writeHostFile(t, filepath.Join(nlRepo, "a.txt"), "a")
		runGit(t, nlRepo, "add", ".")
		runGit(t, nlRepo, "commit", "-m", "nl")

		nlSnap, err := mgr.PrepareSnapshot(ctx, workspace.SnapshotRequest{SandboxID: "nl", RepoPath: nlRepo})
		if err != nil {
			t.Fatalf("PrepareSnapshot failed: %v", err)
		}
		guestTar := buildTarBytes(t, []tarEntrySpec{
			{Name: "a.txt", Typeflag: tar.TypeReg, Body: []byte("a\n")},
		})
		cs, err := mgr.ComputeDiff(ctx, nlSnap, bytes.NewReader(guestTar))
		if err != nil {
			t.Fatalf("ComputeDiff failed: %v", err)
		}
		if len(cs.Changes) != 1 || !strings.Contains(cs.Changes[0].UnifiedDiff, "\\ No newline at end of file") {
			t.Fatalf("expected unified diff with newline marker, got %+v", cs.Changes)
		}

		// Closing ArchiveStream early must not block.
		rc, err := mgr.ArchiveStream(ctx, nlSnap)
		if err != nil {
			t.Fatalf("ArchiveStream failed: %v", err)
		}
		if err := rc.Close(); err != nil {
			t.Fatalf("early Close failed: %v", err)
		}
	})
}
