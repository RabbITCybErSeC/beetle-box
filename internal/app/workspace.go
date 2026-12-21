package app

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/runtime"
	"github.com/RabbITCybErSeC/beetle-box/internal/state"
	"github.com/RabbITCybErSeC/beetle-box/internal/workspace"
)

const defaultGuestWorkspace = "/workspace"

// stagedCopyOut describes one validated guest file waiting for a host write.
type stagedCopyOut struct {
	relPath  string
	destPath string
	mode     fs.FileMode
	data     []byte
}

// copyLimits bounds copy tar streams held in host memory, in both directions.
type copyLimits struct {
	maxFiles      int
	maxFileBytes  int64
	maxTotalBytes int64
}

var defaultCopyLimits = copyLimits{
	maxFiles:      50_000,
	maxFileBytes:  64 << 20,
	maxTotalBytes: 512 << 20,
}

// cappedBuffer stops accepting writes once limit bytes would be exceeded.
type cappedBuffer struct {
	buf      bytes.Buffer
	limit    int64
	exceeded bool
}

var errCopyCapExceeded = errors.New("guest stream exceeds size cap")

func (buffer *cappedBuffer) Write(p []byte) (int, error) {
	if buffer.exceeded || int64(buffer.buf.Len()+len(p)) > buffer.limit {
		buffer.exceeded = true
		return 0, errCopyCapExceeded
	}
	return buffer.buf.Write(p)
}

func capExceeded(message string) error {
	return &domain.AppError{Code: "CAP_EXCEEDED", Message: message, ExitCode: domain.ExitPolicyDenied}
}

// ReviewChanges streams /workspace from the guest container and computes a host-side diff.
func (s *WorkspaceService) ReviewChanges(ctx context.Context, sandboxID string) (workspace.ChangeSet, error) {
	if err := ctx.Err(); err != nil {
		return workspace.ChangeSet{}, err
	}
	snap, tarBuf, err := s.guestWorkspaceTar(ctx, sandboxID)
	if err != nil {
		return workspace.ChangeSet{}, err
	}
	return s.workspace.ComputeDiff(ctx, snap, &tarBuf.buf)
}

// guestWorkspaceTar validates live sandbox state and streams the guest /workspace archive.
func (s *WorkspaceService) guestWorkspaceTar(ctx context.Context, sandboxID string) (workspace.Snapshot, *cappedBuffer, error) {
	rec, err := s.state.Get(ctx, sandboxID)
	if err != nil {
		return workspace.Snapshot{}, nil, err
	}
	if rec.SnapshotDir == "" {
		return workspace.Snapshot{}, nil, &domain.AppError{
			Code:     "MISSING_SNAPSHOT",
			Message:  fmt.Sprintf("sandbox %q has no baseline snapshot", sandboxID),
			ExitCode: domain.ExitError,
		}
	}
	if err := requireRunningContainer(ctx, s.runtime, rec, "resume the sandbox to review workspace changes"); err != nil {
		return workspace.Snapshot{}, nil, err
	}

	tarBuf := &cappedBuffer{limit: s.limits.maxTotalBytes}
	code, err := s.runtime.Exec(ctx, containerIDFor(rec), runtime.ExecRequest{
		Command: []string{"tar", "-cf", "-", "-C", defaultGuestWorkspace, "."},
		Stdout:  tarBuf,
	})
	if tarBuf.exceeded {
		return workspace.Snapshot{}, nil, capExceeded(fmt.Sprintf("guest workspace exceeds max total bytes (%d)", s.limits.maxTotalBytes))
	}
	if err != nil {
		return workspace.Snapshot{}, nil, &domain.AppError{
			Code:     "GUEST_TAR_FAILED",
			Message:  fmt.Sprintf("failed to stream /workspace from guest: %s", safeErrorDetail(err)),
			ExitCode: domain.ExitRuntimeExecError,
			Err:      err,
		}
	}
	if code != 0 {
		return workspace.Snapshot{}, nil, &domain.AppError{
			Code:     "GUEST_TAR_FAILED",
			Message:  fmt.Sprintf("guest tar exited with status %d", code),
			ExitCode: domain.ExitRuntimeExecError,
		}
	}

	snap := workspace.Snapshot{
		SandboxID:   rec.ID,
		RepoPath:    rec.WorkspacePath,
		Commit:      rec.SnapshotCommit,
		SnapshotDir: rec.SnapshotDir,
	}
	return snap, tarBuf, nil
}

