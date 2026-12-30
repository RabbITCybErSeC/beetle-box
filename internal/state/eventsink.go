package state

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

var _ EventSink = (*FileEventSink)(nil)

const (
	// DefaultMaxEvents caps the number of retained events per sandbox in events.jsonl.
	DefaultMaxEvents = 1000
	// DefaultMaxEventFileBytes caps the total size of events.jsonl per sandbox (1 MiB).
	DefaultMaxEventFileBytes = 1 << 20
	// DefaultMaxEventLineBytes caps any single serialized JSONL event line (16 KiB).
	DefaultMaxEventLineBytes = 16 * 1024
	// DefaultMaxEventMessageBytes caps Event.Message before truncation (4 KiB).
	DefaultMaxEventMessageBytes = 4 * 1024
	maxMetaFieldBytes           = 256

	redactedText = "[REDACTED]"
)

var sensitiveFieldKeywords = []string{
	"secret",
	"token",
	"password",
	"passwd",
	"apikey",
	"authorization",
	"authheader",
	"credential",
	"privatekey",
	"cookie",
	"session",
	"bearer",
	"accesskey",
}

var keyNormalizer = strings.NewReplacer("-", "", "_", "")

type subscriber struct {
	ch chan Event
}

// EventSinkOption configures a FileEventSink.
type EventSinkOption func(*FileEventSink)

// WithMaxEvents sets the maximum number of retained events per sandbox.
func WithMaxEvents(n int) EventSinkOption {
	return func(s *FileEventSink) {
		if n > 0 {
			s.maxEvents = n
		}
	}
}

// WithMaxBytes sets the maximum total byte size of events.jsonl per sandbox.
func WithMaxBytes(n int) EventSinkOption {
	return func(s *FileEventSink) {
		if n > 0 {
			s.maxBytes = n
		}
	}
}

// WithMaxLineBytes sets the maximum byte size of a single serialized JSONL event line.
func WithMaxLineBytes(n int) EventSinkOption {
	return func(s *FileEventSink) {
		if n > 0 {
			s.maxLineBytes = n
		}
	}
}

// WithRedactedValues registers literal secret strings to scrub from all events.
func WithRedactedValues(values ...string) EventSinkOption {
	return func(s *FileEventSink) {
		for _, v := range values {
			if v != "" {
				s.redactedLiterals = append(s.redactedLiterals, v)
			}
		}
	}
}

// FileEventSink persists redacted, bounded JSONL events under
// <baseDir>/sandboxes/<sandboxID>/events.jsonl and fans out live updates
// to in-process subscribers (BB-07, BB-09, BB-10, G4).
type FileEventSink struct {
	baseDir         string
	maxEvents       int
	maxBytes        int
	maxLineBytes    int
	maxMessageBytes int
	locks           *lockRegistry

	redactMu         sync.RWMutex
	redactedLiterals []string

	subMu sync.RWMutex
	subs  map[string][]*subscriber
}

