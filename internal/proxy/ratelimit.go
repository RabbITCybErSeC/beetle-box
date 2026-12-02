package proxy

import (
	"math"
	"sync"
	"time"
)

// TokenBucketOption configures optional behavior on TokenBucket.
type TokenBucketOption func(*TokenBucket)

// TokenBucket enforces a per-sandbox sustained request rate with burst capacity.
type TokenBucket struct {
	ratePerMin int
	burst      int
	now        func() time.Time

	mu     sync.Mutex
	tokens float64
	last   time.Time
}

// WithClock overrides the clock function used by TokenBucket (for deterministic tests).
func WithClock(now func() time.Time) TokenBucketOption {
	return func(bucket *TokenBucket) {
		if now != nil {
			bucket.now = now
		}
	}
}

// WithBurst overrides the maximum burst capacity of TokenBucket.
func WithBurst(burst int) TokenBucketOption {
	return func(bucket *TokenBucket) {
		if burst > 0 {
			bucket.burst = burst
		}
	}
}

// NewTokenBucket creates a TokenBucket for ratePerMin requests per minute.
// Values <= 0 disable rate limiting (all requests allowed).
func NewTokenBucket(ratePerMin int, options ...TokenBucketOption) *TokenBucket {
	bucket := &TokenBucket{
		ratePerMin: ratePerMin,
		burst:      ratePerMin,
		now:        time.Now,
	}
	for _, opt := range options {
		if opt != nil {
			opt(bucket)
		}
	}
	if bucket.burst < 1 && ratePerMin > 0 {
		bucket.burst = 1
	}
	bucket.tokens = float64(bucket.burst)
	bucket.last = bucket.now()
	return bucket
}

// Allow consumes one token if available and reports whether the request may proceed.
func (bucket *TokenBucket) Allow() bool {
	if bucket.ratePerMin <= 0 {
		return true
	}

	bucket.mu.Lock()
	defer bucket.mu.Unlock()

	current := bucket.now()
	elapsed := current.Sub(bucket.last)
	if elapsed > 0 {
		refill := elapsed.Seconds() * (float64(bucket.ratePerMin) / 60.0)
		bucket.tokens = min(float64(bucket.burst), bucket.tokens+refill)
		bucket.last = current
	}

	if bucket.tokens < 1.0 {
		return false
	}
	bucket.tokens -= 1.0
	return true
}

// RetryAfterSeconds returns a whole-second Retry-After hint for 429 responses.
func (bucket *TokenBucket) RetryAfterSeconds() int {
	if bucket.ratePerMin <= 0 {
		return 0
	}
	seconds := int(math.Ceil(60.0 / float64(bucket.ratePerMin)))
	if seconds < 1 {
		return 1
	}
	return seconds
}