// safeErrorDetail returns a concise operator-facing cause without secret values.
func safeErrorDetail(err error) string {
	var appErr *domain.AppError
	if errors.As(err, &appErr) && appErr.Message != "" {
		return appErr.Message
	}
	return err.Error()
}

// Export computes host-side diffs and exports reviewed changes with overwrite consent checks.
func (s *WorkspaceService) Export(ctx context.Context, req ExportChangesRequest) (workspace.ExportResult, error) {
	if err := ctx.Err(); err != nil {
		return workspace.ExportResult{}, err
	}
	snap, tarBuf, err := s.guestWorkspaceTar(ctx, req.SandboxID)
	if err != nil {
		return workspace.ExportResult{}, err
	}

	res, err := s.workspace.ExportDiff(ctx, snap, &tarBuf.buf, workspace.ExportRequest{
		DestPath:      req.DestPath,
		Paths:         req.Paths,
		Overwrite:     req.Overwrite,
		ReviewID:      req.ReviewID,
		RequireReview: req.RequireReview,
	})
	if err != nil {
		return workspace.ExportResult{}, err
	}

	_ = s.events.Append(ctx, state.Event{
		ID:        newID("ev"),
		SandboxID: req.SandboxID,
		Timestamp: time.Now().UTC(),
		Level:     "info",
		Source:    "app",
		Kind:      "workspace.exported",
		Message:   fmt.Sprintf("exported %d file(s)", len(res.Exported)),
		Fields: map[string]any{
			"dest_path": req.DestPath,
			"exported":  len(res.Exported),
		},
	})
	return res, nil
}

// CopyIn validates host source paths and streams a tar archive into the guest workspace.
func (service *WorkspaceService) CopyIn(ctx context.Context, req CopyInRequest) (CopyResult, error) {
	if err := ctx.Err(); err != nil {
		return CopyResult{}, err
	}

	srcPath, err := service.workspace.ValidateCopyPath(req.HostRoot, req.HostRelPath, false)
	if err != nil {
		return CopyResult{}, err
	}

	guestDest := req.GuestDestDir
	if guestDest == "" {
		guestDest = defaultGuestWorkspace
	}
	if err := validateGuestDestDir(guestDest); err != nil {
		return CopyResult{}, err
	}

	rec, err := service.state.Get(ctx, req.SandboxID)
	if err != nil {
		return CopyResult{}, err
	}
	if err := requireRunningContainer(ctx, service.runtime, rec, "resume the sandbox before copying files into it"); err != nil {
		return CopyResult{}, err
	}

	tarBytes, files, totalBytes, err := packHostPath(srcPath, filepath.ToSlash(filepath.Clean(req.HostRelPath)), service.limits)
	if err != nil {
		return CopyResult{}, err
	}

	containerID := containerIDFor(rec)
	// Reject any symlinked parent before mkdir/tar can follow it. guestDest is
	// passed as $1 so it is never interpolated into the shell script.
	guestDestCheck := `target=$1; while [ "$target" != "/workspace" ] && [ "$target" != "/" ]; do [ ! -L "$target" ] || exit 1; target=$(dirname "$target"); done; [ ! -L /workspace ]`
	if code, err := service.runtime.Exec(ctx, containerID, runtime.ExecRequest{
		Command: []string{"/bin/sh", "-c", guestDestCheck, "--", guestDest},
	}); err != nil {
		return CopyResult{}, &domain.AppError{
			Code:     "COPY_IN_FAILED",
			Message:  fmt.Sprintf("failed to check guest destination %q: %s", guestDest, safeErrorDetail(err)),
			ExitCode: domain.ExitRuntimeExecError,
			Err:      err,
		}
	} else if code != 0 {
		return CopyResult{}, &domain.AppError{
			Code:     "SYMLINK_FORBIDDEN",
			Message:  fmt.Sprintf("guest destination %q crosses a symlink", guestDest),
			NextStep: "choose a destination whose existing parent directories are real directories",
			ExitCode: domain.ExitPolicyDenied,
		}
	}
	if code, err := service.runtime.Exec(ctx, containerID, runtime.ExecRequest{
		Command: []string{"mkdir", "-p", "--", guestDest},
	}); err != nil {
		return CopyResult{}, &domain.AppError{
			Code:     "COPY_IN_FAILED",
			Message:  fmt.Sprintf("failed to create guest destination %q: %s", guestDest, safeErrorDetail(err)),
			ExitCode: domain.ExitRuntimeExecError,
			Err:      err,
		}
	} else if code != 0 {
		return CopyResult{}, &domain.AppError{
			Code:     "COPY_IN_FAILED",
			Message:  fmt.Sprintf("guest mkdir %q exited with status %d", guestDest, code),
			ExitCode: domain.ExitRuntimeExecError,
		}
	}

	code, err := service.runtime.Exec(ctx, containerID, runtime.ExecRequest{
		Command: []string{"tar", "-xf", "-", "-C", guestDest},
		Stdin:   bytes.NewReader(tarBytes),
	})
	if err != nil {
		return CopyResult{}, &domain.AppError{
			Code:     "COPY_IN_FAILED",
			Message:  "failed to stream files into guest",
			ExitCode: domain.ExitRuntimeExecError,
			Err:      err,
		}
	}
	if code != 0 {
		return CopyResult{}, &domain.AppError{
			Code:     "COPY_IN_FAILED",
			Message:  fmt.Sprintf("guest tar extraction exited with status %d", code),
			ExitCode: domain.ExitRuntimeExecError,
		}
	}

	_ = service.events.Append(ctx, state.Event{
		ID:        newID("ev"),
		SandboxID: rec.ID,
		Timestamp: time.Now().UTC(),
		Level:     "info",
		Source:    "app",
		Kind:      "workspace.copy_in",
		Message:   fmt.Sprintf("copied %d file(s) into guest", len(files)),
	})
	return CopyResult{Files: files, Bytes: totalBytes}, nil
}

