package tui

import (
	"context"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
)

func newPolicyTab(_ context.Context, _ *app.PolicyService, _ *app.SandboxService) tab {
	return stubTab{label: "Network & Policy"}
}