// NewFileEventSink constructs a FileEventSink rooted at baseDir.
func NewFileEventSink(baseDir string, opts ...EventSinkOption) (*FileEventSink, error) {
	if strings.TrimSpace(baseDir) == "" {
		return nil, &domain.AppError{
			Code:     "INVALID_BASE_DIR",
			Message:  "event sink base directory must not be empty",
			ExitCode: domain.ExitUsage,
		}
	}
	s := &FileEventSink{
		baseDir:         filepath.Clean(baseDir),
		maxEvents:       DefaultMaxEvents,
		maxBytes:        DefaultMaxEventFileBytes,
		maxLineBytes:    DefaultMaxEventLineBytes,
		maxMessageBytes: DefaultMaxEventMessageBytes,
		locks:           newLockRegistry(),
		subs:            make(map[string][]*subscriber),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s, nil
}

// RegisterSecret adds a SecretValue's raw text to the sink's literal redaction list.
func (s *FileEventSink) RegisterSecret(sec domain.SecretValue) {
	raw := sec.Expose()
	if raw == "" {
		return
	}
	s.redactMu.Lock()
	defer s.redactMu.Unlock()
	for _, existing := range s.redactedLiterals {
		if existing == raw {
			return
		}
	}
	s.redactedLiterals = append(s.redactedLiterals, raw)
}

// Append redacts, caps, persists, and broadcasts an Event for ev.SandboxID.
func (s *FileEventSink) Append(ctx context.Context, ev Event) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validateSandboxID(ev.SandboxID); err != nil {
		return err
	}
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}

	sanitized, line, err := s.prepareEvent(ev)
	if err != nil {
		return err
	}

	mu := s.locks.get(ev.SandboxID)
	if err := acquireInProcessLock(ctx, mu, true); err != nil {
		return err
	}

	dir := s.sandboxDir(ev.SandboxID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		mu.Unlock()
		return fmt.Errorf("create event directory: %w", err)
	}

	flockFile, err := acquireFlock(ctx, filepath.Join(dir, "events.lock"), true)
	if err != nil {
		mu.Unlock()
		return err
	}

	eventsPath := filepath.Join(dir, "events.jsonl")
	err = s.appendAndTrimLocked(eventsPath, line)
	releaseFlock(flockFile)
	mu.Unlock()
	if err != nil {
		return err
	}

	s.broadcast(sanitized)
	return nil
}

// Tail reads up to limit most recent events for sandboxID in chronological order.
// If limit <= 0, all retained events are returned.
func (s *FileEventSink) Tail(ctx context.Context, sandboxID string, limit int) ([]Event, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateSandboxID(sandboxID); err != nil {
		return nil, err
	}

	mu := s.locks.get(sandboxID)
	if err := acquireInProcessLock(ctx, mu, false); err != nil {
		return nil, err
	}
	defer mu.RUnlock()

	dir := s.sandboxDir(sandboxID)
	eventsPath := filepath.Join(dir, "events.jsonl")
	if _, err := os.Stat(eventsPath); os.IsNotExist(err) {
		return []Event{}, nil
	}

	flockFile, err := acquireFlock(ctx, filepath.Join(dir, "events.lock"), false)
	if err != nil {
		if os.IsNotExist(err) {
			return []Event{}, nil
		}
		return nil, err
	}
	defer releaseFlock(flockFile)

	f, err := os.Open(eventsPath)
	if os.IsNotExist(err) {
		return []Event{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open events.jsonl: %w", err)
	}
	defer f.Close()

	events := make([]Event, 0)
	scanner := bufio.NewScanner(f)
	bufCap := max(s.maxLineBytes+4096, 64*1024)
	scanner.Buffer(make([]byte, 4096), bufCap)

	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var ev Event
		if err := json.Unmarshal(line, &ev); err != nil {
			return nil, &domain.AppError{
				Code:     "EVENTS_CORRUPT",
				Message:  fmt.Sprintf("corrupt event line for sandbox %q", sandboxID),
				ExitCode: domain.ExitError,
				Err:      err,
			}
		}
		events = append(events, ev)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("scan events.jsonl: %w", err)
	}

	if limit > 0 && len(events) > limit {
		events = events[len(events)-limit:]
	}
	return events, nil
}

// Subscribe returns a channel that receives redacted live events for sandboxID
// until ctx is cancelled. Slow subscribers never block Append.
func (s *FileEventSink) Subscribe(ctx context.Context, sandboxID string) (<-chan Event, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateSandboxID(sandboxID); err != nil {
		return nil, err
	}

	sub := &subscriber{ch: make(chan Event, 64)}

	s.subMu.Lock()
	s.subs[sandboxID] = append(s.subs[sandboxID], sub)
	s.subMu.Unlock()

	go func() {
		<-ctx.Done()
		s.removeSubscriber(sandboxID, sub)
	}()

	return sub.ch, nil
}

