package cli

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/spf13/cobra"
)

func addSandboxCommands(root *cobra.Command, opts Options, flags *globalFlags) {
	root.AddCommand(
		newCreateCmd(opts, flags),
		newListCmd(opts, flags),
		newInspectCmd(opts, flags),
		newStopCmd(opts, flags),
		newResumeCmd(opts, flags),
		newRemoveCmd(opts, flags),
		newPruneCmd(opts, flags),
		newResetCmd(opts, flags),
		newExecCmd(opts, flags),
		newShellCmd(opts, flags),
		newLogsCmd(opts),
	)
}

func newCreateCmd(opts Options, flags *globalFlags) *cobra.Command {
	var name, commit, profile, image, agent string
	var cpus, memoryMB int
	var excludes []string
	var credentials []string

	cmd := &cobra.Command{
		Use:   "create <repo>",
		Short: "Create or reuse an isolated sandbox from a committed Git snapshot",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			services, err := requireServices(opts)
			if err != nil {
				return err
			}
			format, err := resolveFormat(flags.json, flags.format)
			if err != nil {
				return err
			}
			res, err := services.Sandbox.Create(cmd.Context(), app.CreateSandboxRequest{
				Name:            name,
				RepoPath:        args[0],
				Commit:          commit,
				Profile:         profile,
				Image:           image,
				Agent:           agent,
				CPUs:            cpus,
				MemoryMB:        memoryMB,
				ExcludePatterns: excludes,
				NoInput:         flags.noInput,
				Credentials:     credentials,
			})
			if err != nil {
				return err
			}
			if !flags.quiet {
				if warning := agentCredentialWarning(cmd.Context(), services, agent, res.Sandbox.Credentials); warning != "" {
					fmt.Fprintf(cmd.ErrOrStderr(), "Warning: %s\n", warning)
				}
			}
			return renderOutput(cmd.OutOrStdout(), format, flags.quiet, res, func(w io.Writer) error {
				action := "Created"
				if res.Reused {
					action = "Reused"
				}
				_, err := fmt.Fprintf(w, "%s sandbox %s (profile=%s phase=%s)\n", action, res.Sandbox.ID, res.Sandbox.Profile, res.Sandbox.Phase)
				return err
			})
		},
	}

	cmd.Flags().StringVar(&name, "name", "", "Optional unique sandbox name")
	cmd.Flags().StringVar(&commit, "commit", "", "Git commit or ref to snapshot (default HEAD)")
	cmd.Flags().StringVar(&profile, "profile", "", "Egress policy profile (default from settings)")
	cmd.Flags().StringVar(&image, "image", "", "Container image override")
	cmd.Flags().StringVar(&agent, "agent", "", "Preferred coding agent preset (see beetle agent ls)")
	cmd.Flags().IntVar(&cpus, "cpus", 0, "CPU count")
	cmd.Flags().IntVar(&memoryMB, "memory", 0, "Memory limit in MiB")
	cmd.Flags().StringSliceVar(&excludes, "exclude", nil, "Glob patterns to exclude from snapshot")
	cmd.Flags().StringArrayVar(&credentials, "credential", nil, "Grant a named credential to this sandbox (repeatable)")
	return cmd
}

func newListCmd(opts Options, flags *globalFlags) *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List sandboxes",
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
			views, err := services.Sandbox.List(cmd.Context())
			if err != nil {
				return err
			}
			return renderOutput(cmd.OutOrStdout(), format, flags.quiet, views, func(w io.Writer) error {
				tw := newTabWriter(w)
				fmt.Fprintln(tw, "ID\tNAME\tPROFILE\tPHASE\tIMAGE\tAGENT\tSESSION\tWARNINGS")
				for _, v := range views {
					fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", v.ID, v.Name, v.Profile, v.Phase, v.Image, v.Agent, sessionSummary(v), strings.Join(v.Warnings, "; "))
				}
				return tw.Flush()
			})
		},
	}
}

func newInspectCmd(opts Options, flags *globalFlags) *cobra.Command {
	return &cobra.Command{
		Use:   "inspect <id>",
		Short: "Inspect a sandbox",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			services, err := requireServices(opts)
			if err != nil {
				return err
			}
			format, err := resolveFormat(flags.json, flags.format)
			if err != nil {
				return err
			}
			view, err := services.Sandbox.Inspect(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			return renderSandboxView(cmd.OutOrStdout(), format, flags.quiet, view)
		},
	}
}

