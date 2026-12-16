// Package integration runs Hookline's API, store and workers together
// against a real Postgres. Tests skip unless HOOKLINE_TEST_DATABASE_URL is set.
//
//	HOOKLINE_TEST_DATABASE_URL=postgres://hookline:hookline@localhost:5432/hookline_test?sslmode=disable \
//	  go test ./test/integration/...
package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/NatiYoni/hookline/internal/api"
	"github.com/NatiYoni/hookline/internal/config"
	"github.com/NatiYoni/hookline/internal/delivery"
	"github.com/NatiYoni/hookline/internal/netguard"
	"github.com/NatiYoni/hookline/internal/signing"
	"github.com/NatiYoni/hookline/internal/store"
)

const adminToken = "test-admin-token-0123456789"

var testStore *store.Store

func TestMain(m *testing.M) {
	url := os.Getenv("HOOKLINE_TEST_DATABASE_URL")
	if url == "" {
		// Unit runs (go test ./...) skip this package.
		os.Exit(0)
	}
	ctx := context.Background()
	st, err := store.Open(ctx, url)
	if err != nil {
		panic(err)
	}
	// Start from an empty schema so migrations are tested from scratch.
	if _, err := st.Pool().Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public`); err != nil {
		panic(err)
	}
	if err := st.Migrate(ctx); err != nil {
		panic(err)
	}
	testStore = st
	code := m.Run()
	st.Close()
	os.Exit(code)
}

// env is one test's running Hookline: an API server and a worker sharing
// the test database, which is emptied first.
type env struct {
	t      *testing.T
	api    *httptest.Server
	worker *delivery.Worker
	wcfg   config.WorkerConfig
}

func fastWorkerConfig() config.WorkerConfig {
	return config.WorkerConfig{
		Concurrency:    8,
		BatchSize:      50,
		PollInterval:   10 * time.Millisecond,
		RequestTimeout: 2 * time.Second,
		Lease:          5 * time.Second,
		MaxAttempts:    5,
		RetryWindow:    time.Hour,
		BackoffBase:    time.Millisecond,
		BackoffMax:     5 * time.Millisecond,
	}
}

func newEnv(t *testing.T, mut ...func(*config.WorkerConfig)) *env {
	t.Helper()
	ctx := context.Background()
	if _, err := testStore.Pool().Exec(ctx,
		`TRUNCATE tenants, api_keys, endpoints, messages, deliveries, attempts CASCADE`); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	policy := netguard.Policy{AllowPrivate: true} // receivers are httptest servers on 127.0.0.1
	wcfg := fastWorkerConfig()
	for _, f := range mut {
		f(&wcfg)
	}
	srv := httptest.NewServer(api.NewHandler(testStore, api.Options{
		AdminToken: adminToken, MaxPayloadBytes: 64 << 10, Policy: policy, Log: log,
	}))
	t.Cleanup(srv.Close)
	return &env{t: t, api: srv, wcfg: wcfg, worker: delivery.NewWorker(testStore, wcfg, policy, log)}
}

// call makes an API request and decodes the JSON response into out (if non-nil).
func (e *env) call(method, path, token string, body any, out any, hdr ...string) *http.Response {
	e.t.Helper()
	var rdr io.Reader
	switch b := body.(type) {
	case nil:
	case []byte:
		rdr = bytes.NewReader(b)
	default:
		buf, err := json.Marshal(b)
		if err != nil {
			e.t.Fatal(err)
		}
		rdr = bytes.NewReader(buf)
	}
	req, err := http.NewRequest(method, e.api.URL+path, rdr)
	if err != nil {
		e.t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			e.t.Fatalf("%s %s: decode %q: %v", method, path, raw, err)
		}
	}
	return resp
}

func (e *env) tenant(name string) string {
	e.t.Helper()
	var out struct {
		APIKey string `json:"api_key"`
	}
	if r := e.call("POST", "/v1/tenants", adminToken, map[string]string{"name": name}, &out); r.StatusCode != 201 {
		e.t.Fatalf("create tenant: %d", r.StatusCode)
	}
	return out.APIKey
}

type endpointOut struct {
	ID     string `json:"id"`
	Secret string `json:"secret"`
}

func (e *env) endpoint(key, url string, eventTypes ...string) endpointOut {
	e.t.Helper()
	var out endpointOut
	body := map[string]any{"url": url, "event_types": eventTypes}
	if r := e.call("POST", "/v1/endpoints", key, body, &out); r.StatusCode != 201 {
		e.t.Fatalf("create endpoint: %d", r.StatusCode)
	}
	return out
}

type deliveryOut struct {
	ID           string  `json:"id"`
	EndpointID   string  `json:"endpoint_id"`
	Status       string  `json:"status"`
	AttemptCount int     `json:"attempt_count"`
	LastError    *string `json:"last_error"`
}

func (e *env) send(key, eventType string, payload any, hdr ...string) (string, int) {
	e.t.Helper()
	var out struct {
		Message struct {
			ID string `json:"id"`
		} `json:"message"`
		Deliveries int `json:"deliveries"`
	}
	r := e.call("POST", "/v1/messages", key, map[string]any{"event_type": eventType, "payload": payload}, &out, hdr...)
	if r.StatusCode != 201 && r.StatusCode != 200 {
		e.t.Fatalf("send message: %d", r.StatusCode)
	}
	return out.Message.ID, out.Deliveries
}

func (e *env) deliveries(key, msgID string) []deliveryOut {
	e.t.Helper()
	var out struct {
		Deliveries []deliveryOut `json:"deliveries"`
	}
	if r := e.call("GET", "/v1/messages/"+msgID, key, nil, &out); r.StatusCode != 200 {
		e.t.Fatalf("get message: %d", r.StatusCode)
	}
	return out.Deliveries
}

// drain runs the worker until nothing is pending or the deadline passes.
func (e *env) drain() {
	e.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := e.worker.RunOnce(context.Background()); err != nil {
			e.t.Fatal(err)
		}
		st, err := testStore.Stats(context.Background())
		if err != nil {
			e.t.Fatal(err)
		}
		if st.Pending == 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	e.t.Fatal("queue did not drain")
}

// receiver is a test webhook endpoint that verifies signatures and
// answers with scripted status codes.
type receiver struct {
	*httptest.Server
	mu       sync.Mutex
	secret   signing.Secret
	codes    []int // consumed in order; the last one repeats
	received []received
}

type received struct {
	ID       string
	Verified error
	Body     map[string]any
}

func newReceiver(t *testing.T, codes ...int) *receiver {
	if len(codes) == 0 {
		codes = []int{200}
	}
	r := &receiver{codes: codes}
	r.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		defer r.mu.Unlock()
		verr := signing.ErrNoMatch
		if r.secret != nil {
			verr = signing.Verify(req.Header, body, time.Now(), signing.DefaultTolerance, r.secret)
		}
		var parsed map[string]any
		_ = json.Unmarshal(body, &parsed)
		r.received = append(r.received, received{ID: req.Header.Get(signing.HeaderID), Verified: verr, Body: parsed})
		code := r.codes[0]
		if len(r.codes) > 1 {
			r.codes = r.codes[1:]
		}
		w.WriteHeader(code)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(r.Close)
	return r
}

func (r *receiver) useSecret(t *testing.T, s string) {
	sec, err := signing.ParseSecret(s)
	if err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	r.secret = sec
	r.mu.Unlock()
}

func (r *receiver) got() []received {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]received(nil), r.received...)
}
