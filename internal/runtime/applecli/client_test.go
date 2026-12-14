package applecli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/runtime"
)

type recordedCall struct {
	spec  CmdSpec
	stdin string
}

type fakeRunner struct {
	lookPathFn func(file string) (string, error)
	runFn      func(ctx context.Context, spec CmdSpec) (CmdResult, error)
	calls      []recordedCall
}

func (runner *fakeRunner) LookPath(file string) (string, error) {
	if runner.lookPathFn != nil {
		return runner.lookPathFn(file)
	}
	return "/usr/local/bin/" + file, nil
}

func (runner *fakeRunner) Run(ctx context.Context, spec CmdSpec) (CmdResult, error) {
	var stdinText string
	if spec.Stdin != nil {
		data, _ := io.ReadAll(spec.Stdin)
		stdinText = string(data)
	}
	runner.calls = append(runner.calls, recordedCall{spec: spec, stdin: stdinText})
	if runner.runFn != nil {
		return runner.runFn(ctx, spec)
	}
	return CmdResult{}, nil
}

func TestDoctorChecksPrerequisites(t *testing.T) {
	testCases := []struct {
		name         string
		goos         string
		goarch       string
		lookPathFn   func(string) (string, error)
		runFn        func(context.Context, CmdSpec) (CmdResult, error)
		wantOK       bool
		wantCode     string
		wantExitCode int
		wantVersion  string
		wantCalls    int
	}{
		{
			name:         "unsupported OS fails closed without invoking runner",
			goos:         "linux",
			goarch:       "arm64",
			wantOK:       false,
			wantCode:     "RUNTIME_UNSUPPORTED",
			wantExitCode: domain.ExitPrerequisiteError,
			wantCalls:    0,
		},
		{
			name:         "unsupported arch fails closed without invoking runner",
			goos:         "darwin",
			goarch:       "amd64",
			wantOK:       false,
			wantCode:     "RUNTIME_UNSUPPORTED",
			wantExitCode: domain.ExitPrerequisiteError,
			wantCalls:    0,
		},
		{
			name:   "missing container binary reports not installed",
			goos:   "darwin",
			goarch: "arm64",
			lookPathFn: func(string) (string, error) {
				return "", errors.New("executable file not found in $PATH")
			},
			wantOK:       false,
			wantCode:     "RUNTIME_NOT_INSTALLED",
			wantExitCode: domain.ExitPrerequisiteError,
			wantCalls:    0,
		},
		{
			name:   "stopped apiserver status reports not running",
			goos:   "darwin",
			goarch: "arm64",
			runFn: func(_ context.Context, spec CmdSpec) (CmdResult, error) {
				if slices.Equal(spec.Args, []string{"--version"}) {
					return CmdResult{Stdout: []byte("container CLI version 0.12.3 (commit f989901)\n")}, nil
				}
				if slices.Equal(spec.Args, []string{"system", "status", "--format", "json"}) {
					return CmdResult{Stdout: []byte(`{"status":"stopped","apiServerVersion":"0.12.3"}`)}, nil
				}
				return CmdResult{}, errors.New("unexpected command")
			},
			wantOK:       false,
			wantCode:     "RUNTIME_NOT_RUNNING",
			wantExitCode: domain.ExitPrerequisiteError,
			wantVersion:  "0.12.3",
			wantCalls:    2,
		},
		{
			name:   "system status command error reports not running",
			goos:   "darwin",
			goarch: "arm64",
			runFn: func(_ context.Context, spec CmdSpec) (CmdResult, error) {
				if slices.Equal(spec.Args, []string{"--version"}) {
					return CmdResult{Stdout: []byte("container CLI version 0.12.3\n")}, nil
				}
				return CmdResult{
					ExitCode: 1,
					Stderr:   []byte("Error: apiserver is not running"),
				}, nil
			},
			wantOK:       false,
			wantCode:     "RUNTIME_NOT_RUNNING",
			wantExitCode: domain.ExitPrerequisiteError,
			wantVersion:  "0.12.3",
			wantCalls:    2,
		},
		{
			name:   "healthy apple container runtime reports ready",
			goos:   "darwin",
			goarch: "arm64",
			runFn: func(_ context.Context, spec CmdSpec) (CmdResult, error) {
				if slices.Equal(spec.Args, []string{"--version"}) {
					return CmdResult{Stdout: []byte("container CLI version 0.12.3 (commit f989901)\n")}, nil
				}
				if slices.Equal(spec.Args, []string{"system", "status", "--format", "json"}) {
					return CmdResult{Stdout: []byte(`{"status":"running","apiServerVersion":"0.12.3","appRoot":"/Users/test/Library/Application Support/com.apple.container"}`)}, nil
				}
				return CmdResult{}, errors.New("unexpected command")
			},
			wantOK:      true,
			wantVersion: "0.12.3",
			wantCalls:   2,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			runner := &fakeRunner{
				lookPathFn: testCase.lookPathFn,
				runFn:      testCase.runFn,
			}
			client := NewClient(Options{
				GOOS:   testCase.goos,
				GOARCH: testCase.goarch,
				Runner: runner,
			})

			var _ runtime.Runtime = client

			report, err := client.Doctor(context.Background())
			if report.OK != testCase.wantOK {
				t.Fatalf("Doctor OK = %v, want %v (err=%v)", report.OK, testCase.wantOK, err)
			}
			if report.Version != testCase.wantVersion {
				t.Fatalf("Doctor Version = %q, want %q", report.Version, testCase.wantVersion)
			}
			if len(runner.calls) != testCase.wantCalls {
				t.Fatalf("runner calls = %d, want %d", len(runner.calls), testCase.wantCalls)
			}

			if testCase.wantOK {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if report.RuntimeName != "apple-container" {
					t.Fatalf("RuntimeName = %q, want %q", report.RuntimeName, "apple-container")
				}
				return
			}

			var appErr *domain.AppError
			if !errors.As(err, &appErr) {
				t.Fatalf("expected *domain.AppError, got %T (%v)", err, err)
			}
			if appErr.Code != testCase.wantCode {
				t.Fatalf("AppError.Code = %q, want %q", appErr.Code, testCase.wantCode)
			}
			if appErr.ExitCode != testCase.wantExitCode {
				t.Fatalf("AppError.ExitCode = %d, want %d", appErr.ExitCode, testCase.wantExitCode)
			}
			if appErr.NextStep == "" {
				t.Fatalf("expected non-empty NextStep")
			}
		})
	}
}

