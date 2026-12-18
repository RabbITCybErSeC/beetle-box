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
	ctx       context.Context
	doctor    *app.DoctorService
	sandboxes *app.SandboxService
	checks    []app.DoctorCheck
	diskUsage *app.DiskUsageSummary
	region    viewport.Model
}

type doctorChecksMessage struct{ report app.DoctorReport }
type doctorDiskUsageMessage struct{ summary app.DiskUsageSummary }
type doctorPrunedMessage struct{ result app.PruneResult }

func newDoctorTab(ctx context.Context, doctor *app.DoctorService, sandboxes *app.SandboxService) tab {
	region := viewport.New()
	region.SoftWrap = true
	return &doctorTab{ctx: ctx, doctor: doctor, sandboxes: sandboxes, region: region}
}

func (*doctorTab) title() string { return "Doctor & Storage" }

func (diagnostics *doctorTab) init() tea.Cmd {
	return tea.Batch(diagnostics.loadChecks, diagnostics.loadDiskUsage)
}

func (diagnostics *doctorTab) update(message tea.Msg) (tab, tea.Cmd) {
	switch message := message.(type) {
	case doctorChecksMessage:
		diagnostics.checks = message.report.Checks
	case doctorDiskUsageMessage:
		diagnostics.diskUsage = &message.summary
	case doctorPrunedMessage:
		removed, skipped := "none", "none"
		if len(message.result.Removed) > 0 {
			removed = strings.Join(message.result.Removed, ", ")
		}
		if len(message.result.Skipped) > 0 {
			skipped = strings.Join(message.result.Skipped, ", ")
		}
		status := fmt.Sprintf("Prune: removed %s; skipped %s", removed, skipped)
		return diagnostics, tea.Sequence(func() tea.Msg { return successMessage(status) }, diagnostics.loadDiskUsage)
	case tea.KeyPressMsg:
		switch message.String() {
		case "c":
			return diagnostics, diagnostics.loadChecks
		case "p":
			return diagnostics, diagnostics.previewPrune
		case "g":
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
	lines := []string{palette.accent.Render("Prerequisite checks")}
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

	lines = append(lines, "", palette.accent.Render("Runtime disk usage (global)"))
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

func (*doctorTab) keyHelp() []keyHelp {
	return []keyHelp{
		{key: "c", description: "re-run checks"},
		{key: "p", description: "prune"},
		{key: "g", description: "diagnostics bundle"},
		{key: "j/k", description: "scroll checks"},
	}
}

func (diagnostics *doctorTab) loadChecks() tea.Msg {
	report, err := diagnostics.doctor.Check(diagnostics.ctx, app.DoctorRequest{})
	if err != nil {
		return errorMessage{err}
	}
	return doctorChecksMessage{report}
}

func (diagnostics *doctorTab) loadDiskUsage() tea.Msg {
	summary, err := diagnostics.doctor.DiskUsage(diagnostics.ctx)
	if err != nil {
		return errorMessage{err}
	}
	return doctorDiskUsageMessage{summary}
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
	return confirmModal{prompt: prompt, items: items, action: "Prune", destructive: true, confirm: func() tea.Msg {
		result, err := diagnostics.sandboxes.Prune(diagnostics.ctx, app.PruneRequest{IDs: ids, Force: true})
		if err != nil {
			return errorMessage{err}
		}
		return doctorPrunedMessage{result}
	}}
}

func (diagnostics *doctorTab) writeBundle(path string) tea.Msg {
	bundle, err := diagnostics.doctor.SupportBundle(diagnostics.ctx, app.BundleRequest{OutputPath: path})
	if err != nil {
		return errorMessage{err}
	}
	return successMessage("Support bundle written to " + bundle.OutputPath)
}
