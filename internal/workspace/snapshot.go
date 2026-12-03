package workspace

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

const (
	defaultMaxFiles      = 50_000
	defaultMaxFileBytes  = 64 << 20
	defaultMaxTotalBytes = 512 << 20
)

// LocalManager implements Manager using host-side git archive snapshots,
// validated tar-stream staging, and consent-gated file exports.
type LocalManager struct {
	baseDir       string
	maxFiles      int
	maxFileBytes  int64
	maxTotalBytes int64
	seq           atomic.Uint64
}

// Option configures safety limits on LocalManager.
type Option func(*LocalManager)

// WithMaxFiles sets the maximum number of files accepted in a snapshot or diff tar stream.
func WithMaxFiles(maxFiles int) Option {
	return func(m *LocalManager) {
		if maxFiles > 0 {
			m.maxFiles = maxFiles
		}
	}
}

// WithMaxFileBytes sets the maximum byte size of any single file in a snapshot or diff tar stream.
func WithMaxFileBytes(maxBytes int64) Option {
	return func(m *LocalManager) {
		if maxBytes > 0 {
			m.maxFileBytes = maxBytes
		}
	}
}

// WithMaxTotalBytes sets the maximum aggregate byte size across all files in a snapshot or diff tar stream.
func WithMaxTotalBytes(maxBytes int64) Option {
	return func(m *LocalManager) {
		if maxBytes > 0 {
			m.maxTotalBytes = maxBytes
		}
	}
}

// NewLocalManager constructs a host-side workspace Manager rooted at baseDir.
func NewLocalManager(baseDir string, opts ...Option) *LocalManager {
	mgr := &LocalManager{
		baseDir:       baseDir,
		maxFiles:      defaultMaxFiles,
		maxFileBytes:  defaultMaxFileBytes,
		maxTotalBytes: defaultMaxTotalBytes,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(mgr)
		}
	}
	return mgr
}

// PrepareSnapshot creates an isolated committed snapshot via git archive with exclusions applied.
func (m *LocalManager) PrepareSnapshot(ctx context.Context, req SnapshotRequest) (Snapshot, error) {
	if req.RepoPath == "" {
		return Snapshot{}, &domain.AppError{
			Code:     "INVALID_REPOSITORY",
			Message:  "repository path must not be empty",
			ExitCode: domain.ExitUsage,
		}
	}
	if err := validateExcludePatterns(req.ExcludePatterns); err != nil {
		return Snapshot{}, err
	}

	commit := req.Commit
	if commit == "" {
		commit = "HEAD"
	}

	resolvedCommit, err := resolveGitCommit(ctx, req.RepoPath, commit)
	if err != nil {
		return Snapshot{}, err
	}

	snapshotID := m.nextID("snap")
	sandboxPrefix := sanitizeIDSegment(req.SandboxID, "sandbox")
	snapshotDir := filepath.Join(m.baseDir, "snapshots", sandboxPrefix+"-"+snapshotID)
	if err := os.MkdirAll(snapshotDir, 0o700); err != nil {
		return Snapshot{}, &domain.AppError{
			Code:     "SNAPSHOT_CREATE_FAILED",
			Message:  "failed to create snapshot directory",
			ExitCode: domain.ExitError,
			Err:      err,
		}
	}

	fileCount, totalBytes, err := m.extractGitArchive(ctx, req.RepoPath, resolvedCommit, snapshotDir, req.ExcludePatterns)
	if err != nil {
		_ = os.RemoveAll(snapshotDir)
		return Snapshot{}, err
	}

	return Snapshot{
		ID:          snapshotID,
		SandboxID:   req.SandboxID,
		RepoPath:    req.RepoPath,
		Commit:      resolvedCommit,
		SnapshotDir: snapshotDir,
		CreatedAt:   time.Now().UTC(),
		FileCount:   fileCount,
		TotalBytes:  totalBytes,
	}, nil
}

// ArchiveStream emits a deterministic tar stream of regular files from snap.SnapshotDir.
func (m *LocalManager) ArchiveStream(ctx context.Context, snap Snapshot) (io.ReadCloser, error) {
	if snap.SnapshotDir == "" {
		return nil, &domain.AppError{
			Code:     "INVALID_SNAPSHOT",
			Message:  "snapshot directory is empty",
			ExitCode: domain.ExitUsage,
		}
	}
	info, err := os.Stat(snap.SnapshotDir)
	if err != nil || !info.IsDir() {
		return nil, &domain.AppError{
			Code:     "INVALID_SNAPSHOT",
			Message:  fmt.Sprintf("snapshot directory %q is not accessible", snap.SnapshotDir),
			ExitCode: domain.ExitPrerequisiteError,
			Err:      err,
		}
	}

	pr, pw := io.Pipe()
	go func() {
		stop := context.AfterFunc(ctx, func() {
			_ = pw.CloseWithError(ctx.Err())
		})
		defer stop()
		err := writeSnapshotTar(ctx, snap.SnapshotDir, pw)
		_ = pw.CloseWithError(err)
	}()
	return pr, nil
}

