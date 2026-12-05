package app

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/policy"
	"github.com/RabbITCybErSeC/beetle-box/internal/runtime"
	"github.com/RabbITCybErSeC/beetle-box/internal/state"
	"github.com/RabbITCybErSeC/beetle-box/internal/workspace"
)

type createValidation struct {
	repoPath    string
	commit      string
	profileName string
	profile     policy.Profile
	image       string
	reusable    *state.SandboxRecord
	problems    []createProblem
}

type createProblem struct {
	field string
	err   error
}

// ValidateCreate reports problems for name, image, cpus, memory, exclude, repo
// and commit, without creating a snapshot, launching a container, or writing state.
// Errors that cannot be corrected on a field are returned separately.
func (service *SandboxService) ValidateCreate(ctx context.Context, req CreateSandboxRequest) (map[string]string, error) {
	validation, err := service.validateCreate(ctx, req)
	if err != nil {
		return nil, err
	}
	problems := make(map[string]string, len(validation.problems))
	for _, problem := range validation.problems {
		problems[problem.field] = problem.inlineMessage()
	}
	return problems, nil
}

func (service *SandboxService) validateCreate(ctx context.Context, req CreateSandboxRequest) (createValidation, error) {
	var validation createValidation
	if err := ctx.Err(); err != nil {
		return validation, err
	}
	if err := service.validateCreateSource(ctx, req, &validation); err != nil {
		return validation, err
	}
	validation.addProblem("exclude", workspace.ValidateExcludePatterns(req.ExcludePatterns))
	validation.addProblem("cpus", runtime.ValidateCPUs(req.CPUs))
	validation.addProblem("memory", runtime.ValidateMemoryMB(req.MemoryMB))
	settings, err := service.config.LoadSettings(ctx)
	if err != nil {
		return validation, err
	}
	validation.profileName = req.Profile
	if validation.profileName == "" {
		validation.profileName = settings.DefaultProfile
	}
	if validation.profileName == "" {
		validation.profileName = offlineProfileName
	}
	profile, err := service.config.LoadProfile(ctx, validation.profileName)
	if err != nil {
		return validation, err
	}
	if errs := service.policy.Validate(profile.Policy); len(errs) > 0 {
		return validation, &domain.AppError{
			Code:     "INVALID_POLICY",
			Message:  fmt.Sprintf("profile %q failed validation: %s: %s", validation.profileName, errs[0].Field, errs[0].Message),
			ExitCode: domain.ExitPolicyDenied,
		}
	}
	validation.profile = profile.Policy
	validation.image = req.Image
	if validation.image == "" {
		validation.image = settings.DefaultImage
	}
	validation.addProblem("image", runtime.ValidateImageReference(validation.image))

	if req.Name == "" {
		return validation, ctx.Err()
	}
	if strings.TrimSpace(req.Name) == "" || strings.ContainsFunc(req.Name, unicode.IsControl) {
		validation.addProblem("name", &domain.AppError{
			Code: "INVALID_SANDBOX_NAME", Message: "sandbox name must not be blank or contain control characters",
			ExitCode: domain.ExitUsage,
		})
	} else if validation.commit != "" {
		if err := service.validateCreateName(ctx, req.Name, &validation); err != nil {
			return validation, err
		}
	}
	return validation, ctx.Err()
}

func (service *SandboxService) validateCreateSource(ctx context.Context, req CreateSandboxRequest, validation *createValidation) error {
	if strings.TrimSpace(req.RepoPath) == "" {
		validation.addProblem("repo", &domain.AppError{
			Code: "INVALID_REPO_PATH", Message: "repository path must not be empty", ExitCode: domain.ExitUsage,
		})
		return nil
	}
	repoPath, err := filepath.Abs(filepath.Clean(req.RepoPath))
	if err != nil {
		validation.addProblem("repo", &domain.AppError{
			Code: "INVALID_REPO_PATH", Message: fmt.Sprintf("resolve repository path: %v", err),
			ExitCode: domain.ExitUsage, Err: err,
		})
		return nil
	}
	validation.repoPath = repoPath
	validation.commit, err = service.workspace.ResolveCommit(ctx, repoPath, req.Commit)
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if hasErrorCode(err, "INVALID_COMMIT") {
		validation.addProblem("commit", err)
		return nil
	}
	var gitExit *exec.ExitError
	if !errors.As(err, &gitExit) {
		return err
	}

	field := "repo"
	if req.Commit != "" && req.Commit != "HEAD" {
		// Git uses the same exit status for a non-repository and a bad ref.
		// A resolvable HEAD distinguishes a bad ref on an otherwise usable source.
		_, headError := service.workspace.ResolveCommit(ctx, repoPath, "HEAD")
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if headError == nil {
			field = "commit"
		} else if !errors.As(headError, &gitExit) {
			return headError
		}
	}
	validation.addProblem(field, err)
	return nil
}

func (service *SandboxService) validateCreateName(ctx context.Context, name string, validation *createValidation) error {
	existing, err := service.state.List(ctx)
	if err != nil {
		return err
	}
	for _, record := range existing {
		if record.Name != name {
			continue
		}
		if filepath.Clean(record.WorkspacePath) == validation.repoPath && record.SnapshotCommit == validation.commit &&
			record.Profile == validation.profileName && record.Image == validation.image {
			validation.reusable = &record
		} else {
			validation.addProblem("name", &domain.AppError{
				Code:     "SANDBOX_NAME_COLLISION",
				Message:  fmt.Sprintf("sandbox name %q is already in use with a different repository, commit, profile, or image", name),
				NextStep: "choose a different --name or remove the existing sandbox",
				ExitCode: domain.ExitError,
			})
		}
		break
	}
	return nil
}

func (validation *createValidation) addProblem(field string, err error) {
	if err != nil {
		validation.problems = append(validation.problems, createProblem{field, err})
	}
}

func (problem createProblem) inlineMessage() string {
	var appError *domain.AppError
	if !errors.As(problem.err, &appError) {
		return problem.err.Error()
	}
	code, message, nextStep := appError.Code, appError.Message, appError.NextStep
	if code == "INVALID_REPOSITORY" {
		// Keep the legacy error for Create; the wizard needs to know which field to fix.
		if problem.field == "repo" {
			code, message, nextStep = "WORKSPACE_NOT_GIT", "the folder has no resolvable Git commit", "choose a Git folder with a commit"
		} else {
			code, nextStep = "INVALID_COMMIT", "use an existing commit or ref"
		}
	}
	if nextStep != "" {
		return fmt.Sprintf("[%s] %s. Next step: %s", code, message, nextStep)
	}
	return fmt.Sprintf("[%s] %s", code, message)
}
