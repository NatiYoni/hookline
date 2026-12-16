package delivery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/NatiYoni/hookline/internal/config"
	"github.com/NatiYoni/hookline/internal/netguard"
	"github.com/NatiYoni/hookline/internal/signing"
	"github.com/NatiYoni/hookline/internal/store"
)

// maxStoredResponse bounds how much of a receiver's response body is kept.
const maxStoredResponse = 4 << 10

// Queue is the subset of the store the worker uses.
type Queue interface {
	ClaimDue(ctx context.Context, limit int, lease time.Duration) ([]store.Job, error)
	CompleteAttempt(ctx context.Context, job store.Job, a store.Attempt, out store.Outcome) error
}

// Worker claims due deliveries and sends them.
type Worker struct {
	queue  Queue
	cfg    config.WorkerConfig
	client *http.Client
	log    *slog.Logger
	now    func() time.Time
	rnd    func(int64) int64
}

// NewWorker builds a worker whose HTTP client enforces the network policy
// on every connection, including redirects (which are not followed).
func NewWorker(q Queue, cfg config.WorkerConfig, policy netguard.Policy, log *slog.Logger) *Worker {
	transport := &http.Transport{
		DialContext:           policy.Dialer().DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConnsPerHost:   4,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: cfg.RequestTimeout,
	}
	return &Worker{
		queue: q,
		cfg:   cfg,
		client: &http.Client{
			Transport: transport,
			Timeout:   cfg.RequestTimeout,
			// A redirect could point at a private address or leak the
			// signature to another host, so it counts as a failed attempt.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		log: log,
		now: time.Now,
		rnd: defaultRand,
	}
}

// Run polls for due deliveries until ctx is cancelled, then waits for
// in-flight attempts to finish (R8: graceful shutdown). Attempts are not cut
// off by shutdown; they are bounded by RequestTimeout instead.
func (w *Worker) Run(ctx context.Context) {
	sem := make(chan struct{}, w.cfg.Concurrency)
	var wg sync.WaitGroup
	defer wg.Wait()

	ticker := time.NewTicker(w.cfg.PollInterval)
	defer ticker.Stop()
	for {
		free := w.cfg.Concurrency - len(sem)
		claimed := 0
		if free > 0 {
			jobs, err := w.queue.ClaimDue(ctx, min(free, w.cfg.BatchSize), w.cfg.Lease)
			if err != nil && ctx.Err() == nil {
				w.log.Error("claim failed", "err", err)
			}
			claimed = len(jobs)
			for _, job := range jobs {
				sem <- struct{}{}
				wg.Add(1)
				go func() {
					defer func() { <-sem; wg.Done() }()
					w.process(context.WithoutCancel(ctx), job)
				}()
			}
		}
		// A full batch means more work is likely due: claim again at once.
		if claimed > 0 && claimed == min(free, w.cfg.BatchSize) {
			if ctx.Err() != nil {
				return
			}
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// RunOnce claims and processes one batch synchronously. Used by tests and
// handy for a one-shot drain.
func (w *Worker) RunOnce(ctx context.Context) (int, error) {
	jobs, err := w.queue.ClaimDue(ctx, w.cfg.BatchSize, w.cfg.Lease)
	if err != nil {
		return 0, err
	}
	for _, job := range jobs {
		w.process(ctx, job)
	}
	return len(jobs), nil
}

func (w *Worker) process(ctx context.Context, job store.Job) {
	log := w.log.With("delivery_id", job.DeliveryID, "message_id", job.MessageID, "attempt", job.AttemptNo)
	attempt, out := w.attempt(ctx, job)
	err := w.queue.CompleteAttempt(ctx, job, attempt, out)
	switch {
	case errors.Is(err, store.ErrLeaseLost):
		log.Warn("lease lost before result was saved; another worker owns the delivery")
	case err != nil:
		// The lease will expire and the delivery will be retried.
		log.Error("saving attempt failed", "err", err)
	default:
		log.Info("attempt finished", "status", out.Status, "http_status", attempt.StatusCode, "duration_ms", attempt.DurationMS)
	}
}

// attempt makes one HTTP call and decides what happens next.
func (w *Worker) attempt(ctx context.Context, job store.Job) (store.Attempt, store.Outcome) {
	start := w.now()
	a := store.Attempt{AttemptNo: job.AttemptNo, StartedAt: start}

	if job.EndpointDisabled {
		msg := "endpoint disabled"
		a.Error = &msg
		return a, store.Outcome{Status: "dead", Error: msg}
	}

	status, header, body, err := w.send(ctx, job, start)
	a.DurationMS = int(w.now().Sub(start).Milliseconds())
	if body != "" {
		a.ResponseBody = &body
	}

	var verdict Verdict
	var errText string
	if err != nil {
		verdict, errText = Retry, err.Error()
		if errors.Is(err, netguard.ErrBlocked) {
			verdict = Permanent
		}
		a.Error = &errText
	} else {
		a.StatusCode = &status
		verdict = Classify(status)
		if verdict != Success {
			errText = fmt.Sprintf("HTTP %d", status)
		}
	}
	return a, w.decide(job, verdict, errText, header)
}

// decide turns a verdict into an outcome, applying the attempt budget and
// retry window. R5, ADR-0004.
func (w *Worker) decide(job store.Job, v Verdict, errText string, h http.Header) store.Outcome {
	switch v {
	case Success:
		return store.Outcome{Status: "succeeded"}
	case Permanent:
		return store.Outcome{Status: "dead", Error: errText}
	}
	if job.WindowAttempt >= w.cfg.MaxAttempts {
		return store.Outcome{Status: "dead", Error: fmt.Sprintf("%s (gave up after %d attempts)", errText, job.WindowAttempt)}
	}
	delay := Backoff(job.WindowAttempt, w.cfg.BackoffBase, w.cfg.BackoffMax, w.rnd)
	if ra := RetryAfter(h, w.cfg.BackoffMax); ra > delay {
		delay = ra
	}
	retryAt := w.now().Add(delay)
	if retryAt.After(job.WindowStartedAt.Add(w.cfg.RetryWindow)) {
		return store.Outcome{Status: "dead", Error: errText + " (retry window exhausted)"}
	}
	return store.Outcome{Status: "pending", RetryAt: retryAt, Error: errText}
}

// envelope is the JSON body every endpoint receives.
type envelope struct {
	Type      string          `json:"type"`
	Timestamp time.Time       `json:"timestamp"`
	Data      json.RawMessage `json:"data"`
}

func (w *Worker) send(ctx context.Context, job store.Job, now time.Time) (int, http.Header, string, error) {
	secret, err := signing.ParseSecret(job.EndpointSecret)
	if err != nil {
		return 0, nil, "", err
	}
	body, err := json.Marshal(envelope{Type: job.EventType, Timestamp: job.MessageCreatedAt.UTC(), Data: job.Payload})
	if err != nil {
		return 0, nil, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, job.EndpointURL, bytes.NewReader(body))
	if err != nil {
		return 0, nil, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Hookline/0.1 (+https://github.com/NatiYoni/hookline)")
	secret.SetHeaders(req.Header, job.MessageID.String(), now, body)

	resp, err := w.client.Do(req)
	if err != nil {
		return 0, nil, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, maxStoredResponse))
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20)) // let the connection be reused
	return resp.StatusCode, resp.Header, cleanText(respBody), nil
}

// cleanText makes a receiver's response safe to store in a Postgres text
// column, which rejects NUL bytes and invalid UTF-8.
func cleanText(b []byte) string {
	return strings.ReplaceAll(strings.ToValidUTF8(string(b), "\uFFFD"), "\x00", "")
}
