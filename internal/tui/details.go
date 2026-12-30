package tui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

const (
	initialLogLines = 500
	maximumLogLines = 5000
	maximumLogBytes = 16 * 1024
	logBatchSize    = 64
)

type logsModal struct {
	ctx        context.Context
	readLogs   func(context.Context, app.LogsRequest) error
	sandbox    app.SandboxView
	region     viewport.Model
	history    logHistory
	stream     *logStream
	timestamps bool
	atEnd      bool
	dirty      bool
	filter     string
	input      *textinput.Model
}

type logHistory struct {
	lines []string
	next  int
	limit int
}

type logStream struct {
	ctx     context.Context
	cancel  context.CancelFunc
	batches chan logBatch
}

type logBatch struct {
	stream *logStream
	lines  []string
	err    error
	done   bool
}

type lineWriter struct {
	partial   []byte
	truncated bool
	publish   func([]string) error
}

func (sandboxes *sandboxesTab) inspectSandbox(id string) tea.Cmd {
	return func() tea.Msg {
		sandbox, err := sandboxes.service.Inspect(sandboxes.ctx, id)
		return sandboxInspectedMessage{sandbox: sandbox, err: err}
	}
}

func openInspectView(sandbox app.SandboxView, palette theme) *scrollModal {
	lines := []string{"ID: " + safeText(sandbox.ID)}
	if sandbox.Name != "" {
		lines = append(lines, "NAME: "+safeText(sandbox.Name))
	}
	lines = append(lines, "PROFILE: "+safeText(sandbox.Profile), "PHASE: "+palette.phaseBadge(sandbox.Phase))
	lines = append(lines, agentMetadataLines(sandbox, true)...)
	if sandbox.Drift {
		lines = append(lines, palette.driftBadge()+" Profile revision changed.")
	}
	for _, warning := range sandbox.Warnings {
		lines = append(lines, "WARNING: "+safeText(warning))
	}
	lines = append(lines, "IMAGE: "+safeText(sandbox.Image))
	created := "unknown"
	if !sandbox.CreatedAt.IsZero() {
		created = sandbox.CreatedAt.UTC().Format(time.RFC3339)
	}
	lines = append(lines,
		"CPUS: "+formatCPUs(sandbox.CPUs),
		"MEMORY: "+formatMemoryMB(sandbox.MemoryMB),
		"SOURCE REPO: "+displayField(sandbox.SourceRepo),
		"REVISION: "+displayField(string(sandbox.Revision)),
		"CREDENTIALS: "+displayCredentials(sandbox.Credentials),
		"CREATED: "+created,
	)
	if sandbox.SnapshotCommit != "" {
		lines = append(lines, "COMMIT: "+safeText(sandbox.SnapshotCommit))
	}
	if sandbox.WorkspacePath != "" {
		lines = append(lines, "WORKSPACE: "+safeText(sandbox.WorkspacePath))
	}
	region := viewport.New()
	region.SoftWrap = true
	region.SetContent(strings.Join(lines, "\n"))
	return &scrollModal{title: "Inspect: " + safeText(sandboxTitle(sandbox)), region: region, fullScreen: true}
}

func formatCPUs(cpus int) string {
	if cpus <= 0 {
		return "unknown"
	}
	return fmt.Sprintf("%d", cpus)
}

func formatMemoryMB(memoryMB int) string {
	if memoryMB <= 0 {
		return "unknown"
	}
	return fmt.Sprintf("%d MB", memoryMB)
}

func displayField(value string) string {
	if value == "" {
		return "unknown"
	}
	return safeText(value)
}

func displayCredentials(names []string) string {
	if len(names) == 0 {
		return "none"
	}
	values := make([]string, 0, len(names))
	for _, name := range names {
		values = append(values, safeText(name))
	}
	return strings.Join(values, ", ")
}

func inspectFailure(err error) (error, bool) {
	var appError *domain.AppError
	if !errors.As(err, &appError) || appError.Code != "SANDBOX_NOT_FOUND" {
		return err, false
	}
	if appError.NextStep != "" {
		return err, true
	}
	withAdvice := *appError
	withAdvice.NextStep = "select an existing sandbox from the refreshed list"
	return &withAdvice, true
}