func newStopCmd(opts Options, flags *globalFlags) *cobra.Command {
	return &cobra.Command{
		Use:   "stop <id>",
		Short: "Stop a running sandbox",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			services, err := requireServices(opts)
			if err != nil {
				return err
			}
			format, err := resolveFormat(flags.json, flags.format)
			if err != nil {
				return err
			}
			view, err := services.Sandbox.Stop(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			return renderSandboxView(cmd.OutOrStdout(), format, flags.quiet, view)
		},
	}
}

func newResumeCmd(opts Options, flags *globalFlags) *cobra.Command {
	var approveRevision string
	command := &cobra.Command{
		Use:   "resume <id>",
		Short: "Resume a stopped sandbox",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			services, err := requireServices(opts)
			if err != nil {
				return err
			}
			format, err := resolveFormat(flags.json, flags.format)
			if err != nil {
				return err
			}
			view, err := services.Sandbox.ResumeWithRequest(cmd.Context(), app.ResumeRequest{ID: args[0], ApproveRevision: approveRevision})
			if err != nil {
				return err
			}
			return renderSandboxView(cmd.OutOrStdout(), format, flags.quiet, view)
		},
	}
	command.Flags().StringVar(&approveRevision, "approve-revision", "", "Approve exactly this profile revision hash")
	return command
}

func newRemoveCmd(opts Options, flags *globalFlags) *cobra.Command {
	var force bool

	cmd := &cobra.Command{
		Use:     "remove <id>",
		Aliases: []string{"rm"},
		Short:   "Remove a sandbox",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			services, err := requireServices(opts)
			if err != nil {
				return err
			}
			format, err := resolveFormat(flags.json, flags.format)
			if err != nil {
				return err
			}
			if err := services.Sandbox.Remove(cmd.Context(), app.RemoveSandboxRequest{
				ID:      args[0],
				Force:   confirm(cmd, flags, force, fmt.Sprintf("Remove sandbox %s and its snapshot?", args[0])),
				NoInput: flags.noInput,
			}); err != nil {
				return err
			}
			res := struct {
				ID      string `json:"id"`
				Removed bool   `json:"removed"`
			}{ID: args[0], Removed: true}
			return renderOutput(cmd.OutOrStdout(), format, flags.quiet, res, func(w io.Writer) error {
				_, err := fmt.Fprintf(w, "Removed sandbox %s\n", args[0])
				return err
			})
		},
	}

	cmd.Flags().BoolVar(&force, "force", false, "Force removal without interactive confirmation")
	return cmd
}

func newPruneCmd(opts Options, flags *globalFlags) *cobra.Command {
	var dryRun, force bool

	cmd := &cobra.Command{
		Use:   "prune",
		Short: "Remove stopped sandboxes",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			services, err := requireServices(opts)
			if err != nil {
				return err
			}
			format, err := resolveFormat(flags.json, flags.format)
			if err != nil {
				return err
			}
			res, err := services.Sandbox.Prune(cmd.Context(), app.PruneRequest{
				DryRun:  dryRun,
				Force:   dryRun || confirm(cmd, flags, force, "Remove all stopped sandboxes?"),
				NoInput: flags.noInput,
			})
			if err != nil {
				return err
			}
			return renderOutput(cmd.OutOrStdout(), format, flags.quiet, res, func(w io.Writer) error {
				if dryRun {
					_, err := fmt.Fprintf(w, "Would remove %d stopped sandbox(es)\n", len(res.Candidates))
					return err
				}
				if _, err := fmt.Fprintf(w, "Removed %d stopped sandbox(es)\n", len(res.Removed)); err != nil {
					return err
				}
				for _, id := range res.Skipped {
					if _, err := fmt.Fprintf(w, "Skipped %s: runtime refused deletion\n", id); err != nil {
						return err
					}
				}
				return nil
			})
		},
	}

	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "List stopped sandboxes without removing them")
	cmd.Flags().BoolVar(&force, "force", false, "Remove stopped sandboxes without interactive confirmation")
	return cmd
}

