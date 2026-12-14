package workspace

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

func TestExportRejectsInvalidHandBuiltChangeSets(t *testing.T) {
	ctx := context.Background()
	mgr := NewLocalManager(t.TempDir())

	if _, err := mgr.export(ctx, ChangeSet{StagingDir: t.TempDir()}, ExportRequest{}); domain.ExitCodeOf(err) != domain.ExitUsage {
		t.Fatalf("empty destination error = %v, want usage exit", err)
	}
	if _, err := mgr.export(ctx, ChangeSet{}, ExportRequest{DestPath: t.TempDir()}); domain.ExitCodeOf(err) != domain.ExitUsage {
		t.Fatalf("empty staging error = %v, want usage exit", err)
	}

	for _, gitPath := range []string{".GIT/hooks/pre-commit", "sub/.git/config"} {
		changes := ChangeSet{
			StagingDir: t.TempDir(),
			Changes:    []FileChange{{Path: gitPath, Kind: ChangeAdded, Mode: 0o600}},
		}
		_, err := mgr.export(ctx, changes, ExportRequest{
			DestPath: filepath.Join(t.TempDir(), "out"),
			Paths:    []string{gitPath},
		})
		if domain.ExitCodeOf(err) != domain.ExitPolicyDenied {
			t.Fatalf("export %q error = %v, want policy denial", gitPath, err)
		}
	}
}
