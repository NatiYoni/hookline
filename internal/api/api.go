// Package api serves Hookline's REST API (see README, "API").
package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/google/uuid"

	"github.com/NatiYoni/hookline/internal/netguard"
	"github.com/NatiYoni/hookline/internal/store"
)

// Ops health thresholds (R6). Breaching either makes /v1/ops/health
// answer 503, so an uptime monitor pages on "falling behind", not only on
// "process down".
const (
	maxDueBacklog   = 1000
	maxOldestDueAge = 5 * time.Minute
)

// Store is the subset of the store the API uses.
type Store interface {
	Ping(ctx context.Context) error
	CreateTenant(ctx context.Context, name string) (store.Tenant, string, error)
	TenantForAPIKey(ctx context.Context, key string) (uuid.UUID, error)
	CreateEndpoint(ctx context.Context, e store.Endpoint) (store.Endpoint, error)
	GetEndpoint(ctx context.Context, tenantID, id uuid.UUID) (store.Endpoint, error)
	ListEndpoints(ctx context.Context, tenantID uuid.UUID, limit int) ([]store.Endpoint, error)
	DisableEndpoint(ctx context.Context, tenantID, id uuid.UUID) (store.Endpoint, error)
	CreateMessage(ctx context.Context, in store.NewMessage) (store.Message, int, bool, error)
	GetMessage(ctx context.Context, tenantID, id uuid.UUID) (store.Message, []store.Delivery, error)
	ListAttempts(ctx context.Context, tenantID, deliveryID uuid.UUID) ([]store.Attempt, error)
	ReplayDelivery(ctx context.Context, tenantID, id uuid.UUID) (store.Delivery, error)
	Stats(ctx context.Context) (store.QueueStats, error)
}

// Options configures the API server.
type Options struct {
	AdminToken      string
	MaxPayloadBytes int64
	Policy          netguard.Policy
	Log             *slog.Logger
}

type server struct {
	store Store
	opts  Options
}

// NewHandler returns the HTTP handler for the whole API.
func NewHandler(st Store, opts Options) http.Handler {
	s := &server{store: st, opts: opts}
	r := chi.NewRouter()
	r.Use(middleware.RequestID, s.logRequests, middleware.Recoverer)

	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	r.Get("/readyz", s.ready)

	r.Route("/v1", func(r chi.Router) {
		r.Group(func(r chi.Router) {
			r.Use(s.requireAdmin)
			r.Post("/tenants", s.createTenant)
			r.Get("/ops/health", s.opsHealth)
		})
		r.Group(func(r chi.Router) {
			r.Use(s.requireTenant)
			r.Post("/endpoints", s.createEndpoint)
			r.Get("/endpoints", s.listEndpoints)
			r.Get("/endpoints/{id}", s.getEndpoint)
			r.Delete("/endpoints/{id}", s.disableEndpoint)
			r.Post("/messages", s.createMessage)
			r.Get("/messages/{id}", s.getMessage)
			r.Get("/deliveries/{id}/attempts", s.listAttempts)
			r.Post("/deliveries/{id}/replay", s.replayDelivery)
		})
	})
	r.NotFound(func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "no such route")
	})
	r.MethodNotAllowed(func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
	})
	return r
}

type ctxKey int

const tenantKey ctxKey = 0

func tenantFrom(r *http.Request) uuid.UUID { return r.Context().Value(tenantKey).(uuid.UUID) }

func bearer(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if len(h) > 7 && strings.EqualFold(h[:7], "bearer ") {
		return strings.TrimSpace(h[7:])
	}
	return ""
}

func (s *server) requireAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := bearer(r)
		if s.opts.AdminToken == "" || subtle.ConstantTimeCompare([]byte(tok), []byte(s.opts.AdminToken)) != 1 {
			writeError(w, http.StatusUnauthorized, "unauthorized", "admin token required")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *server) requireTenant(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := bearer(r)
		if key == "" {
			writeError(w, http.StatusUnauthorized, "unauthorized", "API key required")
			return
		}
		id, err := s.store.TenantForAPIKey(r.Context(), key)
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusUnauthorized, "unauthorized", "invalid API key")
			return
		}
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), tenantKey, id)))
	})
}

func (s *server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
		start := time.Now()
		next.ServeHTTP(ww, r)
		s.opts.Log.Info("http request", "method", r.Method, "path", r.URL.Path, "status", ww.Status(),
			"duration_ms", time.Since(start).Milliseconds(), "request_id", middleware.GetReqID(r.Context()))
	})
}

func (s *server) ready(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.store.Ping(ctx); err != nil {
		writeError(w, http.StatusServiceUnavailable, "not_ready", "database unreachable")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
}

func (s *server) opsHealth(w http.ResponseWriter, r *http.Request) {
	st, err := s.store.Stats(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	var problems []string
	if st.Due >= maxDueBacklog {
		problems = append(problems, "due backlog above threshold")
	}
	if st.OldestDueAgeS >= maxOldestDueAge.Seconds() {
		problems = append(problems, "oldest due delivery is too old")
	}
	code, status := http.StatusOK, "ok"
	if len(problems) > 0 {
		code, status = http.StatusServiceUnavailable, "degraded"
	}
	writeJSON(w, code, map[string]any{"status": status, "problems": problems, "queue": st})
}

// --- helpers ---

type apiError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]apiError{"error": {Code: code, Message: msg}})
}

func (s *server) internalError(w http.ResponseWriter, r *http.Request, err error) {
	s.opts.Log.Error("internal error", "err", err, "path", r.URL.Path, "request_id", middleware.GetReqID(r.Context()))
	writeError(w, http.StatusInternalServerError, "internal", "internal error")
}

// decode reads a JSON body of at most limit bytes into v.
func decode(w http.ResponseWriter, r *http.Request, limit int64, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "request body too large")
			return false
		}
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return false
	}
	return true
}

func pathID(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "not found")
		return uuid.Nil, false
	}
	return id, true
}
