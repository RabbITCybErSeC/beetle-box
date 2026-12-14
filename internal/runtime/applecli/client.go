package applecli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	beetleruntime "github.com/RabbITCybErSeC/beetle-box/internal/runtime"
)

const (
	defaultBinaryName = "container"
	runtimeName       = "apple-container"
	maxCapturedStderr = 8 * 1024
)

type limitedBuffer struct {
	buf   bytes.Buffer
	limit int
}

// Runner executes host CLI commands, allowing deterministic unit tests without
// launching real Apple container VMs.
type Runner interface {
	LookPath(file string) (string, error)
	Run(ctx context.Context, spec CmdSpec) (CmdResult, error)
}

// CmdSpec describes a single CLI invocation.
type CmdSpec struct {
	Name   string
	Args   []string
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	TTY    bool
}

// CmdResult holds the captured output and exit status of a CLI invocation.
type CmdResult struct {
	Stdout   []byte
	Stderr   []byte
	ExitCode int
}

// Options configures an Apple container CLI Client.
type Options struct {
	BinaryPath string
	GOOS       string
	GOARCH     string
	Runner     Runner
}

// Client implements runtime.Runtime over Apple's `container` CLI.
type Client struct {
	binaryPath string
	goos       string
	goarch     string
	runner     Runner
}

type execRunner struct{}

var _ beetleruntime.Runtime = (*Client)(nil)

func (buffer *limitedBuffer) Write(p []byte) (int, error) {
	if buffer.limit > 0 && buffer.buf.Len() < buffer.limit {
		remaining := buffer.limit - buffer.buf.Len()
		if len(p) > remaining {
			buffer.buf.Write(p[:remaining])
		} else {
			buffer.buf.Write(p)
		}
	}
	return len(p), nil
}

func (buffer *limitedBuffer) Bytes() []byte {
	return buffer.buf.Bytes()
}

// NewClient constructs an Apple container CLI runtime adapter.
func NewClient(opts Options) *Client {
	binaryPath := opts.BinaryPath
	if binaryPath == "" {
		binaryPath = defaultBinaryName
	}
	goos := opts.GOOS
	if goos == "" {
		goos = runtime.GOOS
	}
	goarch := opts.GOARCH
	if goarch == "" {
		goarch = runtime.GOARCH
	}
	runner := opts.Runner
	if runner == nil {
		runner = execRunner{}
	}
	return &Client{
		binaryPath: binaryPath,
		goos:       goos,
		goarch:     goarch,
		runner:     runner,
	}
}

func (execRunner) LookPath(file string) (string, error) {
	return exec.LookPath(file)
}

func (execRunner) Run(ctx context.Context, spec CmdSpec) (CmdResult, error) {
	cmd := exec.CommandContext(ctx, spec.Name, spec.Args...)
	if spec.Stdin != nil {
		cmd.Stdin = spec.Stdin
	}

	var stdoutBuf bytes.Buffer
	if spec.Stdout != nil {
		cmd.Stdout = spec.Stdout
	} else {
		cmd.Stdout = &stdoutBuf
	}

	var fullStderr bytes.Buffer
	limitedStderr := &limitedBuffer{limit: maxCapturedStderr}
	switch {
	case spec.Stderr == nil:
		cmd.Stderr = &fullStderr
	case spec.TTY:
		// A direct fd keeps isatty(2) true for the guest and avoids a pipe
		// goroutine racing terminal restore after the child exits.
		cmd.Stderr = spec.Stderr
	default:
		cmd.Stderr = io.MultiWriter(spec.Stderr, limitedStderr)
	}

	err := cmd.Run()
	capturedStderr := fullStderr.Bytes()
	if spec.Stderr != nil && !spec.TTY {
		capturedStderr = limitedStderr.Bytes()
	}
	result := CmdResult{
		Stdout: stdoutBuf.Bytes(),
		Stderr: capturedStderr,
	}
	if err == nil {
		return result, nil
	}
	if ctx.Err() != nil {
		return result, ctx.Err()
	}

	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		result.ExitCode = exitErr.ExitCode()
		return result, nil
	}
	return result, err
}

