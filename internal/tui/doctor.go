package tui

import (
	"context"
	"fmt"
	"strings"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
)

type doctorTab struct {
	tabDisplay
	ctx           context.Context
	doctor        *app.DoctorService
	sandboxes     *app.SandboxService
	checks        []app.DoctorCheck
	diskUsage     *app.DiskUsageSummary
	checksLoading bool
	checksStale   bool
	diskLoading   bool
	diskStale     bool
	bundlePending bool
	pruning       bool
	region        viewport.Model
}

type doctorChecksMessage struct {
	report app.DoctorReport
	err    error
}
type doctorDiskUsageMessage struct {
	summary app.DiskUsageSummary
	err     error
}
type doctorPrunedMessage struct {
	result app.PruneResult
	err    error
}
type doctorBundleRequest struct{ path string }
type doctorBundleResult struct {
	path string
	err  error
}

func newDoctorTab(ctx context.Context, doctor *app.DoctorService, sandboxes *app.SandboxService) tab {
	region := viewport.New()
	region.SoftWrap = true
	return &doctorTab{ctx: ctx, doctor: doctor, sandboxes: sandboxes, region: region}
}

func (*doctorTab) title() string { return "Doctor & Storage" }

func (diagnostics *doctorTab) init() tea.Cmd {
	return tea.Batch(diagnostics.refreshChecks(), diagnostics.refreshDiskUsage())
}

func (diagnostics *doctorTab) update(message tea.Msg) (tab, tea.Cmd) {
	switch message := message.(type) {
	case doctorChecksMessage:
		diagnostics.checksLoading = false
		if message.err != nil {
			diagnostics.checksStale = len(diagnostics.checks) > 0
			return diagnostics, func() tea.Msg { return errorMessage{message.err} }
		}
		diagnostics.checksStale = false
		diagnostics.checks = message.report.Checks
	case doctorDiskUsageMessage:
		diagnostics.diskLoading = false
		if message.err != nil {
			diagnostics.diskStale = diagnostics.diskUsage != nil
			return diagnostics, func() tea.Msg { return errorMessage{message.err} }
		}
		diagnostics.diskStale = false
		diagnostics.diskUsage = &message.summary
	case doctorPrunedMessage:
		diagnostics.pruning = false
		if message.err != nil {
			return diagnostics, func() tea.Msg { return errorMessage{message.err} }
		}
		removed, skipped := "none", "none"
		if len(message.result.Removed) > 0 {
			removed = strings.Join(message.result.Removed, ", ")
		}
		if len(message.result.Skipped) > 0 {
			skipped = strings.Join(message.result.Skipped, ", ")
		}
		status := fmt.Sprintf("Prune: removed %s; skipped %s", removed, skipped)
		return diagnostics, tea.Sequence(func() tea.Msg { return successMessage(status) }, diagnostics.refreshDiskUsage())
	case doctorBundleRequest:
		if diagnostics.bundlePending {
			return diagnostics, nil
		}
		diagnostics.bundlePending = true
		ctx, doctor, path := diagnostics.ctx, diagnostics.doctor, message.path
		return diagnostics, func() tea.Msg {
			bundle, err := doctor.SupportBundle(ctx, app.BundleRequest{OutputPath: path})
			return doctorBundleResult{path: bundle.OutputPath, err: err}
		}
	case doctorBundleResult:
		diagnostics.bundlePending = false
		if message.err != nil {
			return diagnostics, func() tea.Msg { return errorMessage{message.err} }
		}
		return diagnostics, func() tea.Msg { return successMessage("Support bundle written to " + message.path) }
	case tea.KeyPressMsg:
		switch message.String() {
		case "c":
			if diagnostics.checksLoading {
				return diagnostics, nil
			}
			return diagnostics, diagnostics.refreshChecks()
		case "p":
			if diagnostics.pruning {
				return diagnostics, func() tea.Msg {
					return statusMessage("Prune is still running — wait for it to finish.")
				}
			}
			return diagnostics, diagnostics.previewPrune
		case "g":
			if diagnostics.bundlePending {
				return diagnostics, func() tea.Msg {
					return statusMessage("Diagnostics bundle is still being written — wait for it to finish.")
				}
			}
			return diagnostics, func() tea.Msg {
				return newPathInputModal("Redacted diagnostics bundle output path", diagnostics.writeBundle)
			}
		}
		var command tea.Cmd
		diagnostics.region, command = diagnostics.region.Update(message)
		return diagnostics, command
	}
	return diagnostics, nil
}

