package tui

import (
	"bytes"
	"errors"
	"io"
	"os"
	"strings"
	"syscall"
	"testing"

	tea "charm.land/bubbletea/v2"
)

type recordingExecCommand struct {
	ran    bool
	stdin  io.Reader
	stdout io.Writer
	stderr io.Writer
	runErr error
}

func (command *recordingExecCommand) Run() error {
	command.ran = true
	return command.runErr
}

func (command *recordingExecCommand) SetStdin(input io.Reader)   { command.stdin = input }
func (command *recordingExecCommand) SetStdout(output io.Writer) { command.stdout = output }
func (command *recordingExecCommand) SetStderr(output io.Writer) { command.stderr = output }

func TestTerminalHandoffResetsVTStateAfterRun(t *testing.T) {
	for _, runErr := range []error{nil, errors.New("child failed")} {
		inner := &recordingExecCommand{runErr: runErr}
		var output bytes.Buffer
		handoff := &terminalHandoff{inner: inner}
		handoff.SetStdin(strings.NewReader("input"))
		handoff.SetStdout(&output)
		handoff.SetStderr(io.Discard)

		err := handoff.Run()
		if !errors.Is(err, runErr) {
			t.Fatalf("Run() error = %v; want %v", err, runErr)
		}
		if !inner.ran || inner.stdin == nil || inner.stdout != &output || inner.stderr != io.Discard {
			t.Fatalf("inner command was not wired: %+v", inner)
		}
		if output.String() != terminalResetSequence {
			t.Fatalf("reset sequence = %q; want %q", output.String(), terminalResetSequence)
		}
	}
}

func TestTerminalHandoffSkipsResetWithoutOutput(t *testing.T) {
	handoff := &terminalHandoff{inner: &recordingExecCommand{}}
	if err := handoff.Run(); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
}

func TestTerminalHandoffFallsBackToStderrForReset(t *testing.T) {
	var output bytes.Buffer
	handoff := &terminalHandoff{inner: &recordingExecCommand{}}
	handoff.SetStdin(strings.NewReader("input"))
	handoff.SetStderr(&output)
	if err := handoff.Run(); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if output.String() != terminalResetSequence {
		t.Fatalf("reset sequence = %q; want %q", output.String(), terminalResetSequence)
	}
}

func TestTerminalHandoffCallbackForwardsInnerMessage(t *testing.T) {
	callback := restoredExecCallback(func(err error) tea.Msg {
		return statusMessage("finished: " + err.Error())
	})
	message, ok := callback(errors.New("exit status 3")).(terminalRestoredMessage)
	if !ok || message.inner != statusMessage("finished: exit status 3") {
		t.Fatalf("callback = %#v; want a restored message with the inner status", callback(errors.New("exit status 3")))
	}
}

func TestTerminalHandoffCallbackWithoutCallbackKeepsRestoredMessage(t *testing.T) {
	message, ok := restoredExecCallback(nil)(nil).(terminalRestoredMessage)
	if !ok || message.inner != nil {
		t.Fatalf("callback = %#v; want an empty restored message", message)
	}
}

func TestTerminalResetSequenceSanitizesDirtyVTModes(t *testing.T) {
	for _, sequence := range []string{
		"\x1b[?1049l",                                              // leave alternate screen
		"\x1b[?1000l", "\x1b[?1002l", "\x1b[?1003l", "\x1b[?1006l", // mouse tracking
		"\x1b[?2004l", // bracketed paste
		"\x1b[0m", "\x1b[?6l", "\x1b[?69l", "\x1b[r", "\x1b[?7h", "\x1b[4l", "\x1b[?25h",
	} {
		if !strings.Contains(terminalResetSequence, sequence) {
			t.Errorf("terminalResetSequence missing %q: %q", sequence, terminalResetSequence)
		}
	}
}

func TestTerminalHandoffRestoresBlockingTerminalFlags(t *testing.T) {
	ptyFile, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Skipf("open /dev/ptmx: %v", err)
	}
	t.Cleanup(func() { _ = ptyFile.Close() })
	if err := syscall.SetNonblock(int(ptyFile.Fd()), true); err != nil {
		t.Fatal(err)
	}

	regularFile, err := os.CreateTemp(t.TempDir(), "handoff-non-tty")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = regularFile.Close() })
	if err := syscall.SetNonblock(int(regularFile.Fd()), true); err != nil {
		t.Fatal(err)
	}

	handoff := &terminalHandoff{inner: &recordingExecCommand{}}
	handoff.SetStdin(ptyFile)
	handoff.SetStdout(io.Discard)
	handoff.SetStderr(regularFile)
	if err := handoff.Run(); err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	ptyFlags, _, errno := syscall.Syscall(syscall.SYS_FCNTL, ptyFile.Fd(), syscall.F_GETFL, 0)
	if errno != 0 {
		t.Fatalf("fcntl pty: %v", errno)
	}
	if ptyFlags&syscall.O_NONBLOCK != 0 {
		t.Errorf("terminal stream stayed nonblocking after handoff")
	}

	regularFlags, _, errno := syscall.Syscall(syscall.SYS_FCNTL, regularFile.Fd(), syscall.F_GETFL, 0)
	if errno != 0 {
		t.Fatalf("fcntl regular file: %v", errno)
	}
	if regularFlags&syscall.O_NONBLOCK == 0 {
		t.Errorf("non-TTY stream lost O_NONBLOCK after handoff")
	}
}