func TestCreateEnforcesNetworkAndMountInvariants(t *testing.T) {
	t.Run("rejects non-none network mode before invoking runner", func(t *testing.T) {
		runner := &fakeRunner{}
		client := NewClient(Options{GOOS: "darwin", GOARCH: "arm64", Runner: runner})

		_, err := client.Create(context.Background(), runtime.ContainerSpec{
			ID:      "sbx-1",
			Image:   "alpine:3.24",
			Network: runtime.NetworkEnabled,
		})
		if len(runner.calls) != 0 {
			t.Fatalf("expected 0 runner calls, got %d", len(runner.calls))
		}
		var appErr *domain.AppError
		if !errors.As(err, &appErr) || appErr.Code != "POLICY_VIOLATION" || appErr.ExitCode != domain.ExitPolicyDenied {
			t.Fatalf("expected POLICY_VIOLATION / ExitPolicyDenied, got %v", err)
		}
	})

	t.Run("offline create passes --network none and omits proxy sockets", func(t *testing.T) {
		runner := &fakeRunner{}
		client := NewClient(Options{GOOS: "darwin", GOARCH: "arm64", Runner: runner})

		info, err := client.Create(context.Background(), runtime.ContainerSpec{
			ID:             "sbx-1",
			Image:          "alpine:3.24",
			Network:        runtime.NetworkNone,
			GuestBinaryDir: "/tmp/guest-bin",
			WorkDir:        "/workspace",
			CPUs:           2,
			MemoryMB:       1024,
			Env:            map[string]string{"Z_KEY": "2", "A_KEY": "1"},
			Labels:         map[string]string{"beetle.b": "y", "beetle.a": "x"},
			Command:        []string{"sleep", "infinity"},
		})
		if err != nil {
			t.Fatalf("Create error: %v", err)
		}
		if info.ID != "sbx-1" || info.Image != "alpine:3.24" {
			t.Fatalf("unexpected ContainerInfo: %+v", info)
		}
		if len(runner.calls) != 1 {
			t.Fatalf("expected 1 runner call, got %d", len(runner.calls))
		}
		wantArgs := []string{
			"create",
			"--network", "none",
			"--name", "sbx-1",
			"--cpus", "2",
			"--memory", "1024M",
			"-w", "/workspace",
			"-e", "A_KEY=1",
			"-e", "Z_KEY=2",
			"-l", "beetle.a=x",
			"-l", "beetle.b=y",
			"-v", "/tmp/guest-bin:/run/beetle/bin:ro",
			"--",
			"alpine:3.24",
			"sleep", "infinity",
		}
		if !slices.Equal(runner.calls[0].spec.Args, wantArgs) {
			t.Fatalf("Create args = %#v\nwant         %#v", runner.calls[0].spec.Args, wantArgs)
		}
	})

	t.Run("networked E1/K1 create mounts host sockets via -v", func(t *testing.T) {
		runner := &fakeRunner{}
		client := NewClient(Options{GOOS: "darwin", GOARCH: "arm64", Runner: runner})

		_, err := client.Create(context.Background(), runtime.ContainerSpec{
			ID:            "sbx-2",
			Image:         "alpine:3.24",
			ProxySocket:   "/tmp/s/proxy.sock",
			GatewaySocket: "/tmp/s/gateway.sock",
		})
		if err != nil {
			t.Fatalf("Create error: %v", err)
		}
		args := runner.calls[0].spec.Args
		if !containsPair(args, "-v", "/tmp/s/proxy.sock:/run/beetle/proxy.sock") {
			t.Fatalf("missing proxy socket mount in %v", args)
		}
		if !containsPair(args, "-v", "/tmp/s/gateway.sock:/run/beetle/gateway.sock") {
			t.Fatalf("missing gateway socket mount in %v", args)
		}
		if slices.Contains(args, "--publish-socket") {
			t.Fatalf("must not use --publish-socket: %v", args)
		}
	})

	invalidSpecs := []struct {
		name string
		spec runtime.ContainerSpec
	}{
		{
			name: "empty ID",
			spec: runtime.ContainerSpec{ID: "", Image: "alpine:3.24"},
		},
		{
			name: "ID with colon",
			spec: runtime.ContainerSpec{ID: "sbx:1", Image: "alpine:3.24"},
		},
		{
			name: "ID with leading dash",
			spec: runtime.ContainerSpec{ID: "-sbx", Image: "alpine:3.24"},
		},
		{
			name: "empty image",
			spec: runtime.ContainerSpec{ID: "sbx-1", Image: ""},
		},
		{
			name: "relative proxy socket path",
			spec: runtime.ContainerSpec{ID: "sbx-1", Image: "alpine:3.24", ProxySocket: "rel/proxy.sock"},
		},
		{
			name: "proxy socket with colon",
			spec: runtime.ContainerSpec{ID: "sbx-1", Image: "alpine:3.24", ProxySocket: "/tmp/a:b/proxy.sock"},
		},
		{
			name: "gateway socket with NUL",
			spec: runtime.ContainerSpec{ID: "sbx-1", Image: "alpine:3.24", GatewaySocket: "/tmp/gw\x00.sock"},
		},
		{
			name: "guest binary dir with control char",
			spec: runtime.ContainerSpec{ID: "sbx-1", Image: "alpine:3.24", GuestBinaryDir: "/tmp/bin\n"},
		},
	}

	for _, testCase := range invalidSpecs {
		t.Run("rejects_"+testCase.name, func(t *testing.T) {
			runner := &fakeRunner{}
			client := NewClient(Options{GOOS: "darwin", GOARCH: "arm64", Runner: runner})
			_, err := client.Create(context.Background(), testCase.spec)
			if len(runner.calls) != 0 {
				t.Fatalf("expected 0 runner calls, got %d", len(runner.calls))
			}
			if domain.ExitCodeOf(err) != domain.ExitUsage {
				t.Fatalf("expected ExitUsage (%d), got %d (%v)", domain.ExitUsage, domain.ExitCodeOf(err), err)
			}
		})
	}
}

