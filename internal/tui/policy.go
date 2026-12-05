package tui

import (
	"context"
	"fmt"
	"strings"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
)

const policyActivityLimit = 10

type policyTab struct {
	tabDisplay
	ctx       context.Context
	policy    *app.PolicyService
	sandbox   *app.SandboxService
	sandboxID string
	request   uint64
	pending   int
	effective *app.EffectivePolicy
	activity  []app.ActivityEvent
	filter    string
	region    viewport.Model
}

type effectivePolicyMessage struct {
	request   uint64
	effective app.EffectivePolicy
	err       error
}

type policyActivityMessage struct {
	request uint64
	events  []app.ActivityEvent
	err     error
}

type policyNarrowedMessage struct{ sandboxID string }

func newPolicyTab(ctx context.Context, policy *app.PolicyService, sandbox *app.SandboxService) tab {
	return &policyTab{ctx: ctx, policy: policy, sandbox: sandbox, region: viewport.New()}
}

func (*policyTab) title() string { return "Network & Policy" }

func (network *policyTab) init() tea.Cmd {
	if network.sandboxID == "" || network.pending != 0 {
		return nil
	}
	network.request++
	network.pending = 2
	id, request := network.sandboxID, network.request
	return tea.Batch(
		func() tea.Msg {
			effective, err := network.policy.InspectEffective(network.ctx, id)
			return effectivePolicyMessage{request: request, effective: effective, err: err}
		},
		func() tea.Msg {
			events, err := network.sandbox.Activity(network.ctx, id, policyActivityLimit)
			return policyActivityMessage{request: request, events: events, err: err}
		},
	)
}

func (network *policyTab) update(message tea.Msg) (tab, tea.Cmd) {
	switch message := message.(type) {
	case sandboxSelectedMessage:
		if message.id != network.sandboxID {
			network.request++
			network.pending = 0
			network.sandboxID = message.id
			network.effective = nil
			network.activity = nil
			network.region.GotoTop()
			return network, network.init()
		}
	case tickMessage:
		return network, network.init()
	case effectivePolicyMessage:
		if network.sandboxID != "" && message.request == network.request {
			network.pending--
			if message.err != nil {
				return network, func() tea.Msg { return errorMessage{message.err} }
			}
			network.effective = &message.effective
		}
	case policyActivityMessage:
		if network.sandboxID != "" && message.request == network.request {
			network.pending--
			if message.err != nil {
				return network, func() tea.Msg { return errorMessage{message.err} }
			}
			network.activity = message.events
		}
	case tea.KeyPressMsg:
		switch message.String() {
		case "b":
			if network.sandboxID != "" {
				return network, network.promptBlockHost(network.sandboxID)
			}
		case "/":
			if network.sandboxID != "" {
				return network, newFilterModal("Filter activity by kind or message", network.filter,
					func(query string) tea.Cmd {
						network.filter = query
						return nil
					})
			}
		case "esc":
			network.filter = ""
		}
		var command tea.Cmd
		network.region, command = network.region.Update(message)
		return network, command
	case policyNarrowedMessage:
		if message.sandboxID == network.sandboxID {
			return network, network.init()
		}
	}
	return network, nil
}

func (network *policyTab) promptBlockHost(id string) tea.Cmd {
	return func() tea.Msg {
		return newPathInputModal("Host to block (e.g. example.com):", func(input string) tea.Msg {
			host := strings.TrimSpace(input)
			return confirmModal{
				prompt: safeText(fmt.Sprintf("Block host %q for sandbox %s?", host, id)),
				action: "Block host",
				confirm: func() tea.Msg {
					if err := network.policy.Narrow(network.ctx, id, []string{host}); err != nil {
						return errorMessage{err}
					}
					return policyNarrowedMessage{sandboxID: id}
				},
			}
		})
	}
}

func (network *policyTab) view(width, height int) string {
	if network.sandboxID == "" {
		return "Select a sandbox on the Sandboxes tab."
	}

	palette := network.colors()
	panelWidth := width - palette.panel.GetHorizontalFrameSize()
	renderPanel := func(content string) string {
		content = strings.TrimSuffix(content, "\n")
		if panelWidth < 1 {
			return content
		}
		return palette.panel.Width(width).Render(lipgloss.Wrap(content, panelWidth, ""))
	}

	var body strings.Builder
	fmt.Fprintf(&body, "Sandbox: %s\n", safeText(network.sandboxID))
	if network.filter != "" {
		fmt.Fprintln(&body, palette.accent.Render("filter: "+safeText(network.filter)))
	}
	header := strings.TrimSuffix(body.String(), "\n")
	if width > 0 {
		header = lipgloss.Wrap(header, width, "")
	}
	body.Reset()
	if effective := network.effective; effective != nil {
		fmt.Fprintf(&body, "Profile: %s\nRevision: %s\nRate limit: %d/min\n",
			safeText(effective.Profile), safeText(string(effective.Revision)), effective.RateLimitPerMin)
		switch status := effective.ProxyStatus; {
		case status == nil:
			body.WriteString("Proxy: status unavailable\n")
		case status.Running:
			fmt.Fprintf(&body, "Proxy: running (PID %d)\n", status.PID)
		default:
			body.WriteString("Proxy: stopped\n")
		}
		fmt.Fprintln(&body, "\n"+palette.accent.Render("Effective rules:"))
		if len(effective.Rules) == 0 {
			body.WriteString("No explicit rules.\n")
		}
		for _, rule := range effective.Rules {
			fmt.Fprintf(&body, "%s %s", palette.ruleBadge(rule), safeText(rule.Host))
			if rule.Port == 0 {
				body.WriteString(" (any port)\n")
			} else {
				fmt.Fprintf(&body, ":%d\n", rule.Port)
			}
		}
	} else {
		body.WriteString("Effective policy not loaded.\n")
	}
	policy := renderPanel(body.String())

	body.Reset()
	fmt.Fprintln(&body, palette.accent.Render("Recent activity (UTC):"))
	events := network.activity
	if query := strings.ToLower(network.filter); query != "" {
		events = nil
		for _, event := range network.activity {
			if strings.Contains(strings.ToLower(event.Kind), query) ||
				strings.Contains(strings.ToLower(event.Message), query) {
				events = append(events, event)
			}
		}
	}
	if len(events) == 0 {
		if network.filter != "" {
			body.WriteString("No matching activity.")
		} else {
			body.WriteString("No activity to show.")
		}
	}
	for _, event := range events {
		fmt.Fprintf(&body, "%s %s %s: %s\n", event.Timestamp.UTC().Format("15:04:05"),
			palette.eventBadge(event.Level), safeText(event.Kind), safeText(event.Message))
	}
	network.region.SetWidth(width)
	network.region.SetHeight(height)
	network.region.SetContent(strings.Join([]string{header, policy, renderPanel(body.String())}, "\n"))
	return network.region.View()
}

func (*policyTab) keyHelp() []keyHelp {
	return []keyHelp{
		{key: "b", description: "block host"},
		{key: "/", description: "filter activity"},
		{key: "esc", description: "clear filter"},
		{key: "j/k", description: "scroll policy"},
	}
}
