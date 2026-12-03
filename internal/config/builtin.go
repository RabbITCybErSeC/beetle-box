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

var _ Store = (*BuiltinStore)(nil)

// BuiltinStore implements Store with the built-in policy templates before
// Wave 6 adds YAML file persistence and project proposal parsing.
type BuiltinStore struct {
	configDir string
}

// NewBuiltinStore constructs a BuiltinStore rooted at configDir.
func NewBuiltinStore(configDir string) *BuiltinStore {
	return &BuiltinStore{configDir: configDir}
}

// LoadSettings returns the default Beetle Box settings.
func (s *BuiltinStore) LoadSettings(ctx context.Context) (Settings, error) {
	if err := ctx.Err(); err != nil {
		return Settings{}, err
	}
	return Settings{
		ConfigDir:      s.configDir,
		DefaultProfile: defaultProfileName,
		DefaultImage:   defaultImageName,
	}, nil
}

// ListProfiles returns the built-in profiles derived from policy.BuiltinTemplates.
func (s *BuiltinStore) ListProfiles(ctx context.Context) ([]ProfileFile, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	templates := policy.BuiltinTemplates()
	profiles := make([]ProfileFile, 0, len(templates))
	for _, tpl := range templates {
		profiles = append(profiles, ProfileFile{
			Name:   tpl.Name,
			Image:  defaultImageName,
			Policy: tpl,
		})
	}
	return profiles, nil
}

// LoadProfile returns a built-in profile by name or fails with ExitUsage.
func (s *BuiltinStore) LoadProfile(ctx context.Context, name string) (ProfileFile, error) {
	if err := ctx.Err(); err != nil {
		return ProfileFile{}, err
	}
	for _, tpl := range policy.BuiltinTemplates() {
		if tpl.Name == name {
			return ProfileFile{
				Name:   tpl.Name,
				Image:  defaultImageName,
				Policy: tpl,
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
func (s *BuiltinStore) SaveProfile(ctx context.Context, _ ProfileFile, _ int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return notImplementedError("SaveProfile")
}

// LoadProjectProposal fails closed until Wave 6 proposal parsing is implemented.
func (s *BuiltinStore) LoadProjectProposal(ctx context.Context, _ string) (*ProjectFile, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return nil, notImplementedError("LoadProjectProposal")
}

// BuildPlan fails closed until Wave 6 config planning is implemented.
func (s *BuiltinStore) BuildPlan(ctx context.Context, _ EffectiveConfig, _ *ProjectFile, _ *ApprovedRevision) (Plan, error) {
	if err := ctx.Err(); err != nil {
		return Plan{}, err
	}
	return Plan{}, notImplementedError("BuildPlan")
}

// RecordApproval fails closed until Wave 6 approval pinning is implemented.
func (s *BuiltinStore) RecordApproval(ctx context.Context, _ Plan) (ApprovedRevision, error) {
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
