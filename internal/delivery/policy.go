// Package delivery sends queued messages to endpoints: claim, sign, POST,
// record, and schedule a retry or give up (docs/adr/0002, 0004).
package delivery

import (
	"math/rand/v2"
	"net/http"
	"strconv"
	"time"
)

// Backoff returns the delay before retry number n (n >= 1): exponential
// from base, capped at ceiling, with "equal jitter" so retries from many
// deliveries spread out but never collapse to zero delay.
func Backoff(n int, base, ceiling time.Duration, rnd func(int64) int64) time.Duration {
	if n < 1 {
		n = 1
	}
	d := base
	for i := 1; i < n && d < ceiling; i++ {
		d *= 2
	}
	if d > ceiling || d <= 0 {
		d = ceiling
	}
	half := int64(d / 2)
	return time.Duration(half + rnd(half+1))
}

// defaultRand is the jitter source used by workers.
// Jitter only spreads load; it needs no cryptographic randomness.
func defaultRand(n int64) int64 { return rand.Int64N(n) } //nolint:gosec // G404: not security-sensitive

// Verdict classifies one HTTP result.
type Verdict int

// Possible verdicts.
const (
	Success   Verdict = iota // 2xx
	Retry                    // try again later
	Permanent                // never retry
)

// Classify maps a response status to a verdict. Most failures are retried,
// because receivers usually fix a bad deploy within the retry window. 410
// Gone is the receiver saying "stop", so it is final.
func Classify(status int) Verdict {
	switch {
	case status >= 200 && status < 300:
		return Success
	case status == http.StatusGone:
		return Permanent
	default:
		return Retry
	}
}

// RetryAfter reads a Retry-After header in seconds (429/503), capped at ceiling.
// It returns 0 when the header is absent or not a number of seconds.
func RetryAfter(h http.Header, ceiling time.Duration) time.Duration {
	secs, err := strconv.Atoi(h.Get("Retry-After"))
	if err != nil || secs <= 0 {
		return 0
	}
	d := time.Duration(secs) * time.Second
	if d > ceiling {
		return ceiling
	}
	return d
}
