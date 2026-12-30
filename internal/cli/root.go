// Package cli implements Beetle Box's script-safe Cobra CLI over *app.Services.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/charmbracelet/x/term"
	"github.com/spf13/cobra"
)

// Options configures the root Cobra command and its I/O and service dependencies.
type Options struct {
	Services    *app.Services
	Version     string
	BuildTime   string
	In          io.Reader
	Out         io.Writer
	ErrOut      io.Writer
	ProxyRunner func(ctx context.Context, args []string) error
	RunTUI      func(ctx context.Context) error
}

type globalFlags struct {
	json       bool
	format     string
	noInput    bool
	quiet      bool
	noProgress bool
}

type exitCodeError struct {
	code int
	err  error
}

var isTerminal = term.IsTerminal

func (e *exitCodeError) Error() string {
	if e.err != nil {
		return e.err.Error()
	}
	return fmt.Sprintf("command exited with status %d", e.code)
}

func (e *exitCodeError) Unwrap() error {
	return e.err
}

// NewRootCmd constructs the Beetle Box root command and all subcommands.
func NewRootCmd(opts Options) *cobra.Command {
	if opts.In == nil {
		opts.In = os.Stdin
	}
	if opts.Out == nil {
		opts.Out = os.Stdout
	}
	if opts.ErrOut == nil {
		opts.ErrOut = os.Stderr
	}

	flags := &globalFlags{format: formatTable}

	root := &cobra.Command{
		Use:           "beetle",
		Short:         "Beetle Box isolated agent sandbox manager",
		Version:       formatVersion(opts.Version, opts.BuildTime),
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			if cmd.Parent() == nil {
				return nil
			}
			_, err := resolveFormat(flags.json, flags.format)
			return err
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			if opts.RunTUI == nil || flags.noInput || flags.json || flags.quiet || cmd.Flags().Changed("format") {
				return cmd.Help()
			}
			input, inputIsFile := opts.In.(*os.File)
			output, outputIsFile := opts.Out.(*os.File)
			if !inputIsFile || !outputIsFile || !isTerminal(input.Fd()) || !isTerminal(output.Fd()) {
				return cmd.Help()
			}
			return opts.RunTUI(cmd.Context())
		},
	}

	root.SetIn(opts.In)
	root.SetOut(opts.Out)
	root.SetErr(opts.ErrOut)
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		return usageError(err.Error())
	})

	pf := root.PersistentFlags()
	pf.BoolVar(&flags.json, "json", false, "Emit machine-readable JSON output")
	pf.StringVar(&flags.format, "format", formatTable, "Output format (table|json|yaml)")
	pf.BoolVar(&flags.noInput, "no-input", false, "Disable interactive prompts and fail closed")
	pf.BoolVar(&flags.quiet, "quiet", false, "Suppress non-error output")
	pf.BoolVar(&flags.noProgress, "no-progress", false, "Disable progress indicators")

	addOpsCommands(root, opts, flags)
	addSandboxCommands(root, opts, flags)
	addAgentCommands(root, opts, flags)

	return root
}

// Execute runs the CLI with args and returns the mapped process exit code.
func Execute(opts Options, args []string) int {
	return ExecuteContext(context.Background(), opts, args)
}

// ExecuteContext runs the CLI with ctx and args and returns the mapped process exit code.
func ExecuteContext(ctx context.Context, opts Options, args []string) int {
	if opts.Out == nil {
		opts.Out = os.Stdout
	}
	if opts.ErrOut == nil {
		opts.ErrOut = os.Stderr
	}

	root := NewRootCmd(opts)
	root.SetArgs(args)

	err := root.ExecuteContext(ctx)
	if err == nil {
		return domain.ExitOK
	}

	var execErr *exitCodeError
	if errors.As(err, &execErr) {
		if execErr.err != nil {
			renderError(opts.ErrOut, activeFormat(args), execErr.err, execErr.code)
		}
		return execErr.code
	}

	err = normalizeCobraError(err)
	code := domain.ExitCodeOf(err)
	renderError(opts.ErrOut, activeFormat(args), err, code)
	return code
}

func activeFormat(args []string) string {
	format := formatTable
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break // everything after belongs to the guest command
		}
		if arg == "--json" {
			return formatJSON
		}
		if arg == "--format" && i+1 < len(args) {
			format = strings.ToLower(args[i+1])
			i++
		} else if val, ok := strings.CutPrefix(arg, "--format="); ok {
			format = strings.ToLower(val)
		}
	}
	return format
}

func formatVersion(version, buildTime string) string {
	if version == "" {
		version = "dev"
	}
	if buildTime != "" && buildTime != "unknown" {
		return fmt.Sprintf("%s (built %s)", version, buildTime)
	}
	return version
}

func usageError(msg string) error {
	return &domain.AppError{
		Code:     "INVALID_USAGE",
		Message:  msg,
		ExitCode: domain.ExitUsage,
	}
}

func normalizeCobraError(err error) error {
	var appErr *domain.AppError
	if errors.As(err, &appErr) {
		return err
	}
	msg := err.Error()
	if strings.HasPrefix(msg, "unknown command ") ||
		strings.HasPrefix(msg, "unknown flag:") ||
		strings.HasPrefix(msg, "unknown shorthand flag:") ||
		strings.HasPrefix(msg, "accepts ") ||
		strings.HasPrefix(msg, "requires ") ||
		strings.HasPrefix(msg, "required flag(s) ") {
		return usageError(msg)
	}
	return err
}

func requireServices(opts Options) (*app.Services, error) {
	if opts.Services == nil {
		return nil, &domain.AppError{
			Code:     "SERVICES_UNAVAILABLE",
			Message:  "application services are not initialized",
			ExitCode: domain.ExitPrerequisiteError,
		}
	}
	return opts.Services, nil
}
