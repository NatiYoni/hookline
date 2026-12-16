package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// apiKeyPrefix makes keys easy to spot in logs and secret scanners.
const apiKeyPrefix = "hk_"

// Tenant owns endpoints and messages. Every query is scoped by tenant.
type Tenant struct {
	ID        uuid.UUID `json:"id"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
}

// CreateTenant creates a tenant and its first API key. The plaintext key is
// returned once; only its SHA-256 hash is stored.
func (s *Store) CreateTenant(ctx context.Context, name string) (Tenant, string, error) {
	t := Tenant{ID: uuid.New(), Name: name}
	key, err := newAPIKey()
	if err != nil {
		return Tenant{}, "", err
	}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx,
			`INSERT INTO tenants (id, name) VALUES ($1, $2) RETURNING created_at`, t.ID, name,
		).Scan(&t.CreatedAt); err != nil {
			return err
		}
		_, err := tx.Exec(ctx,
			`INSERT INTO api_keys (id, tenant_id, key_hash, prefix) VALUES ($1, $2, $3, $4)`,
			uuid.New(), t.ID, hashKey(key), key[:len(apiKeyPrefix)+6])
		return err
	})
	if err != nil {
		return Tenant{}, "", fmt.Errorf("store: create tenant: %w", err)
	}
	return t, key, nil
}

// TenantForAPIKey resolves an API key to its tenant, or ErrNotFound.
func (s *Store) TenantForAPIKey(ctx context.Context, key string) (uuid.UUID, error) {
	var id uuid.UUID
	err := s.pool.QueryRow(ctx,
		`SELECT tenant_id FROM api_keys WHERE key_hash = $1 AND revoked_at IS NULL`, hashKey(key),
	).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, ErrNotFound
	}
	if err != nil {
		return uuid.Nil, fmt.Errorf("store: api key: %w", err)
	}
	return id, nil
}

func newAPIKey() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("store: generate api key: %w", err)
	}
	return apiKeyPrefix + base64.RawURLEncoding.EncodeToString(b), nil
}

func hashKey(key string) []byte {
	h := sha256.Sum256([]byte(key))
	return h[:]
}