func (s *FileEventSink) removeSubscriber(sandboxID string, target *subscriber) {
	s.subMu.Lock()
	defer s.subMu.Unlock()

	list := s.subs[sandboxID]
	for i, sub := range list {
		if sub == target {
			list[i] = list[len(list)-1]
			list = list[:len(list)-1]
			if len(list) == 0 {
				delete(s.subs, sandboxID)
			} else {
				s.subs[sandboxID] = list
			}
			close(target.ch)
			return
		}
	}
}

func (s *FileEventSink) broadcast(ev Event) {
	s.subMu.RLock()
	defer s.subMu.RUnlock()

	for _, sub := range s.subs[ev.SandboxID] {
		select {
		case sub.ch <- ev:
		default:
		}
	}
}

func (s *FileEventSink) appendAndTrimLocked(eventsPath string, newLine []byte) error {
	var lines [][]byte
	raw, err := os.ReadFile(eventsPath)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read events.jsonl: %w", err)
	}
	if len(raw) > 0 {
		for _, part := range bytes.Split(raw, []byte{'\n'}) {
			trimmed := bytes.TrimSpace(part)
			if len(trimmed) > 0 {
				lines = append(lines, trimmed)
			}
		}
	}

	lines = append(lines, newLine)

	totalBytes := 0
	for _, l := range lines {
		totalBytes += len(l) + 1 // + '\n'
	}

	for len(lines) > 1 && (len(lines) > s.maxEvents || totalBytes > s.maxBytes) {
		totalBytes -= len(lines[0]) + 1
		lines = lines[1:]
	}

	var buf bytes.Buffer
	buf.Grow(totalBytes)
	for _, l := range lines {
		buf.Write(l)
		buf.WriteByte('\n')
	}

	return writeFileAtomic(eventsPath, buf.Bytes(), 0o600)
}

func (s *FileEventSink) prepareEvent(ev Event) (Event, []byte, error) {
	literals := s.snapshotLiterals()

	sanitizedFields, err := sanitizeFields(ev.Fields, literals)
	if err != nil {
		return Event{}, nil, err
	}

	sanitized := Event{
		ID:        truncateText(s.scrubString(ev.ID, literals), maxMetaFieldBytes),
		SandboxID: ev.SandboxID,
		Timestamp: ev.Timestamp,
		Level:     truncateText(s.scrubString(ev.Level, literals), maxMetaFieldBytes),
		Source:    truncateText(s.scrubString(ev.Source, literals), maxMetaFieldBytes),
		Kind:      truncateText(s.scrubString(ev.Kind, literals), maxMetaFieldBytes),
		Message:   truncateText(s.scrubString(ev.Message, literals), s.maxMessageBytes),
		Fields:    sanitizedFields,
	}

	lineCap := min(s.maxLineBytes, s.maxBytes)
	data, err := json.Marshal(sanitized)
	if err != nil {
		return Event{}, nil, &domain.AppError{
			Code:     "EVENT_MARSHAL_FAILED",
			Message:  "failed to marshal sanitized event",
			ExitCode: domain.ExitError,
			Err:      err,
		}
	}

	if len(data)+1 > lineCap && len(sanitized.Message) > 0 {
		overage := len(data) + 1 - lineCap
		targetMsgLen := max(0, len(sanitized.Message)-overage-len(truncatedSuffix))
		sanitized.Message = truncateText(sanitized.Message, targetMsgLen)
		data, err = json.Marshal(sanitized)
		if err != nil {
			return Event{}, nil, fmt.Errorf("marshal truncated event: %w", err)
		}
	}

	if len(data)+1 > lineCap && sanitized.Fields != nil {
		sanitized.Fields = map[string]any{"_truncated": true}
		data, err = json.Marshal(sanitized)
		if err != nil {
			return Event{}, nil, fmt.Errorf("marshal compact event: %w", err)
		}
	}

	if len(data)+1 > lineCap {
		return Event{}, nil, &domain.AppError{
			Code:     "EVENT_TOO_LARGE",
			Message:  fmt.Sprintf("serialized event exceeds %d byte cap", lineCap),
			ExitCode: domain.ExitError,
		}
	}

	return sanitized, data, nil
}