// CopyOut streams a guest path as tar, validates all tar headers, and writes regular files to host.
// Every entry must sit at or under the requested guest path; it is remapped under HostRelPath.
func (service *WorkspaceService) CopyOut(ctx context.Context, req CopyOutRequest) (CopyResult, error) {
	if err := ctx.Err(); err != nil {
		return CopyResult{}, err
	}

	guestRel, err := sanitizeRelativePath(req.GuestPath)
	if err != nil {
		return CopyResult{}, err
	}
	hostRel := guestRel
	if req.HostRelPath != "" {
		if hostRel, err = sanitizeRelativePath(req.HostRelPath); err != nil {
			return CopyResult{}, err
		}
	}
	if _, err := service.workspace.ValidateCopyPath(req.HostRoot, hostRel, false); err != nil {
		return CopyResult{}, err
	}

	rec, err := service.state.Get(ctx, req.SandboxID)
	if err != nil {
		return CopyResult{}, err
	}
	if err := requireRunningContainer(ctx, service.runtime, rec, "resume the sandbox before copying files out of it"); err != nil {
		return CopyResult{}, err
	}
	tarBuf := &cappedBuffer{limit: service.limits.maxTotalBytes}
	code, err := service.runtime.Exec(ctx, containerIDFor(rec), runtime.ExecRequest{
		// "./" keeps a guest path such as "--add-file=x" an operand, never a tar flag.
		Command: []string{"tar", "-cf", "-", "-C", defaultGuestWorkspace, "./" + guestRel},
		Stdout:  tarBuf,
	})
	if tarBuf.exceeded {
		return CopyResult{}, capExceeded(fmt.Sprintf("guest tar exceeds max total bytes (%d)", service.limits.maxTotalBytes))
	}
	if err != nil {
		return CopyResult{}, &domain.AppError{
			Code:     "COPY_OUT_FAILED",
			Message:  "failed to stream files from guest",
			ExitCode: domain.ExitRuntimeExecError,
			Err:      err,
		}
	}
	if code != 0 {
		return CopyResult{}, &domain.AppError{
			Code:     "COPY_OUT_FAILED",
			Message:  fmt.Sprintf("guest tar exited with status %d", code),
			ExitCode: domain.ExitRuntimeExecError,
		}
	}

	tr := tar.NewReader(&tarBuf.buf)
	var planned []stagedCopyOut
	var directories []string
	var totalBytes int64
	seen := map[string]bool{}

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			tarBuf.buf.Reset()
			break
		}
		if err != nil {
			return CopyResult{}, &domain.AppError{
				Code:     "INVALID_TAR_STREAM",
				Message:  "failed to read guest tar stream",
				ExitCode: domain.ExitError,
				Err:      err,
			}
		}
		if hdr.Typeflag == tar.TypeXHeader || hdr.Typeflag == tar.TypeXGlobalHeader {
			continue
		}

		entryRel, err := sanitizeRelativePath(hdr.Name)
		if err != nil {
			return CopyResult{}, err
		}
		if entryRel != guestRel && !strings.HasPrefix(entryRel, guestRel+"/") {
			return CopyResult{}, &domain.AppError{
				Code:     "PATH_TRAVERSAL",
				Message:  fmt.Sprintf("guest tar entry %q is outside requested path %q", entryRel, guestRel),
				ExitCode: domain.ExitPolicyDenied,
			}
		}
		destRel := hostRel + strings.TrimPrefix(entryRel, guestRel)

		lowerRel := strings.ToLower(destRel)
		if seen[lowerRel] {
			return CopyResult{}, &domain.AppError{
				Code:     "DUPLICATE_TAR_ENTRY",
				Message:  fmt.Sprintf("guest tar contains duplicate or case-colliding entry %q", entryRel),
				ExitCode: domain.ExitPolicyDenied,
			}
		}
		seen[lowerRel] = true
		if len(seen) > service.limits.maxFiles {
			return CopyResult{}, capExceeded(fmt.Sprintf("guest tar exceeds max entry count (%d)", service.limits.maxFiles))
		}

		switch hdr.Typeflag {
		case tar.TypeDir:
			destPath, err := service.workspace.ValidateCopyPath(req.HostRoot, destRel, false)
			if err != nil {
				return CopyResult{}, err
			}
			if info, statErr := os.Lstat(destPath); statErr == nil && !info.IsDir() {
				return CopyResult{}, &domain.AppError{
					Code:     "OVERWRITE_REQUIRED",
					Message:  fmt.Sprintf("destination %q is a file, cannot restore a directory there", destRel),
					NextStep: "choose a different host path or remove the conflicting file",
					ExitCode: domain.ExitApprovalRequired,
				}
			} else if statErr != nil && !errors.Is(statErr, fs.ErrNotExist) {
				return CopyResult{}, fmt.Errorf("stat destination %q: %w", destRel, statErr)
			}
			directories = append(directories, destPath)
		case tar.TypeReg:
			destPath, err := service.workspace.ValidateCopyPath(req.HostRoot, destRel, false)
			if err != nil {
				return CopyResult{}, err
			}
			info, statErr := os.Lstat(destPath)
			switch {
			case statErr == nil && info.IsDir():
				return CopyResult{}, &domain.AppError{
					Code:     "OVERWRITE_REQUIRED",
					Message:  fmt.Sprintf("destination %q is a directory, cannot restore a file there", destRel),
					NextStep: "choose a different host path or remove the conflicting directory",
					ExitCode: domain.ExitApprovalRequired,
				}
			case statErr == nil && !req.Overwrite:
				return CopyResult{}, &domain.AppError{
					Code:     "OVERWRITE_REQUIRED",
					Message:  fmt.Sprintf("destination file %q already exists", destRel),
					NextStep: "re-run with overwrite consent enabled to replace existing files",
					ExitCode: domain.ExitApprovalRequired,
				}
			case statErr != nil && !errors.Is(statErr, fs.ErrNotExist):
				return CopyResult{}, fmt.Errorf("stat destination %q: %w", destRel, statErr)
			}

			if hdr.Size > service.limits.maxFileBytes {
				return CopyResult{}, capExceeded(fmt.Sprintf("guest file %q exceeds max file bytes (%d)", entryRel, service.limits.maxFileBytes))
			}
			body, err := io.ReadAll(io.LimitReader(tr, service.limits.maxFileBytes+1))
			if err != nil {
				return CopyResult{}, fmt.Errorf("read tar entry %q: %w", entryRel, err)
			}
			if int64(len(body)) > service.limits.maxFileBytes {
				return CopyResult{}, capExceeded(fmt.Sprintf("guest file %q exceeds max file bytes (%d)", entryRel, service.limits.maxFileBytes))
			}
			mode := fs.FileMode(hdr.Mode) & fs.ModePerm
			if mode == 0 {
				mode = 0o644
			}
			planned = append(planned, stagedCopyOut{
				relPath:  destRel,
				destPath: destPath,
				mode:     mode,
				data:     body,
			})
			totalBytes += int64(len(body))
		default:
			return CopyResult{}, &domain.AppError{
				Code:     "UNSUPPORTED_TAR_ENTRY",
				Message:  fmt.Sprintf("tar entry %q has forbidden type %q", entryRel, hdr.Typeflag),
				ExitCode: domain.ExitPolicyDenied,
			}
		}
	}

	files := make([]string, 0, len(planned))
	for _, directory := range directories {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			return CopyResult{}, fmt.Errorf("create destination directory: %w", err)
		}
	}
	for _, item := range planned {
		if err := os.MkdirAll(filepath.Dir(item.destPath), 0o755); err != nil {
			return CopyResult{}, fmt.Errorf("create destination directory: %w", err)
		}
		if err := writeFileAtomic(item.destPath, item.data, item.mode); err != nil {
			return CopyResult{}, fmt.Errorf("write destination %q: %w", item.relPath, err)
		}
		files = append(files, item.relPath)
	}

	_ = service.events.Append(ctx, state.Event{
		ID:        newID("ev"),
		SandboxID: rec.ID,
		Timestamp: time.Now().UTC(),
		Level:     "info",
		Source:    "app",
		Kind:      "workspace.copy_out",
		Message:   fmt.Sprintf("copied %d file(s) from guest", len(files)),
	})
	return CopyResult{Files: files, Bytes: totalBytes}, nil
}

