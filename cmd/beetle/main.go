// Command beetle is the host CLI and TUI entrypoint for Beetle Box.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/cli"
	"github.com/RabbITCybErSeC/beetle-box/internal/config"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/policy"
	"github.com/RabbITCybErSeC/beetle-box/internal/runtime/applecli"
	"github.com/RabbITCybErSeC/beetle-box/internal/secrets/keychain"
	"github.com/RabbITCybErSeC/beetle-box/internal/state"
	"github.com/RabbITCybErSeC/beetle-box/internal/tui"
	"github.com/RabbITCybErSeC/beetle-box/internal/workspace"
)

var (
	version   = "dev"
	buildTime = "unknown"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	dataPath, err := resolveDir("BEETLE_DATA_DIR", "XDG_DATA_HOME", filepath.Join(".local", "share", "beetle-box"))
	if err != nil {
		fmt.Fprintf(stderr, "[INIT_FAILED] %v\n", err)
		return domain.ExitPrerequisiteError
	}
	configPath, err := resolveDir("BEETLE_CONFIG_DIR", "XDG_CONFIG_HOME", filepath.Join(".config", "beetle-box"))
	if err != nil {
		fmt.Fprintf(stderr, "[INIT_FAILED] %v\n", err)
		return domain.ExitPrerequisiteError
	}

	dataDir := dataPath.Value
	stateStore, err := state.NewFileStore(dataDir)
	if err != nil {
		fmt.Fprintf(stderr, "[INIT_FAILED] %v\n", err)
		return domain.ExitCodeOf(err)
	}
	eventSink, err := state.NewFileEventSink(dataDir)
	if err != nil {
		fmt.Fprintf(stderr, "[INIT_FAILED] %v\n", err)
		return domain.ExitCodeOf(err)
	}

	secretsStore := keychain.NewStore()

	services, err := app.NewServices(app.Dependencies{
		Runtime:   applecli.NewClient(applecli.Options{}),
		Policy:    policy.NewEngine(),
		Proxy:     processProxy{root: filepath.Join(dataDir, "run")},
		Secrets:   secretsStore,
		Workspace: workspace.NewLocalManager(filepath.Join(dataDir, "workspaces")),
		Config:    config.NewFileStore(configPath.Value),
		State:     stateStore,
		Events:    eventSink,

		DataPath:        dataPath,
		ConfigPath:      configPath,
		NoColor:         os.Getenv("NO_COLOR") != "",
		ProxySocketRoot: filepath.Join(dataDir, "run"),
		GuestBinaryPath: resolveGuestBinary(),
	})
	if err != nil {
		fmt.Fprintf(stderr, "[INIT_FAILED] %v\n", err)
		return domain.ExitCodeOf(err)
	}

	return cli.Execute(cli.Options{
		Services:  services,
		Version:   version,
		BuildTime: buildTime,
		In:        stdin,
		Out:       stdout,
		ErrOut:    stderr,
		ProxyRunner: func(ctx context.Context, args []string) error {
			return runProxyWorker(ctx, args, stdin, stateStore, eventSink)
		},
		RunTUI: func(ctx context.Context) error {
			return tui.Run(ctx, services, tui.Options{In: stdin, Out: stdout})
		},
	}, args)
}

func resolveDir(overrideEnv, xdgEnv, homeSuffix string) (app.SettingPath, error) {
	override := os.Getenv(overrideEnv)
	var defaultPath string
	if xdg := os.Getenv(xdgEnv); xdg != "" {
		defaultPath = filepath.Join(xdg, "beetle-box")
		if absolute, err := filepath.Abs(defaultPath); err == nil {
			defaultPath = absolute
		}
	} else {
		home, err := os.UserHomeDir()
		if err != nil && override == "" {
			return app.SettingPath{}, fmt.Errorf("resolve home directory: %w", err)
		}
		if err == nil {
			defaultPath = filepath.Join(home, homeSuffix)
		}
	}
	if override != "" {
		// Proxy socket paths and the worker's record checks need absolute directories.
		absolute, err := filepath.Abs(override)
		return app.SettingPath{Value: absolute, Default: defaultPath, FromEnv: true}, err
	}
	return app.SettingPath{Value: defaultPath, Default: defaultPath}, nil
}

func resolveGuestBinary() string {
	if override := os.Getenv("BEETLE_GUEST_BIN"); override != "" {
		path, _ := filepath.Abs(override)
		return path
	}
	executable, err := os.Executable()
	if err != nil {
		return ""
	}
	return filepath.Join(filepath.Dir(executable), "beetle-guest-linux-arm64")
}