func (client *Client) Doctor(ctx context.Context) (beetleruntime.HealthReport, error) {
	report := beetleruntime.HealthReport{
		RuntimeName: runtimeName,
	}

	if client.goos != "darwin" || client.goarch != "arm64" {
		report.Detail = fmt.Sprintf("unsupported platform %s/%s; Apple container requires darwin/arm64", client.goos, client.goarch)
		return report, &domain.AppError{
			Code:     "RUNTIME_UNSUPPORTED",
			Message:  report.Detail,
			NextStep: "Run Beetle Box on Apple Silicon macOS (darwin/arm64).",
			ExitCode: domain.ExitPrerequisiteError,
		}
	}
	report.Checks = append(report.Checks, "platform: darwin/arm64")

	resolvedPath, err := client.runner.LookPath(client.binaryPath)
	if err != nil {
		report.Detail = fmt.Sprintf("Apple container CLI %q not found in PATH", client.binaryPath)
		return report, &domain.AppError{
			Code:     "RUNTIME_NOT_INSTALLED",
			Message:  report.Detail,
			NextStep: "Install Apple's container CLI from https://github.com/apple/container/releases and ensure `container` is in PATH.",
			ExitCode: domain.ExitPrerequisiteError,
			Err:      err,
		}
	}
	report.Checks = append(report.Checks, "binary: "+resolvedPath)

	versionResult, err := client.runner.Run(ctx, CmdSpec{
		Name: resolvedPath,
		Args: []string{"--version"},
	})
	if ctx.Err() != nil {
		return report, ctx.Err()
	}
	if err != nil || versionResult.ExitCode != 0 {
		report.Detail = "failed to query Apple container CLI version"
		return report, &domain.AppError{
			Code:     "RUNTIME_NOT_INSTALLED",
			Message:  report.Detail,
			NextStep: "Reinstall Apple's container CLI and verify `container --version` succeeds.",
			ExitCode: domain.ExitPrerequisiteError,
			Err:      err,
		}
	}
	report.Version = parseVersion(string(versionResult.Stdout))
	if report.Version != "" {
		report.Checks = append(report.Checks, "version: "+report.Version)
	}

	statusResult, err := client.runner.Run(ctx, CmdSpec{
		Name: resolvedPath,
		Args: []string{"system", "status", "--format", "json"},
	})
	if ctx.Err() != nil {
		return report, ctx.Err()
	}
	if err != nil || statusResult.ExitCode != 0 {
		report.Detail = "Apple container system service is not running"
		return report, &domain.AppError{
			Code:     "RUNTIME_NOT_RUNNING",
			Message:  report.Detail,
			NextStep: "Start the container service with: container system start",
			ExitCode: domain.ExitPrerequisiteError,
			Err:      err,
		}
	}

	status, err := parseSystemStatus(statusResult.Stdout)
	if err != nil {
		report.Detail = "failed to parse Apple container system status"
		return report, &domain.AppError{
			Code:     "RUNTIME_NOT_RUNNING",
			Message:  report.Detail,
			NextStep: "Run `container system start` and retry `beetle doctor`.",
			ExitCode: domain.ExitPrerequisiteError,
			Err:      err,
		}
	}

	if !strings.EqualFold(status.Status, "running") {
		report.Detail = fmt.Sprintf("Apple container system service status is %q", status.Status)
		return report, &domain.AppError{
			Code:     "RUNTIME_NOT_RUNNING",
			Message:  report.Detail,
			NextStep: "Start the container service with: container system start",
			ExitCode: domain.ExitPrerequisiteError,
		}
	}

	report.OK = true
	report.Detail = "Apple container runtime ready"
	report.Checks = append(report.Checks, "apiserver: running")
	return report, nil
}

