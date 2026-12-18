package tui

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

var policyDecisions = [...]string{"all", "blocked", "allowed", "rate-limited"}

type policyTab struct {
	tabDisplay
	ctx        context.Context
	policy     *app.PolicyService
	config     *app.ConfigService
	sandbox    *app.SandboxService
	sandboxID  string
	allRunning bool
	generation uint64
	inFlight   bool
	loaded     bool
	snapshot   policySnapshot
	visible    []policyConnection
	decision   int
	search     string
	cursor     int
	followRow  bool
	region     viewport.Model
}

type policyConnection struct {
	app.Connection
	sandboxID string
}

type policySnapshot struct {
	generation  uint64
	effective   *app.EffectivePolicy
	sandboxes   []app.SandboxView
	connections []policyConnection
	err         error
}

type policyNarrowedMessage struct{ host string }

func newPolicyTab(ctx context.Context, policy *app.PolicyService, sandbox *app.SandboxService, config *app.ConfigService) tab {
	return &policyTab{ctx: ctx, policy: policy, sandbox: sandbox, config: config, region: viewport.New()}
}

func (*policyTab) title() string { return "Network & Policy" }

func (policyTab *policyTab) init() tea.Cmd {
	if policyTab.inFlight || !policyTab.allRunning && policyTab.sandboxID == "" {
		return nil
	}
	policyTab.inFlight = true
	id, allRunning, generation := policyTab.sandboxID, policyTab.allRunning, policyTab.generation
	return func() tea.Msg { return policyTab.loadSnapshot(id, allRunning, generation) }
}

func (policyTab *policyTab) loadSnapshot(id string, allRunning bool, generation uint64) policySnapshot {
	result := policySnapshot{generation: generation}
	if allRunning {
		sandboxes, err := policyTab.sandbox.List(policyTab.ctx)
		if err != nil {
			result.err = err
			return result
		}
		for _, sandbox := range sandboxes {
			if sandbox.Phase == domain.PhaseRunning {
				result.sandboxes = append(result.sandboxes, sandbox)
			}
		}
	} else {
		sandbox, err := policyTab.sandbox.Inspect(policyTab.ctx, id)
		if err != nil {
			result.err = err
			return result
		}
		result.sandboxes = []app.SandboxView{sandbox}
		effective, err := policyTab.policy.InspectEffective(policyTab.ctx, id)
		if err != nil {
			result.err = err
			return result
		}
		result.effective = &effective
	}
	for _, sandbox := range result.sandboxes {
		connections, err := policyTab.policy.Connections(policyTab.ctx, sandbox.ID, 0)
		if err != nil {
			result.err = err
			return result
		}
		for _, connection := range connections {
			result.connections = append(result.connections, policyConnection{Connection: connection, sandboxID: sandbox.ID})
		}
	}
	if allRunning {
		slices.SortStableFunc(result.connections, func(left, right policyConnection) int {
			return right.LastSeen.Compare(left.LastSeen)
		})
	}
	return result
}

func (policyTab *policyTab) update(message tea.Msg) (tab, tea.Cmd) {
	switch message := message.(type) {
	case sandboxSelectedMessage:
		if message.id != policyTab.sandboxID {
			policyTab.sandboxID = message.id
			if !policyTab.allRunning {
				return policyTab, policyTab.changeScope()
			}
		}
	case tickMessage:
		return policyTab, policyTab.init()
	case policySnapshot:
		policyTab.inFlight = false
		if message.generation != policyTab.generation {
			return policyTab, policyTab.init()
		}
		if message.err != nil {
			// A refresh error must not blank rows the user is reading; keep the last
			// valid snapshot until a successful refresh for the same scope replaces it.
			if !policyTab.loaded {
				policyTab.snapshot, policyTab.visible = policySnapshot{}, nil
			}
			return policyTab, func() tea.Msg { return errorMessage{message.err} }
		}
		policyTab.loaded = true
		policyTab.snapshot = message
		policyTab.filterRows(true)
	case policyNarrowedMessage:
		// A refresh started before confirmation may still contain the old rules.
		policyTab.generation++
		return policyTab, tea.Batch(policyTab.init(), func() tea.Msg {
			return successMessage("Blocked " + safeText(message.host))
		})
	case tea.WindowSizeMsg:
		policyTab.followRow = true
	case tea.KeyPressMsg:
		return policyTab, policyTab.handleKey(message)
	}
	return policyTab, nil
}

