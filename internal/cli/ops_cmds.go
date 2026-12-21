package cli

import (
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/spf13/cobra"
)

func addOpsCommands(root *cobra.Command, opts Options, flags *globalFlags) {
	root.AddCommand(
		newVersionCmd(opts, flags),
		newDoctorCmd(opts, flags),
		newDfCmd(opts, flags),
		newDiffCmd(opts, flags),
		newExportCmd(opts, flags),
		newCpCmd(opts, flags),
		newPolicyCmd(opts, flags),
		newProfileCmd(opts, flags),
		newCredentialCmd(opts, flags),
		newSettingsCmd(opts, flags),
		newHiddenProxyCmd(opts),
	)
}

func newVersionCmd(opts Options, flags *globalFlags) *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print Beetle Box version information",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			format, err := resolveFormat(flags.json, flags.format)
			if err != nil {
				return err
			}
			info := struct {
				Version   string `json:"version"`
				BuildTime string `json:"build_time"`
			}{
				Version:   opts.Version,
				BuildTime: opts.BuildTime,
			}
			if info.Version == "" {
				info.Version = "dev"
			}
			return renderOutput(cmd.OutOrStdout(), format, flags.quiet, info, func(w io.Writer) error {
				_, err := fmt.Fprintf(w, "beetle %s\n", formatVersion(info.Version, info.BuildTime))
				return err
			})
		},
	}
}

func newDoctorCmd(opts Options, flags *globalFlags) *cobra.Command {
	var bundlePreview bool
	var bundleOut string
	var force bool

	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Check host runtime and credential backend readiness",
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

			if bundlePreview || bundleOut != "" {
				bundle, err := services.Doctor.SupportBundle(cmd.Context(), app.BundleRequest{
					OutputPath: bundleOut,
					Overwrite:  force,
				})
				if err != nil {
					return err
				}
				if err := renderOutput(cmd.OutOrStdout(), format, flags.quiet, bundle, func(w io.Writer) error {
					if bundle.OutputPath != "" {
						_, err := fmt.Fprintf(w, "Support bundle written to %s\n", bundle.OutputPath)
						return err
					}
					_, err := io.WriteString(w, bundle.PayloadJSON)
					return err
				}); err != nil {
					return err
				}
				if !bundle.Doctor.OK {
					return &exitCodeError{code: domain.ExitPrerequisiteError}
				}
				return nil
			}

			report, err := services.Doctor.Check(cmd.Context(), app.DoctorRequest{
				Interactive: !flags.noInput,
			})
			if err != nil {
				return err
			}
			if err := renderOutput(cmd.OutOrStdout(), format, flags.quiet, report, func(w io.Writer) error {
				tw := newTabWriter(w)
				fmt.Fprintln(tw, "CHECK\tSTATUS\tDETAIL\tNEXT STEP")
				for _, c := range report.Checks {
					fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", c.Name, c.Status, c.Detail, c.NextStep)
				}
				return tw.Flush()
			}); err != nil {
				return err
			}
			if !report.OK {
				return &exitCodeError{code: domain.ExitPrerequisiteError}
			}
			return nil
		},
	}

	cmd.Flags().BoolVar(&bundlePreview, "bundle-preview", false, "Generate a redacted diagnostic support bundle")
	cmd.Flags().StringVar(&bundleOut, "bundle-out", "", "Write redacted diagnostic support bundle to path")
	cmd.Flags().BoolVar(&force, "force", false, "Replace an existing regular support bundle file")
	return cmd
}

func newDfCmd(opts Options, flags *globalFlags) *cobra.Command {
	return &cobra.Command{
		Use:   "df",
		Short: "Report container runtime storage usage",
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
			summary, err := services.Doctor.DiskUsage(cmd.Context())
			if err != nil {
				return err
			}
			return renderOutput(cmd.OutOrStdout(), format, flags.quiet, summary, func(w io.Writer) error {
				tw := newTabWriter(w)
				fmt.Fprintln(tw, "CATEGORY\tBYTES")
				fmt.Fprintf(tw, "images\t%d\n", summary.ImagesBytes)
				fmt.Fprintf(tw, "containers\t%d\n", summary.ContainersBytes)
				fmt.Fprintf(tw, "volumes\t%d\n", summary.VolumesBytes)
				fmt.Fprintf(tw, "total\t%d\n", summary.TotalBytes)
				if err := tw.Flush(); err != nil {
					return err
				}
				for _, warn := range summary.Warnings {
					fmt.Fprintf(w, "Warning: %s\n", warn)
				}
				return nil
			})
		},
	}
}