func openSandboxLogs(ctx context.Context, sandbox app.SandboxView, readLogs func(context.Context, app.LogsRequest) error) tea.Cmd {
	return func() tea.Msg {
		region := viewport.New()
		region.SoftWrap = true
		dialog := &logsModal{
			ctx: ctx, sandbox: sandbox, readLogs: readLogs, region: region,
			history: logHistory{limit: maximumLogLines}, atEnd: true, dirty: true,
		}
		tail := logHistory{limit: initialLogLines}
		writer := lineWriter{publish: func(lines []string) error {
			for _, line := range lines {
				tail.append(line)
			}
			return nil
		}}
		loadContext, cancel := context.WithTimeout(ctx, statsTimeout)
		defer cancel()
		if err := readLogs(loadContext, app.LogsRequest{
			SandboxID: sandbox.ID, Tail: initialLogLines, Out: &writer,
		}); err != nil {
			return errorMessage{logFailure(err)}
		}
		_ = writer.flush()
		for index := range tail.lines {
			dialog.append(tail.line(index))
		}
		return dialog
	}
}

func (dialog *logsModal) update(message tea.Msg) (modal, tea.Cmd) {
	switch message := message.(type) {
	case logBatch:
		if dialog.stream == nil || dialog.stream != message.stream {
			return dialog, nil
		}
		for _, line := range message.lines {
			dialog.append(line)
		}
		if !message.done {
			return dialog, dialog.stream.receive()
		}
		dialog.stopFollow()
		if message.err != nil {
			return dialog, func() tea.Msg { return errorMessage{logFailure(message.err)} }
		}
		return dialog, nil
	case tea.KeyPressMsg:
		switch message.String() {
		case "esc", "ctrl+d", "ctrl+c":
			if message.String() == "esc" && dialog.input != nil {
				dialog.input = nil
				return dialog, nil
			}
			if message.String() == "esc" && dialog.filter != "" {
				dialog.filter = ""
				dialog.dirty, dialog.atEnd = true, true
				return dialog, nil
			}
			dialog.stopFollow()
			return nil, nil
		case "enter":
			if dialog.input != nil {
				dialog.filter = dialog.input.Value()
				dialog.input = nil
				dialog.dirty, dialog.atEnd = true, true
				return dialog, nil
			}
		}
		if dialog.input == nil {
			switch message.String() {
			case "/":
				input := newPromptInput()
				input.Prompt = "Filter: "
				input.SetValue(dialog.filter)
				dialog.input = &input
				return dialog, nil
			case "f":
				if dialog.stream != nil {
					dialog.stopFollow()
					return dialog, nil
				}
				dialog.atEnd = true
				return dialog, dialog.follow()
			case "t":
				dialog.timestamps = !dialog.timestamps
				dialog.dirty = true
				return dialog, nil
			case "g":
				dialog.atEnd = false
				dialog.region.GotoTop()
				return dialog, nil
			case "G":
				dialog.atEnd = true
				return dialog, nil
			}
		}
	}
	if dialog.input != nil {
		var command tea.Cmd
		*dialog.input, command = dialog.input.Update(message)
		return dialog, command
	}
	switch message.(type) {
	case tea.KeyPressMsg, tea.MouseWheelMsg:
		dialog.region, _ = dialog.region.Update(message)
		dialog.atEnd = dialog.region.AtBottom()
	}
	return dialog, nil
}

func (dialog *logsModal) view() string {
	follow := "off"
	if dialog.stream != nil {
		follow = "on"
	}
	return "Logs: " + safeText(sandboxTitle(dialog.sandbox)) + " · follow " + follow
}

func (dialog *logsModal) fullView(width, height int) string {
	width = max(1, width)
	controls := "f follow  t timestamps  / filter  g/G jump  pgup/pgdn scroll  esc close"
	if dialog.input != nil {
		input := *dialog.input
		fitPromptInput(&input, width)
		controls = safeInputView(input)
	} else if dialog.filter != "" {
		controls = "Filter: " + safeText(dialog.filter) + " · / edit filter"
	}
	title := dialog.headerTitle(width)
	controls = lipgloss.Wrap(controls, width, "")
	// Count the two separators between title, controls and log body so the
	// wrapped header cannot push log lines past the window.
	headerHeight := lipgloss.Height(title) + lipgloss.Height(controls) + 2
	dialog.region.SetWidth(width)
	dialog.region.SetHeight(max(0, height-headerHeight))
	if dialog.dirty {
		lines := make([]string, 0, len(dialog.history.lines))
		query := strings.ToLower(dialog.filter)
		for index := range dialog.history.lines {
			line := dialog.history.line(index)
			text := splitLogTimestamp(line)
			if strings.Contains(strings.ToLower(text), query) {
				if dialog.timestamps {
					text = line
				}
				lines = append(lines, safeText(text))
			}
		}
		if len(lines) == 0 {
			if dialog.filter == "" {
				lines = append(lines, "No log lines yet.")
			} else {
				lines = append(lines, "No matching log lines.")
			}
		}
		dialog.region.SetContentLines(lines)
		dialog.dirty = false
	}
	if dialog.atEnd {
		dialog.region.GotoBottom()
	}
	view := title + "\n" + controls
	if body := dialog.region.View(); body != "" {
		view += "\n" + body
	}
	return view
}

