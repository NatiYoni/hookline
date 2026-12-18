package integration

import (
	"io"
	"log/slog"
	"strings"
	"testing"
)

func discardLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestIdempotencyKey(t *testing.T) {
	e := newEnv(t)
	key := e.tenant("acme")
	e.endpoint(key, newReceiver(t).URL)

	first, _ := e.send(key, "order.created", map[string]int{"id": 1}, "Idempotency-Key", "order-1")
	r := e.call("POST", "/v1/messages", key, map[string]any{"event_type": "order.created", "payload": map[string]int{"id": 1}}, nil,
		"Idempotency-Key", "order-1")
	if r.StatusCode != 200 || r.Header.Get("Idempotent-Replayed") != "true" {
		t.Fatalf("retry with same key: %d replayed=%q", r.StatusCode, r.Header.Get("Idempotent-Replayed"))
	}
	again, n := e.send(key, "order.created", map[string]int{"id": 1}, "Idempotency-Key", "order-1")
	if again != first || n != 1 {
		t.Fatalf("same key returned %s (%d deliveries), want %s (1)", again, n, first)
	}
	if r := e.call("POST", "/v1/messages", key, map[string]any{"event_type": "order.created", "payload": map[string]int{"id": 2}}, nil,
		"Idempotency-Key", "order-1"); r.StatusCode != 409 {
		t.Fatalf("same key, different body: %d, want 409", r.StatusCode)
	}
	// Keys are scoped per tenant.
	other := e.tenant("globex")
	if id, _ := e.send(other, "order.created", map[string]int{"id": 1}, "Idempotency-Key", "order-1"); id == first {
		t.Fatal("idempotency key leaked across tenants")
	}
	// Without a key every request is a new message.
	a, _ := e.send(key, "order.created", map[string]int{"id": 1})
	b, _ := e.send(key, "order.created", map[string]int{"id": 1})
	if a == b {
		t.Fatal("requests without a key were merged")
	}
	e.drain()
}

func TestAuthAndTenantIsolation(t *testing.T) {
	e := newEnv(t)
	acme := e.tenant("acme")
	globex := e.tenant("globex")
	ep := e.endpoint(acme, newReceiver(t).URL)
	msgID, _ := e.send(acme, "x", map[string]int{"a": 1})

	for _, tc := range []struct {
		method, path, token string
		want                int
	}{
		{"GET", "/v1/endpoints", "", 401},
		{"GET", "/v1/endpoints", "hk_wrong", 401},
		{"POST", "/v1/tenants", "", 401},
		{"POST", "/v1/tenants", acme, 401},
		{"GET", "/v1/ops/health", acme, 401},
		{"GET", "/v1/messages/" + msgID, globex, 404},
		{"GET", "/v1/endpoints/" + ep.ID, globex, 404},
		{"DELETE", "/v1/endpoints/" + ep.ID, globex, 404},
		{"GET", "/v1/endpoints/not-a-uuid", acme, 404},
		{"GET", "/v1/endpoints/" + ep.ID, acme, 200},
		{"GET", "/v1/nope", acme, 404},
		{"PUT", "/v1/endpoints", acme, 405},
	} {
		if r := e.call(tc.method, tc.path, tc.token, nil, nil); r.StatusCode != tc.want {
			t.Errorf("%s %s: %d, want %d", tc.method, tc.path, r.StatusCode, tc.want)
		}
	}
	var list struct {
		Data []map[string]any `json:"data"`
	}
	e.call("GET", "/v1/endpoints", globex, nil, &list)
	if len(list.Data) != 0 {
		t.Fatalf("globex sees %d of acme's endpoints", len(list.Data))
	}
	e.call("GET", "/v1/endpoints?limit=10", acme, nil, &list)
	if len(list.Data) != 1 || list.Data[0]["secret"] != nil {
		t.Fatalf("list = %v (secret must not be listed)", list.Data)
	}
	e.drain()
}