func newDiffCmd(opts Options, flags *globalFlags) *cobra.Command {
	return &cobra.Command{
		Use:   "diff <id>",
		Short: "Review host-side workspace changes against the baseline snapshot",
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
			changes, err := services.Workspace.ReviewChanges(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			return renderOutput(cmd.OutOrStdout(), format, flags.quiet, changes, func(w io.Writer) error {
				tw := newTabWriter(w)
				fmt.Fprintln(tw, "KIND\tPATH\tSIZE")
				for _, ch := range changes.Changes {
					fmt.Fprintf(tw, "%s\t%s\t%d\n", ch.Kind, ch.Path, ch.Size)
				}
				if err := tw.Flush(); err != nil {
					return err
				}
				for _, u := range changes.Unsupported {
					fmt.Fprintf(w, "Unsupported: %s (%s)\n", u.Path, u.Reason)
				}
				return nil
			})
		},
	}
}

func newExportCmd(opts Options, flags *globalFlags) *cobra.Command {
	var dest string
	var paths []string
	var overwrite bool

	cmd := &cobra.Command{
		Use:   "export <id>",
		Short: "Export reviewed workspace changes to a host directory",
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
			res, err := services.Workspace.Export(cmd.Context(), app.ExportChangesRequest{
				SandboxID: args[0],
				DestPath:  dest,
				Paths:     paths,
				Overwrite: overwrite,
				NoInput:   flags.noInput,
			})
			if err != nil {
				return err
			}
			return renderOutput(cmd.OutOrStdout(), format, flags.quiet, res, func(w io.Writer) error {
				_, err := fmt.Fprintf(w, "Exported %d file(s) to %s (skipped=%d unsupported=%d)\n",
					len(res.Exported), dest, len(res.Skipped), len(res.Unsupported))
				return err
			})
		},
	}

	cmd.Flags().StringVar(&dest, "dest", "", "Host destination directory")
	cmd.Flags().StringSliceVar(&paths, "path", nil, "Specific relative paths to export")
	cmd.Flags().BoolVar(&overwrite, "overwrite", false, "Allow overwriting existing destination files")
	_ = cmd.MarkFlagRequired("dest")
	return cmd
}

func newCpCmd(opts Options, flags *globalFlags) *cobra.Command {
	var overwrite bool

	cmd := &cobra.Command{
		Use:   "cp <src> <dst>",
		Short: "Copy files between host and sandbox (<id>:<path>)",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			services, err := requireServices(opts)
			if err != nil {
				return err
			}
			format, err := resolveFormat(flags.json, flags.format)
			if err != nil {
				return err
			}

			srcID, srcPath, srcIsSandbox := parseSandboxRef(args[0])
			dstID, dstPath, dstIsSandbox := parseSandboxRef(args[1])
			if srcIsSandbox == dstIsSandbox {
				return usageError("cp requires exactly one host path and one <sandbox>:<path> argument")
			}

			var res app.CopyResult
			if !srcIsSandbox {
				if dstID == "" {
					return usageError("destination sandbox id must not be empty")
				}
				guestDest, err := guestWorkspacePath(dstPath, true)
				if err != nil {
					return err
				}
				hostRoot, hostRel, err := splitHostPath(args[0])
				if err != nil {
					return err
				}
				res, err = services.Workspace.CopyIn(cmd.Context(), app.CopyInRequest{
					SandboxID:    dstID,
					HostRoot:     hostRoot,
					HostRelPath:  hostRel,
					GuestDestDir: guestDest,
				})
				if err != nil {
					return err
				}
			} else {
				if srcID == "" || srcPath == "" {
					return usageError("source must be <sandbox>:<path>")
				}
				guestPath, err := guestWorkspacePath(srcPath, false)
				if err != nil {
					return err
				}
				guestRel := strings.TrimPrefix(guestPath, guestWorkspace+"/")
				hostRoot, hostRel, err := splitHostOutTarget(args[1], path.Base(guestRel))
				if err != nil {
					return err
				}
				res, err = services.Workspace.CopyOut(cmd.Context(), app.CopyOutRequest{
					SandboxID:   srcID,
					GuestPath:   guestRel,
					HostRoot:    hostRoot,
					HostRelPath: hostRel,
					Overwrite:   overwrite,
					NoInput:     flags.noInput,
				})
				if err != nil {
					return err
				}
			}

			return renderOutput(cmd.OutOrStdout(), format, flags.quiet, res, func(w io.Writer) error {
				_, err := fmt.Fprintf(w, "Copied %d file(s) (%d bytes)\n", len(res.Files), res.Bytes)
				return err
			})
		},
	}

	cmd.Flags().BoolVar(&overwrite, "overwrite", false, "Allow overwriting existing host files on copy-out")
	return cmd
}

