package config

import (
	"strings"
	"testing"
	"time"
)

func env(kv map[string]string) func(string) string {
	return func(k string) string { return kv[k] }
}

func base() map[string]string {
	return map[string]string{
		"DATABASE_URL":         "postgres://localhost/hookline",
		"HOOKLINE_ADMIN_TOKEN": "0123456789abcdef",
	}
}

func TestLoadDefaults(t *testing.T) {
	c, err := load(env(base()))
	if err != nil {
		t.Fatal(err)
	}
	if c.Role != "all" || c.ListenAddr != ":8080" || c.AllowPrivateNetworks || c.MaxPayloadBytes != 256<<10 {
		t.Fatalf("unexpected defaults: %+v", c)
	}
	if c.Worker.Lease <= c.Worker.RequestTimeout || c.Worker.MaxAttempts != 12 {
		t.Fatalf("unexpected worker defaults: %+v", c.Worker)
	}
}

func TestLoadOverrides(t *testing.T) {
	kv := base()
	kv["HOOKLINE_ROLE"] = "worker"
	kv["HOOKLINE_ADMIN_TOKEN"] = ""
	kv["HOOKLINE_ALLOW_PRIVATE_NETWORKS"] = "true"
	kv["HOOKLINE_WORKER_CONCURRENCY"] = "4"
	kv["HOOKLINE_BACKOFF_BASE"] = "1s"
	c, err := load(env(kv))
	if err != nil {
		t.Fatal(err)
	}
	if c.Role != "worker" || !c.AllowPrivateNetworks || c.Worker.Concurrency != 4 || c.Worker.BackoffBase != time.Second {
		t.Fatalf("overrides not applied: %+v", c)
	}
}

func TestLoadRejectsBadInput(t *testing.T) {
	tests := map[string]struct {
		key, val, want string
	}{
		"no database":       {"DATABASE_URL", "", "DATABASE_URL"},
		"bad role":          {"HOOKLINE_ROLE", "both", "HOOKLINE_ROLE"},
		"short admin token": {"HOOKLINE_ADMIN_TOKEN", "short", "ADMIN_TOKEN"},
		"bad int":           {"HOOKLINE_WORKER_CONCURRENCY", "many", "CONCURRENCY"},
		"bad duration":      {"HOOKLINE_WORKER_LEASE", "soon", "LEASE"},
		"bad bool":          {"HOOKLINE_ALLOW_PRIVATE_NETWORKS", "maybe", "PRIVATE"},
		"zero concurrency":  {"HOOKLINE_WORKER_CONCURRENCY", "0", "CONCURRENCY"},
		"zero batch":        {"HOOKLINE_WORKER_BATCH_SIZE", "0", "BATCH"},
		"zero poll":         {"HOOKLINE_WORKER_POLL_INTERVAL", "0s", "POLL"},
		"zero timeout":      {"HOOKLINE_REQUEST_TIMEOUT", "0s", "REQUEST_TIMEOUT"},
		"lease too short":   {"HOOKLINE_WORKER_LEASE", "1s", "LEASE"},
		"zero attempts":     {"HOOKLINE_MAX_ATTEMPTS", "0", "MAX_ATTEMPTS"},
		"backoff above max": {"HOOKLINE_BACKOFF_BASE", "24h", "BACKOFF"},
		"zero window":       {"HOOKLINE_RETRY_WINDOW", "0s", "RETRY_WINDOW"},
		"zero payload":      {"HOOKLINE_MAX_PAYLOAD_BYTES", "0", "PAYLOAD"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			kv := base()
			kv[tt.key] = tt.val
			_, err := load(env(kv))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want mention of %s", err, tt.want)
			}
		})
	}
}

func TestLoadReadsProcessEnv(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x")
	t.Setenv("HOOKLINE_ADMIN_TOKEN", "0123456789abcdef")
	if _, err := Load(); err != nil {
		t.Fatal(err)
	}
}

func TestDemoSettings(t *testing.T) {
	kv := base()
	kv["HOOKLINE_DEMO"] = "true"
	if _, err := load(env(kv)); err == nil || !strings.Contains(err.Error(), "PUBLIC_URL") {
		t.Fatalf("demo without a public URL: got %v", err)
	}
	kv["RENDER_EXTERNAL_URL"] = "https://hookline.onrender.com/"
	c, err := load(env(kv))
	if err != nil {
		t.Fatal(err)
	}
	if !c.Demo || c.PublicURL != "https://hookline.onrender.com" {
		t.Fatalf("unexpected demo config: %+v", c)
	}
	kv["HOOKLINE_PUBLIC_URL"] = "https://demo.example.com"
	if c, _ := load(env(kv)); c.PublicURL != "https://demo.example.com" {
		t.Fatalf("HOOKLINE_PUBLIC_URL should win, got %q", c.PublicURL)
	}
	kv["HOOKLINE_ROLE"] = "api"
	if _, err := load(env(kv)); err == nil || !strings.Contains(err.Error(), "ROLE=all") {
		t.Fatalf("demo with role api: got %v", err)
	}
}
