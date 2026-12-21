package workspace

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

type stagedFile struct {
	size int64
	mode uint32
}

type exportItem struct {
	relPath  string
	srcPath  string
	destPath string
	mode     fs.FileMode
}

// ComputeDiff validates an untrusted guest tar stream into a temporary host staging
// directory, ignores any guest .git/ directory, flags binary and special entries as
// Unsupported, and computes text diffs against the trusted baseline Snapshot.
// The staging directory is removed before returning; use ExportDiff when the staged
// contents are needed for an export.
func (m *LocalManager) ComputeDiff(ctx context.Context, snap Snapshot, guestWorkspaceTar io.Reader) (ChangeSet, error) {
	stagingDir, changes, err := m.computeDiff(ctx, snap, guestWorkspaceTar)
	if stagingDir != "" {
		_ = os.RemoveAll(stagingDir)
	}
	changes.StagingDir = ""
	return changes, err
}

// ExportDiff computes the guest diff and exports selected paths in one step so the
// temporary staging directory lives exactly as long as the export needs it. When the
// request carries a ReviewID, the fresh diff must match it before any destination write.
func (m *LocalManager) ExportDiff(ctx context.Context, snap Snapshot, guestWorkspaceTar io.Reader, req ExportRequest) (ExportResult, error) {
	stagingDir, changes, err := m.computeDiff(ctx, snap, guestWorkspaceTar)
	if stagingDir != "" {
		defer os.RemoveAll(stagingDir)
	}
	if err != nil {
		return ExportResult{}, err
	}
	if req.RequireReview && req.ReviewID == "" {
		return ExportResult{}, reviewStaleError()
	}
	if req.ReviewID != "" && changes.ReviewID != req.ReviewID {
		return ExportResult{}, reviewStaleError()
	}
	return m.export(ctx, changes, req)
}

// computeDiff returns the staging path even on failure so callers can always clean up.
func (m *LocalManager) computeDiff(ctx context.Context, snap Snapshot, guestWorkspaceTar io.Reader) (string, ChangeSet, error) {
	if snap.SnapshotDir == "" {
		return "", ChangeSet{}, &domain.AppError{
			Code:     "INVALID_SNAPSHOT",
			Message:  "snapshot directory is empty",
			ExitCode: domain.ExitUsage,
		}
	}
	if guestWorkspaceTar == nil {
		return "", ChangeSet{}, &domain.AppError{
			Code:     "INVALID_TAR_STREAM",
			Message:  "guest workspace tar stream must not be nil",
			ExitCode: domain.ExitUsage,
		}
	}

	diffID := m.nextID("diff")
	sandboxPrefix := sanitizeIDSegment(snap.SandboxID, "sandbox")
	stagingDir := filepath.Join(m.baseDir, "staging", sandboxPrefix+"-"+diffID)
	if err := os.MkdirAll(stagingDir, 0o700); err != nil {
		return "", ChangeSet{}, &domain.AppError{
			Code:     "STAGING_CREATE_FAILED",
			Message:  "failed to create staging directory",
			ExitCode: domain.ExitError,
			Err:      err,
		}
	}

	stagedFiles, unsupported, err := m.stageGuestTar(ctx, stagingDir, guestWorkspaceTar)
	if err != nil {
		return stagingDir, ChangeSet{}, err
	}

	baselineFiles, err := collectRegularFiles(snap.SnapshotDir)
	if err != nil {
		return stagingDir, ChangeSet{}, err
	}

	unsupportedSet := make(map[string]struct{}, len(unsupported))
	for _, entry := range unsupported {
		unsupportedSet[entry.Path] = struct{}{}
	}

	allPaths := mergeSortedKeys(baselineFiles, stagedFiles)
	var changes []FileChange

	for _, relPath := range allPaths {
		baseEntry, inBase := baselineFiles[relPath]
		stagedEntry, inStaged := stagedFiles[relPath]

		if inStaged && !inBase {
			stagedBytes, readErr := os.ReadFile(filepath.Join(stagingDir, filepath.FromSlash(relPath)))
			if readErr != nil {
				return stagingDir, ChangeSet{}, wrapIOError("STAGING_READ_FAILED", relPath, readErr)
			}
			if isBinaryData(stagedBytes) {
				unsupported = append(unsupported, UnsupportedChange{Path: relPath, Reason: "binary_file_unsupported"})
				continue
			}
			changes = append(changes, FileChange{
				Path:        relPath,
				Kind:        ChangeAdded,
				Size:        stagedEntry.size,
				Mode:        stagedEntry.mode,
				UnifiedDiff: buildUnifiedDiff(relPath, nil, stagedBytes, ChangeAdded),
			})
			continue
		}

		if inBase && !inStaged {
			if _, alreadyUnsupported := unsupportedSet[relPath]; alreadyUnsupported {
				continue
			}
			baseBytes, readErr := os.ReadFile(filepath.Join(snap.SnapshotDir, filepath.FromSlash(relPath)))
			if readErr != nil {
				return stagingDir, ChangeSet{}, wrapIOError("BASELINE_READ_FAILED", relPath, readErr)
			}
			if isBinaryData(baseBytes) {
				unsupported = append(unsupported, UnsupportedChange{Path: relPath, Reason: "binary_file_unsupported"})
				continue
			}
			changes = append(changes, FileChange{
				Path:        relPath,
				Kind:        ChangeDeleted,
				Size:        baseEntry.size,
				Mode:        baseEntry.mode,
				UnifiedDiff: buildUnifiedDiff(relPath, baseBytes, nil, ChangeDeleted),
			})
			continue
		}

		baseBytes, readErr := os.ReadFile(filepath.Join(snap.SnapshotDir, filepath.FromSlash(relPath)))
		if readErr != nil {
			return stagingDir, ChangeSet{}, wrapIOError("BASELINE_READ_FAILED", relPath, readErr)
		}
		stagedBytes, readErr := os.ReadFile(filepath.Join(stagingDir, filepath.FromSlash(relPath)))
		if readErr != nil {
			return stagingDir, ChangeSet{}, wrapIOError("STAGING_READ_FAILED", relPath, readErr)
		}
		if bytes.Equal(baseBytes, stagedBytes) {
			continue
		}
		if isBinaryData(baseBytes) || isBinaryData(stagedBytes) {
			unsupported = append(unsupported, UnsupportedChange{Path: relPath, Reason: "binary_file_unsupported"})
			continue
		}
		changes = append(changes, FileChange{
			Path:        relPath,
			Kind:        ChangeModified,
			Size:        stagedEntry.size,
			Mode:        stagedEntry.mode,
			UnifiedDiff: buildUnifiedDiff(relPath, baseBytes, stagedBytes, ChangeModified),
		})
	}

	slices.SortFunc(unsupported, func(a, b UnsupportedChange) int {
		return strings.Compare(a.Path, b.Path)
	})

	reviewID, err := reviewFingerprint(snap, stagingDir, changes, unsupported)
	if err != nil {
		return stagingDir, ChangeSet{}, err
	}

	return stagingDir, ChangeSet{
		Snapshot:    snap,
		StagingDir:  stagingDir,
		ReviewID:    reviewID,
		Changes:     changes,
		Unsupported: unsupported,
	}, nil
}

