package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/policy"
	"github.com/RabbITCybErSeC/beetle-box/internal/proxy"
	"github.com/RabbITCybErSeC/beetle-box/internal/secrets/keychain"
	"github.com/RabbITCybErSeC/beetle-box/internal/state"
)

type workerConfig struct {
	proxy.StartConfig
	SessionToken string `json:"session_token"`
}

func runProxyWorker(ctx context.Context, args []string, input io.Reader, store state.Store, events *state.FileEventSink) error {
	if len(args) != 2 || args[0] != "--sandbox" {
		return proxyFailure("INVALID_PROXY_CONFIG", "worker requires --sandbox <id>")
	}
	id := args[1]
	var config workerConfig
	decoder := json.NewDecoder(io.LimitReader(input, 1<<20))
	err := decoder.Decode(&config)
	trailing := decoder.Decode(new(json.RawMessage))
	if input, ok := input.(io.Closer); ok {
		_ = input.Close()
	}
	if err != nil || trailing != io.EOF || config.SandboxID != id ||
		config.SessionToken == "" || config.Revision.Hash == "" {
		return proxyFailure("INVALID_PROXY_CONFIG", "invalid private proxy worker configuration")
	}
	config.GatewaySessionToken = domain.NewSecret(config.SessionToken)
	config.SessionToken = ""

	record, err := store.Get(ctx, id)
	if err != nil {
		return err
	}
	profile := policy.Profile{
		Name: config.Revision.ProfileName, Rules: config.Revision.Rules, RateLimitPerMin: config.Revision.RateLimitPerMin,
	}
	if record.Profile != profile.Name || record.Revision != config.Revision.Hash || record.Revision != policy.ProfileFingerprint(profile) {
		return proxyFailure("POLICY_REVISION_DRIFT", "worker configuration does not match the pinned revision")
	}
	secretsStore := keychain.NewStore()
	routes, err := app.BuildCredentialRoutes(ctx, secretsStore, record.Credentials)
	if err != nil {
		return err
	}
	if !slices.Equal(routes, config.Routes) || !slices.Equal(record.NarrowedHosts, config.NarrowedHosts) {
		return proxyFailure("INVALID_PROXY_CONFIG", "worker routes or narrowed hosts do not match the saved sandbox")
	}
	runDir := filepath.Dir(record.ProxySocket)
	if config.ProxySocketPath != record.ProxySocket || config.GatewaySocketPath != record.GatewaySocket ||
		!filepath.IsAbs(runDir) || filepath.Base(runDir) != id || record.ProxySocket != filepath.Join(runDir, "proxy.sock") ||
		record.GatewaySocket != filepath.Join(runDir, "gateway.sock") {
		return proxyFailure("INVALID_PROXY_CONFIG", "worker socket paths do not match the private sandbox record")
	}
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(runDir)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		return proxyFailure("INVALID_PROXY_CONFIG", "proxy run directory must be private")
	}
	lock, err := lockProxyFile(runDir, "worker.lock")
	if err != nil {
		return err
	}
	defer lock.Close()
	events.RegisterSecret(config.GatewaySessionToken)

	// Only fixed lifecycle messages go to disk; each worker truncates its log on startup.
	log, err := os.OpenFile(filepath.Join(runDir, "proxy.log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	defer log.Close()
	fmt.Fprintln(log, "proxy worker starting")
	defer fmt.Fprintln(log, "proxy worker exiting")

	ctx, cancel := signal.NotifyContext(ctx, syscall.SIGTERM)
	defer cancel()
	controller := proxy.NewSocketController(proxy.WithControllerEventSink(events), proxy.WithControllerSecrets(secretsStore))
	handle, err := controller.Start(ctx, config.StartConfig)
	if err != nil {
		return err
	}
	defer func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = controller.Stop(stopCtx, id)
	}()

	pidPath := filepath.Join(runDir, "proxy.pid")
	pidFile, err := os.OpenFile(pidPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	defer os.Remove(pidPath)
	_, writeErr := fmt.Fprintln(pidFile, handle.PID)
	if err := errors.Join(writeErr, pidFile.Close()); err != nil {
		return err
	}
	controlPath := filepath.Join(runDir, "control.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: controlPath, Net: "unix"})
	if err != nil {
		return err
	}
	defer listener.Close()
	if err := os.Chmod(controlPath, 0o600); err != nil {
		return err
	}
	fmt.Fprintln(log, "proxy worker ready")
	done := make(chan error, 1)
	go func() { done <- proxy.ServeControl(listener, controller, id) }()

	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-done:
			return err
		case <-ticker.C:
			checkCtx, cancel := context.WithTimeout(ctx, time.Second)
			current, err := store.Get(checkCtx, id)
			cancel()
			if err != nil || current.Revision != record.Revision || !slices.Equal(current.Credentials, record.Credentials) {
				return nil
			}
		}
	}
}

func lockProxyFile(runDir, name string) (*os.File, error) {
	file, err := os.OpenFile(filepath.Join(runDir, name), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = file.Close()
		return nil, err
	}
	return file, nil
}

func proxyFailure(code, message string) *domain.AppError {
	return &domain.AppError{Code: code, Message: message, ExitCode: domain.ExitError}
}