func (diagnostics *doctorTab) view(width, height int) string {
	palette := diagnostics.colors()
	checksHeading := "Prerequisite checks"
	switch {
	case diagnostics.checksLoading && len(diagnostics.checks) == 0:
		checksHeading += " — checking…"
	case diagnostics.checksLoading:
		checksHeading += " — refreshing…"
	case diagnostics.checksStale:
		checksHeading += " — stale (last refresh failed)"
	}
	lines := []string{palette.accent.Render(checksHeading)}
	if diagnostics.bundlePending {
		lines = append(lines, "Writing diagnostics bundle…")
	}
	if diagnostics.pruning {
		lines = append(lines, "Pruning stopped sandboxes…")
	}
	if len(diagnostics.checks) == 0 {
		lines = append(lines, "No check results yet")
	}
	for _, check := range diagnostics.checks {
		line := fmt.Sprintf("%s %s: %s", palette.checkBadge(check.Status), safeText(check.Name), safeText(check.Detail))
		if check.NextStep != "" {
			line += " — next: " + safeText(check.NextStep)
		}
		lines = append(lines, line)
	}

	diskHeading := "Runtime disk usage (global)"
	switch {
	case diagnostics.diskLoading && diagnostics.diskUsage == nil:
		diskHeading += " — loading…"
	case diagnostics.diskLoading:
		diskHeading += " — refreshing…"
	case diagnostics.diskStale:
		diskHeading += " — stale (last refresh failed)"
	}
	lines = append(lines, "", palette.accent.Render(diskHeading))
	if usage := diagnostics.diskUsage; usage != nil {
		lines = append(lines,
			"Images: "+formatBytes(usage.ImagesBytes),
			"Containers: "+formatBytes(usage.ContainersBytes),
			"Volumes: "+formatBytes(usage.VolumesBytes),
			"Total: "+formatBytes(usage.TotalBytes),
			fmt.Sprintf("Stopped sandboxes: %d", usage.StoppedCount),
		)
		for _, warning := range usage.Warnings {
			lines = append(lines, palette.checkBadge("WARN")+" "+safeText(warning))
		}
	} else {
		lines = append(lines, "No disk usage available")
	}
	diagnostics.region.SetWidth(width)
	diagnostics.region.SetHeight(height)
	diagnostics.region.SetContentLines(lines)
	return diagnostics.region.View()
}

func (diagnostics *doctorTab) keyHelp() []keyHelp {
	checks := keyHelp{key: "c", description: "re-run checks"}
	if diagnostics.checksLoading {
		checks = keyHelp{key: "…", description: "checking prerequisites"}
	}
	prune := keyHelp{key: "p", description: "prune"}
	if diagnostics.pruning {
		prune = keyHelp{key: "…", description: "pruning stopped sandboxes"}
	}
	bundle := keyHelp{key: "g", description: "diagnostics bundle"}
	if diagnostics.bundlePending {
		bundle = keyHelp{key: "…", description: "writing diagnostics bundle"}
	}
	return []keyHelp{checks, prune, bundle, {key: "j/k", description: "scroll checks"}}
}

func (diagnostics *doctorTab) refreshChecks() tea.Cmd {
	if diagnostics.checksLoading {
		return nil
	}
	diagnostics.checksLoading = true
	ctx, doctor := diagnostics.ctx, diagnostics.doctor
	return func() tea.Msg {
		report, err := doctor.Check(ctx, app.DoctorRequest{})
		return doctorChecksMessage{report: report, err: err}
	}
}

func (diagnostics *doctorTab) refreshDiskUsage() tea.Cmd {
	if diagnostics.diskLoading {
		return nil
	}
	diagnostics.diskLoading = true
	ctx, doctor := diagnostics.ctx, diagnostics.doctor
	return func() tea.Msg {
		summary, err := doctor.DiskUsage(ctx)
		return doctorDiskUsageMessage{summary: summary, err: err}
	}
}

func (diagnostics *doctorTab) previewPrune() tea.Msg {
	preview, err := diagnostics.sandboxes.Prune(diagnostics.ctx, app.PruneRequest{DryRun: true})
	if err != nil {
		return errorMessage{err}
	}
	if len(preview.Candidates) == 0 {
		return statusMessage("No stopped sandboxes to prune")
	}

	ids := make([]string, 0, len(preview.Candidates))
	items := make([]string, 0, len(preview.Candidates))
	for _, sandbox := range preview.Candidates {
		ids = append(ids, sandbox.ID)
		if sandbox.Name == "" {
			items = append(items, "- "+safeText(sandbox.ID))
		} else {
			items = append(items, safeText(fmt.Sprintf("- %q (%s)", sandbox.Name, sandbox.ID)))
		}
	}
	prompt := strings.Join([]string{
		fmt.Sprintf("Prune %d stopped sandbox(es)?", len(preview.Candidates)),
		"Reclaims stopped-sandbox state, including sandbox changes.",
		"Only the sandboxes listed below that are still stopped will be pruned:",
	}, "\n")
	return confirmModal{prompt: prompt, items: items, action: "Prune", destructive: true,
		onConfirm: func() { diagnostics.pruning = true },
		confirm: func() tea.Msg {
			result, err := diagnostics.sandboxes.Prune(diagnostics.ctx, app.PruneRequest{IDs: ids, Force: true})
			return doctorPrunedMessage{result: result, err: err}
		},
	}
}

func (diagnostics *doctorTab) writeBundle(path string) tea.Msg {
	return doctorBundleRequest{path: path}
}
