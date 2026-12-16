package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Endpoint is a URL that receives a tenant's messages.
type Endpoint struct {
	ID          uuid.UUID  `json:"id"`
	TenantID    uuid.UUID  `json:"-"`
	URL         string     `json:"url"`
	Description string     `json:"description"`
	Secret      string     `json:"-"`
	EventTypes  []string   `json:"event_types"`
	DisabledAt  *time.Time `json:"disabled_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

const endpointColumns = `id, tenant_id, url, description, secret, event_types, disabled_at, created_at, updated_at`

func scanEndpoint(row pgx.Row) (Endpoint, error) {
	var e Endpoint
	err := row.Scan(&e.ID, &e.TenantID, &e.URL, &e.Description, &e.Secret,
		&e.EventTypes, &e.DisabledAt, &e.CreatedAt, &e.UpdatedAt)
	return e, err
}

// CreateEndpoint stores a new endpoint. ID, timestamps and DisabledAt are set here.
func (s *Store) CreateEndpoint(ctx context.Context, e Endpoint) (Endpoint, error) {
	if e.EventTypes == nil {
		e.EventTypes = []string{}
	}
	out, err := scanEndpoint(s.pool.QueryRow(ctx,
		`INSERT INTO endpoints (id, tenant_id, url, description, secret, event_types)
		 VALUES ($1, $2, $3, $4, $5, $6) RETURNING `+endpointColumns,
		uuid.New(), e.TenantID, e.URL, e.Description, e.Secret, e.EventTypes))
	if err != nil {
		return Endpoint{}, fmt.Errorf("store: create endpoint: %w", err)
	}
	return out, nil
}

// GetEndpoint returns one of the tenant's endpoints, or ErrNotFound.
func (s *Store) GetEndpoint(ctx context.Context, tenantID, id uuid.UUID) (Endpoint, error) {
	e, err := scanEndpoint(s.pool.QueryRow(ctx,
		`SELECT `+endpointColumns+` FROM endpoints WHERE tenant_id = $1 AND id = $2`, tenantID, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Endpoint{}, ErrNotFound
	}
	if err != nil {
		return Endpoint{}, fmt.Errorf("store: get endpoint: %w", err)
	}
	return e, nil
}

// ListEndpoints returns the tenant's endpoints, newest first, at most limit.
func (s *Store) ListEndpoints(ctx context.Context, tenantID uuid.UUID, limit int) ([]Endpoint, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+endpointColumns+` FROM endpoints WHERE tenant_id = $1
		 ORDER BY created_at DESC, id LIMIT $2`, tenantID, limit)
	if err != nil {
		return nil, fmt.Errorf("store: list endpoints: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Endpoint, error) { return scanEndpoint(r) })
	if err != nil {
		return nil, fmt.Errorf("store: list endpoints: %w", err)
	}
	return out, nil
}

// DisableEndpoint stops new messages from fanning out to the endpoint.
// Pending deliveries to it are given up by the worker. Idempotent.
func (s *Store) DisableEndpoint(ctx context.Context, tenantID, id uuid.UUID) (Endpoint, error) {
	e, err := scanEndpoint(s.pool.QueryRow(ctx,
		`UPDATE endpoints SET disabled_at = COALESCE(disabled_at, now()), updated_at = now()
		 WHERE tenant_id = $1 AND id = $2 RETURNING `+endpointColumns, tenantID, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Endpoint{}, ErrNotFound
	}
	if err != nil {
		return Endpoint{}, fmt.Errorf("store: disable endpoint: %w", err)
	}
	return e, nil
}