func (client *Client) Create(ctx context.Context, spec beetleruntime.ContainerSpec) (beetleruntime.ContainerInfo, error) {
	if spec.Network != beetleruntime.NetworkNone {
		return beetleruntime.ContainerInfo{}, &domain.AppError{
			Code:     "POLICY_VIOLATION",
			Message:  fmt.Sprintf("network mode %q is forbidden; v1 requires NetworkNone", spec.Network),
			NextStep: "Use runtime.NetworkNone (--network none) with host-mediated proxy/gateway sockets.",
			ExitCode: domain.ExitPolicyDenied,
		}
	}

	if err := validateContainerID(spec.ID); err != nil {
		return beetleruntime.ContainerInfo{}, err
	}
	if err := beetleruntime.ValidateImageReference(spec.Image); err != nil {
		return beetleruntime.ContainerInfo{}, err
	}
	if err := validateMountPath("proxy socket", spec.ProxySocket); err != nil {
		return beetleruntime.ContainerInfo{}, err
	}
	if err := validateMountPath("gateway socket", spec.GatewaySocket); err != nil {
		return beetleruntime.ContainerInfo{}, err
	}
	if err := validateMountPath("guest binary directory", spec.GuestBinaryDir); err != nil {
		return beetleruntime.ContainerInfo{}, err
	}
	if err := validateMountPath("guest binary", spec.GuestBinaryPath); err != nil {
		return beetleruntime.ContainerInfo{}, err
	}
	if spec.GuestBinaryDir != "" && spec.GuestBinaryPath != "" {
		return beetleruntime.ContainerInfo{}, usageError("guest binary path and directory are mutually exclusive")
	}
	if err := beetleruntime.ValidateCPUs(spec.CPUs); err != nil {
		return beetleruntime.ContainerInfo{}, err
	}
	if err := beetleruntime.ValidateMemoryMB(spec.MemoryMB); err != nil {
		return beetleruntime.ContainerInfo{}, err
	}
	if spec.WorkDir != "" && (hasControlChars(spec.WorkDir) || !strings.HasPrefix(spec.WorkDir, "/")) {
		return beetleruntime.ContainerInfo{}, usageError("workdir must be an absolute path without control characters")
	}

	args := []string{"create", "--network", "none", "--name", spec.ID}
	if spec.CPUs > 0 {
		args = append(args, "--cpus", strconv.Itoa(spec.CPUs))
	}
	if spec.MemoryMB > 0 {
		args = append(args, "--memory", fmt.Sprintf("%dM", spec.MemoryMB))
	}
	if spec.WorkDir != "" {
		args = append(args, "-w", spec.WorkDir)
	}

	var err error
	args, err = appendSortedKVFlags(args, "-e", spec.Env)
	if err != nil {
		return beetleruntime.ContainerInfo{}, err
	}
	args, err = appendSortedKVFlags(args, "-l", spec.Labels)
	if err != nil {
		return beetleruntime.ContainerInfo{}, err
	}

	if spec.ProxySocket != "" {
		args = append(args, "-v", spec.ProxySocket+":"+beetleruntime.GuestProxySocket)
	}
	if spec.GatewaySocket != "" {
		args = append(args, "-v", spec.GatewaySocket+":"+beetleruntime.GuestGatewaySocket)
	}
	if spec.GuestBinaryDir != "" {
		args = append(args, "-v", spec.GuestBinaryDir+":/run/beetle/bin:ro")
	}
	if spec.GuestBinaryPath != "" {
		info, err := os.Stat(spec.GuestBinaryPath)
		if err != nil || !info.Mode().IsRegular() {
			return beetleruntime.ContainerInfo{}, usageError("guest binary must be a regular file")
		}
		args = append(args, "-v", spec.GuestBinaryPath+":"+beetleruntime.GuestHelperPath+":ro")
	}

	args = append(args, "--", spec.Image)
	args = append(args, spec.Command...)

	if err := client.runCommand(ctx, "create", args...); err != nil {
		return beetleruntime.ContainerInfo{}, err
	}

	name := spec.Name
	if name == "" {
		name = spec.ID
	}
	return beetleruntime.ContainerInfo{
		ID:     spec.ID,
		Name:   name,
		Image:  spec.Image,
		Phase:  domain.PhaseStopped,
		Labels: maps.Clone(spec.Labels),
	}, nil
}

func (client *Client) Start(ctx context.Context, id string) error {
	if err := validateContainerID(id); err != nil {
		return err
	}
	return client.runCommand(ctx, "start", "start", id)
}

func (client *Client) Stop(ctx context.Context, id string, timeout time.Duration) error {
	if err := validateContainerID(id); err != nil {
		return err
	}
	args := []string{"stop"}
	if timeout > 0 {
		seconds := max(int(timeout.Seconds()), 1)
		args = append(args, "--time", strconv.Itoa(seconds))
	}
	args = append(args, id)
	return client.runCommand(ctx, "stop", args...)
}