// reviewFingerprint identifies the reviewed contents without archive order,
// timestamps or staging paths, so a fresh diff can be compared before export.
func reviewFingerprint(snap Snapshot, stagingDir string, changes []FileChange, unsupported []UnsupportedChange) (string, error) {
	hasher := sha256.New()
	fmt.Fprintln(hasher, "beetle-box review v1")
	writeReviewField(hasher, snap.SandboxID)
	writeReviewField(hasher, snap.Commit)
	for _, change := range changes {
		writeReviewField(hasher, change.Path)
		writeReviewField(hasher, string(change.Kind))
		writeReviewField(hasher, fmt.Sprintf("%o", change.Mode))
		if change.Kind == ChangeDeleted {
			continue
		}
		data, err := os.ReadFile(filepath.Join(stagingDir, filepath.FromSlash(change.Path)))
		if err != nil {
			return "", wrapIOError("STAGING_READ_FAILED", change.Path, err)
		}
		writeReviewField(hasher, string(data))
	}
	for _, entry := range unsupported {
		writeReviewField(hasher, entry.Path)
		writeReviewField(hasher, entry.Reason)
	}
	return "sha256:" + fmt.Sprintf("%x", hasher.Sum(nil)), nil
}

func writeReviewField(writer io.Writer, value string) {
	fmt.Fprintf(writer, "%d:%s", len(value), value)
}

func reviewStaleError() *domain.AppError {
	return &domain.AppError{
		Code:     "REVIEW_STALE",
		Message:  "workspace contents changed after this review was loaded",
		NextStep: "refresh the changes and review them again before exporting",
		ExitCode: domain.ExitApprovalRequired,
	}
}

