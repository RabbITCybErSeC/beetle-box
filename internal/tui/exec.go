// Terminal handoffs run child processes on the host TTY. They must restore the
// saved termios and reset VT modes before Bubble Tea repaints the dashboard.
package tui

import (
	"io"
	"os"
	"os/exec"
	"syscall"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/term"
)

// Reset stray alternate-screen, mouse, focus and bracketed-paste modes, then
// SGR, DECOM, cursor keys, DECSLRM, DECSTBM, DECAWM, IRM and cursor visibility.
// Interactive children can leave these modes behind on exit.
const terminalResetSequence = "\x1b[?1049l\x1b[?1047l" +
	"\x1b[?1000l\x1b[?1002l\x1b[?1003l\x1b[?1004l\x1b[?1006l\x1b[?2004l" +
	"\x1b[0m\x1b[?6l\x1b[?1l\x1b[?69l\x1b[r\x1b[?7h\x1b[4l\x1b[?25h"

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
	terminalFile := firstTerminalFile(handoff.stdin, handoff.stdout, handoff.stderr)
	var saved *term.State
	if terminalFile != nil {
		saved, _ = term.GetState(terminalFile.Fd())
	}
	defer func() {
		if saved != nil && terminalFile != nil {
			_ = term.Restore(terminalFile.Fd(), saved)
		}
		// Interactive children (including container exec) can leave the shared
		// TTY description nonblocking, which makes Bubble Tea's stdout writes
		// fail partway through a frame. Restore blocking mode on TTY streams
		// before resetting, leaving redirected pipes and files alone.
		for _, stream := range []any{handoff.stdin, handoff.stdout, handoff.stderr} {
			if file, ok := stream.(*os.File); ok && term.IsTerminal(file.Fd()) {
				_ = syscall.SetNonblock(int(file.Fd()), false)
			}
		}
		// A handoff may only have one output stream wired to the TTY.
		output := handoff.stdout
		if output == nil {
			output = handoff.stderr
		}
		if output != nil {
			_, _ = io.WriteString(output, terminalResetSequence)
		}
	}()
	return handoff.inner.Run()
}

// firstTerminalFile uses the first stream that is a terminal because the child
// may inherit only one of the three.
func firstTerminalFile(stdin io.Reader, stdout, stderr io.Writer) *os.File {
	for _, stream := range []any{stdin, stdout, stderr} {
		if file, ok := stream.(*os.File); ok && term.IsTerminal(file.Fd()) {
			return file
		}
	}
	return nil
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