func (client *Client) Remove(ctx context.Context, id string, force bool) error {
	if err := validateContainerID(id); err != nil {
		return err
	}
	args := []string{"delete"}
	if force {
		args = append(args, "-f")
	}
	args = append(args, id)
	err := client.runCommand(ctx, "remove", args...)
	var appError *domain.AppError
	// Match the specific refusal emitted by Apple's server, not a later status check.
	if !force && errors.As(err, &appError) && appError.Code == "RUNTIME_COMMAND_FAILED" &&
		strings.Contains(appError.Message, `invalidState: "container `+id+` is running and can not be deleted"`) {
		return &domain.AppError{
			Code:     beetleruntime.CodeContainerRunning,
			Message:  appError.Message,
			ExitCode: appError.ExitCode,
		}
	}
	return err
}

func (client *Client) runCommand(ctx context.Context, action string, args ...string) error {
	_, err := client.runJSONCommand(ctx, action, args...)
	return err
}

func validateContainerID(id string) error {
	if id == "" {
		return usageError("container ID must not be empty")
	}
	if strings.HasPrefix(id, "-") {
		return usageError(fmt.Sprintf("container ID %q must not start with '-'", id))
	}
	if hasControlChars(id) || strings.ContainsAny(id, ":/ \t") {
		return usageError(fmt.Sprintf("container ID %q contains invalid characters", id))
	}
	return nil
}

func validateMountPath(label, path string) error {
	if path == "" {
		return nil
	}
	if !filepath.IsAbs(path) {
		return usageError(fmt.Sprintf("%s %q must be an absolute path", label, path))
	}
	if hasControlChars(path) || strings.Contains(path, ":") {
		return usageError(fmt.Sprintf("%s %q contains forbidden characters", label, path))
	}
	return nil
}

func appendSortedKVFlags(args []string, flag string, values map[string]string) ([]string, error) {
	for _, key := range slices.Sorted(maps.Keys(values)) {
		if key == "" || strings.HasPrefix(key, "-") || strings.Contains(key, "=") || hasControlChars(key) {
			return nil, usageError(fmt.Sprintf("invalid %s key %q", flag, key))
		}
		value := values[key]
		if hasControlChars(value) {
			return nil, usageError(fmt.Sprintf("invalid %s value for key %q", flag, key))
		}
		args = append(args, flag, key+"="+value)
	}
	return args, nil
}

func hasControlChars(text string) bool {
	for index := 0; index < len(text); index++ {
		ch := text[index]
		if ch < 0x20 || ch == 0x7f {
			return true
		}
	}
	return false
}

func usageError(message string) *domain.AppError {
	return &domain.AppError{
		Code:     "INVALID_SPEC",
		Message:  message,
		ExitCode: domain.ExitUsage,
	}
}

func isNotFoundError(stderrText string) bool {
	lower := strings.ToLower(stderrText)
	return strings.Contains(lower, "not found") ||
		strings.Contains(lower, "does not exist") ||
		strings.Contains(lower, "no such container")
}

func (client *Client) Exec(ctx context.Context, id string, req beetleruntime.ExecRequest) (int, error) {
	if err := validateContainerID(id); err != nil {
		return domain.ExitUsage, err
	}
	if len(req.Command) == 0 {
		return domain.ExitUsage, usageError("exec command must not be empty")
	}
	if req.WorkDir != "" && (hasControlChars(req.WorkDir) || !strings.HasPrefix(req.WorkDir, "/")) {
		return domain.ExitUsage, usageError("exec workdir must be an absolute path without control characters")
	}

	args := []string{"exec"}
	if req.Detach {
		if req.Stdin != nil || req.TTY {
			return domain.ExitUsage, usageError("detached exec cannot attach stdin or a TTY")
		}
		args = append(args, "--detach")
	}
	if req.Stdin != nil {
		args = append(args, "-i")
	}
	if req.TTY {
		args = append(args, "-t")
	}
	if req.WorkDir != "" {
		args = append(args, "-w", req.WorkDir)
	}

	var err error
	args, err = appendSortedKVFlags(args, "-e", req.Env)
	if err != nil {
		return domain.ExitUsage, err
	}

	args = append(args, "--", id)
	args = append(args, req.Command...)

	result, err := client.runner.Run(ctx, CmdSpec{
		Name:   client.binaryPath,
		Args:   args,
		Stdin:  req.Stdin,
		Stdout: req.Stdout,
		Stderr: req.Stderr,
		TTY:    req.TTY,
	})
	if err != nil {
		return domain.ExitRuntimeExecError, &domain.AppError{
			Code:     "RUNTIME_EXEC_FAILED",
			Message:  "container exec failed",
			ExitCode: domain.ExitRuntimeExecError,
			Err:      err,
		}
	}
	if result.ExitCode != 0 && isRuntimeExecFailure(result.Stderr) {
		return domain.ExitRuntimeExecError, &domain.AppError{
			Code:     "RUNTIME_EXEC_FAILED",
			Message:  strings.TrimSpace(string(result.Stderr)),
			ExitCode: domain.ExitRuntimeExecError,
		}
	}
	// A TTY writes stderr straight to the terminal, so a non-zero exit with no
	// captured stderr may be a dead container rather than a guest exit code.
	if req.TTY && req.Stderr != nil && result.ExitCode != 0 && len(result.Stderr) == 0 {
		info, inspectErr := client.Inspect(ctx, id)
		if inspectErr != nil || info.Phase != domain.PhaseRunning {
			message := fmt.Sprintf("container exec failed: sandbox %q is not running", id)
			if inspectErr != nil {
				message = fmt.Sprintf("container exec failed: cannot inspect sandbox %q", id)
			}
			return domain.ExitRuntimeExecError, &domain.AppError{
				Code:     "RUNTIME_EXEC_FAILED",
				Message:  message,
				ExitCode: domain.ExitRuntimeExecError,
				Err:      inspectErr,
			}
		}
	}
	return result.ExitCode, nil
}

