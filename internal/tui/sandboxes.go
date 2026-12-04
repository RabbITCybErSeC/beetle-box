package tui

import (
	"context"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
)

func newSandboxesTab(_ context.Context, _ *app.SandboxService, _ *app.WorkspaceService, _ *app.ConfigService) tab {
	return stubTab{label: "Sandboxes"}
}
