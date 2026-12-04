package tui

import (
	"context"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
)

func newChangesTab(_ context.Context, _ *app.WorkspaceService) tab {
	return stubTab{label: "Changes & Export"}
}
