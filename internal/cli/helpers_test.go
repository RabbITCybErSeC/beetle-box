package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
)

func TestParseSandboxRefTreatsPathsAsHost(t *testing.T) {
	cases := []struct {
		raw       string
		wantID    string
		wantPath  string
		isSandbox bool
	}{
		{"sbx-1:out/report.txt", "sbx-1", "out/report.txt", true},
		{"sbx-1:/workspace/a", "sbx-1", "/workspace/a", true},
		{"/tmp/a:b/f", "", "", false},
		{"./x:y", "", "", false},
		{"dir/f:1", "", "", false},
		{"plain.txt", "", "", false},
	}
	for _, testCase := range cases {
		id, guestPath, ok := parseSandboxRef(testCase.raw)
		if id != testCase.wantID || guestPath != testCase.wantPath || ok != testCase.isSandbox {
			t.Fatalf("parseSandboxRef(%q) = (%q, %q, %v)", testCase.raw, id, guestPath, ok)
		}
	}
}

func TestGuestWorkspacePath(t *testing.T) {
	good := map[string]string{
		"out/report.txt":            "/workspace/out/report.txt",
		"/workspace/out/report.txt": "/workspace/out/report.txt",
		"sub":                       "/workspace/sub",
	}
	for raw, want := range good {
		if got, err := guestWorkspacePath(raw, false); err != nil || got != want {
			t.Fatalf("guestWorkspacePath(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}
	for _, raw := range []string{"/etc/passwd", "../x", "/workspace/../etc", "/workspace"} {
		if _, err := guestWorkspacePath(raw, false); err == nil {
			t.Fatalf("guestWorkspacePath(%q) accepted", raw)
		}
	}
	if got, err := guestWorkspacePath("", true); err != nil || got != "/workspace" {
		t.Fatalf("copy-in default dest = %q, %v", got, err)
	}
}

func TestSplitHostOutTarget(t *testing.T) {
	dir := t.TempDir()
	root, rel, err := splitHostOutTarget(dir, "report.txt")
	if err != nil || root != dir || rel != "report.txt" {
		t.Fatalf("existing dir: (%q, %q, %v)", root, rel, err)
	}
	file := filepath.Join(dir, "existing.txt")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	root, rel, err = splitHostOutTarget(file, "report.txt")
	if err != nil || root != dir || rel != "existing.txt" {
		t.Fatalf("file target: (%q, %q, %v)", root, rel, err)
	}
}

func TestActiveFormatStopsAtDoubleDash(t *testing.T) {
	if got := activeFormat([]string{"exec", "sbx", "--", "curl", "--json"}); got != formatTable {
		t.Fatalf("activeFormat read guest flag: %q", got)
	}
	if got := activeFormat([]string{"inspect", "x", "--format", "YAML"}); got != formatYAML {
		t.Fatalf("activeFormat = %q, want yaml", got)
	}
}

func TestMarshalYAMLKeepsStringTypes(t *testing.T) {
	out, err := marshalYAML(map[string]any{
		"flag":    "true",
		"nothing": "null",
		"octal":   "007",
		"dash":    "-foo",
		"sha":     "12345e67",
		"a key":   1,
		"yes":     false,
		"list":    []string{"x"},
		"empty":   map[string]string{},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`flag: "true"`, `nothing: "null"`, `octal: "007"`, `dash: "-foo"`, `sha: "12345e67"`,
		`"a key": 1`, `"yes": false`, "list:\n  - \"x\"", "empty: {}",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("YAML missing %q:\n%s", want, out)
		}
	}
}

func TestRenderErrorYAML(t *testing.T) {
	var buf strings.Builder
	renderError(&buf, formatYAML, usageError("bad"), 2)
	if !strings.Contains(buf.String(), `code: "INVALID_USAGE"`) {
		t.Fatalf("YAML error output = %q", buf.String())
	}
}

func TestSandboxViewTextShowsLimitsAndSourceOrUnknown(t *testing.T) {
	for _, testCase := range []struct {
		name string
		view app.SandboxView
		want []string
	}{
		{"recorded", app.SandboxView{CPUs: 2, MemoryMB: 1024, SourceRepo: "/src/api"}, []string{"CPUS: 2", "MEMORY: 1024 MB", "SOURCE: /src/api"}},
		{"older record", app.SandboxView{}, []string{"CPUS: unknown", "MEMORY: unknown", "SOURCE: unknown"}},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			var output bytes.Buffer
			if err := renderSandboxView(&output, "table", false, testCase.view); err != nil {
				t.Fatal(err)
			}
			var lines []string
			for _, line := range strings.Split(output.String(), "\n") {
				lines = append(lines, strings.Join(strings.Fields(line), " "))
			}
			for _, want := range testCase.want {
				if !slices.Contains(lines, want) {
					t.Errorf("missing %q in:\n%s", want, output.String())
				}
			}
		})
	}
}
