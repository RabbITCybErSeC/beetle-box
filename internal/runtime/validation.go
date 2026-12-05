package runtime

import (
	"fmt"
	"strings"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

func ValidateImageReference(image string) error {
	switch {
	case image == "":
		return invalidSpec("container image must not be empty")
	case strings.HasPrefix(image, "-"):
		return invalidSpec(fmt.Sprintf("container image %q must not start with '-'", image))
	case strings.ContainsFunc(image, func(character rune) bool { return character <= ' ' || character == 0x7f }):
		return invalidSpec(fmt.Sprintf("container image %q contains invalid characters", image))
	}
	return nil
}

func ValidateCPUs(cpus int) error {
	if cpus < 0 {
		return invalidSpec("CPUs must not be negative")
	}
	return nil
}

func ValidateMemoryMB(memoryMB int) error {
	if memoryMB < 0 {
		return invalidSpec("MemoryMB must not be negative")
	}
	return nil
}

func invalidSpec(message string) *domain.AppError {
	return &domain.AppError{Code: "INVALID_SPEC", Message: message, ExitCode: domain.ExitUsage}
}