func TestLifecycleStartStopRemove(t *testing.T) {
	runner := &fakeRunner{}
	client := NewClient(Options{GOOS: "darwin", GOARCH: "arm64", Runner: runner})
	ctx := context.Background()

	if err := client.Start(ctx, "sbx-1"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := client.Stop(ctx, "sbx-1", 5_000_000_000); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := client.Remove(ctx, "sbx-1", true); err != nil {
		t.Fatalf("Remove force: %v", err)
	}
	if err := client.Remove(ctx, "sbx-1", false); err != nil {
		t.Fatalf("Remove non-force: %v", err)
	}

	want := [][]string{
		{"start", "sbx-1"},
		{"stop", "--time", "5", "sbx-1"},
		{"delete", "-f", "sbx-1"},
		{"delete", "sbx-1"},
	}
	if len(runner.calls) != len(want) {
		t.Fatalf("calls = %d, want %d", len(runner.calls), len(want))
	}
	for index, wantArgs := range want {
		if !slices.Equal(runner.calls[index].spec.Args, wantArgs) {
			t.Fatalf("call[%d] args = %v, want %v", index, runner.calls[index].spec.Args, wantArgs)
		}
	}
}

func TestRemoveMapsRunningRefusalOnlyForNonForcedDelete(t *testing.T) {
	const refusal = `Error: internalError: "failed to delete container" (cause: "invalidState: "container sbx-1 is running and can not be deleted"")`
	tests := []struct {
		name     string
		force    bool
		stderr   string
		wantCode string
	}{
		{name: "running", stderr: refusal, wantCode: "CONTAINER_RUNNING"},
		{name: "forced", force: true, stderr: refusal, wantCode: "RUNTIME_COMMAND_FAILED"},
		{name: "stopping", stderr: strings.Replace(refusal, "is running", "is stopping", 1), wantCode: "RUNTIME_COMMAND_FAILED"},
		{name: "unrelated", stderr: `Error: internalError: "failed to delete container"`, wantCode: "RUNTIME_COMMAND_FAILED"},
		{name: "missing", stderr: `Error: notFound: "container with ID sbx-1 not found"`, wantCode: "CONTAINER_NOT_FOUND"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			runner := &fakeRunner{
				runFn: func(context.Context, CmdSpec) (CmdResult, error) {
					return CmdResult{ExitCode: 1, Stderr: []byte(test.stderr)}, nil
				},
			}
			client := NewClient(Options{Runner: runner})
			err := client.Remove(t.Context(), "sbx-1", test.force)
			var appError *domain.AppError
			if !errors.As(err, &appError) || appError.Code != test.wantCode {
				t.Fatalf("Remove error = %v, want %s", err, test.wantCode)
			}
		})
	}
}

func containsPair(args []string, flag, value string) bool {
	for index := 0; index+1 < len(args); index++ {
		if args[index] == flag && args[index+1] == value {
			return true
		}
	}
	return false
}