// export copies selected regular added/modified files from changes.StagingDir to req.DestPath,
// refusing to target the source checkout or overwrite existing files without explicit consent.
func (m *LocalManager) export(ctx context.Context, changes ChangeSet, req ExportRequest) (ExportResult, error) {
	if req.DestPath == "" {
		return ExportResult{}, &domain.AppError{
			Code:     "INVALID_EXPORT_DEST",
			Message:  "export destination path must not be empty",
			ExitCode: domain.ExitUsage,
		}
	}
	if changes.StagingDir == "" {
		return ExportResult{}, &domain.AppError{
			Code:     "INVALID_CHANGESET",
			Message:  "changeset staging directory is empty",
			ExitCode: domain.ExitUsage,
		}
	}
	if err := validateExportDestination(changes.Snapshot.RepoPath, req.DestPath); err != nil {
		return ExportResult{}, err
	}

	changeByPath := make(map[string]FileChange, len(changes.Changes))
	for _, ch := range changes.Changes {
		changeByPath[ch.Path] = ch
	}

	targetPaths := req.Paths
	if len(targetPaths) == 0 {
		targetPaths = make([]string, 0, len(changes.Changes))
		for _, ch := range changes.Changes {
			targetPaths = append(targetPaths, ch.Path)
		}
	}

	result := ExportResult{
		Unsupported: slices.Clone(changes.Unsupported),
	}
	var plan []exportItem

	for _, relPath := range targetPaths {
		if err := ctx.Err(); err != nil {
			return ExportResult{}, err
		}
		if hasGitSegment(strings.ReplaceAll(relPath, "\\", "/")) {
			return ExportResult{}, policyDenied("GIT_PATH_FORBIDDEN", fmt.Sprintf("exporting .git path %q is forbidden", relPath))
		}
		ch, ok := changeByPath[relPath]
		if !ok || ch.Kind == ChangeDeleted || ch.IsBinary {
			result.Skipped = append(result.Skipped, relPath)
			continue
		}

		srcPath, err := validateCopyPath(changes.StagingDir, relPath, false)
		if err != nil {
			return ExportResult{}, err
		}
		destPath, err := validateCopyPath(req.DestPath, relPath, false)
		if err != nil {
			return ExportResult{}, err
		}

		if _, statErr := os.Lstat(destPath); statErr == nil && !req.Overwrite {
			return ExportResult{}, &domain.AppError{
				Code:     "OVERWRITE_REQUIRED",
				Message:  fmt.Sprintf("destination file %q already exists", relPath),
				NextStep: "re-run with overwrite consent enabled to replace existing files",
				ExitCode: domain.ExitApprovalRequired,
			}
		} else if statErr != nil && !errors.Is(statErr, fs.ErrNotExist) {
			return ExportResult{}, wrapIOError("EXPORT_STAT_FAILED", relPath, statErr)
		}

		mode := fs.FileMode(ch.Mode)
		if mode == 0 {
			mode = 0o644
		}
		plan = append(plan, exportItem{
			relPath:  relPath,
			srcPath:  srcPath,
			destPath: destPath,
			mode:     mode,
		})
	}

	for _, item := range plan {
		if err := ctx.Err(); err != nil {
			return ExportResult{}, err
		}
		if err := copyFileAtomic(item.srcPath, item.destPath, item.mode); err != nil {
			return ExportResult{}, err
		}
		result.Exported = append(result.Exported, item.relPath)
	}

	return result, nil
}

