package tui

import (
	"context"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
)

func newDoctorTab(_ context.Context, _ *app.DoctorService, _ *app.SandboxService) tab {
	return stubTab{label: "Doctor & Storage"}
}
