package api

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/NatiYoni/hookline/internal/store"
)

// brokenStore fails every call, to check that database errors become a
// generic 500 / 503 without leaking details.
type brokenStore struct{ Store }

var errDB = errors.New("connection refused to 10.0.0.7")

func (brokenStore) Ping(context.Context) error { return errDB }
func (brokenStore) TenantForAPIKey(context.Context, string) (uuid.UUID, error) {
	return uuid.Nil, errDB
}
func (brokenStore) CreateTenant(context.Context, string) (store.Tenant, string, error) {
	return store.Tenant{}, "", errDB
}
func (brokenStore) Stats(context.Context) (store.QueueStats, error) { return store.QueueStats{}, errDB }

func TestDatabaseErrorsDoNotLeak(t *testing.T) {
	h := NewHandler(brokenStore{}, Options{
		AdminToken: "admin-token-0123456789", MaxPayloadBytes: 1024,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	tests := []struct {
		method, path, token, body string
		want                      int
	}{
		{"GET", "/readyz", "", "", http.StatusServiceUnavailable},
		{"GET", "/v1/endpoints", "hk_x", "", http.StatusInternalServerError},
		{"POST", "/v1/tenants", "admin-token-0123456789", `{"name":"a"}`, http.StatusInternalServerError},
		{"GET", "/v1/ops/health", "admin-token-0123456789", "", http.StatusInternalServerError},
	}
	for _, tt := range tests {
		req := httptest.NewRequest(tt.method, tt.path, strings.NewReader(tt.body))
		if tt.token != "" {
			req.Header.Set("Authorization", "Bearer "+tt.token)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tt.want {
			t.Errorf("%s %s = %d, want %d", tt.method, tt.path, rec.Code, tt.want)
		}
		if strings.Contains(rec.Body.String(), "10.0.0.7") {
			t.Errorf("%s %s leaked the internal error: %s", tt.method, tt.path, rec.Body)
		}
	}
}

func TestBearerParsing(t *testing.T) {
	for in, want := range map[string]string{
		"Bearer abc": "abc", "bearer  abc ": "abc", "Basic abc": "", "Bearer": "", "": "",
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("Authorization", in)
		if got := bearer(r); got != want {
			t.Errorf("bearer(%q) = %q, want %q", in, got, want)
		}
	}
}
