package state

import (
	"bytes"
	"sync"
)

var _ LogRingBuffer = (*RingBuffer)(nil)

// DefaultMaxLineBytes caps any single buffered log line so a stream without
// newlines cannot grow memory without bound (BB-09, BB-10).
const DefaultMaxLineBytes = 16 * 1024

const truncatedSuffix = "...[truncated]"

// RingBuffer is a thread-safe, line- and byte-bounded buffer for streaming logs.
type RingBuffer struct {
	mu           sync.Mutex
	maxLines     int
	maxLineBytes int
	lines        []string
	head         int
	count        int
	partial      []byte
	dropping     bool // true after truncating an overlong line until next '\n'
}

// NewRingBuffer creates a RingBuffer retaining at most maxLines lines, each
// capped at DefaultMaxLineBytes bytes.
func NewRingBuffer(maxLines int) *RingBuffer {
	return NewRingBufferWithLimits(maxLines, DefaultMaxLineBytes)
}

// NewRingBufferWithLimits creates a RingBuffer with explicit line and per-line byte caps.
func NewRingBufferWithLimits(maxLines, maxLineBytes int) *RingBuffer {
	if maxLines < 0 {
		maxLines = 0
	}
	if maxLineBytes <= 0 {
		maxLineBytes = DefaultMaxLineBytes
	}
	var lines []string
	if maxLines > 0 {
		lines = make([]string, maxLines)
	}
	return &RingBuffer{
		maxLines:     maxLines,
		maxLineBytes: maxLineBytes,
		lines:        lines,
	}
}

// Write appends p to the buffer in O(len(p)) time, splitting lines on '\n',
// stripping trailing '\r', and truncating overlong lines to maxLineBytes.
func (r *RingBuffer) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	if r.maxLines == 0 {
		return len(p), nil
	}

	rest := p
	for len(rest) > 0 {
		nl := bytes.IndexByte(rest, '\n')
		if r.dropping {
			if nl < 0 {
				break
			}
			r.dropping = false
			rest = rest[nl+1:]
			continue
		}

		var chunk []byte
		hasNewline := nl >= 0
		if hasNewline {
			chunk = rest[:nl]
			rest = rest[nl+1:]
		} else {
			chunk = rest
			rest = nil
		}

		avail := r.maxLineBytes - len(r.partial)
		if len(chunk) > avail {
			r.partial = append(r.partial, chunk[:avail]...)
			line := string(bytes.TrimSuffix(r.partial, []byte{'\r'})) + truncatedSuffix
			r.pushLineLocked(line)
			r.partial = r.partial[:0]
			if !hasNewline {
				r.dropping = true
			}
			continue
		}

		r.partial = append(r.partial, chunk...)
		if hasNewline {
			line := string(bytes.TrimSuffix(r.partial, []byte{'\r'}))
			r.pushLineLocked(line)
			r.partial = r.partial[:0]
		}
	}

	return len(p), nil
}

// Snapshot returns up to maxLines most recent lines in chronological order.
// If maxLines <= 0, all buffered lines (up to the ring capacity) are returned.
func (r *RingBuffer) Snapshot(maxLines int) []string {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.maxLines == 0 {
		return []string{}
	}

	total := r.count
	hasPartial := len(r.partial) > 0
	if hasPartial {
		total++
	}
	if total == 0 {
		return []string{}
	}

	dropOldest := 0
	if total > r.maxLines {
		dropOldest = total - r.maxLines
	}

	availableCompleted := r.count - dropOldest
	if availableCompleted < 0 {
		availableCompleted = 0
	}

	lines := make([]string, 0, availableCompleted+1)
	for i := dropOldest; i < r.count; i++ {
		idx := (r.head + i) % r.maxLines
		lines = append(lines, r.lines[idx])
	}
	if hasPartial {
		lines = append(lines, string(bytes.TrimSuffix(r.partial, []byte{'\r'})))
	}

	if maxLines > 0 && len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}

	out := make([]string, len(lines))
	copy(out, lines)
	return out
}

func (r *RingBuffer) pushLineLocked(line string) {
	if r.count < r.maxLines {
		idx := (r.head + r.count) % r.maxLines
		r.lines[idx] = line
		r.count++
		return
	}
	r.lines[r.head] = line
	r.head = (r.head + 1) % r.maxLines
}