func TestExecDistinguishesGuestExitFromRuntimeFailure(t *testing.T) {
	t.Run("passes through guest exit codes 0, 42, and 127 with nil error", func(t *testing.T) {
		for _, wantCode := range []int{0, 42, 127} {
			runner := &fakeRunner{
				runFn: func(_ context.Context, spec CmdSpec) (CmdResult, error) {
					if spec.Stdout != nil {
						_, _ = io.WriteString(spec.Stdout, "guest-out")
					}
					if wantCode == 127 && spec.Stderr != nil {
						_, _ = io.WriteString(spec.Stderr, "sh: 1: missingcmd: not found\n")
					}
					return CmdResult{
						ExitCode: wantCode,
						Stderr:   []byte("sh: 1: missingcmd: not found\n"),
					}, nil
				},
			}
			client := NewClient(Options{GOOS: "darwin", GOARCH: "arm64", Runner: runner})
			var stdout, stderr bytes.Buffer
			code, err := client.Exec(context.Background(), "sbx-1", runtime.ExecRequest{
				Command: []string{"sh", "-c", "exit"},
				Env:     map[string]string{"B": "2", "A": "1"},
				WorkDir: "/workspace",
				Stdin:   strings.NewReader("in"),
				Stdout:  &stdout,
				Stderr:  &stderr,
				TTY:     true,
			})
			if err != nil {
				t.Fatalf("code=%d: unexpected error: %v", wantCode, err)
			}
			if code != wantCode {
				t.Fatalf("Exec code = %d, want %d", code, wantCode)
			}
			if stdout.String() != "guest-out" {
				t.Fatalf("stdout = %q, want %q", stdout.String(), "guest-out")
			}
			wantArgs := []string{"exec", "-i", "-t", "-w", "/workspace", "-e", "A=1", "-e", "B=2", "--", "sbx-1", "sh", "-c", "exit"}
			if !slices.Equal(runner.calls[0].spec.Args, wantArgs) {
				t.Fatalf("Exec args = %v, want %v", runner.calls[0].spec.Args, wantArgs)
			}
		}
	})

	t.Run("returns ExitRuntimeExecError when container is not running or not found", func(t *testing.T) {
		for _, stderrMsg := range []string{
			"Error: container \"sbx-1\" is not running\n",
			"Error: notFound: container \"sbx-1\" not found\n",
			"Error: Unknown option '--bogus'\n",
			"Error: no such container: sbx-1\n",
			"Error: failed to exec in container: process exited\n",
			"cannot exec: container is not running\n",
		} {
			runner := &fakeRunner{
				runFn: func(_ context.Context, _ CmdSpec) (CmdResult, error) {
					return CmdResult{ExitCode: 1, Stderr: []byte(stderrMsg)}, nil
				},
			}
			client := NewClient(Options{GOOS: "darwin", GOARCH: "arm64", Runner: runner})
			code, err := client.Exec(context.Background(), "sbx-1", runtime.ExecRequest{
				Command: []string{"echo", "hi"},
			})
			if err == nil {
				t.Fatalf("expected error for %q", stderrMsg)
			}
			if code != domain.ExitRuntimeExecError {
				t.Fatalf("code = %d, want %d", code, domain.ExitRuntimeExecError)
			}
			if domain.ExitCodeOf(err) != domain.ExitRuntimeExecError {
				t.Fatalf("ExitCodeOf(err) = %d, want %d", domain.ExitCodeOf(err), domain.ExitRuntimeExecError)
			}
		}
	})

	t.Run("keeps guest exit codes when stderr is not captured", func(t *testing.T) {
		runner := &fakeRunner{
			runFn: func(_ context.Context, _ CmdSpec) (CmdResult, error) {
				return CmdResult{ExitCode: 127, Stderr: []byte("sh: 1: missingcmd: not found\n")}, nil
			},
		}
		client := NewClient(Options{GOOS: "darwin", GOARCH: "arm64", Runner: runner})
		code, err := client.Exec(context.Background(), "sbx-1", runtime.ExecRequest{
			Command: []string{"missingcmd"},
		})
		if err != nil || code != 127 {
			t.Fatalf("Exec = (%d, %v), want (127, nil)", code, err)
		}
	})

	t.Run("returns ExitRuntimeExecError on runner error or cancelled context", func(t *testing.T) {
		runner := &fakeRunner{
			runFn: func(_ context.Context, _ CmdSpec) (CmdResult, error) {
				return CmdResult{}, context.Canceled
			},
		}
		client := NewClient(Options{GOOS: "darwin", GOARCH: "arm64", Runner: runner})
		code, err := client.Exec(context.Background(), "sbx-1", runtime.ExecRequest{
			Command: []string{"echo", "hi"},
		})
		if code != domain.ExitRuntimeExecError || domain.ExitCodeOf(err) != domain.ExitRuntimeExecError {
			t.Fatalf("got (%d, %v), want ExitRuntimeExecError", code, err)
		}
	})
}

func TestExecTTYInspectFallbackDetectsRuntimeFailure(t *testing.T) {
	const stopStatus = `[{"status":"stopped","configuration":{"id":"sbx-1"}}]`
	tests := []struct {
		name       string
		inspect    func() (CmdResult, error)
		wantCode   int
		wantAppErr string
	}{
		{
			name: "stopped container is a runtime failure",
			inspect: func() (CmdResult, error) {
				return CmdResult{Stdout: []byte(stopStatus)}, nil
			},
			wantCode:   domain.ExitRuntimeExecError,
			wantAppErr: "RUNTIME_EXEC_FAILED",
		},
		{
			name: "inspect failure is a runtime failure",
			inspect: func() (CmdResult, error) {
				return CmdResult{}, errors.New("apiserver down")
			},
			wantCode:   domain.ExitRuntimeExecError,
			wantAppErr: "RUNTIME_EXEC_FAILED",
		},
		{
			name: "running container keeps the guest exit code",
			inspect: func() (CmdResult, error) {
				return CmdResult{Stdout: []byte(`[{"status":"running","configuration":{"id":"sbx-1"}}]`)}, nil
			},
			wantCode: 1,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			runner := &fakeRunner{
				runFn: func(_ context.Context, spec CmdSpec) (CmdResult, error) {
					if len(spec.Args) > 0 && spec.Args[0] == "inspect" {
						return test.inspect()
					}
					return CmdResult{ExitCode: 1}, nil
				},
			}
			client := NewClient(Options{GOOS: "darwin", GOARCH: "arm64", Runner: runner})
			code, err := client.Exec(context.Background(), "sbx-1", runtime.ExecRequest{
				Command: []string{"sh"},
				TTY:     true,
				Stderr:  &bytes.Buffer{},
			})
			if code != test.wantCode {
				t.Fatalf("Exec code = %d, want %d", code, test.wantCode)
			}
			if test.wantAppErr == "" {
				if err != nil {
					t.Fatalf("Exec error = %v, want guest exit passthrough", err)
				}
				return
			}
			var appErr *domain.AppError
			if !errors.As(err, &appErr) || appErr.Code != test.wantAppErr {
				t.Fatalf("Exec error = %v, want %s", err, test.wantAppErr)
			}
		})
	}
}

