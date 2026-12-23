// Package config loads Hookline's settings from the environment.
// Every setting has a safe default except DATABASE_URL and the admin token.
package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config is the full runtime configuration.
type Config struct {
	DatabaseURL string
	// DBSchema, if set, keeps all of Hookline's tables in that schema, so
	// it can share a database with another application.
	DBSchema   string
	ListenAddr string
	// AdminToken guards tenant creation and the ops endpoints.
	AdminToken string
	// Role selects what this process runs: "all", "api" or "worker".
	Role string

	Worker WorkerConfig
	// AllowPrivateNetworks disables SSRF protection. Only for local
	// development and tests, never in production (see docs/security.md).
	AllowPrivateNetworks bool
	MaxPayloadBytes      int64

	// Demo turns on the public demo: a dashboard at /, throwaway tenants,
	// built-in test receivers and per-visitor rate limits (internal/demo).
	Demo bool
	// PublicURL is this service's own https address, used for the demo
	// receivers' endpoint URLs. Defaults to RENDER_EXTERNAL_URL.
	PublicURL string
}

// WorkerConfig tunes the delivery workers.
type WorkerConfig struct {
	Concurrency    int
	BatchSize      int
	PollInterval   time.Duration
	RequestTimeout time.Duration
	// Lease is how long a claimed delivery stays invisible to other workers.
	// It must exceed RequestTimeout.
	Lease       time.Duration
	MaxAttempts int
	// RetryWindow is the longest a delivery is retried after it was created.
	RetryWindow time.Duration
	BackoffBase time.Duration
	BackoffMax  time.Duration
}

// Load reads the configuration from the environment and validates it.
func Load() (Config, error) {
	return load(os.Getenv)
}

func load(getenv func(string) string) (Config, error) {
	p := parser{getenv: getenv}
	c := Config{
		DatabaseURL:          getenv("DATABASE_URL"),
		DBSchema:             getenv("HOOKLINE_DB_SCHEMA"),
		ListenAddr:           p.str("HOOKLINE_LISTEN_ADDR", ":8080"),
		AdminToken:           getenv("HOOKLINE_ADMIN_TOKEN"),
		Role:                 p.str("HOOKLINE_ROLE", "all"),
		AllowPrivateNetworks: p.boolean("HOOKLINE_ALLOW_PRIVATE_NETWORKS", false),
		MaxPayloadBytes:      int64(p.integer("HOOKLINE_MAX_PAYLOAD_BYTES", 256*1024)),
		Demo:                 p.boolean("HOOKLINE_DEMO", false),
		PublicURL:            strings.TrimRight(p.str("HOOKLINE_PUBLIC_URL", getenv("RENDER_EXTERNAL_URL")), "/"),
		Worker: WorkerConfig{
			Concurrency:    p.integer("HOOKLINE_WORKER_CONCURRENCY", 16),
			BatchSize:      p.integer("HOOKLINE_WORKER_BATCH_SIZE", 32),
			PollInterval:   p.duration("HOOKLINE_WORKER_POLL_INTERVAL", 500*time.Millisecond),
			RequestTimeout: p.duration("HOOKLINE_REQUEST_TIMEOUT", 15*time.Second),
			Lease:          p.duration("HOOKLINE_WORKER_LEASE", 60*time.Second),
			MaxAttempts:    p.integer("HOOKLINE_MAX_ATTEMPTS", 12),
			RetryWindow:    p.duration("HOOKLINE_RETRY_WINDOW", 72*time.Hour),
			BackoffBase:    p.duration("HOOKLINE_BACKOFF_BASE", 5*time.Second),
			BackoffMax:     p.duration("HOOKLINE_BACKOFF_MAX", 6*time.Hour),
		},
	}
	if p.err != nil {
		return Config{}, p.err
	}
	return c, c.Validate()
}

// Validate reports the first invalid setting.
func (c Config) Validate() error {
	switch {
	case c.DatabaseURL == "":
		return errors.New("DATABASE_URL is required")
	case c.Role != "all" && c.Role != "api" && c.Role != "worker":
		return fmt.Errorf("HOOKLINE_ROLE must be all, api or worker, got %q", c.Role)
	case c.Role != "worker" && len(c.AdminToken) < 16:
		return errors.New("HOOKLINE_ADMIN_TOKEN must be at least 16 characters")
	case c.MaxPayloadBytes <= 0:
		return errors.New("HOOKLINE_MAX_PAYLOAD_BYTES must be positive")
	case c.Demo && c.Role != "all":
		return errors.New("HOOKLINE_DEMO needs HOOKLINE_ROLE=all")
	case c.Demo && !strings.HasPrefix(c.PublicURL, "https://") && !c.AllowPrivateNetworks:
		return errors.New("HOOKLINE_DEMO needs HOOKLINE_PUBLIC_URL (or RENDER_EXTERNAL_URL) to be an https URL")
	}
	return c.Worker.Validate()
}

// Validate reports the first invalid worker setting.
func (w WorkerConfig) Validate() error {
	switch {
	case w.Concurrency < 1:
		return errors.New("HOOKLINE_WORKER_CONCURRENCY must be at least 1")
	case w.BatchSize < 1:
		return errors.New("HOOKLINE_WORKER_BATCH_SIZE must be at least 1")
	case w.PollInterval <= 0:
		return errors.New("HOOKLINE_WORKER_POLL_INTERVAL must be positive")
	case w.RequestTimeout <= 0:
		return errors.New("HOOKLINE_REQUEST_TIMEOUT must be positive")
	case w.Lease <= w.RequestTimeout:
		return errors.New("HOOKLINE_WORKER_LEASE must be longer than HOOKLINE_REQUEST_TIMEOUT")
	case w.MaxAttempts < 1:
		return errors.New("HOOKLINE_MAX_ATTEMPTS must be at least 1")
	case w.BackoffBase <= 0 || w.BackoffMax < w.BackoffBase:
		return errors.New("HOOKLINE_BACKOFF_BASE must be positive and not above HOOKLINE_BACKOFF_MAX")
	case w.RetryWindow <= 0:
		return errors.New("HOOKLINE_RETRY_WINDOW must be positive")
	}
	return nil
}

type parser struct {
	getenv func(string) string
	err    error
}

func (p *parser) str(key, def string) string {
	if v := p.getenv(key); v != "" {
		return v
	}
	return def
}

func (p *parser) integer(key string, def int) int {
	v := p.getenv(key)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil && p.err == nil {
		p.err = fmt.Errorf("%s: %w", key, err)
	}
	return n
}

func (p *parser) duration(key string, def time.Duration) time.Duration {
	v := p.getenv(key)
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil && p.err == nil {
		p.err = fmt.Errorf("%s: %w", key, err)
	}
	return d
}

func (p *parser) boolean(key string, def bool) bool {
	v := p.getenv(key)
	if v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil && p.err == nil {
		p.err = fmt.Errorf("%s: %w", key, err)
	}
	return b
}
