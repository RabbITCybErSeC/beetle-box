package tui

import (
	"context"
	"fmt"
	"strings"
	"unicode"

	tea "charm.land/bubbletea/v2"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
)

const policyActivityLimit = 10

type policyTab struct {
	ctx       context.Context
	policy    *app.PolicyService
	sandbox   *app.SandboxService
	sandboxID string
	request   uint64
	effective *app.EffectivePolicy
	activity  []app.ActivityEvent
}

type effectivePolicyMessage struct {
	request   uint64
	effective app.EffectivePolicy
}

type policyActivityMessage struct {
	request uint64
	events  []app.ActivityEvent
}

type policyNarrowedMessage struct{ sandboxID string }

func newPolicyTab(ctx context.Context, policy *app.PolicyService, sandbox *app.SandboxService) tab {
	return &policyTab{ctx: ctx, policy: policy, sandbox: sandbox}
}

func (*policyTab) title() string { return "Network & Policy" }

func (network *policyTab) init() tea.Cmd {
	if network.sandboxID == "" {
		return nil
	}
	network.request++
	id, request := network.sandboxID, network.request
	return tea.Batch(
		func() tea.Msg {
			effective, err := network.policy.InspectEffective(network.ctx, id)
			if err != nil {
				return errorMessage{err}
			}
			return effectivePolicyMessage{request: request, effective: effective}
		},
		func() tea.Msg {
			events, err := network.sandbox.Activity(network.ctx, id, policyActivityLimit)
			if err != nil {
				return errorMessage{err}
			}
			return policyActivityMessage{request: request, events: events}
		},
	)
}

func (network *policyTab) update(message tea.Msg) (tab, tea.Cmd) {
	switch message := message.(type) {
	case sandboxSelectedMessage:
		if message.id != network.sandboxID {
			network.sandboxID = message.id
			network.effective = nil
			network.activity = nil
			return network, network.init()
		}
	case tickMessage:
		return network, network.init()
	case effectivePolicyMessage:
		if network.sandboxID != "" && message.request == network.request {
			network.effective = &message.effective
		}
	case policyActivityMessage:
		if network.sandboxID != "" && message.request == network.request {
			network.activity = message.events
		}
	case tea.KeyPressMsg:
		if message.String() == "b" && network.sandboxID != "" {
			return network, network.promptBlockHost(network.sandboxID)
		}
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
				prompt: fmt.Sprintf("Block host %q for sandbox %s?", host, id),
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

func (network *policyTab) view(_ int, height int) string {
	if network.sandboxID == "" {
		return "Select a sandbox on the Sandboxes tab."
	}

	var body strings.Builder
	fmt.Fprintf(&body, "Sandbox: %s\n", network.sandboxID)
	if effective := network.effective; effective != nil {
		fmt.Fprintf(&body, "Profile: %s\nRevision: %s\nRate limit: %d/min\n",
			effective.Profile, effective.Revision, effective.RateLimitPerMin)
		switch status := effective.ProxyStatus; {
		case status == nil:
			body.WriteString("Proxy: status unavailable\n")
		case status.Running:
			fmt.Fprintf(&body, "Proxy: running (PID %d)\n", status.PID)
		default:
			body.WriteString("Proxy: stopped\n")
		}
		body.WriteString("\nEffective rules:\n")
		if len(effective.Rules) == 0 {
			body.WriteString("No explicit rules.\n")
		}
		for _, rule := range effective.Rules {
			fmt.Fprintf(&body, "%s %s", ruleBadge(rule), rule.Host)
			if rule.Port == 0 {
				body.WriteString(" (any port)\n")
			} else {
				fmt.Fprintf(&body, ":%d\n", rule.Port)
			}
		}
	} else {
		body.WriteString("Effective policy not loaded.\n")
	}

	body.WriteString("\nRecent activity (UTC):\n")
	if len(network.activity) == 0 {
		body.WriteString("No activity to show.")
		return body.String()
	}
	events := network.activity
	if height > 0 {
		visible := max(1, height-strings.Count(body.String(), "\n"))
		events = events[max(0, len(events)-visible):]
	}
	for _, event := range events {
		fmt.Fprintf(&body, "%s %s %s: %s\n", event.Timestamp.UTC().Format("15:04:05"),
			eventBadge(event.Level), policyEventText(event.Kind), policyEventText(event.Message))
	}
	return strings.TrimSuffix(body.String(), "\n")
}

func (*policyTab) keyHelp() []keyHelp {
	return []keyHelp{{key: "b", description: "Block a host (narrow policy)"}}
}

func policyEventText(text string) string {
	// Keep event text on one line and prevent it from sending terminal control sequences.
	return strings.Map(func(character rune) rune {
		if unicode.IsControl(character) {
			return ' '
		}
		return character
	}, text)
}