func TestStreamLogsPassesFlagsAndStreamsOutput(t *testing.T) {
	runner := &fakeRunner{
		runFn: func(_ context.Context, spec CmdSpec) (CmdResult, error) {
			_, _ = io.WriteString(spec.Stdout, "line1\nline2\n")
			return CmdResult{}, nil
		},
	}
	client := NewClient(Options{GOOS: "darwin", GOARCH: "arm64", Runner: runner})
	since := time.Date(2026, 12, 3, 6, 0, 0, 0, time.UTC)
	var out bytes.Buffer

	err := client.StreamLogs(context.Background(), "sbx-1", runtime.LogOptions{
		Follow:     true,
		Tail:       50,
		Since:      since,
		Timestamps: true,
	}, &out)
	if err != nil {
		t.Fatalf("StreamLogs: %v", err)
	}
	if out.String() != "line1\nline2\n" {
		t.Fatalf("out = %q, want %q", out.String(), "line1\nline2\n")
	}
	// Apple container 0.12.3 logs only accepts -f and -n; -t/--since exit 64.
	wantArgs := []string{"logs", "-f", "-n", "50", "sbx-1"}
	if !slices.Equal(runner.calls[0].spec.Args, wantArgs) {
		t.Fatalf("StreamLogs args = %v, want %v", runner.calls[0].spec.Args, wantArgs)
	}
}

func TestStreamLogsFollowWithoutHistoryUsesZeroTail(t *testing.T) {
	tests := []struct {
		name string
		opts runtime.LogOptions
		want []string
	}{
		{name: "follow keeps history by default", opts: runtime.LogOptions{Follow: true}, want: []string{"logs", "-f", "sbx-1"}},
		{name: "follow with explicit skip history", opts: runtime.LogOptions{Follow: true, SkipHistory: true}, want: []string{"logs", "-f", "-n", "0", "sbx-1"}},
		{name: "skip history without follow", opts: runtime.LogOptions{SkipHistory: true}, want: []string{"logs", "-n", "0", "sbx-1"}},
		{name: "tail without follow", opts: runtime.LogOptions{Tail: 20}, want: []string{"logs", "-n", "20", "sbx-1"}},
		{name: "no flags", opts: runtime.LogOptions{}, want: []string{"logs", "sbx-1"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			runner := &fakeRunner{}
			client := NewClient(Options{GOOS: "darwin", GOARCH: "arm64", Runner: runner})
			if err := client.StreamLogs(context.Background(), "sbx-1", test.opts, &bytes.Buffer{}); err != nil {
				t.Fatalf("StreamLogs: %v", err)
			}
			if !slices.Equal(runner.calls[0].spec.Args, test.want) {
				t.Fatalf("StreamLogs args = %v, want %v", runner.calls[0].spec.Args, test.want)
			}
		})
	}
}

func TestStreamLogsSurfacesStderrWhenRunnerFails(t *testing.T) {
	runner := &fakeRunner{
		runFn: func(_ context.Context, _ CmdSpec) (CmdResult, error) {
			return CmdResult{Stderr: []byte("  Error: Unknown option '-t'\n")}, errors.New("exit status 64")
		},
	}
	client := NewClient(Options{GOOS: "darwin", GOARCH: "arm64", Runner: runner})
	err := client.StreamLogs(context.Background(), "sbx-1", runtime.LogOptions{}, &bytes.Buffer{})
	var appErr *domain.AppError
	if !errors.As(err, &appErr) || appErr.Code != "RUNTIME_COMMAND_FAILED" {
		t.Fatalf("StreamLogs error = %v, want RUNTIME_COMMAND_FAILED", err)
	}
	if !strings.Contains(appErr.Message, "Unknown option") {
		t.Fatalf("StreamLogs message = %q, want runner stderr detail", appErr.Message)
	}
}

