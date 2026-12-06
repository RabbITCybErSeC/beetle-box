package config

import (
	"context"
	"fmt"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

const (
	defaultProfileName = "offline"
	defaultImageName   = "beetle-box/base:latest"
)

var _ Store = (*FileStore)(nil)

type FileStore struct {
	configDir string
}

func NewFileStore(configDir string) *FileStore {
	return &FileStore{configDir: configDir}
}

// LoadProjectProposal fails closed until Wave 6 proposal parsing is implemented.
func (fileStore *FileStore) LoadProjectProposal(ctx context.Context, _ string) (*ProjectFile, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return nil, notImplementedError("LoadProjectProposal")
}

// BuildPlan fails closed until Wave 6 config planning is implemented.
func (fileStore *FileStore) BuildPlan(ctx context.Context, _ EffectiveConfig, _ *ProjectFile, _ *ApprovedRevision) (Plan, error) {
	if err := ctx.Err(); err != nil {
		return Plan{}, err
	}
	return Plan{}, notImplementedError("BuildPlan")
}

// RecordApproval fails closed until Wave 6 approval pinning is implemented.
func (fileStore *FileStore) RecordApproval(ctx context.Context, _ Plan) (ApprovedRevision, error) {
	if err := ctx.Err(); err != nil {
		return ApprovedRevision{}, err
	}
	return ApprovedRevision{}, notImplementedError("RecordApproval")
}

func notImplementedError(op string) error {
	return &domain.AppError{
		Code:     "CONFIG_NOT_IMPLEMENTED",
		Message:  fmt.Sprintf("%s requires YAML config support (not yet enabled)", op),
		ExitCode: domain.ExitError,
	}
}
