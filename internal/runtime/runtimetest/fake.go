// Package runtimetest provides thread-safe in-memory fakes for internal/runtime.
// It is intended solely for tests; internal/arch_test.go forbids importing it from non-test files.
package runtimetest

import (
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/runtime"
)

var _ runtime.Runtime = (*FakeRuntime)(nil)

// ExecCall records an invocation of FakeRuntime.Exec for test assertions.
type ExecCall struct {
	ContainerID string
	Request     runtime.ExecRequest
}

// FakeRuntime is a thread-safe in-memory Runtime implementation for tests.
// Create enforces the v1 fail-closed invariant that Network must be NetworkNone.
type FakeRuntime struct {
	mu           sync.RWMutex
	containers   map[string]runtime.ContainerInfo
	specs        map[string]runtime.ContainerSpec
	logs         map[string][]byte
	execCalls    []ExecCall
	nextID       int
	doctorReport runtime.HealthReport
	doctorErr    error
	inspectErr   error
	execExitCode int
	execStdout   string
	execErr      error
	execHandler  func(ctx context.Context, id string, req runtime.ExecRequest) (int, error)
	diskReport   runtime.DiskUsageReport
	diskErr      error
	listErr      error
}

// NewFakeRuntime creates an initialized FakeRuntime.
func NewFakeRuntime() *FakeRuntime {
	return &FakeRuntime{
		containers: make(map[string]runtime.ContainerInfo),
		specs:      make(map[string]runtime.ContainerSpec),
		logs:       make(map[string][]byte),
		doctorReport: runtime.HealthReport{
			OK:          true,
			RuntimeName: "fake-runtime",
			Version:     "0.0.0-test",
			Detail:      "fake runtime ready",
		},
	}
}

// SetDoctor configures the HealthReport and error returned by Doctor.
func (f *FakeRuntime) SetDoctor(report runtime.HealthReport, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.doctorReport = report
	f.doctorErr = err
}

// SetExecResult configures the synthetic exit code, stdout, and error returned by Exec.
func (f *FakeRuntime) SetExecResult(exitCode int, stdout string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.execExitCode = exitCode
	f.execStdout = stdout
	f.execErr = err
}

// SetExecHandler registers a custom callback invoked by Exec after recording the call.
func (f *FakeRuntime) SetExecHandler(fn func(ctx context.Context, id string, req runtime.ExecRequest) (int, error)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.execHandler = fn
}

// SetDiskUsage configures the DiskUsageReport returned by DiskUsage.
func (f *FakeRuntime) SetDiskUsage(report runtime.DiskUsageReport) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.diskReport = report
}

// SetInspectError makes Inspect return err.
func (f *FakeRuntime) SetInspectError(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.inspectErr = err
}

// SetDiskUsageError makes DiskUsage return err.
func (f *FakeRuntime) SetDiskUsageError(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.diskErr = err
}

// SetListError makes List return err.
func (f *FakeRuntime) SetListError(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listErr = err
}

func (f *FakeRuntime) Doctor(ctx context.Context) (runtime.HealthReport, error) {
	if err := ctx.Err(); err != nil {
		return runtime.HealthReport{}, err
	}
	f.mu.RLock()
	defer f.mu.RUnlock()
	if f.doctorErr != nil {
		return runtime.HealthReport{}, f.doctorErr
	}
	rep := f.doctorReport
	rep.Checks = slices.Clone(rep.Checks)
	return rep, nil
}