func (m *LocalManager) stageGuestTar(
	ctx context.Context,
	stagingDir string,
	r io.Reader,
) (map[string]stagedFile, []UnsupportedChange, error) {
	tr := tar.NewReader(r)
	staged := make(map[string]stagedFile)
	seen := make(map[string]struct{})
	var unsupported []UnsupportedChange
	var entryCount int
	var totalBytes int64

	for {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return staged, unsupported, nil
		}
		if err != nil {
			return nil, nil, &domain.AppError{
				Code:     "INVALID_TAR_STREAM",
				Message:  "failed to read guest tar stream",
				ExitCode: domain.ExitError,
				Err:      err,
			}
		}
		if hdr.Typeflag == tar.TypeXGlobalHeader || hdr.Typeflag == tar.TypeXHeader {
			continue
		}

		cleanRel, isGit, err := sanitizeTarPath(hdr.Name)
		if err != nil {
			return nil, nil, err
		}
		if isGit || cleanRel == "." {
			continue
		}

		lowerPath := strings.ToLower(cleanRel)
		if _, dup := seen[lowerPath]; dup {
			return nil, nil, policyDenied("DUPLICATE_TAR_ENTRY", fmt.Sprintf("duplicate tar entry %q", cleanRel))
		}
		seen[lowerPath] = struct{}{}

		entryCount++
		if entryCount > m.maxFiles {
			return nil, nil, policyDenied("CAP_EXCEEDED", fmt.Sprintf("guest tar exceeds max entry count (%d)", m.maxFiles))
		}

		switch hdr.Typeflag {
		case tar.TypeDir:
			if _, err := validateCopyPath(stagingDir, cleanRel, false); err != nil {
				return nil, nil, err
			}
		case tar.TypeSymlink:
			reason := "symlink_unsupported"
			if strings.HasPrefix(hdr.Linkname, "/") || hasDrivePrefix(hdr.Linkname) || strings.Contains(hdr.Linkname, "..") {
				reason = "symlink_escape_rejected"
			}
			unsupported = append(unsupported, UnsupportedChange{Path: cleanRel, Reason: reason})
		case tar.TypeLink:
			unsupported = append(unsupported, UnsupportedChange{Path: cleanRel, Reason: "hardlink_unsupported"})
		case tar.TypeFifo, tar.TypeChar, tar.TypeBlock:
			unsupported = append(unsupported, UnsupportedChange{Path: cleanRel, Reason: "special_file_unsupported"})
		case tar.TypeReg:
			if hdr.Size > m.maxFileBytes {
				return nil, nil, policyDenied("CAP_EXCEEDED", fmt.Sprintf("file %q exceeds max byte limit (%d)", cleanRel, m.maxFileBytes))
			}

			targetPath, err := validateCopyPath(stagingDir, cleanRel, false)
			if err != nil {
				return nil, nil, err
			}
			mode := normalizedFileMode(hdr.Mode)
			written, err := writeLimitedRegularFile(targetPath, tr, m.maxFileBytes, 0o600)
			if err != nil {
				return nil, nil, err
			}
			totalBytes += written
			if totalBytes > m.maxTotalBytes {
				return nil, nil, policyDenied("CAP_EXCEEDED", fmt.Sprintf("guest tar exceeds max total bytes (%d)", m.maxTotalBytes))
			}
			staged[cleanRel] = stagedFile{size: written, mode: uint32(mode)}
		default:
			unsupported = append(unsupported, UnsupportedChange{Path: cleanRel, Reason: "unsupported_entry_type"})
		}
	}
}

func collectRegularFiles(root string) (map[string]stagedFile, error) {
	files := make(map[string]stagedFile)
	err := filepath.WalkDir(root, func(currentPath string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if currentPath == root {
			return nil
		}
		relPath, err := filepath.Rel(root, currentPath)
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
		files[slashRel] = stagedFile{size: info.Size(), mode: uint32(info.Mode().Perm())}
		return nil
	})
	if err != nil {
		return nil, wrapIOError("BASELINE_WALK_FAILED", root, err)
	}
	return files, nil
}

