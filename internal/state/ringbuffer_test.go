package state

import (
	"fmt"
	"slices"
	"sync"
	"testing"
)

func TestRingBufferBasicAndPartialLines(t *testing.T) {
	rb := NewRingBuffer(5)

	if got := rb.Snapshot(0); len(got) != 0 {
		t.Fatalf("empty Snapshot(0) = %v, want empty", got)
	}

	if _, err := rb.Write([]byte("alpha\nbet")); err != nil {
		t.Fatalf("Write 1 error = %v", err)
	}
	wantMid := []string{"alpha", "bet"}
	if got := rb.Snapshot(0); !slices.Equal(got, wantMid) {
		t.Fatalf("Snapshot mid = %v, want %v", got, wantMid)
	}

	if _, err := rb.Write([]byte("a\ngamma\n\ndelta\n")); err != nil {
		t.Fatalf("Write 2 error = %v", err)
	}
	wantAll := []string{"alpha", "beta", "gamma", "", "delta"}
	if got := rb.Snapshot(0); !slices.Equal(got, wantAll) {
		t.Fatalf("Snapshot all = %v, want %v", got, wantAll)
	}

	wantTail := []string{"", "delta"}
	if got := rb.Snapshot(2); !slices.Equal(got, wantTail) {
		t.Fatalf("Snapshot(2) = %v, want %v", got, wantTail)
	}
}

func TestRingBufferMaxLinesBound(t *testing.T) {
	rb := NewRingBuffer(3)

	if _, err := rb.Write([]byte("one\ntwo\nthree\nfour\n")); err != nil {
		t.Fatalf("Write error = %v", err)
	}
	want := []string{"two", "three", "four"}
	if got := rb.Snapshot(0); !slices.Equal(got, want) {
		t.Fatalf("Snapshot(0) = %v, want %v", got, want)
	}

	// Partial line should not cause Snapshot to exceed maxLines.
	if _, err := rb.Write([]byte("five-partial")); err != nil {
		t.Fatalf("Write partial error = %v", err)
	}
	wantWithPartial := []string{"three", "four", "five-partial"}
	if got := rb.Snapshot(0); !slices.Equal(got, wantWithPartial) {
		t.Fatalf("Snapshot with partial = %v, want %v", got, wantWithPartial)
	}

	if _, err := rb.Write([]byte("\n")); err != nil {
		t.Fatalf("Write newline error = %v", err)
	}
	wantCompleted := []string{"three", "four", "five-partial"}
	if got := rb.Snapshot(0); !slices.Equal(got, wantCompleted) {
		t.Fatalf("Snapshot completed = %v, want %v", got, wantCompleted)
	}

	// Zero capacity drops everything without panicking.
	zero := NewRingBuffer(0)
	if n, err := zero.Write([]byte("ignored\n")); err != nil || n != len("ignored\n") {
		t.Fatalf("zero.Write = (%d, %v), want (%d, nil)", n, err, len("ignored\n"))
	}
	if got := zero.Snapshot(10); len(got) != 0 {
		t.Fatalf("zero.Snapshot = %v, want empty", got)
	}
}

func TestRingBufferConcurrentReadersAndWriters(t *testing.T) {
	const capacity = 25
	rb := NewRingBuffer(capacity)

	var writerWG sync.WaitGroup
	var readerWG sync.WaitGroup
	done := make(chan struct{})

	for w := range 6 {
		writerWG.Add(1)
		go func(id int) {
			defer writerWG.Done()
			for i := range 250 {
				msg := fmt.Sprintf("worker-%d-msg-%d\n", id, i)
				mid := len(msg) / 2
				if _, err := rb.Write([]byte(msg[:mid])); err != nil {
					t.Errorf("Write part 1 error = %v", err)
				}
				if _, err := rb.Write([]byte(msg[mid:])); err != nil {
					t.Errorf("Write part 2 error = %v", err)
				}
			}
		}(w)
	}

	for range 4 {
		readerWG.Add(1)
		go func() {
			defer readerWG.Done()
			for {
				snap := rb.Snapshot(0)
				if len(snap) > capacity {
					t.Errorf("Snapshot(0) len = %d, want <= %d", len(snap), capacity)
				}
				tail := rb.Snapshot(10)
				if len(tail) > 10 {
					t.Errorf("Snapshot(10) len = %d, want <= 10", len(tail))
				}
				select {
				case <-done:
					return
				default:
				}
			}
		}()
	}

	writerWG.Wait()
	close(done)
	readerWG.Wait()

	final := rb.Snapshot(0)
	if len(final) != capacity {
		t.Fatalf("final Snapshot(0) len = %d, want %d", len(final), capacity)
	}
}

func TestRingBufferByteBoundAndCRLF(t *testing.T) {
	rb := NewRingBufferWithLimits(4, 16)

	// CRLF lines should trim trailing '\r'.
	if _, err := rb.Write([]byte("hello\r\nworld\r\n")); err != nil {
		t.Fatalf("Write CRLF error = %v", err)
	}
	if got := rb.Snapshot(0); !slices.Equal(got, []string{"hello", "world"}) {
		t.Fatalf("CRLF Snapshot = %q, want [hello world]", got)
	}

	// 1 MiB write with no newline must truncate to one bounded line and drop the rest.
	big := make([]byte, 1024*1024)
	for i := range big {
		big[i] = 'a'
	}
	if n, err := rb.Write(big); err != nil || n != len(big) {
		t.Fatalf("big Write = (%d, %v)", n, err)
	}
	// A subsequent newline ends drop mode and starts the next line cleanly.
	if _, err := rb.Write([]byte("still-dropped\nafter\n")); err != nil {
		t.Fatalf("Write after big error = %v", err)
	}

	snap := rb.Snapshot(0)
	want := []string{"hello", "world", "aaaaaaaaaaaaaaaa...[truncated]", "after"}
	if !slices.Equal(snap, want) {
		t.Fatalf("Snapshot after truncation = %q, want %q", snap, want)
	}
}

func TestRingBufferManySmallWritesLinear(t *testing.T) {
	rb := NewRingBufferWithLimits(4, 64)
	one := []byte{'x'}
	for range 100_000 {
		if _, err := rb.Write(one); err != nil {
			t.Fatalf("Write error = %v", err)
		}
	}
	snap := rb.Snapshot(0)
	if len(snap) != 1 || len(snap[0]) > 64+len(truncatedSuffix) {
		t.Fatalf("unexpected bounded snapshot: len=%d lineLen=%d", len(snap), len(snap[0]))
	}
}