// writeFileAtomic writes via a temp file and rename so a failed copy never leaves partial
// files, and an existing destination symlink is replaced rather than followed.
func writeFileAtomic(destPath string, data []byte, mode fs.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(destPath), ".beetle-copy-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, destPath)
}

func validateGuestDestDir(dest string) error {
	if strings.ContainsRune(dest, 0) {
		return &domain.AppError{
			Code:     "INVALID_PATH",
			Message:  "guest destination contains NUL byte",
			ExitCode: domain.ExitPolicyDenied,
		}
	}
	if strings.ContainsRune(dest, '\\') {
		return &domain.AppError{
			Code:     "INVALID_PATH",
			Message:  "guest destination must not contain backslashes",
			ExitCode: domain.ExitPolicyDenied,
		}
	}
	for _, seg := range strings.Split(dest, "/") {
		if seg == ".." {
			return &domain.AppError{
				Code:     "PATH_TRAVERSAL",
				Message:  fmt.Sprintf("guest destination %q contains parent traversal", dest),
				ExitCode: domain.ExitPolicyDenied,
			}
		}
	}
	cleaned := path.Clean(dest)
	if cleaned != defaultGuestWorkspace && !strings.HasPrefix(cleaned, defaultGuestWorkspace+"/") {
		return &domain.AppError{
			Code:     "PATH_TRAVERSAL",
			Message:  fmt.Sprintf("guest destination %q must stay inside %s", dest, defaultGuestWorkspace),
			ExitCode: domain.ExitPolicyDenied,
		}
	}
	return nil
}

