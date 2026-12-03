package main

import (
	"context"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/proxy"
)

// offlineOnlyProxy fails closed for networked profiles. An in-process
// proxy.SocketController would die when this short-lived CLI process exits, leaving
// sandboxes with dead proxy sockets, so egress stays disabled until a detached
// per-sandbox proxy supervisor is wired in.
type offlineOnlyProxy struct{}

var _ proxy.Controller = offlineOnlyProxy{}

func errProxyUnsupported() error {
	return &domain.AppError{
		Code:     "PROXY_UNSUPPORTED",
		Message:  "networked profiles need the detached egress proxy, which this build does not include",
		NextStep: "use --profile offline",
		ExitCode: domain.ExitPrerequisiteError,
	}
}

func (offlineOnlyProxy) Start(context.Context, proxy.StartConfig) (proxy.Handle, error) {
	return proxy.Handle{}, errProxyUnsupported()
}

func (offlineOnlyProxy) Stop(context.Context, string) error { return nil }

func (offlineOnlyProxy) Status(_ context.Context, sandboxID string) (proxy.ProxyStatus, error) {
	return proxy.ProxyStatus{SandboxID: sandboxID}, nil
}

func (offlineOnlyProxy) NarrowPolicy(context.Context, string, []string) error {
	return errProxyUnsupported()
}