func (s *FileEventSink) snapshotLiterals() []string {
	s.redactMu.RLock()
	defer s.redactMu.RUnlock()
	if len(s.redactedLiterals) == 0 {
		return nil
	}
	out := make([]string, len(s.redactedLiterals))
	copy(out, s.redactedLiterals)
	return out
}

func (s *FileEventSink) scrubString(val string, literals []string) string {
	return scrubLiterals(val, literals)
}

func (s *FileEventSink) sandboxDir(sandboxID string) string {
	return filepath.Join(s.baseDir, "sandboxes", sandboxID)
}

func scrubLiterals(val string, literals []string) string {
	for _, lit := range literals {
		if lit != "" && strings.Contains(val, lit) {
			val = strings.ReplaceAll(val, lit, redactedText)
		}
	}
	return val
}

func sanitizeFields(fields map[string]any, literals []string) (map[string]any, error) {
	if fields == nil {
		return nil, nil
	}

	preScrubbed := preScrubBytes(fields, literals)
	rawJSON, err := json.Marshal(preScrubbed)
	if err != nil {
		return nil, &domain.AppError{
			Code:     "EVENT_FIELDS_INVALID",
			Message:  "failed to marshal event fields for redaction",
			ExitCode: domain.ExitError,
			Err:      err,
		}
	}

	var decoded any
	dec := json.NewDecoder(bytes.NewReader(rawJSON))
	dec.UseNumber()
	if err := dec.Decode(&decoded); err != nil {
		return nil, &domain.AppError{
			Code:     "EVENT_FIELDS_INVALID",
			Message:  "failed to decode event fields for redaction",
			ExitCode: domain.ExitError,
			Err:      err,
		}
	}

	scrubbed, ok := sanitizeDecoded(decoded, literals).(map[string]any)
	if !ok {
		return nil, &domain.AppError{
			Code:     "EVENT_FIELDS_INVALID",
			Message:  "unexpected event fields structure after redaction",
			ExitCode: domain.ExitError,
		}
	}
	return scrubbed, nil
}

// preScrubBytes converts []byte values into scrubbed strings before json.Marshal
// so raw secret bytes are never base64-encoded into JSON.
func preScrubBytes(v any, literals []string) any {
	switch val := v.(type) {
	case []byte:
		return scrubLiterals(string(val), literals)
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, item := range val {
			if isSensitiveKey(k) {
				out[scrubLiterals(k, literals)] = redactedText
				continue
			}
			out[scrubLiterals(k, literals)] = preScrubBytes(item, literals)
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = preScrubBytes(item, literals)
		}
		return out
	default:
		return v
	}
}

func sanitizeDecoded(v any, literals []string) any {
	switch val := v.(type) {
	case string:
		return scrubLiterals(val, literals)
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, item := range val {
			cleanKey := scrubLiterals(k, literals)
			if isSensitiveKey(k) {
				out[cleanKey] = redactedText
				continue
			}
			out[cleanKey] = sanitizeDecoded(item, literals)
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = sanitizeDecoded(item, literals)
		}
		return out
	default:
		return v
	}
}

func isSensitiveKey(key string) bool {
	norm := keyNormalizer.Replace(strings.ToLower(key))
	// Session identifiers are audit metadata, not credentials; token-bearing
	// fields such as session_token remain redacted.
	if norm == "sessionid" {
		return false
	}
	for _, kw := range sensitiveFieldKeywords {
		if strings.Contains(norm, kw) {
			return true
		}
	}
	return false
}

func truncateText(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	if maxBytes <= len(truncatedSuffix) {
		return s[:maxBytes]
	}
	return s[:maxBytes-len(truncatedSuffix)] + truncatedSuffix
}