func (m *LocalManager) nextID(prefix string) string {
	seq := m.seq.Add(1)
	return fmt.Sprintf("%s-%d-%d", prefix, time.Now().UTC().UnixNano(), seq)
}

func (m *LocalManager) extractGitArchive(
	ctx context.Context,
	repoPath string,
	commit string,
	snapshotDir string,
	excludes []string,
) (int, int64, error) {
	cmdCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	cmd := exec.CommandContext(cmdCtx, "git", "-C", repoPath, "archive", "--format=tar", commit)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return 0, 0, &domain.AppError{
			Code:     "GIT_ARCHIVE_FAILED",
			Message:  "failed to open git archive pipe",
			ExitCode: domain.ExitError,
			Err:      err,
		}
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		return 0, 0, &domain.AppError{
			Code:     "GIT_ARCHIVE_FAILED",
			Message:  "failed to start git archive",
			ExitCode: domain.ExitPrerequisiteError,
			Err:      err,
		}
	}

	fileCount, totalBytes, extractErr := m.readArchiveIntoSnapshot(stdout, snapshotDir, excludes)
	if extractErr != nil {
		// Cancel git and close stdout so git never blocks on a full pipe during Wait.
		cancel()
		_ = stdout.Close()
		_ = cmd.Wait()
		return 0, 0, extractErr
	}
	if waitErr := cmd.Wait(); waitErr != nil {
		return 0, 0, &domain.AppError{
			Code:     "GIT_ARCHIVE_FAILED",
			Message:  fmt.Sprintf("git archive failed: %s", strings.TrimSpace(stderr.String())),
			ExitCode: domain.ExitPrerequisiteError,
			Err:      waitErr,
		}
	}
	return fileCount, totalBytes, nil
}

func (m *LocalManager) readArchiveIntoSnapshot(r io.Reader, snapshotDir string, excludes []string) (int, int64, error) {
	tr := tar.NewReader(r)
	var fileCount int
	var totalBytes int64

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return fileCount, totalBytes, nil
		}
		if err != nil {
			return 0, 0, &domain.AppError{
				Code:     "GIT_ARCHIVE_FAILED",
				Message:  "failed to read git archive tar stream",
				ExitCode: domain.ExitError,
				Err:      err,
			}
		}
		if hdr.Typeflag == tar.TypeXGlobalHeader || hdr.Typeflag == tar.TypeXHeader {
			continue
		}

		cleanRel, isGit, err := sanitizeTarPath(hdr.Name)
		if err != nil {
			return 0, 0, err
		}
		if isGit || cleanRel == "." || matchesExclude(cleanRel, excludes) {
			continue
		}

		targetPath, err := validateCopyPath(snapshotDir, cleanRel, false)
		if err != nil {
			return 0, 0, err
		}

		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(targetPath, 0o700); err != nil {
				return 0, 0, &domain.AppError{
					Code:     "SNAPSHOT_WRITE_FAILED",
					Message:  fmt.Sprintf("failed to create directory %q", cleanRel),
					ExitCode: domain.ExitError,
					Err:      err,
				}
			}
		case tar.TypeReg:
			fileCount++
			if fileCount > m.maxFiles {
				return 0, 0, policyDenied("CAP_EXCEEDED", fmt.Sprintf("snapshot exceeds max file count (%d)", m.maxFiles))
			}
			written, err := writeLimitedRegularFile(targetPath, tr, m.maxFileBytes, 0o600)
			if err != nil {
				return 0, 0, err
			}
			totalBytes += written
			if totalBytes > m.maxTotalBytes {
				return 0, 0, policyDenied("CAP_EXCEEDED", fmt.Sprintf("snapshot exceeds max total bytes (%d)", m.maxTotalBytes))
			}
		default:
			// Committed symlinks or special entries are never dereferenced or created on host.
			continue
		}
	}
}

func writeSnapshotTar(ctx context.Context, snapshotDir string, w io.Writer) error {
	tw := tar.NewWriter(w)
	walkErr := filepath.WalkDir(snapshotDir, func(currentPath string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if currentPath == snapshotDir {
			return nil
		}

		relPath, err := filepath.Rel(snapshotDir, currentPath)
		if err != nil {
			return err
		}
		slashRel := filepath.ToSlash(relPath)
		if hasGitSegment(slashRel) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() || entry.Type()&fs.ModeSymlink != 0 {
			return nil
		}

		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}

		hdr := &tar.Header{
			Name:     slashRel,
			Mode:     int64(info.Mode().Perm()),
			Size:     info.Size(),
			Typeflag: tar.TypeReg,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}

		f, err := os.Open(currentPath)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(tw, f)
		closeErr := f.Close()
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	})
	if walkErr != nil {
		_ = tw.Close()
		return walkErr
	}
	return tw.Close()
}

// ResolveCommit resolves ref (empty means HEAD) to a full commit SHA in repoPath.
func (m *LocalManager) ResolveCommit(ctx context.Context, repoPath, ref string) (string, error) {
	if ref == "" {
		ref = "HEAD"
	}
	return resolveGitCommit(ctx, repoPath, ref)
}