func newResetCmd(opts Options, flags *globalFlags) *cobra.Command {
	var force bool

	cmd := &cobra.Command{
		Use:   "reset <id>",
		Short: "Reset a sandbox workspace to its baseline snapshot",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			services, err := requireServices(opts)
			if err != nil {
				return err
			}
			format, err := resolveFormat(flags.json, flags.format)
			if err != nil {
				return err
			}
			view, err := services.Sandbox.Reset(cmd.Context(), app.ResetSandboxRequest{
				ID:      args[0],
				Force:   confirm(cmd, flags, force, fmt.Sprintf("Discard all changes in sandbox %s and restore its baseline?", args[0])),
				NoInput: flags.noInput,
			})
			if err != nil {
				return err
			}
			return renderSandboxView(cmd.OutOrStdout(), format, flags.quiet, view)
		},
	}

	cmd.Flags().BoolVar(&force, "force", false, "Confirm workspace reset without interactive prompt")
	return cmd
}

func newExecCmd(opts Options, flags *globalFlags) *cobra.Command {
	var workDir string
	var tty bool

	cmd := &cobra.Command{
		Use:   "exec <id> -- <cmd...>",
		Short: "Execute a command inside a running sandbox",
		Args:  cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			services, err := requireServices(opts)
			if err != nil {
				return err
			}
			if tty && (flags.noInput || !streamIsTerminal(cmd.InOrStdin()) || !streamIsTerminal(cmd.OutOrStdout())) {
				return usageError("beetle exec --tty requires an interactive terminal; drop --tty for non-interactive commands")
			}
			execRequest := app.ExecRequest{
				SandboxID: args[0],
				Command:   args[1:],
				WorkDir:   workDir,
				Stdout:    cmd.OutOrStdout(),
				Stderr:    cmd.ErrOrStderr(),
				TTY:       tty,
			}
			// Forward stdin only for a real terminal or pipe/regular file; a bare
			// --no-input run must not force container exec -i, and character devices
			// such as /dev/null or /dev/ttys* are never forwarded.
			if tty {
				execRequest.Stdin = cmd.InOrStdin()
			} else if !flags.noInput {
				if input, ok := cmd.InOrStdin().(*os.File); ok {
					if info, statErr := input.Stat(); statErr == nil &&
						(info.Mode()&os.ModeNamedPipe != 0 || info.Mode().IsRegular()) {
						execRequest.Stdin = input
					}
				}
			}
			code, err := services.Sandbox.Exec(cmd.Context(), execRequest)
			if err != nil {
				return err
			}
			if code != 0 {
				return &exitCodeError{code: code}
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&workDir, "workdir", "", "Working directory inside the sandbox")
	cmd.Flags().BoolVar(&tty, "tty", false, "Allocate a pseudo-TTY")
	return cmd
}

func newShellCmd(opts Options, flags *globalFlags) *cobra.Command {
	return &cobra.Command{
		Use:   "shell <id>",
		Short: "Open an interactive shell inside a running sandbox",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			services, err := requireServices(opts)
			if err != nil {
				return err
			}
			if flags.noInput || !streamIsTerminal(cmd.InOrStdin()) || !streamIsTerminal(cmd.OutOrStdout()) {
				return usageError("beetle shell requires an interactive terminal; use beetle exec for non-interactive commands")
			}
			code, err := services.Sandbox.Exec(cmd.Context(), app.ExecRequest{
				SandboxID: args[0],
				Command:   []string{"/bin/sh"},
				Stdin:     cmd.InOrStdin(),
				Stdout:    cmd.OutOrStdout(),
				Stderr:    cmd.ErrOrStderr(),
				TTY:       true,
			})
			if err != nil {
				return err
			}
			if code != 0 {
				return &exitCodeError{code: code}
			}
			return nil
		},
	}
}

func streamIsTerminal(stream any) bool {
	file, ok := stream.(*os.File)
	return ok && isTerminal(file.Fd())
}

func newLogsCmd(opts Options) *cobra.Command {
	var follow bool
	var tail int

	cmd := &cobra.Command{
		Use:   "logs <id>",
		Short: "Stream container logs for a sandbox",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			services, err := requireServices(opts)
			if err != nil {
				return err
			}
			return services.Sandbox.Logs(cmd.Context(), app.LogsRequest{
				SandboxID:   args[0],
				Follow:      follow,
				Tail:        tail,
				SkipHistory: cmd.Flags().Changed("tail") && tail == 0,
				Out:         cmd.OutOrStdout(),
			})
		},
	}

	cmd.Flags().BoolVar(&follow, "follow", false, "Follow log output")
	cmd.Flags().IntVar(&tail, "tail", 0, "Number of lines to show from the end of the logs")
	return cmd
}