func TestExecRunnerTTYStderrPassthrough(t *testing.T) {
	t.Run("TTY passes stderr directly without capture", func(t *testing.T) {
		var stderr bytes.Buffer
		result, err := execRunner{}.Run(context.Background(), CmdSpec{
			Name:   "/bin/sh",
			Args:   []string{"-c", "printf tty-stderr >&2"},
			Stderr: &stderr,
			TTY:    true,
		})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if stderr.String() != "tty-stderr" {
			t.Fatalf("stderr = %q, want tty-stderr", stderr.String())
		}
		if len(result.Stderr) != 0 {
			t.Fatalf("TTY run captured stderr = %q, want direct passthrough", result.Stderr)
		}
	})

	t.Run("non-TTY writes stderr and keeps capped capture", func(t *testing.T) {
		var stderr bytes.Buffer
		result, err := execRunner{}.Run(context.Background(), CmdSpec{
			Name:   "/bin/sh",
			Args:   []string{"-c", "printf plain-stderr >&2"},
			Stderr: &stderr,
		})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if stderr.String() != "plain-stderr" {
			t.Fatalf("stderr = %q, want plain-stderr", stderr.String())
		}
		if string(result.Stderr) != "plain-stderr" {
			t.Fatalf("captured stderr = %q, want plain-stderr", result.Stderr)
		}
	})
}

func TestNormalizePhaseMapsAppleLifecycleStates(t *testing.T) {
	tests := []struct {
		status string
		want   domain.SandboxPhase
	}{
		{status: "starting", want: domain.PhasePreparing},
		{status: "stopping", want: domain.PhaseRunning},
		{status: "paused", want: domain.PhaseStopped},
		{status: "running", want: domain.PhaseRunning},
		{status: "stopped", want: domain.PhaseStopped},
		{status: "exited", want: domain.PhaseExited},
		{status: "mystery", want: domain.PhaseUnknown},
	}
	for _, test := range tests {
		if got := normalizePhase(test.status); got != test.want {
			t.Fatalf("normalizePhase(%q) = %q, want %q", test.status, got, test.want)
		}
	}
}

func TestListAndInspectParseCoreFoundationEpochAndPhases(t *testing.T) {
	// 2026-12-03T06:00:00Z is 818056800 seconds after 2001-01-01T00:00:00Z.
	const cfSeconds = 818056800.0
	wantStarted := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(cfSeconds) * time.Second)

	listPayload := `[
		{
			"status": "running",
			"startedDate": 818056800.0,
			"configuration": {
				"id": "sbx-1",
				"image": {"reference": "alpine:3.24"},
				"labels": {"beetle.sandbox": "true"}
			}
		},
		{
			"status": "stopped",
			"startedDate": 0,
			"configuration": {
				"id": "sbx-2",
				"image": {"reference": "python:3.12-slim"},
				"labels": {}
			}
		}
	]`

	t.Run("List parses entries and phases", func(t *testing.T) {
		runner := &fakeRunner{
			runFn: func(_ context.Context, spec CmdSpec) (CmdResult, error) {
				if !slices.Equal(spec.Args, []string{"list", "--all", "--format", "json"}) {
					return CmdResult{}, errors.New("unexpected args")
				}
				return CmdResult{Stdout: []byte(listPayload)}, nil
			},
		}
		client := NewClient(Options{GOOS: "darwin", GOARCH: "arm64", Runner: runner})
		infos, err := client.List(context.Background())
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(infos) != 2 {
			t.Fatalf("len(infos) = %d, want 2", len(infos))
		}
		if infos[0].ID != "sbx-1" || infos[0].Phase != domain.PhaseRunning || !infos[0].StartedAt.Equal(wantStarted) {
			t.Fatalf("infos[0] = %+v, want running at %v", infos[0], wantStarted)
		}
		if infos[0].Image != "alpine:3.24" || infos[0].Labels["beetle.sandbox"] != "true" {
			t.Fatalf("infos[0] image/labels = %+v", infos[0])
		}
		if infos[1].ID != "sbx-2" || infos[1].Phase != domain.PhaseStopped || !infos[1].StartedAt.IsZero() {
			t.Fatalf("infos[1] = %+v, want stopped with zero StartedAt", infos[1])
		}
	})

	t.Run("Inspect returns single container or CONTAINER_NOT_FOUND when empty", func(t *testing.T) {
		runner := &fakeRunner{
			runFn: func(_ context.Context, spec CmdSpec) (CmdResult, error) {
				if slices.Equal(spec.Args, []string{"inspect", "sbx-1"}) {
					return CmdResult{Stdout: []byte(`[{"status":"running","startedDate":818056800.0,"configuration":{"id":"sbx-1","image":{"reference":"alpine:3.24"}}}]`)}, nil
				}
				if slices.Equal(spec.Args, []string{"inspect", "missing"}) {
					return CmdResult{Stdout: []byte(`[]`)}, nil
				}
				return CmdResult{}, errors.New("unexpected args")
			},
		}
		client := NewClient(Options{GOOS: "darwin", GOARCH: "arm64", Runner: runner})

		info, err := client.Inspect(context.Background(), "sbx-1")
		if err != nil {
			t.Fatalf("Inspect: %v", err)
		}
		if info.ID != "sbx-1" || info.Phase != domain.PhaseRunning || !info.StartedAt.Equal(wantStarted) {
			t.Fatalf("Inspect = %+v", info)
		}

		_, err = client.Inspect(context.Background(), "missing")
		var appErr *domain.AppError
		if !errors.As(err, &appErr) || appErr.Code != "CONTAINER_NOT_FOUND" {
			t.Fatalf("expected CONTAINER_NOT_FOUND, got %v", err)
		}
	})
}