func (f *FakeRuntime) Create(ctx context.Context, spec runtime.ContainerSpec) (runtime.ContainerInfo, error) {
	if err := ctx.Err(); err != nil {
		return runtime.ContainerInfo{}, err
	}
	if spec.Network != runtime.NetworkNone {
		return runtime.ContainerInfo{}, &domain.AppError{
			Code:     "POLICY_VIOLATION",
			Message:  fmt.Sprintf("container network mode %q forbidden in v1; must be none", spec.Network),
			ExitCode: domain.ExitPolicyDenied,
		}
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	id := spec.ID
	if id == "" {
		f.nextID++
		id = fmt.Sprintf("fake-%d", f.nextID)
	}
	if _, exists := f.containers[id]; exists {
		return runtime.ContainerInfo{}, &domain.AppError{
			Code:     "CONTAINER_EXISTS",
			Message:  fmt.Sprintf("container %q already exists", id),
			ExitCode: domain.ExitError,
		}
	}

	info := runtime.ContainerInfo{
		ID:        id,
		Name:      spec.Name,
		Image:     spec.Image,
		Phase:     domain.PhasePreparing,
		CreatedAt: time.Now().UTC(),
		Labels:    maps.Clone(spec.Labels),
	}
	f.containers[id] = info
	f.specs[id] = cloneSpec(spec)
	return info, nil
}

func (f *FakeRuntime) Start(ctx context.Context, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()

	info, ok := f.containers[id]
	if !ok {
		return notFoundError(id)
	}
	info.Phase = domain.PhaseRunning
	info.StartedAt = time.Now().UTC()
	f.containers[id] = info
	return nil
}

func (f *FakeRuntime) Stop(ctx context.Context, id string, _ time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()

	info, ok := f.containers[id]
	if !ok {
		return notFoundError(id)
	}
	info.Phase = domain.PhaseStopped
	f.containers[id] = info
	return nil
}

func (f *FakeRuntime) Remove(ctx context.Context, id string, force bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()

	info, ok := f.containers[id]
	if !ok {
		return notFoundError(id)
	}
	if !force && info.Phase == domain.PhaseRunning {
		return &domain.AppError{
			Code:     runtime.CodeContainerRunning,
			Message:  fmt.Sprintf("container %q is running", id),
			ExitCode: domain.ExitError,
		}
	}
	delete(f.containers, id)
	delete(f.specs, id)
	delete(f.logs, id)
	return nil
}

func (f *FakeRuntime) Exec(ctx context.Context, id string, req runtime.ExecRequest) (int, error) {
	if err := ctx.Err(); err != nil {
		return domain.ExitRuntimeExecError, err
	}
	f.mu.Lock()
	info, ok := f.containers[id]
	if !ok {
		f.mu.Unlock()
		return domain.ExitRuntimeExecError, notFoundError(id)
	}
	if info.Phase != domain.PhaseRunning {
		f.mu.Unlock()
		return domain.ExitRuntimeExecError, &domain.AppError{
			Code:     "CONTAINER_NOT_RUNNING",
			Message:  fmt.Sprintf("container %q is %s", id, info.Phase),
			ExitCode: domain.ExitRuntimeExecError,
		}
	}
	reqCopy := req
	reqCopy.Command = slices.Clone(req.Command)
	reqCopy.Env = maps.Clone(req.Env)
	f.execCalls = append(f.execCalls, ExecCall{
		ContainerID: id,
		Request:     reqCopy,
	})
	exitCode := f.execExitCode
	stdoutText := f.execStdout
	execErr := f.execErr
	handler := f.execHandler
	f.mu.Unlock()

	if handler != nil {
		return handler(ctx, id, req)
	}

	if req.Stdout != nil && stdoutText != "" {
		if _, err := io.WriteString(req.Stdout, stdoutText); err != nil {
			return domain.ExitRuntimeExecError, err
		}
	}
	return exitCode, execErr
}

func (f *FakeRuntime) Inspect(ctx context.Context, id string) (runtime.ContainerInfo, error) {
	if err := ctx.Err(); err != nil {
		return runtime.ContainerInfo{}, err
	}
	f.mu.RLock()
	defer f.mu.RUnlock()
	if f.inspectErr != nil {
		return runtime.ContainerInfo{}, f.inspectErr
	}

	info, ok := f.containers[id]
	if !ok {
		return runtime.ContainerInfo{}, notFoundError(id)
	}
	info.Labels = maps.Clone(info.Labels)
	return info, nil
}

func (f *FakeRuntime) List(ctx context.Context) ([]runtime.ContainerInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.mu.RLock()
	defer f.mu.RUnlock()
	if f.listErr != nil {
		return nil, f.listErr
	}

	keys := slices.Sorted(maps.Keys(f.containers))
	out := make([]runtime.ContainerInfo, 0, len(keys))
	for _, k := range keys {
		info := f.containers[k]
		info.Labels = maps.Clone(info.Labels)
		out = append(out, info)
	}
	return out, nil
}

func (f *FakeRuntime) Stats(ctx context.Context, id string) (runtime.ResourceStats, error) {
	if err := ctx.Err(); err != nil {
		return runtime.ResourceStats{}, err
	}
	f.mu.RLock()
	defer f.mu.RUnlock()

	if _, ok := f.containers[id]; !ok {
		return runtime.ResourceStats{}, notFoundError(id)
	}
	return runtime.ResourceStats{
		ContainerID: id,
		Timestamp:   time.Now().UTC(),
	}, nil
}

func (f *FakeRuntime) DiskUsage(ctx context.Context) (runtime.DiskUsageReport, error) {
	if err := ctx.Err(); err != nil {
		return runtime.DiskUsageReport{}, err
	}
	f.mu.RLock()
	defer f.mu.RUnlock()
	if f.diskErr != nil {
		return runtime.DiskUsageReport{}, f.diskErr
	}
	return f.diskReport, nil
}

func (f *FakeRuntime) Build(ctx context.Context, spec runtime.BuildSpec) (runtime.ImageDigest, error) {
	if err := ctx.Err(); err != nil {
		return runtime.ImageDigest{}, err
	}
	ref := spec.Tag
	if ref == "" {
		ref = "beetle-local:latest"
	}
	return runtime.ImageDigest{
		Ref:    ref,
		Digest: "sha256:0000000000000000000000000000000000000000000000000000000000000000",
	}, nil
}

func (f *FakeRuntime) StreamLogs(ctx context.Context, id string, opts runtime.LogOptions, out io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.RLock()
	_, exists := f.containers[id]
	buf := slices.Clone(f.logs[id])
	f.mu.RUnlock()

	if !exists {
		return notFoundError(id)
	}
	if opts.SkipHistory {
		buf = nil
	}
	if opts.Tail > 0 {
		lines := strings.SplitAfter(string(buf), "\n")
		if lines[len(lines)-1] == "" {
			lines = lines[:len(lines)-1]
		}
		if len(lines) > opts.Tail {
			buf = []byte(strings.Join(lines[len(lines)-opts.Tail:], ""))
		}
	}
	if out != nil && len(buf) > 0 {
		_, err := out.Write(buf)
		return err
	}
	return nil
}

// AppendLogs appends synthetic log bytes for a container in tests.
func (f *FakeRuntime) AppendLogs(id string, data []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.logs[id] = append(f.logs[id], data...)
}

// ExecCalls returns a snapshot of recorded Exec invocations.
func (f *FakeRuntime) ExecCalls() []ExecCall {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return slices.Clone(f.execCalls)
}

// CreatedSpec returns a deep copy of the ContainerSpec stored for id.
func (f *FakeRuntime) CreatedSpec(id string) (runtime.ContainerSpec, bool) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	spec, ok := f.specs[id]
	if !ok {
		return runtime.ContainerSpec{}, false
	}
	return cloneSpec(spec), true
}

func cloneSpec(spec runtime.ContainerSpec) runtime.ContainerSpec {
	out := spec
	out.Command = slices.Clone(spec.Command)
	out.Env = maps.Clone(spec.Env)
	out.Labels = maps.Clone(spec.Labels)
	return out
}

func notFoundError(id string) error {
	return &domain.AppError{
		Code:     "CONTAINER_NOT_FOUND",
		Message:  fmt.Sprintf("container %q not found", id),
		ExitCode: domain.ExitError,
	}
}
