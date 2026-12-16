package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Job is a claimed delivery with everything a worker needs to send it.
type Job struct {
	DeliveryID uuid.UUID
	LeaseToken uuid.UUID
	// AttemptNo numbers this attempt across the delivery's whole life.
	AttemptNo int
	// WindowAttempt numbers it within the current retry budget (1-based).
	WindowAttempt   int
	WindowStartedAt time.Time

	MessageID        uuid.UUID
	EventType        string
	Payload          json.RawMessage
	MessageCreatedAt time.Time

	EndpointURL      string
	EndpointSecret   string
	EndpointDisabled bool
}

// ClaimDue leases up to limit due deliveries for lease. Rows are claimed
// with FOR UPDATE SKIP LOCKED, so concurrent workers never claim the same
// row (R1). The lease is stored in next_attempt_at: if the worker dies, the
// row becomes due again when the lease expires.
func (s *Store) ClaimDue(ctx context.Context, limit int, lease time.Duration) ([]Job, error) {
	rows, err := s.pool.Query(ctx, `
		WITH due AS (
			SELECT id FROM deliveries
			WHERE status = 'pending' AND next_attempt_at <= now()
			ORDER BY next_attempt_at
			LIMIT $1
			FOR UPDATE SKIP LOCKED
		)
		UPDATE deliveries d SET
			attempt_count   = d.attempt_count + 1,
			lease_token     = gen_random_uuid(),
			next_attempt_at = now() + make_interval(secs => $2),
			updated_at      = now()
		FROM due, messages m, endpoints e
		WHERE d.id = due.id AND m.id = d.message_id AND e.id = d.endpoint_id
		RETURNING d.id, d.lease_token, d.attempt_count, d.attempt_count - d.window_attempt_base,
			d.window_started_at, m.id, m.event_type, m.payload, m.created_at,
			e.url, e.secret, e.disabled_at IS NOT NULL`,
		limit, lease.Seconds())
	if err != nil {
		return nil, fmt.Errorf("store: claim: %w", err)
	}
	jobs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Job, error) {
		var j Job
		err := r.Scan(&j.DeliveryID, &j.LeaseToken, &j.AttemptNo, &j.WindowAttempt,
			&j.WindowStartedAt, &j.MessageID, &j.EventType, &j.Payload, &j.MessageCreatedAt,
			&j.EndpointURL, &j.EndpointSecret, &j.EndpointDisabled)
		return j, err
	})
	if err != nil {
		return nil, fmt.Errorf("store: claim: %w", err)
	}
	return jobs, nil
}

// Attempt is the record of one HTTP call.
type Attempt struct {
	AttemptNo    int       `json:"attempt_no"`
	StartedAt    time.Time `json:"started_at"`
	DurationMS   int       `json:"duration_ms"`
	StatusCode   *int      `json:"status_code,omitempty"`
	Error        *string   `json:"error,omitempty"`
	ResponseBody *string   `json:"response_body,omitempty"`
}

// Outcome is what happens to a delivery after an attempt.
type Outcome struct {
	// Status is "succeeded", "pending" (retry at RetryAt) or "dead".
	Status  string
	RetryAt time.Time
	Error   string
}