func TestStatsAndDiskUsageParseJSON(t *testing.T) {
	runner := &fakeRunner{
		runFn: func(_ context.Context, spec CmdSpec) (CmdResult, error) {
			if slices.Equal(spec.Args, []string{"stats", "--no-stream", "--format", "json", "sbx-1"}) {
				return CmdResult{Stdout: []byte(`{"id":"sbx-1","cpuUsageUsec":12345,"memoryUsageBytes":67108864,"memoryLimitBytes":1073741824,"blockReadBytes":1000,"blockWriteBytes":2048,"numProcesses":4}`)}, nil
			}
			if slices.Equal(spec.Args, []string{"system", "df", "--format", "json"}) {
				return CmdResult{Stdout: []byte(`{"images":{"sizeInBytes":500000,"reclaimable":1000,"active":1,"total":2},"containers":{"sizeInBytes":200000,"reclaimable":0,"active":1,"total":1},"volumes":{"sizeInBytes":50000,"reclaimable":0,"active":0,"total":1}}`)}, nil
			}
			return CmdResult{}, errors.New("unexpected args")
		},
	}
	client := NewClient(Options{GOOS: "darwin", GOARCH: "arm64", Runner: runner})

	stats, err := client.Stats(context.Background(), "sbx-1")
	if err != nil {
		t.Fatalf("Stats: %v", err)
	}
	if stats.ContainerID != "sbx-1" || stats.MemoryBytes != 67108864 || stats.MemoryLimitBytes != 1073741824 || stats.DiskBytes != 3048 {
		t.Fatalf("unexpected Stats: %+v", stats)
	}

	df, err := client.DiskUsage(context.Background())
	if err != nil {
		t.Fatalf("DiskUsage: %v", err)
	}
	if df.ImagesBytes != 500000 || df.ContainersBytes != 200000 || df.VolumesBytes != 50000 || df.TotalBytes != 750000 {
		t.Fatalf("unexpected DiskUsage: %+v", df)
	}
}

func TestStatsMapsNoSuchContainerToNotFound(t *testing.T) {
	runner := &fakeRunner{
		runFn: func(_ context.Context, _ CmdSpec) (CmdResult, error) {
			return CmdResult{ExitCode: 1, Stderr: []byte("Error: no such container: sbx-1\n")}, nil
		},
	}
	client := NewClient(Options{GOOS: "darwin", GOARCH: "arm64", Runner: runner})
	_, err := client.Stats(context.Background(), "sbx-1")
	var appErr *domain.AppError
	if !errors.As(err, &appErr) || appErr.Code != "CONTAINER_NOT_FOUND" {
		t.Fatalf("Stats error = %v, want CONTAINER_NOT_FOUND", err)
	}
}

