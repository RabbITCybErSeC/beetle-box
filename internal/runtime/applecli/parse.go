package applecli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"regexp"
	"strings"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	beetleruntime "github.com/RabbITCybErSeC/beetle-box/internal/runtime"
)

var coreFoundationEpoch = time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)

type systemStatusJSON struct {
	Status           string `json:"status"`
	APIServerVersion string `json:"apiServerVersion"`
	AppRoot          string `json:"appRoot"`
	InstallRoot      string `json:"installRoot"`
}

type dfBucketJSON struct {
	SizeInBytes uint64 `json:"sizeInBytes"`
	Reclaimable uint64 `json:"reclaimable"`
	Active      int    `json:"active"`
	Total       int    `json:"total"`
}

type systemDFJSON struct {
	Images     dfBucketJSON `json:"images"`
	Containers dfBucketJSON `json:"containers"`
	Volumes    dfBucketJSON `json:"volumes"`
}

type imageRefJSON string

func (ref *imageRefJSON) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) > 0 && trimmed[0] == '"' {
		var value string
		if err := json.Unmarshal(trimmed, &value); err != nil {
			return err
		}
		*ref = imageRefJSON(value)
		return nil
	}
	var obj struct {
		Reference string `json:"reference"`
	}
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return err
	}
	*ref = imageRefJSON(obj.Reference)
	return nil
}

type containerConfigJSON struct {
	ID     string            `json:"id"`
	Image  imageRefJSON      `json:"image"`
	Labels map[string]string `json:"labels"`
}

type containerEntryJSON struct {
	Status        string              `json:"status"`
	StartedDate   float64             `json:"startedDate"`
	Configuration containerConfigJSON `json:"configuration"`
}

type containerStatsJSON struct {
	ID               string `json:"id"`
	CPUUsageUsec     uint64 `json:"cpuUsageUsec"`
	MemoryUsageBytes uint64 `json:"memoryUsageBytes"`
	MemoryLimitBytes uint64 `json:"memoryLimitBytes"`
	BlockReadBytes   uint64 `json:"blockReadBytes"`
	BlockWriteBytes  uint64 `json:"blockWriteBytes"`
	NumProcesses     uint64 `json:"numProcesses"`
}

func parseVersion(output string) string {
	fields := strings.Fields(output)
	for index, field := range fields {
		if strings.EqualFold(field, "version") && index+1 < len(fields) {
			return strings.TrimPrefix(fields[index+1], "v")
		}
	}
	if len(fields) > 0 {
		return strings.TrimPrefix(fields[0], "v")
	}
	return ""
}

func parseSystemStatus(data []byte) (systemStatusJSON, error) {
	var status systemStatusJSON
	if err := json.Unmarshal(data, &status); err != nil {
		return systemStatusJSON{}, fmt.Errorf("decode system status JSON: %w", err)
	}
	return status, nil
}

func parseContainerList(data []byte) ([]beetleruntime.ContainerInfo, error) {
	var entries []containerEntryJSON
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, fmt.Errorf("decode container list JSON: %w", err)
	}
	infos := make([]beetleruntime.ContainerInfo, 0, len(entries))
	for _, entry := range entries {
		infos = append(infos, toContainerInfo(entry))
	}
	return infos, nil
}

func toContainerInfo(entry containerEntryJSON) beetleruntime.ContainerInfo {
	var startedAt time.Time
	if entry.StartedDate > 0 && !math.IsNaN(entry.StartedDate) && !math.IsInf(entry.StartedDate, 0) {
		sec, frac := math.Modf(entry.StartedDate)
		startedAt = coreFoundationEpoch.Add(time.Duration(sec)*time.Second + time.Duration(math.Round(frac*1e9)))
	}
	return beetleruntime.ContainerInfo{
		ID:        entry.Configuration.ID,
		Name:      entry.Configuration.ID,
		Image:     string(entry.Configuration.Image),
		Phase:     normalizePhase(entry.Status),
		StartedAt: startedAt,
		Labels:    maps.Clone(entry.Configuration.Labels),
	}
}

func normalizePhase(status string) domain.SandboxPhase {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "running", "stopping":
		return domain.PhaseRunning
	case "stopped", "paused":
		return domain.PhaseStopped
	case "exited", "agent_exited":
		return domain.PhaseExited
	case "preparing", "creating", "starting":
		return domain.PhasePreparing
	case "failed":
		return domain.PhaseFailed
	default:
		return domain.PhaseUnknown
	}
}

func parseContainerStats(id string, data []byte) (beetleruntime.ResourceStats, error) {
	trimmed := bytes.TrimSpace(data)
	var raw containerStatsJSON
	if len(trimmed) > 0 && trimmed[0] == '[' {
		var list []containerStatsJSON
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return beetleruntime.ResourceStats{}, fmt.Errorf("decode container stats JSON: %w", err)
		}
		if len(list) == 0 {
			return beetleruntime.ResourceStats{}, fmt.Errorf("empty container stats response for %q", id)
		}
		raw = list[0]
	} else {
		if err := json.Unmarshal(trimmed, &raw); err != nil {
			return beetleruntime.ResourceStats{}, fmt.Errorf("decode container stats JSON: %w", err)
		}
	}

	containerID := raw.ID
	if containerID == "" {
		containerID = id
	}
	return beetleruntime.ResourceStats{
		ContainerID:      containerID,
		MemoryBytes:      raw.MemoryUsageBytes,
		MemoryLimitBytes: raw.MemoryLimitBytes,
		DiskBytes:        raw.BlockReadBytes + raw.BlockWriteBytes,
		Timestamp:        time.Now().UTC(),
	}, nil
}

func parseSystemDF(data []byte) (beetleruntime.DiskUsageReport, error) {
	var df systemDFJSON
	if err := json.Unmarshal(data, &df); err != nil {
		return beetleruntime.DiskUsageReport{}, fmt.Errorf("decode system df JSON: %w", err)
	}
	return beetleruntime.DiskUsageReport{
		ImagesBytes:     df.Images.SizeInBytes,
		ContainersBytes: df.Containers.SizeInBytes,
		VolumesBytes:    df.Volumes.SizeInBytes,
		TotalBytes:      df.Images.SizeInBytes + df.Containers.SizeInBytes + df.Volumes.SizeInBytes,
	}, nil
}

func parseImageDigest(output string) string {
	for _, field := range strings.Fields(output) {
		if strings.HasPrefix(field, "sha256:") {
			return strings.TrimRight(field, ",.;)")
		}
	}
	return ""
}

func isRuntimeExecFailure(stderr []byte) bool {
	trimmed := strings.TrimSpace(string(stderr))
	if trimmed == "" {
		return false
	}
	lower := strings.ToLower(trimmed)
	// Match specific Apple container CLI runtime errors rather than generic guest "Error:" lines.
	runtimePrefixes := []string{
		"error: notfound:",
		"error: invalidstate:",
		"error: get failed:",
		"error: internalerror:",
		"error: unavailable:",
		"error: unknown container",
		"error: unknown option",
		"error: no such container",
		"error: failed to exec",
		"error: failed to connect",
	}
	for _, prefix := range runtimePrefixes {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return strings.Contains(lower, "apiserver is not running") ||
		strings.Contains(lower, "cannot exec: container is not running") ||
		appleContainerStateError.MatchString(lower)
}

// appleContainerStateError matches Apple container CLI lifecycle errors such as
// `Error: container "sbx-1" is not running`, never generic guest "Error:" lines.
var appleContainerStateError = regexp.MustCompile(`^error: container \S+ (is not running|is not started|not found)`)