func (dialog *logsModal) headerTitle(width int) string {
	follow := "off"
	if dialog.stream != nil {
		follow = "on"
	}
	suffix := " · follow " + follow
	prefix := "Logs: "
	room := width - lipgloss.Width(prefix) - lipgloss.Width(suffix)
	if room < 1 {
		return ansi.Truncate(prefix+safeText(sandboxTitle(dialog.sandbox))+suffix, width, "…")
	}
	return prefix + ansi.Truncate(safeText(sandboxTitle(dialog.sandbox)), room, "…") + suffix
}

func (dialog *logsModal) append(line string) {
	dialog.history.append(line)
	dialog.dirty = true
}

func (dialog *logsModal) follow() tea.Cmd {
	ctx, cancel := context.WithCancel(dialog.ctx)
	stream := &logStream{ctx: ctx, cancel: cancel, batches: make(chan logBatch, 8)}
	dialog.stream = stream
	sandboxID, readLogs := dialog.sandbox.ID, dialog.readLogs
	produce := func() tea.Msg {
		writer := lineWriter{publish: func(lines []string) error {
			return stream.send(logBatch{stream: stream, lines: lines})
		}}
		err := readLogs(ctx, app.LogsRequest{
			SandboxID: sandboxID, Follow: true, SkipHistory: true, Tail: 0, Out: &writer,
		})
		if err == nil {
			err = writer.flush()
		}
		_ = stream.send(logBatch{stream: stream, err: err, done: true})
		return nil
	}
	return tea.Batch(produce, stream.receive())
}

func (dialog *logsModal) stopFollow() {
	if dialog.stream != nil {
		dialog.stream.cancel()
		dialog.stream = nil
	}
}

func (stream *logStream) send(batch logBatch) error {
	select {
	case stream.batches <- batch:
		return nil
	case <-stream.ctx.Done():
		return stream.ctx.Err()
	}
}

func (stream *logStream) receive() tea.Cmd {
	return func() tea.Msg {
		select {
		case batch := <-stream.batches:
			return batch
		case <-stream.ctx.Done():
			return nil
		}
	}
}

func (history *logHistory) append(line string) {
	if len(history.lines) < history.limit {
		history.lines = append(history.lines, line)
		return
	}
	history.lines[history.next] = line
	history.next = (history.next + 1) % history.limit
}

func (history *logHistory) line(index int) string {
	return history.lines[(history.next+index)%len(history.lines)]
}

func splitLogTimestamp(line string) string {
	prefix, text, found := strings.Cut(line, " ")
	if found {
		if _, err := time.Parse(time.RFC3339Nano, prefix); err == nil {
			return text
		}
	}
	return line
}

func (writer *lineWriter) Write(data []byte) (int, error) {
	size := len(data)
	var lines []string
	for len(data) != 0 {
		part, rest, complete := bytes.Cut(data, []byte{'\n'})
		room := maximumLogBytes - len(writer.partial)
		writer.partial = append(writer.partial, part[:min(room, len(part))]...)
		writer.truncated = writer.truncated || len(part) > room
		if !complete {
			break
		}
		lines = append(lines, writer.takeLine())
		data = rest
		if len(lines) == logBatchSize {
			if err := writer.publish(lines); err != nil {
				return size - len(data), err
			}
			lines = nil
		}
	}
	if len(lines) == 0 {
		return size, nil
	}
	return size, writer.publish(lines)
}

func (writer *lineWriter) flush() error {
	if len(writer.partial) == 0 {
		return nil
	}
	return writer.publish([]string{writer.takeLine()})
}

func (writer *lineWriter) takeLine() string {
	line := string(writer.partial)
	if writer.truncated {
		line += " … [line truncated]"
	}
	writer.partial, writer.truncated = writer.partial[:0], false
	return line
}

func logFailure(err error) error {
	var appError *domain.AppError
	if errors.As(err, &appError) && appError.NextStep == "" {
		withAdvice := *appError
		withAdvice.NextStep = "check the sandbox and container runtime with beetle doctor"
		return &withAdvice
	}
	if appError == nil {
		return fmt.Errorf("read sandbox logs: %w", err)
	}
	return err
}
