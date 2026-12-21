package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

const (
	formatTable = "table"
	formatJSON  = "json"
	formatYAML  = "yaml"
)

type errorEnvelope struct {
	Code     string     `json:"code"`
	Message  string     `json:"message"`
	NextStep string     `json:"next_step,omitempty"`
	ExitCode int        `json:"exit_code"`
	Drift    *app.Drift `json:"drift,omitempty"`
}

func resolveFormat(jsonFlag bool, formatFlag string) (string, error) {
	norm := strings.ToLower(strings.TrimSpace(formatFlag))
	switch norm {
	case "", formatTable, formatJSON, formatYAML:
	default:
		return "", &domain.AppError{
			Code:     "INVALID_FORMAT",
			Message:  fmt.Sprintf("unsupported --format %q (expected table, json, or yaml)", formatFlag),
			ExitCode: domain.ExitUsage,
		}
	}
	if jsonFlag {
		return formatJSON, nil
	}
	if norm == "" {
		return formatTable, nil
	}
	return norm, nil
}

func renderOutput(w io.Writer, format string, quiet bool, value any, tableFn func(io.Writer) error) error {
	if quiet {
		return nil
	}
	switch format {
	case formatJSON:
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(value)
	case formatYAML:
		out, err := marshalYAML(value)
		if err != nil {
			return err
		}
		_, err = io.WriteString(w, out)
		return err
	default:
		if tableFn == nil {
			return nil
		}
		return tableFn(w)
	}
}

func renderError(w io.Writer, format string, err error, exitCode int) {
	if err == nil {
		return
	}
	env := errorEnvelope{
		Code:     "ERROR",
		Message:  err.Error(),
		ExitCode: exitCode,
	}
	var appErr *domain.AppError
	if errors.As(err, &appErr) && appErr != nil {
		if appErr.Code != "" {
			env.Code = appErr.Code
		}
		if appErr.Message != "" {
			env.Message = appErr.Message
		}
		env.NextStep = appErr.NextStep
	}
	var approval *app.DriftApprovalError
	if errors.As(err, &approval) {
		env.Drift = &approval.Drift
	}

	switch format {
	case formatJSON:
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		_ = enc.Encode(env)
		return
	case formatYAML:
		if out, yamlErr := marshalYAML(env); yamlErr == nil {
			_, _ = io.WriteString(w, out)
			return
		}
	}

	fmt.Fprintf(w, "[%s] %s\n", env.Code, env.Message)
	if env.Drift != nil {
		renderProfileDrift(w, *env.Drift)
	}
	if env.NextStep != "" {
		fmt.Fprintf(w, "Next step: %s\n", env.NextStep)
	}
}

func newTabWriter(w io.Writer) *tabwriter.Writer {
	return tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
}

// marshalYAML converts any JSON-serializable Go value into block-style YAML while
// preserving json struct tags and SecretValue redaction (the value round-trips through JSON).
// Strings are always double-quoted (Go escapes are valid YAML) so values like "true",
// "null", "007", or "-foo" keep their string type.
func marshalYAML(value any) (string, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var normalized any
	if err := dec.Decode(&normalized); err != nil {
		return "", err
	}
	var buf bytes.Buffer
	writeYAMLNode(&buf, normalized, 0)
	return buf.String(), nil
}

// writeYAMLNode writes node as a complete block starting at the current line.
func writeYAMLNode(buf *bytes.Buffer, node any, indent int) {
	prefix := strings.Repeat("  ", indent)
	switch typed := node.(type) {
	case map[string]any:
		if len(typed) == 0 {
			buf.WriteString(prefix + "{}\n")
			return
		}
		for _, key := range slices.Sorted(maps.Keys(typed)) {
			buf.WriteString(prefix + yamlKey(key) + ":")
			writeYAMLChild(buf, typed[key], indent+1)
		}
	case []any:
		if len(typed) == 0 {
			buf.WriteString(prefix + "[]\n")
			return
		}
		for _, item := range typed {
			buf.WriteString(prefix + "-")
			writeYAMLChild(buf, item, indent+1)
		}
	default:
		buf.WriteString(prefix + yamlScalar(node) + "\n")
	}
}

// writeYAMLChild writes the value after "key:" or "-": scalars and empty collections
// inline, non-empty collections as an indented block on the following lines.
func writeYAMLChild(buf *bytes.Buffer, child any, indent int) {
	switch typed := child.(type) {
	case map[string]any:
		if len(typed) == 0 {
			buf.WriteString(" {}\n")
			return
		}
	case []any:
		if len(typed) == 0 {
			buf.WriteString(" []\n")
			return
		}
	default:
		buf.WriteString(" " + yamlScalar(child) + "\n")
		return
	}
	buf.WriteString("\n")
	writeYAMLNode(buf, child, indent)
}

var plainYAMLKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*$`)

func yamlKey(key string) string {
	switch strings.ToLower(key) {
	case "true", "false", "null", "yes", "no", "on", "off", "y", "n", "~":
		return strconv.Quote(key)
	}
	if plainYAMLKey.MatchString(key) {
		return key
	}
	return strconv.Quote(key)
}

func yamlScalar(v any) string {
	switch typed := v.(type) {
	case nil:
		return "null"
	case bool:
		return strconv.FormatBool(typed)
	case json.Number:
		return typed.String()
	case string:
		return strconv.Quote(typed)
	default:
		return strconv.Quote(fmt.Sprint(v))
	}
}