func (policyTab *policyTab) changeScope() tea.Cmd {
	policyTab.generation++
	policyTab.snapshot, policyTab.visible = policySnapshot{}, nil
	policyTab.loaded = false
	policyTab.cursor = 0
	policyTab.region.GotoTop()
	return policyTab.init()
}

func (policyTab *policyTab) handleKey(message tea.KeyPressMsg) tea.Cmd {
	switch message.String() {
	case "s":
		policyTab.allRunning = !policyTab.allRunning
		return policyTab.changeScope()
	case "o":
		policyTab.decision = (policyTab.decision + 1) % len(policyDecisions)
		policyTab.filterRows(false)
		return nil
	case "/":
		if policyTab.sandboxID != "" || policyTab.allRunning {
			return newFilterModal("Search connections", policyTab.search, func(query string) tea.Cmd {
				policyTab.search = strings.TrimSpace(query)
				policyTab.filterRows(false)
				return nil
			})
		}
	case "esc":
		if policyTab.search != "" {
			policyTab.search = ""
			policyTab.filterRows(false)
		}
	case "up", "down":
		if len(policyTab.visible) > 0 {
			direction := 1
			if message.String() == "up" {
				direction = -1
			}
			policyTab.cursor = min(len(policyTab.visible)-1, max(0, policyTab.cursor+direction))
			policyTab.followRow = true
			return nil
		}
	case "a", "b":
		if len(policyTab.visible) == 0 {
			return nil
		}
		row := policyTab.visible[policyTab.cursor]
		if message.String() == "b" {
			return policyTab.promptBlockHost(row.sandboxID, row.Host)
		}
		if row.Decision == "blocked" {
			return policyTab.proposeAllow(row)
		}
	}
	var command tea.Cmd
	policyTab.region, command = policyTab.region.Update(message)
	return command
}

func (policyTab *policyTab) filterRows(keepSelection bool) {
	var selected policyConnection
	if keepSelection && len(policyTab.visible) > 0 {
		selected = policyTab.visible[policyTab.cursor]
	}
	policyTab.visible = policyTab.visible[:0]
	policyTab.cursor = 0
	query := strings.ToLower(policyTab.search)
	for _, row := range policyTab.snapshot.connections {
		if policyTab.decision != 0 && row.Decision != policyDecisions[policyTab.decision] {
			continue
		}
		if query != "" && !strings.Contains(strings.ToLower(row.Host), query) &&
			!strings.Contains(strings.ToLower(row.Reason), query) &&
			!strings.Contains(row.Decision, query) && !strings.Contains(strconv.Itoa(row.Port), query) &&
			!(policyTab.allRunning && strings.Contains(strings.ToLower(row.sandboxID), query)) {
			continue
		}
		if row.sandboxID == selected.sandboxID && row.Host == selected.Host &&
			row.Port == selected.Port && row.Decision == selected.Decision {
			policyTab.cursor = len(policyTab.visible)
		}
		policyTab.visible = append(policyTab.visible, row)
	}
	if !keepSelection {
		policyTab.region.GotoTop()
	}
}

func (policyTab *policyTab) promptBlockHost(id, host string) tea.Cmd {
	return func() tea.Msg {
		return confirmModal{
			prompt: safeText(fmt.Sprintf("Block host %q for sandbox %s?", host, id)),
			action: "Block host",
			confirm: func() tea.Msg {
				if err := policyTab.policy.Narrow(policyTab.ctx, id, []string{host}); err != nil {
					return errorMessage{err}
				}
				return policyNarrowedMessage{host: host}
			},
		}
	}
}

