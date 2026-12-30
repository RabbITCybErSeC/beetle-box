package cli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/charmbracelet/x/term"
	"github.com/spf13/cobra"
)

type credentialResult struct {
	Name      string `json:"name" yaml:"name"`
	Action    string `json:"action" yaml:"action"`
	SandboxID string `json:"sandbox_id,omitempty" yaml:"sandbox_id,omitempty"`
}

func newCredentialCmd(opts Options, flags *globalFlags) *cobra.Command {
	command := &cobra.Command{Use: "credential", Short: "Manage named host credentials and sandbox grants"}
	command.AddCommand(&cobra.Command{
		Use: "ls", Short: "List credential metadata without values", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			services, err := requireServices(opts)
			if err != nil {
				return err
			}
			entries, err := services.Credentials.List(cmd.Context())
			if err != nil {
				return err
			}
			format, err := resolveFormat(flags.json, flags.format)
			if err != nil {
				return err
			}
			return renderOutput(cmd.OutOrStdout(), format, flags.quiet, entries, func(output io.Writer) error {
				table := newTabWriter(output)
				fmt.Fprintln(table, "NAME\tPROVIDER\tCREATED\tGRANTED TO")
				for _, entry := range entries {
					fmt.Fprintf(table, "%s\t%s\t%s\t%s\n", entry.Name, entry.Provider,
						entry.CreatedAt.Format(time.RFC3339), strings.Join(entry.GrantedTo, ", "))
				}
				return table.Flush()
			})
		},
	})
	var provider string
	var fromStdin bool
	providerUsage := "Provider"
	if opts.Services != nil && opts.Services.Credentials != nil {
		providers := opts.Services.Credentials.Providers()
		ids := make([]string, 0, len(providers))
		for _, spec := range providers {
			ids = append(ids, spec.ID)
		}
		providerUsage = "Provider (" + strings.Join(ids, "|") + ")"
	}
	set := &cobra.Command{
		Use: "set <name>", Short: "Store or rotate a credential from a no-echo prompt or stdin", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			services, err := requireServices(opts)
			if err != nil {
				return err
			}
			value, err := readCredentialInput(cmd, fromStdin, flags.noInput)
			if err != nil {
				return err
			}
			defer clear(value)
			if err := services.Credentials.Set(cmd.Context(), args[0], provider, domain.NewSecret(string(value))); err != nil {
				return err
			}
			return renderCredentialResult(cmd, flags, credentialResult{Name: args[0], Action: "stored"})
		},
	}
	// A mistakenly supplied flag could contain the key itself.
	set.SetFlagErrorFunc(func(_ *cobra.Command, _ error) error {
		return usageError("credential set accepts --provider and --stdin, never a secret value on the command line")
	})
	set.Flags().StringVar(&provider, "provider", "", providerUsage)
	set.Flags().BoolVar(&fromStdin, "stdin", false, "Read the key from stdin")
	_ = set.MarkFlagRequired("provider")
	command.AddCommand(set)

	for _, action := range []struct {
		use      string
		short    string
		result   string
		argCount int
		mutate   func(context.Context, *app.CredentialService, []string) error
	}{
		{"rm <name>", "Delete an ungranted credential", "removed", 1, func(ctx context.Context, service *app.CredentialService, args []string) error {
			return service.Remove(ctx, args[0])
		}},
		{"grant <sandbox> <name>", "Grant a credential to one sandbox", "granted", 2, func(ctx context.Context, service *app.CredentialService, args []string) error {
			return service.Grant(ctx, args[0], args[1:])
		}},
		{"revoke <sandbox> <name>", "Revoke a sandbox grant; briefly restarts its proxy", "revoked", 2, func(ctx context.Context, service *app.CredentialService, args []string) error {
			return service.Revoke(ctx, args[0], args[1])
		}},
	} {
		command.AddCommand(&cobra.Command{
			Use: action.use, Short: action.short, Args: cobra.ExactArgs(action.argCount),
			RunE: func(cmd *cobra.Command, args []string) error {
				services, err := requireServices(opts)
				if err != nil {
					return err
				}
				if err := action.mutate(cmd.Context(), services.Credentials, args); err != nil {
					return err
				}
				result := credentialResult{Name: args[len(args)-1], Action: action.result}
				if len(args) == 2 {
					result.SandboxID = args[0]
				}
				return renderCredentialResult(cmd, flags, result)
			},
		})
	}
	return command
}

func readCredentialInput(cmd *cobra.Command, fromStdin, noInput bool) ([]byte, error) {
	const maxLength = 4096
	if fromStdin {
		value, err := io.ReadAll(io.LimitReader(cmd.InOrStdin(), maxLength+3))
		if err != nil || len(value) > maxLength+2 {
			clear(value)
			return nil, usageError("could not read a single credential of at most 4096 bytes from stdin")
		}
		return bytes.TrimSuffix(bytes.TrimSuffix(value, []byte{'\n'}), []byte{'\r'}), nil
	}
	input, isFile := cmd.InOrStdin().(*os.File)
	if noInput || !isFile || !isTerminal(input.Fd()) {
		return nil, usageError("credential set needs a terminal or --stdin; --no-input requires --stdin")
	}
	fmt.Fprint(cmd.ErrOrStderr(), "Credential: ")
	value, err := term.ReadPassword(input.Fd())
	fmt.Fprintln(cmd.ErrOrStderr())
	if err != nil {
		clear(value)
		return nil, usageError("could not read the credential from the terminal")
	}
	return value, nil
}

func renderCredentialResult(cmd *cobra.Command, flags *globalFlags, result credentialResult) error {
	format, err := resolveFormat(flags.json, flags.format)
	if err != nil {
		return err
	}
	return renderOutput(cmd.OutOrStdout(), format, flags.quiet, result, func(output io.Writer) error {
		detail := ""
		if result.SandboxID != "" {
			detail = " (sandbox " + result.SandboxID + ")"
		}
		_, err := fmt.Fprintf(output, "Credential %s: %s%s\n", result.Name, result.Action, detail)
		return err
	})
}