func newPolicyCmd(opts Options, flags *globalFlags) *cobra.Command {
	policyCmd := &cobra.Command{
		Use:   "policy",
		Short: "Inspect and narrow sandbox egress policies",
	}

	inspectCmd := &cobra.Command{
		Use:   "inspect <id>",
		Short: "Inspect effective egress policy and proxy status",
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
			eff, err := services.Policy.InspectEffective(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			return renderOutput(cmd.OutOrStdout(), format, flags.quiet, eff, func(w io.Writer) error {
				tw := newTabWriter(w)
				fmt.Fprintf(tw, "SANDBOX:\t%s\n", eff.SandboxID)
				fmt.Fprintf(tw, "PROFILE:\t%s\n", eff.Profile)
				fmt.Fprintf(tw, "REVISION:\t%s\n", eff.Revision)
				fmt.Fprintf(tw, "RATE LIMIT:\t%d/min\n", eff.RateLimitPerMin)
				fmt.Fprintf(tw, "RULES:\t%d\n", len(eff.Rules))
				for _, route := range eff.GatewayRoutes {
					fmt.Fprintf(tw, "GATEWAY ROUTE:\t%s (%s)\n", route.Path, route.Credential)
				}
				return tw.Flush()
			})
		},
	}

	var blocks []string
	narrowCmd := &cobra.Command{
		Use:   "narrow <id>",
		Short: "Add extra blocked hosts to a running sandbox policy",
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
			if err := services.Policy.Narrow(cmd.Context(), args[0], blocks); err != nil {
				return err
			}
			res := struct {
				SandboxID string   `json:"sandbox_id"`
				Blocked   []string `json:"blocked"`
			}{SandboxID: args[0], Blocked: blocks}
			return renderOutput(cmd.OutOrStdout(), format, flags.quiet, res, func(w io.Writer) error {
				_, err := fmt.Fprintf(w, "Narrowed policy for %s (%d host(s) blocked)\n", args[0], len(blocks))
				return err
			})
		},
	}
	narrowCmd.Flags().StringSliceVar(&blocks, "block", nil, "Host pattern to block")
	_ = narrowCmd.MarkFlagRequired("block")

	var decision string
	logCmd := &cobra.Command{
		Use:   "log <id>",
		Short: "List grouped sandbox egress decisions",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			switch decision {
			case "allowed", "blocked", "rate-limited":
			case "":
				if cmd.Flags().Changed("decision") {
					return usageError("--decision must be allowed, blocked, or rate-limited")
				}
			default:
				return usageError("--decision must be allowed, blocked, or rate-limited")
			}
			services, err := requireServices(opts)
			if err != nil {
				return err
			}
			format, err := resolveFormat(flags.json, flags.format)
			if err != nil {
				return err
			}
			rows, err := services.Policy.Connections(cmd.Context(), args[0], 0)
			if err != nil {
				return err
			}
			if decision != "" {
				selected := rows[:0]
				for _, row := range rows {
					if row.Decision == decision {
						selected = append(selected, row)
					}
				}
				rows = selected
			}
			return renderOutput(cmd.OutOrStdout(), format, flags.quiet, rows, func(out io.Writer) error {
				table := newTabWriter(out)
				fmt.Fprintln(table, "HOST\tPORT\tHITS\tDECISION\tREASON\tMATCHED RULE\tLAST SEEN")
				for _, row := range rows {
					fmt.Fprintf(table, "%s\t%d\t%d\t%s\t%s\t%s\t%s\n",
						row.Host, row.Port, row.Count, row.Decision, row.Reason, row.MatchedRule, row.LastSeen.Format(time.RFC3339))
				}
				return table.Flush()
			})
		},
	}
	logCmd.Flags().StringVar(&decision, "decision", "", "Filter by allowed, blocked, or rate-limited")
	policyCmd.AddCommand(inspectCmd, narrowCmd, logCmd)
	return policyCmd
}