func renderSandboxView(w io.Writer, format string, quiet bool, view app.SandboxView) error {
	return renderOutput(w, format, quiet, view, func(out io.Writer) error {
		tw := newTabWriter(out)
		fmt.Fprintf(tw, "ID:\t%s\n", view.ID)
		if view.Name != "" {
			fmt.Fprintf(tw, "NAME:\t%s\n", view.Name)
		}
		fmt.Fprintf(tw, "PROFILE:\t%s\n", view.Profile)
		fmt.Fprintf(tw, "PHASE:\t%s\n", view.Phase)
		fmt.Fprintf(tw, "AGENT:\t%s\n", view.Agent)
		fmt.Fprintf(tw, "SESSION:\t%s\n", sessionSummary(view))
		for _, warning := range view.Warnings {
			fmt.Fprintf(tw, "WARNING:\t%s\n", warning)
		}
		fmt.Fprintf(tw, "IMAGE:\t%s\n", view.Image)
		if view.SnapshotCommit != "" {
			fmt.Fprintf(tw, "COMMIT:\t%s\n", view.SnapshotCommit)
		}
		if view.WorkspacePath != "" {
			fmt.Fprintf(tw, "WORKSPACE:\t%s\n", view.WorkspacePath)
		}
		source, cpus, memory := "unknown", "unknown", "unknown"
		if view.SourceRepo != "" {
			source = view.SourceRepo
		}
		if view.CPUs > 0 {
			cpus = strconv.Itoa(view.CPUs)
		}
		if view.MemoryMB > 0 {
			memory = strconv.Itoa(view.MemoryMB) + " MB"
		}
		fmt.Fprintf(tw, "SOURCE:\t%s\nCPUS:\t%s\nMEMORY:\t%s\n", source, cpus, memory)
		return tw.Flush()
	})
}

func sessionSummary(view app.SandboxView) string {
	if view.SessionPhase == "" {
		return ""
	}
	summary := view.SessionPhase
	if view.SessionID != "" {
		summary += " " + view.SessionID
	}
	if view.SessionExitCode != nil {
		summary += fmt.Sprintf(" (exit %d)", *view.SessionExitCode)
	}
	return summary
}

func agentCredentialWarning(ctx context.Context, services *app.Services, agentID string, granted []string) string {
	if agentID == "" {
		return ""
	}
	var spec app.AgentSpec
	found := false
	for _, candidate := range services.Agents.ListAgents() {
		if candidate.ID == agentID {
			spec = candidate
			found = true
			break
		}
	}
	if !found {
		return ""
	}
	if len(granted) == 0 {
		return fmt.Sprintf("agent %q supports providers %s, but no credentials are granted", agentID, strings.Join(spec.Providers, ", "))
	}
	credentials, err := services.Credentials.List(ctx)
	if err != nil {
		return ""
	}
	grantedSet := make(map[string]bool, len(granted))
	for _, name := range granted {
		grantedSet[name] = true
	}
	providers := make([]string, 0, len(granted))
	for _, credential := range credentials {
		if !grantedSet[credential.Name] {
			continue
		}
		if slices.Contains(spec.Providers, credential.Provider) {
			return ""
		}
		providers = append(providers, credential.Provider)
	}
	if len(providers) == 0 {
		return fmt.Sprintf("agent %q supports providers %s, but no credentials are granted", agentID, strings.Join(spec.Providers, ", "))
	}
	slices.Sort(providers)
	return fmt.Sprintf("agent %q supports providers %s, but granted credentials only provide %s",
		agentID, strings.Join(spec.Providers, ", "), strings.Join(slices.Compact(providers), ", "))
}

// confirm returns true when a destructive action is approved: by --force, or by an
// explicit "y" on an interactive terminal. Under --no-input or without a TTY it returns
// false so the app layer fails closed with ExitApprovalRequired.
func confirm(cmd *cobra.Command, flags *globalFlags, force bool, question string) bool {
	if force {
		return true
	}
	if flags.noInput {
		return false
	}
	in, ok := cmd.InOrStdin().(*os.File)
	if !ok {
		return false
	}
	info, err := in.Stat()
	if err != nil || info.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	fmt.Fprintf(cmd.ErrOrStderr(), "%s [y/N] ", question)
	answer, _ := bufio.NewReader(in).ReadString('\n')
	answer = strings.ToLower(strings.TrimSpace(answer))
	return answer == "y" || answer == "yes"
}