// CompleteAttempt records an attempt and applies its outcome, but only if
// the worker still holds the lease. Otherwise it returns ErrLeaseLost and
// changes nothing, so a slow worker can never overwrite a newer result.
func (s *Store) CompleteAttempt(ctx context.Context, job Job, a Attempt, out Outcome) error {
	var errText *string
	if out.Error != "" {
		errText = &out.Error
	}
	var retryAt any
	if out.Status == "pending" {
		retryAt = out.RetryAt
	}
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE deliveries SET
				status          = $3::delivery_status,
				next_attempt_at = COALESCE($4::timestamptz, next_attempt_at),
				lease_token     = NULL,
				last_error      = $5,
				updated_at      = now(),
				completed_at    = CASE WHEN $3 = 'pending' THEN NULL ELSE now() END
			WHERE id = $1 AND lease_token = $2 AND status = 'pending'`,
			job.DeliveryID, job.LeaseToken, out.Status, retryAt, errText)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrLeaseLost
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO attempts (id, delivery_id, attempt_no, started_at, duration_ms, status_code, error, response_body)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
			uuid.New(), job.DeliveryID, job.AttemptNo, a.StartedAt, a.DurationMS, a.StatusCode, a.Error, a.ResponseBody)
		return err
	})
	if errors.Is(err, ErrLeaseLost) {
		return err
	}
	if err != nil {
		return fmt.Errorf("store: complete attempt: %w", err)
	}
	return nil
}

// ListAttempts returns a delivery's attempts, oldest first.
func (s *Store) ListAttempts(ctx context.Context, tenantID, deliveryID uuid.UUID) ([]Attempt, error) {
	var exists bool
	if err := s.pool.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM deliveries WHERE tenant_id = $1 AND id = $2)`, tenantID, deliveryID,
	).Scan(&exists); err != nil {
		return nil, fmt.Errorf("store: list attempts: %w", err)
	}
	if !exists {
		return nil, ErrNotFound
	}
	rows, err := s.pool.Query(ctx, `
		SELECT attempt_no, started_at, duration_ms, status_code, error, response_body
		FROM attempts WHERE delivery_id = $1 ORDER BY attempt_no`, deliveryID)
	if err != nil {
		return nil, fmt.Errorf("store: list attempts: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Attempt, error) {
		var a Attempt
		err := r.Scan(&a.AttemptNo, &a.StartedAt, &a.DurationMS, &a.StatusCode, &a.Error, &a.ResponseBody)
		return a, err
	})
	if err != nil {
		return nil, fmt.Errorf("store: list attempts: %w", err)
	}
	return out, nil
}

// ReplayDelivery queues a finished (dead or succeeded) delivery again with a
// fresh retry budget. A pending delivery returns ErrNotReplayable.
func (s *Store) ReplayDelivery(ctx context.Context, tenantID, id uuid.UUID) (Delivery, error) {
	d, err := scanDelivery(s.pool.QueryRow(ctx, `
		UPDATE deliveries SET
			status              = 'pending',
			next_attempt_at     = now(),
			lease_token         = NULL,
			window_started_at   = now(),
			window_attempt_base = attempt_count,
			updated_at          = now(),
			completed_at        = NULL
		WHERE tenant_id = $1 AND id = $2 AND status <> 'pending'
		RETURNING `+deliveryColumns, tenantID, id))
	if errors.Is(err, pgx.ErrNoRows) {
		var exists bool
		if err := s.pool.QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM deliveries WHERE tenant_id = $1 AND id = $2)`, tenantID, id,
		).Scan(&exists); err != nil {
			return Delivery{}, fmt.Errorf("store: replay: %w", err)
		}
		if exists {
			return Delivery{}, ErrNotReplayable
		}
		return Delivery{}, ErrNotFound
	}
	if err != nil {
		return Delivery{}, fmt.Errorf("store: replay: %w", err)
	}
	return d, nil
}

// QueueStats summarises the delivery queue for the ops health check (R6).
type QueueStats struct {
	Pending       int64   `json:"pending"`
	Due           int64   `json:"due"`
	OldestDueAgeS float64 `json:"oldest_due_age_seconds"`
	DeadLastHour  int64   `json:"dead_last_hour"`
}

// Stats reads the queue summary.
func (s *Store) Stats(ctx context.Context) (QueueStats, error) {
	var st QueueStats
	err := s.pool.QueryRow(ctx, `
		SELECT
			count(*) FILTER (WHERE status = 'pending'),
			count(*) FILTER (WHERE status = 'pending' AND next_attempt_at <= now()),
			COALESCE(EXTRACT(EPOCH FROM now() - min(next_attempt_at)
				FILTER (WHERE status = 'pending' AND next_attempt_at <= now())), 0)::float8,
			count(*) FILTER (WHERE status = 'dead' AND updated_at > now() - interval '1 hour')
		FROM deliveries`).Scan(&st.Pending, &st.Due, &st.OldestDueAgeS, &st.DeadLastHour)
	if err != nil {
		return QueueStats{}, fmt.Errorf("store: stats: %w", err)
	}
	return st, nil
}