func newSettingsCmd(opts Options, flags *globalFlags) *cobra.Command {
	settingsCmd := &cobra.Command{
		Use:   "settings",
		Short: "Inspect or edit user settings in settings.yaml",
	}
	settingsCmd.AddCommand(
		&cobra.Command{
			Use:   "ls",
			Short: "List settings, defaults, and sources",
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
				rows, err := services.Config.Settings(cmd.Context())
				if err != nil {
					return err
				}
				return renderOutput(cmd.OutOrStdout(), format, flags.quiet, rows, func(writer io.Writer) error {
					table := newTabWriter(writer)
					fmt.Fprintln(table, "KEY\tVALUE\tDEFAULT\tSOURCE\tAPPLIES")
					for _, row := range rows {
						fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\n", row.Key, row.Value, row.Default, row.Source, row.Applies)
					}
					return table.Flush()
				})
			},
		},
		&cobra.Command{
			Use:   "get KEY",
			Short: "Print the effective value of a setting",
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
				rows, err := services.Config.Settings(cmd.Context())
				if err != nil {
					return err
				}
				for _, row := range rows {
					if row.Key == args[0] {
						return renderOutput(cmd.OutOrStdout(), format, flags.quiet, row, func(writer io.Writer) error {
							_, err := fmt.Fprintln(writer, row.Value)
							return err
						})
					}
				}
				return &domain.AppError{Code: "CONFIG_INVALID", Message: fmt.Sprintf("unknown settings key %q", args[0]), ExitCode: domain.ExitUsage}
			},
		},
		&cobra.Command{
			Use:     "set KEY VALUE",
			Short:   "Set a value in settings.yaml",
			Example: `  beetle settings set tui.externalTerminal '["ghostty","-e"]'`,
			Args:    cobra.ExactArgs(2),
			RunE: func(cmd *cobra.Command, args []string) error {
				services, err := requireServices(opts)
				if err != nil {
					return err
				}
				return services.Config.SetSetting(cmd.Context(), args[0], args[1])
			},
		},
		&cobra.Command{
			Use:   "unset KEY",
			Short: "Remove an override and restore its default",
			Args:  cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				services, err := requireServices(opts)
				if err != nil {
					return err
				}
				return services.Config.UnsetSetting(cmd.Context(), args[0])
			},
		},
	)
	return settingsCmd
}

func newHiddenProxyCmd(opts Options) *cobra.Command {
	return &cobra.Command{
		Use:                "__proxy",
		Hidden:             true,
		DisableFlagParsing: true, // worker flags are parsed by ProxyRunner
		Short:              "Internal per-sandbox proxy worker entrypoint",
		RunE: func(cmd *cobra.Command, args []string) error {
			if opts.ProxyRunner == nil {
				return &domain.AppError{
					Code:     "PROXY_RUNNER_UNAVAILABLE",
					Message:  "internal proxy runner is not configured",
					ExitCode: domain.ExitPrerequisiteError,
				}
			}
			return opts.ProxyRunner(cmd.Context(), args)
		},
	}
}

const guestWorkspace = "/workspace"

// parseSandboxRef splits "<sandbox>:<path>". Arguments that look like host paths
// ("/a:b", "./x:y", "dir/f:1") are never treated as sandbox references.
func parseSandboxRef(raw string) (string, string, bool) {
	idx := strings.IndexByte(raw, ':')
	if idx < 0 || strings.ContainsAny(raw[:idx], "/\\") || strings.HasPrefix(raw, ".") || strings.HasPrefix(raw, "~") {
		return "", "", false
	}
	return raw[:idx], raw[idx+1:], true
}

// guestWorkspacePath resolves a guest path (absolute under /workspace, or relative to it)
// to an absolute /workspace path. Only a copy-in destination may be /workspace itself.
func guestWorkspacePath(raw string, allowRoot bool) (string, error) {
	cleaned := path.Clean(guestWorkspace + "/" + raw)
	if path.IsAbs(raw) {
		cleaned = path.Clean(raw)
	}
	if hasParentTraversal(raw) || (cleaned != guestWorkspace && !strings.HasPrefix(cleaned, guestWorkspace+"/")) {
		return "", &domain.AppError{
			Code:     "PATH_TRAVERSAL",
			Message:  fmt.Sprintf("guest path %q must stay inside %s", raw, guestWorkspace),
			ExitCode: domain.ExitPolicyDenied,
		}
	}
	if cleaned == guestWorkspace && !allowRoot {
		return "", usageError("copy a path inside /workspace, or use `beetle export` to review and export the whole workspace")
	}
	return cleaned, nil
}

func hasParentTraversal(raw string) bool {
	for _, seg := range strings.Split(strings.ReplaceAll(raw, "\\", "/"), "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

func splitHostPath(raw string) (string, string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", "", err
	}
	if hasParentTraversal(raw) {
		return cwd, raw, nil
	}
	if filepath.IsAbs(raw) {
		cleaned := filepath.Clean(raw)
		return filepath.Dir(cleaned), filepath.Base(cleaned), nil
	}
	return cwd, raw, nil
}

// splitHostOutTarget maps a copy-out destination to (root, relative name): an existing
// directory receives the guest base name inside it; any other path names the target itself.
func splitHostOutTarget(raw, guestBase string) (string, string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", "", err
	}
	if hasParentTraversal(raw) {
		return cwd, raw, nil
	}
	abs, err := filepath.Abs(filepath.Clean(raw))
	if err != nil {
		return "", "", err
	}
	if info, statErr := os.Stat(abs); statErr == nil && info.IsDir() {
		return abs, guestBase, nil
	}
	return filepath.Dir(abs), filepath.Base(abs), nil
}