func (policyTab *policyTab) proposeAllow(row policyConnection) tea.Cmd {
	prompt := "Propose allow " + safeText(net.JoinHostPort(row.Host, strconv.Itoa(row.Port)))
	if strings.ContainsRune(row.Host, '*') {
		return func() tea.Msg { return statusMessage("An allow proposal requires an exact host.") }
	}
	return func() tea.Msg {
		sandbox, err := policyTab.sandbox.Inspect(policyTab.ctx, row.sandboxID)
		if err != nil {
			return errorMessage{err}
		}
		source, err := policyTab.config.Profile(policyTab.ctx, sandbox.Profile)
		if err != nil {
			return errorMessage{err}
		}
		profiles, err := policyTab.config.Profiles(policyTab.ctx)
		if err != nil {
			return errorMessage{err}
		}
		var users []string
		for _, profile := range profiles {
			if profile.Source == "user" && profile.Problem == "" {
				users = append(users, safeText(profile.Name))
			}
		}
		targetPrompt := prompt + "\nEnter a user profile"
		if len(users) > 0 {
			targetPrompt += " (" + strings.Join(users, ", ") + ")"
		}
		if source.Source == "builtin" {
			targetPrompt += "\nCopy " + safeText(source.Name) + " first by entering a new name. A copy does not reassign the sandbox."
		}
		dialog := newPathInputModal(targetPrompt+":", func(input string) tea.Msg {
			name := strings.TrimSpace(input)
			rule := app.PolicyRule{Action: "allow", Host: row.Host, Port: row.Port}
			target, err := policyTab.config.Profile(policyTab.ctx, name)
			save := func() error { return policyTab.config.AddRule(policyTab.ctx, name, rule, target.MtimeUnixNano) }
			var problem *domain.AppError
			switch {
			case source.Source == "builtin" && errors.As(err, &problem) && problem.Code == "PROFILE_NOT_FOUND":
				save = func() error {
					return policyTab.config.CopyProfileWithRule(policyTab.ctx, source.Name, name, source.Revision, rule)
				}
			case err != nil:
				return errorMessage{err}
			case target.Source == "builtin":
				return statusMessage("Built-in profiles are read-only; choose a user profile or enter a new name.")
			}
			status := "Saved " + safeText(name) + ". Running sandbox keeps its old revision."
			if name == source.Name {
				status += " Resume with approval to apply it."
			} else {
				status += " The sandbox still uses " + safeText(source.Name) + "."
			}
			return confirmModal{
				prompt: "Review policy diff for " + safeText(name) + "\n+ [WIDENS] allow " + safeText(net.JoinHostPort(row.Host, strconv.Itoa(row.Port))),
				action: "Save revision",
				confirm: func() tea.Msg {
					return profilesChangedMessage{name: name, status: status, err: save()}
				},
			}
		})
		if source.Source == "user" {
			dialog.input.SetValue(source.Name)
			dialog.input.CursorEnd()
		}
		return dialog
	}
}