func TestValidation(t *testing.T) {
	e := newEnv(t)
	key := e.tenant("acme")
	tests := []struct {
		name, path string
		body       any
		want       int
	}{
		{"bad json", "/v1/endpoints", []byte("{"), 400},
		{"unknown field", "/v1/endpoints", map[string]any{"url": "http://x.test", "foo": 1}, 400},
		{"bad scheme", "/v1/endpoints", map[string]any{"url": "ftp://x.test"}, 422},
		{"bad secret", "/v1/endpoints", map[string]any{"url": "http://x.test", "secret": "short"}, 422},
		{"too many event types", "/v1/endpoints", map[string]any{"url": "http://x.test", "event_types": make([]string, 51)}, 422},
		{"empty event type", "/v1/endpoints", map[string]any{"url": "http://x.test", "event_types": []string{""}}, 422},
		{"long description", "/v1/endpoints", map[string]any{"url": "http://x.test", "description": strings.Repeat("d", 1001)}, 422},
		{"missing event_type", "/v1/messages", map[string]any{"payload": 1}, 422},
		{"missing payload", "/v1/messages", map[string]any{"event_type": "x"}, 422},
		{"null payload", "/v1/messages", []byte(`{"event_type":"x","payload":null}`), 422},
		{"payload too large", "/v1/messages", map[string]any{"event_type": "x", "payload": strings.Repeat("a", 70<<10)}, 413},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if r := e.call("POST", tt.path, key, tt.body, nil); r.StatusCode != tt.want {
				t.Fatalf("status %d, want %d", r.StatusCode, tt.want)
			}
		})
	}
	if r := e.call("POST", "/v1/messages", key, map[string]any{"event_type": "x", "payload": 1}, nil,
		"Idempotency-Key", strings.Repeat("k", 256)); r.StatusCode != 422 {
		t.Errorf("long idempotency key: %d", r.StatusCode)
	}
	if r := e.call("GET", "/v1/endpoints?limit=0", key, nil, nil); r.StatusCode != 400 {
		t.Errorf("limit=0: %d", r.StatusCode)
	}
	if r := e.call("POST", "/v1/tenants", adminToken, map[string]string{"name": " "}, nil); r.StatusCode != 422 {
		t.Errorf("blank tenant name: %d", r.StatusCode)
	}
	custom := "whsec_" + "MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw" // public Standard Webhooks test vector, not a real secret
	var ep endpointOut
	if r := e.call("POST", "/v1/endpoints", key, map[string]any{"url": "http://x.test", "secret": custom}, &ep); r.StatusCode != 201 || ep.Secret != custom {
		t.Errorf("custom secret: %d %q", r.StatusCode, ep.Secret)
	}
}

func TestHealthEndpoints(t *testing.T) {
	e := newEnv(t)
	for _, p := range []string{"/healthz", "/readyz"} {
		if r := e.call("GET", p, "", nil, nil); r.StatusCode != 200 {
			t.Errorf("%s: %d", p, r.StatusCode)
		}
	}
	var out struct {
		Status string `json:"status"`
	}
	if r := e.call("GET", "/v1/ops/health", adminToken, nil, &out); r.StatusCode != 200 || out.Status != "ok" {
		t.Errorf("ops health: %d %q", r.StatusCode, out.Status)
	}
}

func TestOpsHealthDegradesWhenQueueFallsBehind(t *testing.T) {
	e := newEnv(t)
	key := e.tenant("acme")
	e.endpoint(key, newReceiver(t).URL)
	e.send(key, "x", map[string]int{"a": 1})
	if _, err := testStore.Pool().Exec(t.Context(),
		`UPDATE deliveries SET next_attempt_at = now() - interval '10 minutes'`); err != nil {
		t.Fatal(err)
	}
	var out struct {
		Status   string   `json:"status"`
		Problems []string `json:"problems"`
	}
	if r := e.call("GET", "/v1/ops/health", adminToken, nil, &out); r.StatusCode != 503 || out.Status != "degraded" {
		t.Fatalf("ops health: %d %+v", r.StatusCode, out)
	}
	e.drain()
}