func sanitizeRelativePath(raw string) (string, error) {
	if raw == "" || strings.ContainsRune(raw, 0) {
		return "", &domain.AppError{
			Code:     "INVALID_PATH",
			Message:  "path must be non-empty and free of NUL bytes",
			ExitCode: domain.ExitPolicyDenied,
		}
	}
	if strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "\\") {
		return "", &domain.AppError{
			Code:     "PATH_TRAVERSAL",
			Message:  fmt.Sprintf("absolute path %q is not allowed", raw),
			ExitCode: domain.ExitPolicyDenied,
		}
	}
	slash := strings.ReplaceAll(raw, "\\", "/")
	for _, seg := range strings.Split(slash, "/") {
		if seg == ".." {
			return "", &domain.AppError{
				Code:     "PATH_TRAVERSAL",
				Message:  fmt.Sprintf("path traversal %q is not allowed", raw),
				ExitCode: domain.ExitPolicyDenied,
			}
		}
	}
	cleaned := path.Clean(slash)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", &domain.AppError{
			Code:     "PATH_TRAVERSAL",
			Message:  fmt.Sprintf("invalid relative path %q", raw),
			ExitCode: domain.ExitPolicyDenied,
		}
	}
	return cleaned, nil
}

func packHostPath(srcPath, relName string, limits copyLimits) ([]byte, []string, int64, error) {
	info, err := os.Lstat(srcPath)
	if err != nil {
		return nil, nil, 0, fmt.Errorf("stat %q: %w", relName, err)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return nil, nil, 0, &domain.AppError{
			Code:     "SYMLINK_FORBIDDEN",
			Message:  fmt.Sprintf("symlinks are not allowed in copy-in: %q", relName),
			ExitCode: domain.ExitPolicyDenied,
		}
	}

	buf := &cappedBuffer{limit: limits.maxTotalBytes}
	tw := tar.NewWriter(buf)
	var files []string
	var totalBytes int64
	var entries int

	addFile := func(fullPath, tarName string, fi fs.FileInfo) error {
		file, openErr := os.Open(fullPath)
		if openErr != nil {
			return openErr
		}
		defer file.Close()
		// Bound the read itself: the file may grow after it was listed.
		data, readErr := io.ReadAll(io.LimitReader(file, limits.maxFileBytes+1))
		if readErr != nil {
			return readErr
		}
		if int64(len(data)) > limits.maxFileBytes {
			return capExceeded(fmt.Sprintf("host file %q exceeds max file bytes (%d)", tarName, limits.maxFileBytes))
		}
		hdr := &tar.Header{
			Name:     tarName,
			Mode:     int64(fi.Mode() & fs.ModePerm),
			Size:     int64(len(data)),
			Typeflag: tar.TypeReg,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if _, err := tw.Write(data); err != nil {
			return err
		}
		files = append(files, tarName)
		totalBytes += int64(len(data))
		return nil
	}

	if info.Mode().IsRegular() {
		err = addFile(srcPath, path.Clean(relName), info)
	} else if info.IsDir() {
		err = filepath.WalkDir(srcPath, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entries++; entries > limits.maxFiles {
				return capExceeded(fmt.Sprintf("host source exceeds max entry count (%d)", limits.maxFiles))
			}
			if d.Type()&fs.ModeSymlink != 0 {
				return &domain.AppError{
					Code:     "SYMLINK_FORBIDDEN",
					Message:  fmt.Sprintf("symlinks are not allowed in copy-in: %q", p),
					ExitCode: domain.ExitPolicyDenied,
				}
			}
			rel, relErr := filepath.Rel(srcPath, p)
			if relErr != nil {
				return relErr
			}
			tarName := path.Clean(path.Join(relName, filepath.ToSlash(rel)))
			if d.IsDir() {
				return tw.WriteHeader(&tar.Header{
					Name:     tarName + "/",
					Mode:     0o755,
					Typeflag: tar.TypeDir,
				})
			}
			if !d.Type().IsRegular() {
				return &domain.AppError{
					Code:     "UNSUPPORTED_FILE_TYPE",
					Message:  fmt.Sprintf("special file %q is not allowed in copy-in", tarName),
					ExitCode: domain.ExitPolicyDenied,
				}
			}
			fi, fiErr := d.Info()
			if fiErr != nil {
				return fiErr
			}
			return addFile(p, tarName, fi)
		})
	} else {
		return nil, nil, 0, &domain.AppError{
			Code:     "UNSUPPORTED_FILE_TYPE",
			Message:  fmt.Sprintf("special file %q is not allowed in copy-in", relName),
			ExitCode: domain.ExitPolicyDenied,
		}
	}

	if err == nil {
		err = tw.Close()
	}
	if buf.exceeded {
		return nil, nil, 0, capExceeded(fmt.Sprintf("host tar exceeds max total bytes (%d)", limits.maxTotalBytes))
	}
	if err != nil {
		return nil, nil, 0, err
	}
	return buf.buf.Bytes(), files, totalBytes, nil
}
