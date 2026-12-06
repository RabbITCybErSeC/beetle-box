package config

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"gopkg.in/yaml.v3"
)

func loadYAML(ctx context.Context, path, invalidCode string) (*yaml.Node, int64, error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	info, err := secureYAMLInfo(path)
	if err != nil || info == nil {
		return nil, 0, err
	}
	// Refuse a link or FIFO substituted after Lstat.
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, syscall.ELOOP) {
		return nil, 0, insecureYAML(path)
	}
	if err != nil {
		return nil, 0, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return nil, 0, err
	}
	if err := validateYAMLFile(path, opened); err != nil {
		return nil, 0, err
	}
	if !os.SameFile(info, opened) || !info.ModTime().Equal(opened.ModTime()) {
		return nil, 0, yamlConflict(path)
	}
	content, err := io.ReadAll(file)
	if err != nil {
		return nil, 0, err
	}
	document, err := decodeDocument(bytes.NewReader(content))
	if err != nil {
		return nil, 0, &domain.AppError{
			Code: invalidCode, Message: filepath.Base(path) + " must contain a single valid YAML mapping", ExitCode: domain.ExitUsage,
		}
	}
	if document == nil {
		// yaml.v3 returns EOF without a node for a file containing only comments.
		document = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map",
			HeadComment: strings.TrimSpace(strings.TrimPrefix(string(content), "\uFEFF"))}
	}
	return document, opened.ModTime().UnixNano(), nil
}

func saveYAML(ctx context.Context, path string, document *yaml.Node, expectedMtime int64) error {
	if err := checkYAMLVersion(ctx, path, expectedMtime); err != nil || document == nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	temp, err := os.CreateTemp(dir, ".config-*.yaml")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	encoder := yaml.NewEncoder(temp)
	encoder.SetIndent(2)
	writeError := encoder.Encode(document)
	if writeError == nil {
		writeError = encoder.Close()
	}
	if writeError == nil {
		writeError = temp.Sync()
	}
	if err := errors.Join(writeError, temp.Close()); err != nil {
		return err
	}
	if err := checkYAMLVersion(ctx, path, expectedMtime); err != nil {
		return err
	}
	return os.Rename(temp.Name(), path)
}

func checkYAMLVersion(ctx context.Context, path string, expectedMtime int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	info, err := secureYAMLInfo(path)
	if err != nil {
		return err
	}
	if (info == nil && expectedMtime != 0) ||
		(info != nil && (expectedMtime == 0 || info.ModTime().UnixNano() != expectedMtime)) {
		return yamlConflict(path)
	}
	return nil
}

func secureYAMLInfo(path string) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return info, validateYAMLFile(path, info)
}

func validateYAMLFile(path string, info os.FileInfo) error {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o022 != 0 || !ok || stat.Uid != uint32(os.Geteuid()) {
		return insecureYAML(path)
	}
	return nil
}

func insecureYAML(path string) error {
	return &domain.AppError{
		Code: "CONFIG_INSECURE", Message: filepath.Base(path) + " must be a user-owned regular file, not a symlink or writable by group or others",
		NextStep: "replace any symlink or special file; use chmod 600 on the file", ExitCode: domain.ExitError,
	}
}

func yamlConflict(path string) error {
	return &domain.AppError{
		Code: "CONFIG_CONFLICT", Message: filepath.Base(path) + " changed since it was loaded",
		NextStep: "reload the file and retry the edit", ExitCode: domain.ExitError,
	}
}