func (client *Client) Inspect(ctx context.Context, id string) (beetleruntime.ContainerInfo, error) {
	if err := validateContainerID(id); err != nil {
		return beetleruntime.ContainerInfo{}, err
	}
	result, err := client.runJSONCommand(ctx, "inspect", "inspect", id)
	if err != nil {
		return beetleruntime.ContainerInfo{}, err
	}
	entries, err := parseContainerList(result.Stdout)
	if err != nil {
		return beetleruntime.ContainerInfo{}, &domain.AppError{
			Code:     "RUNTIME_PARSE_ERROR",
			Message:  "failed to parse container inspect output",
			ExitCode: domain.ExitError,
			Err:      err,
		}
	}
	if len(entries) == 0 {
		return beetleruntime.ContainerInfo{}, &domain.AppError{
			Code:     "CONTAINER_NOT_FOUND",
			Message:  fmt.Sprintf("container %q not found", id),
			ExitCode: domain.ExitError,
		}
	}
	return entries[0], nil
}

func (client *Client) List(ctx context.Context) ([]beetleruntime.ContainerInfo, error) {
	result, err := client.runJSONCommand(ctx, "list", "list", "--all", "--format", "json")
	if err != nil {
		return nil, err
	}
	entries, err := parseContainerList(result.Stdout)
	if err != nil {
		return nil, &domain.AppError{
			Code:     "RUNTIME_PARSE_ERROR",
			Message:  "failed to parse container list output",
			ExitCode: domain.ExitError,
			Err:      err,
		}
	}
	return entries, nil
}

func (client *Client) Stats(ctx context.Context, id string) (beetleruntime.ResourceStats, error) {
	if err := validateContainerID(id); err != nil {
		return beetleruntime.ResourceStats{}, err
	}
	result, err := client.runJSONCommand(ctx, "stats", "stats", "--no-stream", "--format", "json", id)
	if err != nil {
		return beetleruntime.ResourceStats{}, err
	}
	stats, err := parseContainerStats(id, result.Stdout)
	if err != nil {
		return beetleruntime.ResourceStats{}, &domain.AppError{
			Code:     "RUNTIME_PARSE_ERROR",
			Message:  "failed to parse container stats output",
			ExitCode: domain.ExitError,
			Err:      err,
		}
	}
	return stats, nil
}

func (client *Client) DiskUsage(ctx context.Context) (beetleruntime.DiskUsageReport, error) {
	result, err := client.runJSONCommand(ctx, "system df", "system", "df", "--format", "json")
	if err != nil {
		return beetleruntime.DiskUsageReport{}, err
	}
	report, err := parseSystemDF(result.Stdout)
	if err != nil {
		return beetleruntime.DiskUsageReport{}, &domain.AppError{
			Code:     "RUNTIME_PARSE_ERROR",
			Message:  "failed to parse container system df output",
			ExitCode: domain.ExitError,
			Err:      err,
		}
	}
	return report, nil
}