func (policyTab *policyTab) view(width, height int) string {
	if !policyTab.allRunning && policyTab.sandboxID == "" {
		return "Select a sandbox on the Sandboxes tab, or press s for all running sandboxes."
	}
	palette := policyTab.colors()
	scope := "Sandbox: " + safeText(policyTab.sandboxID)
	if policyTab.allRunning {
		scope = "All running sandboxes"
	}
	if policyTab.inFlight {
		scope += " · refreshing…"
	}
	lines := []string{scope}
	if !policyTab.allRunning && len(policyTab.snapshot.sandboxes) != 0 {
		lines = append(lines, palette.proxyBadge(policyTab.snapshot.sandboxes[0]))
	}
	var total, allowed, blocked, limited int
	for _, row := range policyTab.snapshot.connections {
		total += row.Count
		switch row.Decision {
		case "allowed":
			allowed += row.Count
		case "blocked":
			blocked += row.Count
		case "rate-limited":
			limited += row.Count
		}
	}
	lines = append(lines, fmt.Sprintf("%d total · %s · %s · %s", total,
		palette.info.Render(fmt.Sprintf("● %d allowed", allowed)),
		palette.danger.Render(fmt.Sprintf("● %d blocked", blocked)),
		palette.warning.Render(fmt.Sprintf("%d rate-limited", limited))))
	if policyTab.search != "" {
		lines = append(lines, palette.accent.Render("search: "+safeText(policyTab.search)))
	}
	for index, line := range lines {
		lines[index] = ansi.Wrap(line, width, "")
	}
	lines = strings.Split(strings.Join(lines, "\n"), "\n")

	decision := "Decision: " + policyDecisions[policyTab.decision]
	hostColumn := "Host"
	if policyTab.allRunning {
		hostColumn = "Host / sandbox"
	}
	columnWidths := [6]int{0, 5, 5, 17, 0, 10}
	if width >= 80 {
		columnWidths[3], columnWidths[5] = 22, 19
	}
	remaining := width - 7 - columnWidths[1] - columnWidths[2] - columnWidths[3] - columnWidths[5]
	columnWidths[0], columnWidths[4] = max(1, remaining/2), max(1, remaining-remaining/2)
	lines = append(lines, strings.Split(palette.accent.Render(renderPolicyRow("  ", columnWidths,
		[6]string{hostColumn, "Port", "Hits", decision, "Reason", "Last seen"})), "\n")...)
	if len(policyTab.visible) == 0 {
		switch {
		case policyTab.inFlight && len(policyTab.snapshot.sandboxes) == 0:
			lines = append(lines, "Loading connections…")
		case policyTab.search != "" || policyTab.decision != 0:
			lines = append(lines, "No matching connections.")
		default:
			lines = append(lines, "No connections to show.")
		}
	}
	var selectedStart, selectedEnd int
	for index, row := range policyTab.visible {
		host := safeText(row.Host)
		if policyTab.allRunning {
			host += "\n" + safeText(row.sandboxID)
		}
		marker := "  "
		if index == policyTab.cursor {
			selectedStart = len(lines)
			marker = palette.accent.Render(">") + " "
		}
		lines = append(lines, strings.Split(renderPolicyRow(marker, columnWidths, [6]string{
			host, strconv.Itoa(row.Port), strconv.Itoa(row.Count), row.Decision,
			safeText(row.Reason), row.LastSeen.UTC().Format("2006-01-02 15:04:05"),
		}), "\n")...)
		if index == policyTab.cursor {
			selectedEnd = len(lines)
		}
	}

	var details strings.Builder
	if policyTab.allRunning && len(policyTab.snapshot.sandboxes) > 0 {
		fmt.Fprintln(&details, palette.accent.Render("Proxy status by sandbox:"))
		for _, sandbox := range policyTab.snapshot.sandboxes {
			fmt.Fprintln(&details, safeText(sandbox.ID), palette.proxyBadge(sandbox))
		}
	}
	if effective := policyTab.snapshot.effective; effective != nil {
		fmt.Fprintf(&details, "Profile: %s\nRevision: %s\nRate limit: %d/min\n\n",
			safeText(effective.Profile), safeText(string(effective.Revision)), effective.RateLimitPerMin)
		fmt.Fprintln(&details, palette.accent.Render("Effective rules:"))
		if len(effective.Rules) == 0 {
			fmt.Fprintln(&details, "No explicit rules.")
		}
		for _, rule := range effective.Rules {
			fmt.Fprintf(&details, "%s %s", palette.ruleBadge(rule), safeText(rule.Host))
			if rule.Port == 0 {
				fmt.Fprintln(&details, " (any port)")
			} else {
				fmt.Fprintf(&details, ":%d\n", rule.Port)
			}
		}
	}
	if details.Len() > 0 {
		lines = append(lines, "")
		lines = append(lines, strings.Split(ansi.Wrap(strings.TrimSuffix(details.String(), "\n"), width, ""), "\n")...)
	}
	policyTab.region.SetWidth(width)
	policyTab.region.SetHeight(height)
	policyTab.region.SetContentLines(lines)
	if policyTab.followRow && selectedEnd > selectedStart {
		offset := policyTab.region.YOffset()
		policyTab.region.SetYOffset(min(selectedStart, max(offset, selectedEnd-height)))
	}
	policyTab.followRow = false
	return policyTab.region.View()
}

func renderPolicyRow(marker string, widths [6]int, values [6]string) string {
	cells := []string{marker}
	for index, value := range values {
		cell := lipgloss.NewStyle().Width(widths[index]).Render(ansi.Wrap(value, widths[index], ""))
		cells = append(cells, cell)
		if index < len(values)-1 {
			cells = append(cells, " ")
		}
	}
	return lipgloss.JoinHorizontal(lipgloss.Top, cells...)
}

func (policyTab *policyTab) keyHelp() []keyHelp {
	if !policyTab.allRunning && policyTab.sandboxID == "" {
		return []keyHelp{{key: "s", description: "all running sandboxes"}}
	}
	var help []keyHelp
	if len(policyTab.visible) > 0 && policyTab.cursor >= 0 && policyTab.cursor < len(policyTab.visible) {
		row := policyTab.visible[policyTab.cursor]
		help = append(help, keyHelp{key: "↑/↓", description: "select row"}, keyHelp{key: "b", description: "block host"})
		if row.Decision == "blocked" {
			help = append(help, keyHelp{key: "a", description: "propose allow"})
		}
	}
	help = append(help, keyHelp{key: "o", description: "decision filter"}, keyHelp{key: "/", description: "search"},
		keyHelp{key: "s", description: "switch scope"})
	if policyTab.search != "" {
		help = append(help, keyHelp{key: "esc", description: "clear search"})
	}
	return append(help, keyHelp{key: "j/k", description: "scroll"})
}
