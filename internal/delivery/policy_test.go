package delivery

import (
	"net/http"
	"testing"
	"time"
)

func TestBackoffGrowsAndCaps(t *testing.T) {
	base, ceiling := 5*time.Second, time.Minute
	lower := func(int64) int64 { return 0 }
	clamp := func(n int64) int64 { return n - 1 }

	tests := []struct {
		n        int
		min, max time.Duration
	}{
		{0, 2500 * time.Millisecond, 5 * time.Second},
		{1, 2500 * time.Millisecond, 5 * time.Second},
		{2, 5 * time.Second, 10 * time.Second},
		{3, 10 * time.Second, 20 * time.Second},
		{5, 30 * time.Second, time.Minute}, // 80s capped to 60s
		{50, 30 * time.Second, time.Minute},
	}
	for _, tt := range tests {
		if got := Backoff(tt.n, base, ceiling, lower); got != tt.min {
			t.Errorf("Backoff(%d) low = %v, want %v", tt.n, got, tt.min)
		}
		if got := Backoff(tt.n, base, ceiling, clamp); got != tt.max {
			t.Errorf("Backoff(%d) high = %v, want %v", tt.n, got, tt.max)
		}
	}
	for i := 0; i < 1000; i++ {
		if d := Backoff(4, base, ceiling, defaultRand); d < 20*time.Second || d > 40*time.Second {
			t.Fatalf("Backoff(4) = %v, out of [20s, 40s]", d)
		}
	}
}

func TestClassify(t *testing.T) {
	tests := map[int]Verdict{
		200: Success, 204: Success, 299: Success,
		301: Retry, 400: Retry, 401: Retry, 404: Retry, 429: Retry, 500: Retry, 503: Retry,
		410: Permanent,
	}
	for code, want := range tests {
		if got := Classify(code); got != want {
			t.Errorf("Classify(%d) = %v, want %v", code, got, want)
		}
	}
}

func TestRetryAfter(t *testing.T) {
	h := func(v string) http.Header { return http.Header{"Retry-After": []string{v}} }
	if got := RetryAfter(h("30"), time.Hour); got != 30*time.Second {
		t.Errorf("got %v", got)
	}
	if got := RetryAfter(h("99999"), time.Minute); got != time.Minute {
		t.Errorf("cap: got %v", got)
	}
	for _, v := range []string{"", "-1", "Wed, 21 Oct 2015 07:28:00 GMT"} {
		if got := RetryAfter(h(v), time.Hour); got != 0 {
			t.Errorf("RetryAfter(%q) = %v, want 0", v, got)
		}
	}
}