func (client *Client) Build(ctx context.Context, spec beetleruntime.BuildSpec) (beetleruntime.ImageDigest, error) {
	if spec.ContextDir == "" || hasControlChars(spec.ContextDir) {
		return beetleruntime.ImageDigest{}, usageError("build ContextDir must be a valid directory path")
	}
	absContext, err := filepath.Abs(spec.ContextDir)
	if err != nil {
		return beetleruntime.ImageDigest{}, usageError(fmt.Sprintf("resolve ContextDir: %v", err))
	}
	absContext = filepath.Clean(absContext)

	args := []string{"build"}
	if spec.Tag != "" {
		if strings.HasPrefix(spec.Tag, "-") || hasControlChars(spec.Tag) {
			return beetleruntime.ImageDigest{}, usageError(fmt.Sprintf("invalid build tag %q", spec.Tag))
		}
		args = append(args, "-t", spec.Tag)
	}
	if spec.Platform != "" {
		if strings.HasPrefix(spec.Platform, "-") || hasControlChars(spec.Platform) {
			return beetleruntime.ImageDigest{}, usageError(fmt.Sprintf("invalid build platform %q", spec.Platform))
		}
		args = append(args, "--platform", spec.Platform)
	}

	if spec.Dockerfile != "" {
		if hasControlChars(spec.Dockerfile) {
			return beetleruntime.ImageDigest{}, usageError("Dockerfile path contains invalid control characters")
		}
		resolvedDockerfile, err := containDockerfile(absContext, spec.Dockerfile)
		if err != nil {
			return beetleruntime.ImageDigest{}, err
		}
		args = append(args, "-f", resolvedDockerfile)
	} else {
		defaultDF := filepath.Join(absContext, "Dockerfile")
		if _, statErr := os.Lstat(defaultDF); statErr == nil {
			if _, err := containDockerfile(absContext, "Dockerfile"); err != nil {
				return beetleruntime.ImageDigest{}, err
			}
		}
	}

	args, err = appendSortedKVFlags(args, "--build-arg", spec.BuildArgs)
	if err != nil {
		return beetleruntime.ImageDigest{}, err
	}
	args = append(args, absContext)

	result, err := client.runJSONCommand(ctx, "build", args...)
	if err != nil {
		return beetleruntime.ImageDigest{}, err
	}
	return beetleruntime.ImageDigest{
		Ref:    spec.Tag,
		Digest: parseImageDigest(string(result.Stdout)),
	}, nil
}

func (client *Client) runJSONCommand(ctx context.Context, action string, args ...string) (CmdResult, error) {
	result, err := client.runner.Run(ctx, CmdSpec{
		Name: client.binaryPath,
		Args: args,
	})
	if err != nil {
		return CmdResult{}, &domain.AppError{
			Code:     "RUNTIME_COMMAND_FAILED",
			Message:  fmt.Sprintf("container %s failed", action),
			ExitCode: domain.ExitError,
			Err:      err,
		}
	}
	if result.ExitCode != 0 {
		return CmdResult{}, commandExitError(action, result)
	}
	return result, nil
}

func commandExitError(action string, result CmdResult) error {
	stderrText := strings.TrimSpace(string(result.Stderr))
	if isNotFoundError(stderrText) {
		return &domain.AppError{
			Code:     "CONTAINER_NOT_FOUND",
			Message:  stderrText,
			ExitCode: domain.ExitError,
		}
	}
	if stderrText == "" {
		stderrText = fmt.Sprintf("container %s exited with status %d", action, result.ExitCode)
	}
	return &domain.AppError{
		Code:     "RUNTIME_COMMAND_FAILED",
		Message:  stderrText,
		ExitCode: domain.ExitError,
	}
}

