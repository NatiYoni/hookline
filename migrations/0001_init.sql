-- 0001_init: tenants, API keys, endpoints, messages and the delivery queue.
-- Postgres is the source of truth and the queue (ADR-0001). A message and its
-- delivery rows are written in one transaction (R2), so a message is never
-- accepted without being queued.

CREATE TABLE tenants (
    id         uuid PRIMARY KEY,
    name       text NOT NULL CHECK (length(name) BETWEEN 1 AND 200),
    created_at timestamptz NOT NULL DEFAULT now()
);

-- API keys are stored as SHA-256 hashes; the plaintext is shown once.
CREATE TABLE api_keys (
    id         uuid PRIMARY KEY,
    tenant_id  uuid NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    key_hash   bytea NOT NULL UNIQUE,
    prefix     text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    revoked_at timestamptz
);

CREATE TABLE endpoints (
    id          uuid PRIMARY KEY,
    tenant_id   uuid NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    url         text NOT NULL,
    description text NOT NULL DEFAULT '',
    secret      text NOT NULL,
    -- Empty array = subscribe to every event type.
    event_types text[] NOT NULL DEFAULT '{}',
    disabled_at timestamptz,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX endpoints_tenant_idx ON endpoints (tenant_id) WHERE disabled_at IS NULL;

-- R3: idempotency is a unique constraint, not memory. request_hash lets us
-- reject a reused key with a different body instead of silently ignoring it.
CREATE TABLE messages (
    id              uuid PRIMARY KEY,
    tenant_id       uuid NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    event_type      text NOT NULL CHECK (length(event_type) BETWEEN 1 AND 255),
    payload         jsonb NOT NULL,
    idempotency_key text,
    request_hash    bytea NOT NULL,
    created_at      timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, idempotency_key)
);
CREATE INDEX messages_tenant_created_idx ON messages (tenant_id, created_at DESC);

CREATE TYPE delivery_status AS ENUM ('pending', 'succeeded', 'dead');

-- One row per (message, endpoint): this table is the queue.
-- While a worker holds a delivery, next_attempt_at is its lease expiry and
-- lease_token identifies the holder (R1). A crashed worker's lease simply
-- expires and another worker picks the row up: at-least-once delivery.
CREATE TABLE deliveries (
    id              uuid PRIMARY KEY,
    tenant_id       uuid NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    message_id      uuid NOT NULL REFERENCES messages (id) ON DELETE CASCADE,
    endpoint_id     uuid NOT NULL REFERENCES endpoints (id) ON DELETE CASCADE,
    status          delivery_status NOT NULL DEFAULT 'pending',
    attempt_count   integer NOT NULL DEFAULT 0,
    next_attempt_at timestamptz NOT NULL DEFAULT now(),
    lease_token     uuid,
    last_error      text,
    -- A replay starts a fresh retry budget: attempts and the retry window are
    -- counted from these two values, while attempt_count keeps numbering
    -- attempts across replays.
    window_started_at   timestamptz NOT NULL DEFAULT now(),
    window_attempt_base integer NOT NULL DEFAULT 0,
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    completed_at    timestamptz,
    UNIQUE (message_id, endpoint_id)
);
CREATE INDEX deliveries_due_idx ON deliveries (next_attempt_at) WHERE status = 'pending';
CREATE INDEX deliveries_message_idx ON deliveries (message_id);
CREATE INDEX deliveries_dead_idx ON deliveries (tenant_id, updated_at DESC) WHERE status = 'dead';

-- Every HTTP attempt is recorded, success or not (R6: observable).
CREATE TABLE attempts (
    id            uuid PRIMARY KEY,
    delivery_id   uuid NOT NULL REFERENCES deliveries (id) ON DELETE CASCADE,
    attempt_no    integer NOT NULL,
    started_at    timestamptz NOT NULL,
    duration_ms   integer NOT NULL,
    status_code   integer,
    error         text,
    response_body text,
    UNIQUE (delivery_id, attempt_no)
);
