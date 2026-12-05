package config

import (
	"context"
	"fmt"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/policy"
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

// ListProfiles returns the built-in profiles derived from policy.BuiltinTemplates.
func (fileStore *FileStore) ListProfiles(ctx context.Context) ([]ProfileFile, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	templates := policy.BuiltinTemplates()
	profiles := make([]ProfileFile, 0, len(templates))
	for _, template := range templates {
		profiles = append(profiles, ProfileFile{
			Name:   template.Name,
			Policy: template,
		})
	}
	return profiles, nil
}

// LoadProfile returns a built-in profile by name or fails with ExitUsage.
func (fileStore *FileStore) LoadProfile(ctx context.Context, name string) (ProfileFile, error) {
	if err := ctx.Err(); err != nil {
		return ProfileFile{}, err
	}
	for _, template := range policy.BuiltinTemplates() {
		if template.Name == name {
			return ProfileFile{
				Name:   template.Name,
				Policy: template,
			}, nil
		}
	}
	return ProfileFile{}, &domain.AppError{
		Code:     "PROFILE_NOT_FOUND",
		Message:  fmt.Sprintf("profile %q not found", name),
		NextStep: "use one of the built-in profiles: offline, agent-only, project-dev",
		ExitCode: domain.ExitUsage,
	}
}

// SaveProfile fails closed until Wave 6 YAML persistence is implemented.
func (fileStore *FileStore) SaveProfile(ctx context.Context, _ ProfileFile, _ int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return notImplementedError("SaveProfile")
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