func TestBuildEnforcesSnapshotContextContainment(t *testing.T) {
	ctxDir := t.TempDir()
	outsideDir := t.TempDir()
	insideDockerfile := filepath.Join(ctxDir, "Dockerfile")
	if err := os.WriteFile(insideDockerfile, []byte("FROM alpine:3.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	outsideDockerfile := filepath.Join(outsideDir, "Dockerfile.evil")
	if err := os.WriteFile(outsideDockerfile, []byte("FROM alpine:3.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Run("rejects relative traversal escaping ContextDir", func(t *testing.T) {
		runner := &fakeRunner{}
		client := NewClient(Options{GOOS: "darwin", GOARCH: "arm64", Runner: runner})
		_, err := client.Build(context.Background(), runtime.BuildSpec{
			ContextDir: ctxDir,
			Dockerfile: "../escape/Dockerfile",
			Tag:        "beetle/test:v1",
		})
		if len(runner.calls) != 0 {
			t.Fatalf("expected 0 runner calls, got %d", len(runner.calls))
		}
		if domain.ExitCodeOf(err) != domain.ExitPolicyDenied {
			t.Fatalf("expected ExitPolicyDenied (%d), got %d (%v)", domain.ExitPolicyDenied, domain.ExitCodeOf(err), err)
		}
	})

	t.Run("rejects absolute Dockerfile outside ContextDir", func(t *testing.T) {
		runner := &fakeRunner{}
		client := NewClient(Options{GOOS: "darwin", GOARCH: "arm64", Runner: runner})
		_, err := client.Build(context.Background(), runtime.BuildSpec{
			ContextDir: ctxDir,
			Dockerfile: outsideDockerfile,
			Tag:        "beetle/test:v1",
		})
		if len(runner.calls) != 0 {
			t.Fatalf("expected 0 runner calls, got %d", len(runner.calls))
		}
		if domain.ExitCodeOf(err) != domain.ExitPolicyDenied {
			t.Fatalf("expected ExitPolicyDenied (%d), got %d (%v)", domain.ExitPolicyDenied, domain.ExitCodeOf(err), err)
		}
	})

	t.Run("allows Dockerfile inside ContextDir and passes build args", func(t *testing.T) {
		runner := &fakeRunner{
			runFn: func(_ context.Context, _ CmdSpec) (CmdResult, error) {
				return CmdResult{Stdout: []byte("Successfully built sha256:abcdef123456\n")}, nil
			},
		}
		client := NewClient(Options{GOOS: "darwin", GOARCH: "arm64", Runner: runner})
		digest, err := client.Build(context.Background(), runtime.BuildSpec{
			ContextDir: ctxDir,
			Dockerfile: "Dockerfile",
			Tag:        "beetle/test:v1",
			Platform:   "linux/arm64",
			BuildArgs:  map[string]string{"Z": "2", "A": "1"},
		})
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		if digest.Ref != "beetle/test:v1" || digest.Digest != "sha256:abcdef123456" {
			t.Fatalf("unexpected digest: %+v", digest)
		}
		resolvedDockerfile, err := filepath.EvalSymlinks(insideDockerfile)
		if err != nil {
			t.Fatalf("EvalSymlinks: %v", err)
		}
		wantArgs := []string{
			"build",
			"-t", "beetle/test:v1",
			"--platform", "linux/arm64",
			"-f", resolvedDockerfile,
			"--build-arg", "A=1",
			"--build-arg", "Z=2",
			ctxDir,
		}
		if !slices.Equal(runner.calls[0].spec.Args, wantArgs) {
			t.Fatalf("Build args = %v, want %v", runner.calls[0].spec.Args, wantArgs)
		}
	})
}

func TestWave4ReviewRegressions(t *testing.T) {
	t.Run("guest stderr starting with Error: keeps guest exit code", func(t *testing.T) {
		for _, guestStderr := range []string{
			"Error: Cannot find module 'x'\n",
			"Error: file not found\n",
			"error: pathspec 'main' did not match\n",
		} {
			runner := &fakeRunner{runFn: func(_ context.Context, _ CmdSpec) (CmdResult, error) {
				return CmdResult{ExitCode: 1, Stderr: []byte(guestStderr)}, nil
			}}
			client := NewClient(Options{GOOS: "darwin", GOARCH: "arm64", Runner: runner})
			code, err := client.Exec(context.Background(), "sbx-1", runtime.ExecRequest{Command: []string{"node"}})
			if err != nil || code != 1 {
				t.Fatalf("stderr %q: got (%d, %v), want (1, nil)", guestStderr, code, err)
			}
		}
	})

	t.Run("real Apple not-found error is a runtime failure", func(t *testing.T) {
		runner := &fakeRunner{runFn: func(_ context.Context, _ CmdSpec) (CmdResult, error) {
			return CmdResult{ExitCode: 1, Stderr: []byte("Error: get failed: container sbx-1 not found\n")}, nil
		}}
		client := NewClient(Options{GOOS: "darwin", GOARCH: "arm64", Runner: runner})
		code, _ := client.Exec(context.Background(), "sbx-1", runtime.ExecRequest{Command: []string{"true"}})
		if code != domain.ExitRuntimeExecError {
			t.Fatalf("code = %d, want %d", code, domain.ExitRuntimeExecError)
		}
	})

	t.Run("rejects flag-like env keys, labels, and relative workdirs", func(t *testing.T) {
		specs := map[string]runtime.ContainerSpec{
			"env key":  {ID: "sbx-1", Image: "alpine:3.24", Env: map[string]string{"-e --network": "default"}},
			"label":    {ID: "sbx-1", Image: "alpine:3.24", Labels: map[string]string{"-v": "/:/host"}},
			"workdir":  {ID: "sbx-1", Image: "alpine:3.24", WorkDir: "-v=/:/host"},
			"cpus":     {ID: "sbx-1", Image: "alpine:3.24", CPUs: -1},
			"memoryMB": {ID: "sbx-1", Image: "alpine:3.24", MemoryMB: -1},
		}
		for name, spec := range specs {
			runner := &fakeRunner{}
			client := NewClient(Options{GOOS: "darwin", GOARCH: "arm64", Runner: runner})
			if _, err := client.Create(context.Background(), spec); err == nil || len(runner.calls) != 0 {
				t.Fatalf("%s: err=%v calls=%d, want rejection before runner", name, err, len(runner.calls))
			}
		}
		runner := &fakeRunner{}
		client := NewClient(Options{GOOS: "darwin", GOARCH: "arm64", Runner: runner})
		if _, err := client.Exec(context.Background(), "sbx-1", runtime.ExecRequest{Command: []string{"true"}, WorkDir: "-w"}); err == nil || len(runner.calls) != 0 {
			t.Fatalf("Exec WorkDir: err=%v calls=%d, want rejection", err, len(runner.calls))
		}
	})

	t.Run("Build fails closed on dangling and default escaping Dockerfile symlinks", func(t *testing.T) {
		outside := t.TempDir()
		if err := os.WriteFile(filepath.Join(outside, "Dockerfile"), []byte("FROM scratch\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		dangling := t.TempDir()
		if err := os.Symlink(filepath.Join(outside, "missing"), filepath.Join(dangling, "Dockerfile")); err != nil {
			t.Fatal(err)
		}
		escapingDefault := t.TempDir()
		if err := os.Symlink(filepath.Join(outside, "Dockerfile"), filepath.Join(escapingDefault, "Dockerfile")); err != nil {
			t.Fatal(err)
		}
		cases := map[string]runtime.BuildSpec{
			"dangling explicit": {ContextDir: dangling, Dockerfile: "Dockerfile", Tag: "beetle/t:v1"},
			"escaping default":  {ContextDir: escapingDefault, Tag: "beetle/t:v1"},
		}
		for name, spec := range cases {
			runner := &fakeRunner{}
			client := NewClient(Options{GOOS: "darwin", GOARCH: "arm64", Runner: runner})
			_, err := client.Build(context.Background(), spec)
			if domain.ExitCodeOf(err) != domain.ExitPolicyDenied || len(runner.calls) != 0 {
				t.Fatalf("%s: exit=%d calls=%d err=%v, want ExitPolicyDenied before runner", name, domain.ExitCodeOf(err), len(runner.calls), err)
			}
		}
	})
}
