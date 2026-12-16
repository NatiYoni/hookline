package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Message is one event sent by a tenant.
type Message struct {
	ID             uuid.UUID       `json:"id"`
	TenantID       uuid.UUID       `json:"-"`
	EventType      string          `json:"event_type"`
	Payload        json.RawMessage `json:"payload"`
	IdempotencyKey *string         `json:"idempotency_key,omitempty"`
	CreatedAt      time.Time       `json:"created_at"`
}

// NewMessage is the input to CreateMessage.
type NewMessage struct {
	TenantID       uuid.UUID
	EventType      string
	Payload        json.RawMessage
	IdempotencyKey string // optional
	// RequestHash fingerprints the request so a reused key with a different
	// body is rejected (ErrIdempotencyConflict).
	RequestHash []byte
}

// Delivery tracks one message to one endpoint.
type Delivery struct {
	ID            uuid.UUID  `json:"id"`
	MessageID     uuid.UUID  `json:"message_id"`
	EndpointID    uuid.UUID  `json:"endpoint_id"`
	Status        string     `json:"status"`
	AttemptCount  int        `json:"attempt_count"`
	NextAttemptAt *time.Time `json:"next_attempt_at,omitempty"`
	LastError     *string    `json:"last_error,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
	CompletedAt   *time.Time `json:"completed_at,omitempty"`
}

// CreateMessage stores a message and fans it out to every enabled endpoint
// subscribed to its event type, in one transaction (R2). If the idempotency
// key was already used with the same request, the original message is
// returned with created=false and nothing new is queued.
func (s *Store) CreateMessage(ctx context.Context, in NewMessage) (msg Message, deliveries int, created bool, err error) {
	var key *string
	if in.IdempotencyKey != "" {
		key = &in.IdempotencyKey
	}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		msg = Message{ID: uuid.New(), TenantID: in.TenantID, EventType: in.EventType, IdempotencyKey: key}
		err := tx.QueryRow(ctx,
			`INSERT INTO messages (id, tenant_id, event_type, payload, idempotency_key, request_hash)
			 VALUES ($1, $2, $3, $4, $5, $6)
			 ON CONFLICT (tenant_id, idempotency_key) DO NOTHING
			 RETURNING payload, created_at`,
			msg.ID, in.TenantID, in.EventType, in.Payload, key, in.RequestHash,
		).Scan(&msg.Payload, &msg.CreatedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			// The key exists: return the original if the request matches.
			var hash []byte
			if err := tx.QueryRow(ctx,
				`SELECT id, event_type, payload, created_at, request_hash FROM messages
				 WHERE tenant_id = $1 AND idempotency_key = $2`, in.TenantID, key,
			).Scan(&msg.ID, &msg.EventType, &msg.Payload, &msg.CreatedAt, &hash); err != nil {
				return err
			}
			if !bytes.Equal(hash, in.RequestHash) {
				return ErrIdempotencyConflict
			}
			return tx.QueryRow(ctx, `SELECT count(*) FROM deliveries WHERE message_id = $1`, msg.ID).Scan(&deliveries)
		}
		if err != nil {
			return err
		}
		created = true
		tag, err := tx.Exec(ctx,
			`INSERT INTO deliveries (id, tenant_id, message_id, endpoint_id)
			 SELECT gen_random_uuid(), $1, $2, e.id FROM endpoints e
			 WHERE e.tenant_id = $1 AND e.disabled_at IS NULL
			   AND (cardinality(e.event_types) = 0 OR $3 = ANY (e.event_types))`,
			in.TenantID, msg.ID, in.EventType)
		deliveries = int(tag.RowsAffected())
		return err
	})
	if errors.Is(err, ErrIdempotencyConflict) {
		return Message{}, 0, false, err
	}
	if err != nil {
		return Message{}, 0, false, fmt.Errorf("store: create message: %w", err)
	}
	return msg, deliveries, created, nil
}

// GetMessage returns one of the tenant's messages and its deliveries.
func (s *Store) GetMessage(ctx context.Context, tenantID, id uuid.UUID) (Message, []Delivery, error) {
	m := Message{TenantID: tenantID}
	err := s.pool.QueryRow(ctx,
		`SELECT id, event_type, payload, idempotency_key, created_at FROM messages
		 WHERE tenant_id = $1 AND id = $2`, tenantID, id,
	).Scan(&m.ID, &m.EventType, &m.Payload, &m.IdempotencyKey, &m.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Message{}, nil, ErrNotFound
	}
	if err != nil {
		return Message{}, nil, fmt.Errorf("store: get message: %w", err)
	}
	rows, err := s.pool.Query(ctx,
		`SELECT `+deliveryColumns+` FROM deliveries WHERE message_id = $1 ORDER BY created_at, id`, id)
	if err != nil {
		return Message{}, nil, fmt.Errorf("store: get message deliveries: %w", err)
	}
	ds, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Delivery, error) { return scanDelivery(r) })
	if err != nil {
		return Message{}, nil, fmt.Errorf("store: get message deliveries: %w", err)
	}
	return m, ds, nil
}

const deliveryColumns = `id, message_id, endpoint_id, status, attempt_count,
	CASE WHEN status = 'pending' THEN next_attempt_at END, last_error, created_at, updated_at, completed_at`

func scanDelivery(row pgx.Row) (Delivery, error) {
	var d Delivery
	err := row.Scan(&d.ID, &d.MessageID, &d.EndpointID, &d.Status, &d.AttemptCount,
		&d.NextAttemptAt, &d.LastError, &d.CreatedAt, &d.UpdatedAt, &d.CompletedAt)
	return d, err
}