func mergeSortedKeys(left, right map[string]stagedFile) []string {
	seen := make(map[string]struct{}, len(left)+len(right))
	keys := make([]string, 0, len(left)+len(right))
	for k := range left {
		seen[k] = struct{}{}
		keys = append(keys, k)
	}
	for k := range right {
		if _, ok := seen[k]; !ok {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	return keys
}

func isBinaryData(data []byte) bool {
	sample := data
	if len(sample) > 8192 {
		sample = sample[:8192]
	}
	if bytes.IndexByte(sample, 0) >= 0 {
		return true
	}
	return !utf8.Valid(data)
}

func buildUnifiedDiff(relPath string, oldBytes, newBytes []byte, kind ChangeKind) string {
	oldLines := splitLines(oldBytes)
	newLines := splitLines(newBytes)
	oldHasNL := len(oldBytes) == 0 || oldBytes[len(oldBytes)-1] == '\n'
	newHasNL := len(newBytes) == 0 || newBytes[len(newBytes)-1] == '\n'

	var out strings.Builder
	switch kind {
	case ChangeAdded:
		fmt.Fprintf(&out, "--- /dev/null\n+++ b/%s\n@@ -0,0 +1,%d @@\n", relPath, len(newLines))
		for _, line := range newLines {
			out.WriteByte('+')
			out.WriteString(line)
			out.WriteByte('\n')
		}
		if len(newLines) > 0 && !newHasNL {
			out.WriteString("\\ No newline at end of file\n")
		}
	case ChangeDeleted:
		fmt.Fprintf(&out, "--- a/%s\n+++ /dev/null\n@@ -1,%d +0,0 @@\n", relPath, len(oldLines))
		for _, line := range oldLines {
			out.WriteByte('-')
			out.WriteString(line)
			out.WriteByte('\n')
		}
		if len(oldLines) > 0 && !oldHasNL {
			out.WriteString("\\ No newline at end of file\n")
		}
	default:
		prefix := 0
		for prefix < len(oldLines) && prefix < len(newLines) && oldLines[prefix] == newLines[prefix] {
			prefix++
		}
		oldEnd := len(oldLines)
		newEnd := len(newLines)
		for oldEnd > prefix && newEnd > prefix && oldLines[oldEnd-1] == newLines[newEnd-1] {
			oldEnd--
			newEnd--
		}

		// If only the trailing newline changed, include the final line in the hunk.
		if prefix == oldEnd && prefix == newEnd && oldHasNL != newHasNL && len(oldLines) > 0 && len(newLines) > 0 {
			prefix = len(oldLines) - 1
			oldEnd = len(oldLines)
			newEnd = len(newLines)
		}

		oldCount := oldEnd - prefix
		newCount := newEnd - prefix
		oldStart := prefix + 1
		if oldCount == 0 {
			oldStart = prefix
		}
		newStart := prefix + 1
		if newCount == 0 {
			newStart = prefix
		}

		fmt.Fprintf(&out, "--- a/%s\n+++ b/%s\n@@ -%d,%d +%d,%d @@\n",
			relPath, relPath, oldStart, oldCount, newStart, newCount)
		for idx, line := range oldLines[prefix:oldEnd] {
			out.WriteByte('-')
			out.WriteString(line)
			out.WriteByte('\n')
			if prefix+idx == len(oldLines)-1 && !oldHasNL {
				out.WriteString("\\ No newline at end of file\n")
			}
		}
		for idx, line := range newLines[prefix:newEnd] {
			out.WriteByte('+')
			out.WriteString(line)
			out.WriteByte('\n')
			if prefix+idx == len(newLines)-1 && !newHasNL {
				out.WriteString("\\ No newline at end of file\n")
			}
		}
	}
	return out.String()
}

func splitLines(data []byte) []string {
	if len(data) == 0 {
		return nil
	}
	text := strings.TrimSuffix(string(data), "\n")
	if text == "" {
		return []string{""}
	}
	return strings.Split(text, "\n")
}

func validateExportDestination(repoPath, destPath string) error {
	if _, err := resolveWithExistingAncestor(destPath); err != nil {
		return policyDenied("INVALID_EXPORT_DEST", fmt.Sprintf("cannot resolve export destination %q: %v", destPath, err))
	}
	if repoPath == "" {
		return nil
	}
	overlap, err := pathsOverlap(repoPath, destPath)
	if err != nil {
		return policyDenied("INVALID_REPOSITORY", fmt.Sprintf("cannot resolve repository path %q: %v", repoPath, err))
	}
	if overlap {
		return policyDenied("EXPORT_TARGET_REPO", "export destination cannot be or overlap the original source repository checkout")
	}
	return nil
}

func copyFileAtomic(srcPath, destPath string, mode fs.FileMode) error {
	destDir := filepath.Dir(destPath)
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return wrapIOError("EXPORT_WRITE_FAILED", destPath, err)
	}

	src, err := os.Open(srcPath)
	if err != nil {
		return wrapIOError("EXPORT_READ_FAILED", srcPath, err)
	}
	defer src.Close()

	tmp, err := os.CreateTemp(destDir, ".beetle-export-*")
	if err != nil {
		return wrapIOError("EXPORT_WRITE_FAILED", destPath, err)
	}
	tmpPath := tmp.Name()

	_, copyErr := io.Copy(tmp, src)
	chmodErr := tmp.Chmod(mode)
	closeErr := tmp.Close()
	if copyErr != nil || chmodErr != nil || closeErr != nil {
		_ = os.Remove(tmpPath)
		if copyErr != nil {
			return wrapIOError("EXPORT_WRITE_FAILED", destPath, copyErr)
		}
		if chmodErr != nil {
			return wrapIOError("EXPORT_WRITE_FAILED", destPath, chmodErr)
		}
		return wrapIOError("EXPORT_WRITE_FAILED", destPath, closeErr)
	}

	if err := os.Rename(tmpPath, destPath); err != nil {
		_ = os.Remove(tmpPath)
		return wrapIOError("EXPORT_WRITE_FAILED", destPath, err)
	}
	return nil
}

func wrapIOError(code, target string, err error) *domain.AppError {
	return &domain.AppError{
		Code:     code,
		Message:  fmt.Sprintf("filesystem operation failed for %q", target),
		ExitCode: domain.ExitError,
		Err:      err,
	}
}