func resolveGitCommit(ctx context.Context, repoPath, commit string) (string, error) {
	if strings.HasPrefix(commit, "-") || strings.ContainsRune(commit, 0) {
		return "", policyDenied("INVALID_COMMIT", fmt.Sprintf("invalid commit reference %q", commit))
	}
	cmd := exec.CommandContext(ctx, "git", "-C", repoPath, "rev-parse", "--verify", commit+"^{commit}")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", &domain.AppError{
			Code:     "INVALID_REPOSITORY",
			Message:  fmt.Sprintf("failed to resolve commit %q in %q: %s", commit, repoPath, strings.TrimSpace(stderr.String())),
			ExitCode: domain.ExitPrerequisiteError,
			Err:      err,
		}
	}
	return strings.TrimSpace(stdout.String()), nil
}

func validateExcludePatterns(patterns []string) error {
	for _, pattern := range patterns {
		if pattern == "" || strings.ContainsRune(pattern, 0) {
			return policyDenied("INVALID_EXCLUDE", "exclude pattern must be non-empty and free of NUL bytes")
		}
		if strings.HasPrefix(pattern, "/") || strings.HasPrefix(pattern, "\\") || hasDrivePrefix(pattern) {
			return policyDenied("PATH_TRAVERSAL", fmt.Sprintf("absolute exclude pattern %q is not allowed", pattern))
		}
		slashPattern := strings.ReplaceAll(pattern, "\\", "/")
		for _, seg := range strings.Split(slashPattern, "/") {
			if seg == ".." {
				return policyDenied("PATH_TRAVERSAL", fmt.Sprintf("exclude pattern %q must not contain '..'", pattern))
			}
		}
	}
	return nil
}

func matchesExclude(relPath string, patterns []string) bool {
	base := path.Base(relPath)
	pathParts := strings.Split(relPath, "/")
	for _, rawPattern := range patterns {
		pattern := strings.TrimPrefix(path.Clean(strings.ReplaceAll(rawPattern, "\\", "/")), "./")
		if pattern == "" || pattern == "." {
			continue
		}
		if relPath == pattern || strings.HasPrefix(relPath, strings.TrimSuffix(pattern, "/")+"/") {
			return true
		}
		if matched, err := path.Match(pattern, relPath); err == nil && matched {
			return true
		}
		if !strings.Contains(pattern, "/") {
			if matched, err := path.Match(pattern, base); err == nil && matched {
				return true
			}
		}
		if prefix, ok := strings.CutSuffix(pattern, "/*"); ok {
			if relPath == prefix || strings.HasPrefix(relPath, prefix+"/") {
				return true
			}
		}
		if strings.Contains(pattern, "**") && matchDoubleStar(strings.Split(pattern, "/"), pathParts) {
			return true
		}
	}
	return false
}

func matchDoubleStar(patParts, pathParts []string) bool {
	if len(patParts) == 0 {
		return len(pathParts) == 0
	}
	if patParts[0] == "**" {
		for i := 0; i <= len(pathParts); i++ {
			if matchDoubleStar(patParts[1:], pathParts[i:]) {
				return true
			}
		}
		return false
	}
	if len(pathParts) == 0 {
		return false
	}
	matched, err := path.Match(patParts[0], pathParts[0])
	if err != nil || !matched {
		return false
	}
	return matchDoubleStar(patParts[1:], pathParts[1:])
}

func normalizedFileMode(mode int64) fs.FileMode {
	if mode&0o111 != 0 {
		return 0o755
	}
	return 0o644
}

func writeLimitedRegularFile(targetPath string, r io.Reader, maxBytes int64, mode fs.FileMode) (int64, error) {
	if err := os.MkdirAll(filepath.Dir(targetPath), 0o700); err != nil {
		return 0, &domain.AppError{
			Code:     "WRITE_FAILED",
			Message:  fmt.Sprintf("failed to create parent directory for %q", targetPath),
			ExitCode: domain.ExitError,
			Err:      err,
		}
	}
	f, err := os.OpenFile(targetPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return 0, &domain.AppError{
			Code:     "WRITE_FAILED",
			Message:  fmt.Sprintf("failed to open %q", targetPath),
			ExitCode: domain.ExitError,
			Err:      err,
		}
	}

	written, copyErr := io.Copy(f, io.LimitReader(r, maxBytes+1))
	closeErr := f.Close()
	if copyErr != nil {
		return 0, &domain.AppError{
			Code:     "WRITE_FAILED",
			Message:  fmt.Sprintf("failed to write %q", targetPath),
			ExitCode: domain.ExitError,
			Err:      copyErr,
		}
	}
	if closeErr != nil {
		return 0, &domain.AppError{
			Code:     "WRITE_FAILED",
			Message:  fmt.Sprintf("failed to close %q", targetPath),
			ExitCode: domain.ExitError,
			Err:      closeErr,
		}
	}
	if written > maxBytes {
		_ = os.Remove(targetPath)
		return 0, policyDenied("CAP_EXCEEDED", fmt.Sprintf("file exceeds max byte limit (%d)", maxBytes))
	}
	return written, nil
}

func sanitizeIDSegment(raw, fallback string) string {
	var b strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return fallback
	}
	return b.String()
}
