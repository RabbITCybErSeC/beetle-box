package cli

import (
	"fmt"
	"io"
	"strconv"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/spf13/cobra"
)

func newProfileCmd(opts Options, flags *globalFlags) *cobra.Command {
	group := &cobra.Command{Use: "profile", Short: "Inspect and edit user egress profiles"}
	makeCommand := func(use, description string, count int, run func(*cobra.Command, *app.ConfigService, []string) error) *cobra.Command {
		return &cobra.Command{
			Use: use, Short: description, Args: cobra.ExactArgs(count),
			RunE: func(command *cobra.Command, args []string) error {
				services, err := requireServices(opts)
				if err != nil {
					return err
				}
				return run(command, services.Config, args)
			},
		}
	}
	render := func(command *cobra.Command, data any, table func(io.Writer) error) error {
		format, err := resolveFormat(flags.json, flags.format)
		if err != nil {
			return err
		}
		return renderOutput(command.OutOrStdout(), format, flags.quiet, data, table)
	}
	group.AddCommand(
		makeCommand("ls", "List profiles, revisions and sandbox counts", 0, func(command *cobra.Command, service *app.ConfigService, _ []string) error {
			profiles, err := service.Profiles(command.Context())
			if err != nil {
				return err
			}
			return render(command, profiles, func(writer io.Writer) error {
				table := newTabWriter(writer)
				fmt.Fprintln(table, "NAME\tSOURCE\tRULES\tIN USE\tREVISION\tSTATUS")
				for _, profile := range profiles {
					status := "valid"
					if profile.Problem != "" {
						status = "PROFILE_INVALID"
					}
					fmt.Fprintf(table, "%s\t%s\t%d\t%d\t%s\t%s\n", profile.Name, profile.Source, profile.RuleCount, profile.InUse, profile.Revision, status)
				}
				return table.Flush()
			})
		}),
		makeCommand("show NAME", "Show a profile and its numbered rules", 1, func(command *cobra.Command, service *app.ConfigService, args []string) error {
			profile, err := service.Profile(command.Context(), args[0])
			if err != nil {
				return err
			}
			return render(command, profile, func(writer io.Writer) error {
				table := newTabWriter(writer)
				fmt.Fprintf(table, "%s (%s) %s — %d requests/minute (0: unlimited)\n", profile.Name, profile.Source, profile.Revision, profile.RateLimitPerMin)
				fmt.Fprintln(table, "#\tACTION\tHOST\tPORT\tCOMMENT")
				for index, rule := range profile.Rules {
					action := string(rule.Action)
					if rule.Disabled {
						action += " [disabled]"
					}
					fmt.Fprintf(table, "%d\t%s\t%s\t%d\t%q\n", index+1, action, rule.Host, rule.Port, rule.Comment)
				}
				return table.Flush()
			})
		}),
		makeCommand("copy FROM TO", "Copy a profile to a new editable file", 2, func(command *cobra.Command, service *app.ConfigService, args []string) error {
			return service.CopyProfile(command.Context(), args[0], args[1])
		}),
		makeCommand("validate NAME", "Validate a saved profile", 1, func(command *cobra.Command, service *app.ConfigService, args []string) error {
			if err := service.ValidateProfile(command.Context(), args[0]); err != nil {
				return err
			}
			return render(command, map[string]any{"name": args[0], "valid": true}, func(writer io.Writer) error {
				_, err := fmt.Fprintf(writer, "%s: valid\n", args[0])
				return err
			})
		}),
	)
	rules := &cobra.Command{Use: "rule", Short: "Edit rules in a user profile"}
	var port int
	var comment string
	add := makeCommand("add NAME ACTION HOST", "Add an allow or block rule", 3, func(command *cobra.Command, service *app.ConfigService, args []string) error {
		profile, err := service.Profile(command.Context(), args[0])
		if err != nil {
			return err
		}
		rule := app.PolicyRule{Action: app.PolicyAction(args[1]), Host: args[2], Port: port, Comment: comment}
		return service.AddRule(command.Context(), args[0], rule, profile.MtimeUnixNano)
	})
	add.Flags().IntVar(&port, "port", 0, "Destination port (0 blocks all ports; allow requires an explicit port)")
	add.Flags().StringVar(&comment, "comment", "", "Explain why this rule is needed")
	rules.AddCommand(add,
		makeCommand("rm NAME INDEX", "Remove a rule by its one-based number in profile show", 2,
			func(command *cobra.Command, service *app.ConfigService, args []string) error {
				index, err := strconv.Atoi(args[1])
				if err != nil || index < 1 {
					return usageError("rule index must be a positive number")
				}
				profile, err := service.Profile(command.Context(), args[0])
				if err != nil {
					return err
				}
				return service.RemoveRule(command.Context(), args[0], index-1, profile.MtimeUnixNano)
			}),
		makeCommand("toggle NAME INDEX", "Enable or temporarily disable a rule by its one-based number in profile show", 2,
			func(command *cobra.Command, service *app.ConfigService, args []string) error {
				index, err := strconv.Atoi(args[1])
				if err != nil || index < 1 {
					return usageError("rule index must be a positive number")
				}
				profile, err := service.Profile(command.Context(), args[0])
				if err != nil {
					return err
				}
				_, err = service.ToggleRule(command.Context(), args[0], index-1, profile.MtimeUnixNano)
				return err
			}),
	)
	group.AddCommand(rules)
	return group
}

func renderProfileDrift(writer io.Writer, drift app.Drift) {
	summary := "narrows only"
	if drift.Widens {
		summary = "[WIDENS]"
	} else if !drift.Diff.Changed {
		summary = "no egress rule changes"
	}
	fmt.Fprintf(writer, "Profile revision: %s → %s (%s)\n", drift.FromHash, drift.ToHash, summary)
	if drift.PreviousUnknown {
		fmt.Fprintln(writer, "Previous rules unknown")
		return
	}
	if drift.FromRate != drift.ToRate {
		fmt.Fprintf(writer, "  Rate limit: %d → %d requests/minute (0: unlimited)\n", drift.FromRate, drift.ToRate)
	}
	for _, rule := range drift.Diff.Added {
		label := ""
		if rule.Action == "allow" {
			label = " [WIDENS]"
		}
		fmt.Fprintf(writer, "  + %s %s:%d%s\n", rule.Action, rule.Host, rule.Port, label)
	}
	for _, rule := range drift.Diff.Removed {
		label := ""
		if rule.Action == "block" {
			label = " [WIDENS]"
		}
		fmt.Fprintf(writer, "  - %s %s:%d%s\n", rule.Action, rule.Host, rule.Port, label)
	}
	for _, rule := range drift.Diff.Modified {
		fmt.Fprintf(writer, "  ~ %s %s:%d\n", rule.Action, rule.Host, rule.Port)
	}
}