func containDockerfile(absContext, dockerfile string) (string, error) {
	candidate := dockerfile
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(absContext, candidate)
	}
	candidate = filepath.Clean(candidate)

	if !isWithinDir(absContext, candidate) {
		return "", &domain.AppError{
			Code:     "POLICY_VIOLATION",
			Message:  fmt.Sprintf("Dockerfile %q escapes snapshot build context %q", dockerfile, absContext),
			NextStep: "Place the Dockerfile inside the committed snapshot ContextDir.",
			ExitCode: domain.ExitPolicyDenied,
		}
	}

	if _, ctxStatErr := os.Lstat(absContext); ctxStatErr == nil {
		evalContext, err := filepath.EvalSymlinks(absContext)
		if err != nil {
			return "", &domain.AppError{
				Code:     "POLICY_VIOLATION",
				Message:  fmt.Sprintf("cannot resolve snapshot build context %q", absContext),
				ExitCode: domain.ExitPolicyDenied,
				Err:      err,
			}
		}

		// Verify every existing path component from absContext to candidate stays inside evalContext
		// and reject dangling or escaping symlinks fail-closed.
		rel, err := filepath.Rel(absContext, candidate)
		if err != nil {
			return "", &domain.AppError{
				Code:     "POLICY_VIOLATION",
				Message:  fmt.Sprintf("Dockerfile %q escapes snapshot build context", dockerfile),
				ExitCode: domain.ExitPolicyDenied,
			}
		}
		cur := absContext
		for _, seg := range strings.Split(filepath.ToSlash(rel), "/") {
			if seg == "" || seg == "." {
				continue
			}
			cur = filepath.Join(cur, seg)
			info, lstatErr := os.Lstat(cur)
			if lstatErr != nil {
				if errors.Is(lstatErr, os.ErrNotExist) {
					break
				}
				return "", &domain.AppError{
					Code:     "POLICY_VIOLATION",
					Message:  fmt.Sprintf("cannot inspect Dockerfile path %q", dockerfile),
					ExitCode: domain.ExitPolicyDenied,
					Err:      lstatErr,
				}
			}
			resolved, evalErr := filepath.EvalSymlinks(cur)
			if evalErr != nil {
				if info.Mode()&os.ModeSymlink != 0 {
					return "", &domain.AppError{
						Code:     "POLICY_VIOLATION",
						Message:  fmt.Sprintf("Dockerfile %q contains dangling or unresolvable symlink", dockerfile),
						NextStep: "Remove symlinks pointing outside the snapshot build context.",
						ExitCode: domain.ExitPolicyDenied,
						Err:      evalErr,
					}
				}
				return "", &domain.AppError{
					Code:     "POLICY_VIOLATION",
					Message:  fmt.Sprintf("Dockerfile %q could not be resolved inside snapshot ContextDir", dockerfile),
					ExitCode: domain.ExitPolicyDenied,
					Err:      evalErr,
				}
			}
			if !isWithinDir(evalContext, resolved) {
				return "", &domain.AppError{
					Code:     "POLICY_VIOLATION",
					Message:  fmt.Sprintf("Dockerfile %q resolves via symlink outside snapshot ContextDir", dockerfile),
					NextStep: "Remove symlinks pointing outside the snapshot build context.",
					ExitCode: domain.ExitPolicyDenied,
				}
			}
		}
		if evalDockerfile, evalErr := filepath.EvalSymlinks(candidate); evalErr == nil {
			return evalDockerfile, nil
		}
	}
	return candidate, nil
}

func isWithinDir(baseDir, targetPath string) bool {
	rel, err := filepath.Rel(baseDir, targetPath)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func (client *Client) StreamLogs(ctx context.Context, id string, opts beetleruntime.LogOptions, out io.Writer) error {
	if err := validateContainerID(id); err != nil {
		return err
	}
	if out == nil {
		return usageError("log output writer must not be nil")
	}

	if opts.Tail < 0 {
		return usageError("log tail count must not be negative")
	}
	args := []string{"logs"}
	if opts.Follow {
		args = append(args, "-f")
	}
	if opts.Tail > 0 {
		args = append(args, "-n", strconv.Itoa(opts.Tail))
	} else if opts.SkipHistory {
		args = append(args, "-n", "0")
	}
	// Apple container 0.12.3 logs does not support -t or --since; both exit 64.
	args = append(args, id)

	result, err := client.runner.Run(ctx, CmdSpec{
		Name:   client.binaryPath,
		Args:   args,
		Stdout: out,
	})
	if err != nil {
		message := "container logs failed"
		if stderrText := strings.TrimSpace(string(result.Stderr)); stderrText != "" {
			message = stderrText
		}
		return &domain.AppError{
			Code:     "RUNTIME_COMMAND_FAILED",
			Message:  message,
			ExitCode: domain.ExitError,
			Err:      err,
		}
	}
	if result.ExitCode != 0 {
		return commandExitError("logs", result)
	}
	return nil
}
