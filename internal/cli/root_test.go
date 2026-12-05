package cli

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/RabbITCybErSeC/beetle-box/internal/app/apptest"
)

func TestRootStartsTUIOnlyOnInteractiveTerminal(t *testing.T) {
	tests := []struct {
		name        string
		args        []string
		redirectIn  bool
		redirectOut bool
		noHook      bool
		wantTUI     bool
		wantOutput  string
	}{
		{name: "bare terminal", wantTUI: true},
		{name: "no hook", noHook: true, wantOutput: "Usage:"},
		{name: "redirected stdin", redirectIn: true, wantOutput: "Usage:"},
		{name: "redirected stdout", redirectOut: true, wantOutput: "Usage:"},
		{name: "no input", args: []string{"--no-input"}, wantOutput: "Usage:"},
		{name: "json", args: []string{"--json"}, wantOutput: "Usage:"},
		{name: "format", args: []string{"--format=table"}, wantOutput: "Usage:"},
		{name: "invalid root format still shows help", args: []string{"--format=bad"}, wantOutput: "Usage:"},
		{name: "quiet", args: []string{"--quiet"}, wantOutput: "Usage:"},
		{name: "explicit help", args: []string{"--help"}, wantOutput: "Usage:"},
		{name: "list subcommand", args: []string{"list"}, wantOutput: "ID  NAME  PROFILE  PHASE  IMAGE"},
		{name: "doctor json subcommand", args: []string{"doctor", "--json"}, wantOutput: `"checks"`},
	}
	services := apptest.NewHarness(t).Services
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	detectTerminal := isTerminal
	t.Cleanup(func() { isTerminal = detectTerminal })
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			output, err := os.CreateTemp(t.TempDir(), "output")
			if err != nil {
				t.Fatal(err)
			}
			defer output.Close()
			isTerminal = func(descriptor uintptr) bool {
				switch descriptor {
				case os.Stdin.Fd():
					return true
				case output.Fd():
					return !test.redirectOut
				default:
					return detectTerminal(descriptor)
				}
			}
			called := false
			hook := func(ctx context.Context) error {
				called = true
				return ctx.Err()
			}
			if test.noHook {
				hook = nil
			}
			input := os.Stdin
			if test.redirectIn {
				input = null
			}
			opts := Options{Services: services, In: input, Out: output, ErrOut: io.Discard, RunTUI: hook}
			if code := ExecuteContext(t.Context(), opts, test.args); code != 0 {
				t.Fatalf("exit = %d, want 0", code)
			}
			data, err := os.ReadFile(output.Name())
			if err != nil {
				t.Fatal(err)
			}
			if called != test.wantTUI || !strings.Contains(string(data), test.wantOutput) || (called && len(data) != 0) {
				t.Fatalf("called TUI = %v, output = %q; want TUI %v and output %q", called, data, test.wantTUI, test.wantOutput)
			}
		})
	}
}

func TestRootReturnsTUIHookErrorAndPassesContext(t *testing.T) {
	detectTerminal := isTerminal
	t.Cleanup(func() { isTerminal = detectTerminal })
	isTerminal = func(uintptr) bool { return true }
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	want := errors.New("tui failed")
	root := NewRootCmd(Options{RunTUI: func(got context.Context) error {
		if got != ctx {
			t.Errorf("hook did not receive the command context")
		}
		return want
	}})
	root.SetArgs([]string{})
	if err := root.ExecuteContext(ctx); !errors.Is(err, want) {
		t.Fatalf("root error = %v; want %v", err, want)
	}
}
