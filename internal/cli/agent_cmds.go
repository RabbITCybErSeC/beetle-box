package cli

import (
	"fmt"
	"io"
	"strings"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/spf13/cobra"
)

func addAgentCommands(root *cobra.Command, opts Options, flags *globalFlags) {
	root.AddCommand(
		newAgentCmd(opts, flags),
		newRunCmd(opts, flags),
		newAttachCmd(opts, flags),
	)
}

func newAgentCmd(opts Options, flags *globalFlags) *cobra.Command {
	command := &cobra.Command{
		Use:   "agent",
		Short: "Inspect registered coding agent presets",
	}
	command.AddCommand(&cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "List available coding agent presets",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			services, err := requireServices(opts)
			if err != nil {
				return err
			}
			format, err := resolveFormat(flags.json, flags.format)
			if err != nil {
				return err
			}
			agents := services.Agents.ListAgents()
			return renderOutput(cmd.OutOrStdout(), format, flags.quiet, agents, func(output io.Writer) error {
				table := newTabWriter(output)
				fmt.Fprintln(table, "ID\tNAME\tBINARY\tPROVIDERS")
				for _, spec := range agents {
					fmt.Fprintf(table, "%s\t%s\t%s\t%s\n", spec.ID, spec.Name, spec.Binary, strings.Join(spec.Providers, ", "))
				}
				return table.Flush()
			})
		},
	})
	return command
}

func newRunCmd(opts Options, flags *globalFlags) *cobra.Command {
	var agentID string
	var detach bool

	command := &cobra.Command{
		Use:   "run <id> [--agent <name>] [--detach] [-- <args...>]",
		Short: "Start a supervised coding agent session in a running sandbox",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			services, err := requireServices(opts)
			if err != nil {
				return err
			}
			format, err := resolveFormat(flags.json, flags.format)
			if err != nil {
				return err
			}
			attached := !detach && !flags.noInput
			if attached && (!streamIsTerminal(cmd.InOrStdin()) || !streamIsTerminal(cmd.OutOrStdout())) {
				return usageError("beetle run requires an interactive terminal; use --detach or --no-input for background sessions")
			}

			sandboxID := args[0]
			selectedAgent := agentID
			if selectedAgent == "" {
				view, err := services.Sandbox.Inspect(cmd.Context(), sandboxID)
				if err != nil {
					return err
				}
				selectedAgent = view.Agent
				if selectedAgent == "" {
					return usageError(fmt.Sprintf("sandbox %q has no saved agent preset; specify --agent (%s, or %s with -- <command>)",
						sandboxID, strings.Join(availableAgentIDs(services), ", "), app.CustomAgentID))
				}
			}

			request := app.StartAgentRequest{SandboxID: sandboxID, Agent: selectedAgent}
			if selectedAgent == app.CustomAgentID {
				request.Command = args[1:]
			} else {
				request.Args = args[1:]
			}
			view, err := services.Agents.StartSession(cmd.Context(), request)
			if err != nil {
				return err
			}
			if !attached {
				return renderAgentSession(cmd.OutOrStdout(), format, flags.quiet, view)
			}
			if view.SessionPhase != "running" {
				if err := renderAgentSession(cmd.OutOrStdout(), format, flags.quiet, view); err != nil {
					return err
				}
				if view.SessionExitCode != nil && *view.SessionExitCode != 0 {
					return &exitCodeError{code: *view.SessionExitCode}
				}
				return nil
			}
			_, err = services.Agents.AttachSession(cmd.Context(), app.AttachAgentRequest{
				SandboxID: sandboxID,
				Stdin:     cmd.InOrStdin(),
				Stdout:    cmd.OutOrStdout(),
				Stderr:    cmd.ErrOrStderr(),
			})
			return err
		},
	}

	command.Flags().StringVar(&agentID, "agent", "", "Agent preset ID (or custom with -- <command>)")
	command.Flags().BoolVar(&detach, "detach", false, "Start the session in the background without attaching")
	return command
}

func newAttachCmd(opts Options, flags *globalFlags) *cobra.Command {
	return &cobra.Command{
		Use:   "attach <id>",
		Short: "Attach the terminal to a sandbox's supervised agent session",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			services, err := requireServices(opts)
			if err != nil {
				return err
			}
			if flags.noInput || !streamIsTerminal(cmd.InOrStdin()) || !streamIsTerminal(cmd.OutOrStdout()) {
				return usageError("beetle attach requires an interactive terminal")
			}
			_, err = services.Agents.AttachSession(cmd.Context(), app.AttachAgentRequest{
				SandboxID: args[0],
				Stdin:     cmd.InOrStdin(),
				Stdout:    cmd.OutOrStdout(),
				Stderr:    cmd.ErrOrStderr(),
			})
			return err
		},
	}
}

func availableAgentIDs(services *app.Services) []string {
	agents := services.Agents.ListAgents()
	ids := make([]string, 0, len(agents))
	for _, spec := range agents {
		ids = append(ids, spec.ID)
	}
	return ids
}

func renderAgentSession(output io.Writer, format string, quiet bool, view app.AgentSessionView) error {
	return renderOutput(output, format, quiet, view, func(writer io.Writer) error {
		table := newTabWriter(writer)
		fmt.Fprintf(table, "SANDBOX:\t%s\n", view.SandboxID)
		fmt.Fprintf(table, "AGENT:\t%s\n", view.Agent)
		fmt.Fprintf(table, "SESSION:\t%s\n", view.SessionID)
		fmt.Fprintf(table, "PHASE:\t%s\n", view.SessionPhase)
		if view.SessionExitCode != nil {
			fmt.Fprintf(table, "EXIT CODE:\t%d\n", *view.SessionExitCode)
		}
		return table.Flush()
	})
}
