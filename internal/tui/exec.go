// Terminal handoffs run child processes on the host TTY. They must restore the
// saved termios and reset VT modes before Bubble Tea repaints the dashboard.
package tui

import (
	"io"
	"os"
	"os/exec"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/term"
)

// Resets SGR, DECOM, DECSLRM, DECSTBM, re-enables DECAWM, clears IRM and shows
// the cursor. Some interactive children leave these modes behind on exit.
const terminalResetSequence = "\x1b[0m\x1b[?6l\x1b[?69l\x1b[r\x1b[?7h\x1b[4l\x1b[?25h"

type terminalHandoff struct {
	inner  tea.ExecCommand
	stdin  io.Reader
	stdout io.Writer
	stderr io.Writer
}

// execCmdRunner adapts *exec.Cmd to tea.ExecCommand for the shared handoff.
type execCmdRunner struct {
	command *exec.Cmd
}

type terminalRestoredMessage struct {
	inner tea.Msg
}

func (handoff *terminalHandoff) Run() error {
	var terminalFile *os.File
	var saved *term.State
	if file, ok := handoff.stdin.(*os.File); ok && term.IsTerminal(file.Fd()) {
		terminalFile = file
		saved, _ = term.GetState(file.Fd())
	}
	defer func() {
		if saved != nil && terminalFile != nil {
			_ = term.Restore(terminalFile.Fd(), saved)
		}
		if handoff.stdout != nil {
			_, _ = io.WriteString(handoff.stdout, terminalResetSequence)
		}
	}()
	return handoff.inner.Run()
}

func (handoff *terminalHandoff) SetStdin(input io.Reader) {
	handoff.stdin = input
	handoff.inner.SetStdin(input)
}

func (handoff *terminalHandoff) SetStdout(output io.Writer) {
	handoff.stdout = output
	handoff.inner.SetStdout(output)
}

func (handoff *terminalHandoff) SetStderr(output io.Writer) {
	handoff.stderr = output
	handoff.inner.SetStderr(output)
}

func execWithTerminalHandoff(command tea.ExecCommand, callback tea.ExecCallback) tea.Cmd {
	return tea.Exec(&terminalHandoff{inner: command}, restoredExecCallback(callback))
}

func execProcessWithTerminalHandoff(command *exec.Cmd, callback tea.ExecCallback) tea.Cmd {
	return execWithTerminalHandoff(&execCmdRunner{command: command}, callback)
}

func restoredExecCallback(callback tea.ExecCallback) tea.ExecCallback {
	return func(err error) tea.Msg {
		if callback == nil {
			return terminalRestoredMessage{}
		}
		return terminalRestoredMessage{inner: callback(err)}
	}
}

func (runner *execCmdRunner) Run() error {
	return runner.command.Run()
}

func (runner *execCmdRunner) SetStdin(input io.Reader) {
	if runner.command.Stdin == nil {
		runner.command.Stdin = input
	}
}

func (runner *execCmdRunner) SetStdout(output io.Writer) {
	if runner.command.Stdout == nil {
		runner.command.Stdout = output
	}
}

func (runner *execCmdRunner) SetStderr(output io.Writer) {
	if runner.command.Stderr == nil {
		runner.command.Stderr = output
	}
}
