package tui

import (
	"context"
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
)

type doctorTab struct {
	ctx       context.Context
	doctor    *app.DoctorService
	sandboxes *app.SandboxService
	checks    []app.DoctorCheck
	diskUsage *app.DiskUsageSummary
}

type doctorChecksMessage struct{ report app.DoctorReport }
type doctorDiskUsageMessage struct{ summary app.DiskUsageSummary }
type doctorPrunedMessage struct{ result app.PruneResult }

func newDoctorTab(ctx context.Context, doctor *app.DoctorService, sandboxes *app.SandboxService) tab {
	return &doctorTab{ctx: ctx, doctor: doctor, sandboxes: sandboxes}
}

func (*doctorTab) title() string { return "Doctor & Storage" }

func (doctorTab *doctorTab) init() tea.Cmd {
	return tea.Batch(doctorTab.loadChecks, doctorTab.loadDiskUsage)
}

func (doctorTab *doctorTab) update(message tea.Msg) (tab, tea.Cmd) {
	switch message := message.(type) {
	case doctorChecksMessage:
		doctorTab.checks = message.report.Checks
	case doctorDiskUsageMessage:
		doctorTab.diskUsage = &message.summary
	case doctorPrunedMessage:
		removed, skipped := "none", "none"
		if len(message.result.Removed) > 0 {
			removed = strings.Join(message.result.Removed, ", ")
		}
		if len(message.result.Skipped) > 0 {
			skipped = strings.Join(message.result.Skipped, ", ")
		}
		status := fmt.Sprintf("Prune: removed %s; skipped %s", removed, skipped)
		return doctorTab, tea.Sequence(func() tea.Msg { return statusMessage(status) }, doctorTab.loadDiskUsage)
	case tea.KeyPressMsg:
		switch message.String() {
		case "c":
			return doctorTab, doctorTab.loadChecks
		case "p":
			return doctorTab, doctorTab.previewPrune
		case "g":
			return doctorTab, func() tea.Msg {
				return newPathInputModal("Redacted diagnostics bundle output path", doctorTab.writeBundle)
			}
		}
	}
	return doctorTab, nil
}

func (doctorTab *doctorTab) view(int, int) string {
	lines := []string{dashboardTheme.accent.Render("Prerequisite checks")}
	if len(doctorTab.checks) == 0 {
		lines = append(lines, "No check results yet")
	}
	for _, check := range doctorTab.checks {
		line := fmt.Sprintf("%s %s: %s", checkBadge(check.Status), safeText(check.Name), safeText(check.Detail))
		if check.NextStep != "" {
			line += " — next: " + safeText(check.NextStep)
		}
		lines = append(lines, line)
	}

	lines = append(lines, "", dashboardTheme.accent.Render("Runtime disk usage (global)"))
	if usage := doctorTab.diskUsage; usage != nil {
		lines = append(lines,
			"Images: "+formatBytes(usage.ImagesBytes),
			"Containers: "+formatBytes(usage.ContainersBytes),
			"Volumes: "+formatBytes(usage.VolumesBytes),
			"Total: "+formatBytes(usage.TotalBytes),
			fmt.Sprintf("Stopped sandboxes: %d", usage.StoppedCount),
		)
		for _, warning := range usage.Warnings {
			lines = append(lines, checkBadge("WARN")+" "+safeText(warning))
		}
	} else {
		lines = append(lines, "No disk usage available")
	}
	return strings.Join(lines, "\n")
}

func (*doctorTab) keyHelp() []keyHelp {
	return []keyHelp{
		{key: "c", description: "Re-run checks"},
		{key: "p", description: "Preview prune"},
		{key: "g", description: "Write redacted diagnostics bundle"},
	}
}

func (doctorTab *doctorTab) loadChecks() tea.Msg {
	report, err := doctorTab.doctor.Check(doctorTab.ctx, app.DoctorRequest{})
	if err != nil {
		return errorMessage{err}
	}
	return doctorChecksMessage{report}
}

func (doctorTab *doctorTab) loadDiskUsage() tea.Msg {
	summary, err := doctorTab.doctor.DiskUsage(doctorTab.ctx)
	if err != nil {
		return errorMessage{err}
	}
	return doctorDiskUsageMessage{summary}
}

func (doctorTab *doctorTab) previewPrune() tea.Msg {
	preview, err := doctorTab.sandboxes.Prune(doctorTab.ctx, app.PruneRequest{DryRun: true})
	if err != nil {
		return errorMessage{err}
	}
	if len(preview.Candidates) == 0 {
		return statusMessage("No stopped sandboxes to prune")
	}

	ids := make([]string, 0, len(preview.Candidates))
	lines := []string{dashboardTheme.accent.Render("Prune preview"), "Reclaims stopped-sandbox state, including sandbox changes.",
		"Only the sandboxes listed below that are still stopped will be pruned:"}
	for _, sandbox := range preview.Candidates {
		ids = append(ids, sandbox.ID)
		if sandbox.Name == "" {
			lines = append(lines, "- "+safeText(sandbox.ID))
		} else {
			lines = append(lines, safeText(fmt.Sprintf("- %q (%s)", sandbox.Name, sandbox.ID)))
		}
	}
	return confirmModal{prompt: strings.Join(lines, "\n"), confirm: func() tea.Msg {
		result, err := doctorTab.sandboxes.Prune(doctorTab.ctx, app.PruneRequest{IDs: ids, Force: true})
		if err != nil {
			return errorMessage{err}
		}
		return doctorPrunedMessage{result}
	}}
}

func (doctorTab *doctorTab) writeBundle(path string) tea.Msg {
	bundle, err := doctorTab.doctor.SupportBundle(doctorTab.ctx, app.BundleRequest{OutputPath: path})
	if err != nil {
		return errorMessage{err}
	}
	return statusMessage("Support bundle written to " + bundle.OutputPath)
}
