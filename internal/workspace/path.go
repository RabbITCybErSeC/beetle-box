package workspace

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

// ValidateCopyPath verifies that relPath stays inside root without NUL bytes,
// absolute paths, parent traversal, or (unless allowSymlinkEscape is true)
// symlinks resolving outside root (including dangling symlinks).
func (m *LocalManager) ValidateCopyPath(root, relPath string, allowSymlinkEscape bool) (string, error) {
	return validateCopyPath(root, relPath, allowSymlinkEscape)
}

func validateCopyPath(root, relPath string, allowSymlinkEscape bool) (string, error) {
	if root == "" || strings.ContainsRune(root, 0) {
		return "", policyDenied("INVALID_PATH", "root path must be non-empty and free of NUL bytes")
	}
	if relPath == "" || strings.ContainsRune(relPath, 0) {
		return "", policyDenied("INVALID_PATH", "relative path must be non-empty and free of NUL bytes")
	}
	if filepath.IsAbs(relPath) || strings.HasPrefix(relPath, "/") || strings.HasPrefix(relPath, "\\") || hasDrivePrefix(relPath) {
		return "", policyDenied("PATH_TRAVERSAL", fmt.Sprintf("absolute path %q is not allowed", relPath))
	}

	slashRel := strings.ReplaceAll(relPath, "\\", "/")
	for _, seg := range strings.Split(slashRel, "/") {
		if seg == ".." {
			return "", policyDenied("PATH_TRAVERSAL", fmt.Sprintf("path traversal %q is not allowed", relPath))
		}
	}

	cleaned := filepath.Clean(filepath.FromSlash(slashRel))
	if cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return "", policyDenied("PATH_TRAVERSAL", fmt.Sprintf("path traversal %q escapes root", relPath))
	}

	canonicalRoot, err := resolveWithExistingAncestor(root)
	if err != nil {
		return "", policyDenied("INVALID_PATH", fmt.Sprintf("cannot resolve root %q: %v", root, err))
	}

	if !allowSymlinkEscape {
		if err := checkNoEscapingSymlinks(canonicalRoot, cleaned); err != nil {
			return "", err
		}
	}

	candidate := filepath.Join(canonicalRoot, cleaned)
	resolvedTarget, err := resolveWithExistingAncestor(candidate)
	if err != nil {
		return "", policyDenied("INVALID_PATH", fmt.Sprintf("cannot resolve target %q: %v", relPath, err))
	}

	if !allowSymlinkEscape && !isWithinRoot(canonicalRoot, resolvedTarget) {
		return "", policyDenied("SYMLINK_ESCAPE", fmt.Sprintf("path %q resolves outside root %q", relPath, root))
	}
	return resolvedTarget, nil
}

func checkNoEscapingSymlinks(canonicalRoot, cleanedRel string) error {
	if cleanedRel == "." {
		return nil
	}
	cur := canonicalRoot
	for _, seg := range strings.Split(cleanedRel, string(filepath.Separator)) {
		if seg == "" || seg == "." {
			continue
		}
		cur = filepath.Join(cur, seg)
		info, err := os.Lstat(cur)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return policyDenied("INVALID_PATH", fmt.Sprintf("cannot lstat %q: %v", cur, err))
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			resolved, evalErr := filepath.EvalSymlinks(cur)
			if evalErr != nil {
				// Fail closed on dangling symlinks or unreadable link targets.
				return policyDenied("SYMLINK_ESCAPE", fmt.Sprintf("dangling or unreadable symlink %q is not allowed", cur))
			}
			if !isWithinRoot(canonicalRoot, resolved) {
				return policyDenied("SYMLINK_ESCAPE", fmt.Sprintf("symlink %q resolves outside root", cur))
			}
			cur = resolved
		}
	}
	return nil
}

// sanitizeTarPath validates an untrusted tar header name against control chars,
// traversal, and absolute paths, and flags any case-insensitive .git segment.
func sanitizeTarPath(rawName string) (cleanRel string, isGit bool, err error) {
	if rawName == "" || hasControlChar(rawName) {
		return "", false, policyDenied("PATH_TRAVERSAL", "tar entry has empty name or control character")
	}
	if strings.HasPrefix(rawName, "/") || strings.HasPrefix(rawName, "\\") || hasDrivePrefix(rawName) {
		return "", false, policyDenied("PATH_TRAVERSAL", fmt.Sprintf("tar entry %q uses absolute path", rawName))
	}

	slashName := strings.ReplaceAll(rawName, "\\", "/")
	for _, seg := range strings.Split(slashName, "/") {
		if seg == ".." {
			return "", false, policyDenied("PATH_TRAVERSAL", fmt.Sprintf("tar entry %q contains parent traversal", rawName))
		}
	}

	cleaned := path.Clean(slashName)
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", false, policyDenied("PATH_TRAVERSAL", fmt.Sprintf("tar entry %q escapes staging root", rawName))
	}
	if hasGitSegment(cleaned) {
		return cleaned, true, nil
	}
	return cleaned, false, nil
}

func hasGitSegment(slashPath string) bool {
	for _, seg := range strings.Split(slashPath, "/") {
		if strings.EqualFold(seg, ".git") {
			return true
		}
	}
	return false
}

func hasControlChar(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

func resolveWithExistingAncestor(target string) (string, error) {
	absPath, err := filepath.Abs(target)
	if err != nil {
		return "", err
	}

	cur := absPath
	var trailing []string
	for {
		resolved, err := filepath.EvalSymlinks(cur)
		if err == nil {
			for i := len(trailing) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, trailing[i])
			}
			return resolved, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", err
		}
		trailing = append(trailing, filepath.Base(cur))
		cur = parent
	}
}

func pathsOverlap(repoPath, destPath string) (bool, error) {
	canonRepo, err := resolveWithExistingAncestor(repoPath)
	if err != nil {
		return false, err
	}
	canonDest, err := resolveWithExistingAncestor(destPath)
	if err != nil {
		return false, err
	}
	if isWithinRoot(canonRepo, canonDest) || isWithinRoot(canonDest, canonRepo) {
		return true, nil
	}

	// Check os.SameFile across existing ancestors to catch case-insensitive APFS variants.
	if repoInfo, err := os.Stat(canonRepo); err == nil {
		if ancestorMatchesFile(canonDest, repoInfo) {
			return true, nil
		}
	}
	if destInfo, err := os.Stat(canonDest); err == nil {
		if ancestorMatchesFile(canonRepo, destInfo) {
			return true, nil
		}
	}
	return false, nil
}

func ancestorMatchesFile(targetPath string, refInfo os.FileInfo) bool {
	cur := targetPath
	for {
		if info, err := os.Stat(cur); err == nil {
			if os.SameFile(info, refInfo) {
				return true
			}
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return false
		}
		cur = parent
	}
}

func isWithinRoot(canonicalRoot, canonicalTarget string) bool {
	if canonicalRoot == string(filepath.Separator) {
		return strings.HasPrefix(canonicalTarget, canonicalRoot)
	}
	return canonicalTarget == canonicalRoot || strings.HasPrefix(canonicalTarget, canonicalRoot+string(filepath.Separator))
}

func hasDrivePrefix(p string) bool {
	if len(p) < 2 || p[1] != ':' {
		return false
	}
	c := p[0]
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func policyDenied(code, message string) *domain.AppError {
	return &domain.AppError{
		Code:     code,
		Message:  message,
		ExitCode: domain.ExitPolicyDenied,
	}
}
