package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/NatiYoni/hookline/internal/signing"
	"github.com/NatiYoni/hookline/internal/store"
)

const (
	maxEventTypes      = 50
	maxNameLen         = 255
	maxIdempotencyKey  = 255
	defaultListLimit   = 50
	maxListLimit       = 200
	smallBodyLimit     = 16 << 10
	idempotencyHeader  = "Idempotency-Key"
	idempotentReplayed = "Idempotent-Replayed"
)

func (s *server) createTenant(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name string `json:"name"`
	}
	if !decode(w, r, smallBodyLimit, &in) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || len(in.Name) > 200 {
		writeError(w, http.StatusUnprocessableEntity, "invalid_name", "name must be 1-200 characters")
		return
	}
	t, key, err := s.store.CreateTenant(r.Context(), in.Name)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"tenant": t, "api_key": key})
}

type endpointView struct {
	store.Endpoint
	// Secret is only returned when the endpoint is created.
	Secret string `json:"secret,omitempty"`
}

func (s *server) createEndpoint(w http.ResponseWriter, r *http.Request) {
	var in struct {
		URL         string   `json:"url"`
		Description string   `json:"description"`
		EventTypes  []string `json:"event_types"`
		Secret      string   `json:"secret"`
	}
	if !decode(w, r, smallBodyLimit, &in) {
		return
	}
	if _, err := s.opts.Policy.CheckURL(in.URL); err != nil {
		writeError(w, http.StatusUnprocessableEntity, "invalid_url", err.Error())
		return
	}
	if len(in.Description) > 1000 {
		writeError(w, http.StatusUnprocessableEntity, "invalid_description", "description must be at most 1000 characters")
		return
	}
	if msg := validEventTypes(in.EventTypes); msg != "" {
		writeError(w, http.StatusUnprocessableEntity, "invalid_event_types", msg)
		return
	}
	if in.Secret == "" {
		sec, err := signing.NewSecret()
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		in.Secret = sec
	} else if _, err := signing.ParseSecret(in.Secret); err != nil {
		writeError(w, http.StatusUnprocessableEntity, "invalid_secret", err.Error())
		return
	}
	e, err := s.store.CreateEndpoint(r.Context(), store.Endpoint{
		TenantID: tenantFrom(r), URL: in.URL, Description: in.Description,
		Secret: in.Secret, EventTypes: in.EventTypes,
	})
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, endpointView{Endpoint: e, Secret: e.Secret})
}

func validEventTypes(ts []string) string {
	if len(ts) > maxEventTypes {
		return "at most 50 event types"
	}
	for _, t := range ts {
		if t == "" || len(t) > maxNameLen {
			return "event types must be 1-255 characters"
		}
	}
	return ""
}

func (s *server) listEndpoints(w http.ResponseWriter, r *http.Request) {
	limit := defaultListLimit
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > maxListLimit {
			writeError(w, http.StatusBadRequest, "invalid_limit", "limit must be 1-200")
			return
		}
		limit = n
	}
	es, err := s.store.ListEndpoints(r.Context(), tenantFrom(r), limit)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": es})
}

func (s *server) getEndpoint(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	e, err := s.store.GetEndpoint(r.Context(), tenantFrom(r), id)
	s.respond(w, r, http.StatusOK, e, err)
}

func (s *server) disableEndpoint(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	e, err := s.store.DisableEndpoint(r.Context(), tenantFrom(r), id)
	s.respond(w, r, http.StatusOK, e, err)
}

func (s *server) createMessage(w http.ResponseWriter, r *http.Request) {
	var in struct {
		EventType string          `json:"event_type"`
		Payload   json.RawMessage `json:"payload"`
	}
	if !decode(w, r, s.opts.MaxPayloadBytes, &in) {
		return
	}
	if in.EventType == "" || len(in.EventType) > maxNameLen {
		writeError(w, http.StatusUnprocessableEntity, "invalid_event_type", "event_type must be 1-255 characters")
		return
	}
	if len(in.Payload) == 0 || bytes.Equal(in.Payload, []byte("null")) {
		writeError(w, http.StatusUnprocessableEntity, "invalid_payload", "payload is required")
		return
	}
	key := r.Header.Get(idempotencyHeader)
	if len(key) > maxIdempotencyKey {
		writeError(w, http.StatusUnprocessableEntity, "invalid_idempotency_key", "Idempotency-Key must be at most 255 characters")
		return
	}

	var compact bytes.Buffer
	if err := json.Compact(&compact, in.Payload); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	h := sha256.New()
	h.Write([]byte(in.EventType))
	h.Write([]byte{0})
	h.Write(compact.Bytes())

	msg, n, created, err := s.store.CreateMessage(r.Context(), store.NewMessage{
		TenantID: tenantFrom(r), EventType: in.EventType, Payload: compact.Bytes(),
		IdempotencyKey: key, RequestHash: h.Sum(nil),
	})
	if errors.Is(err, store.ErrIdempotencyConflict) {
		writeError(w, http.StatusConflict, "idempotency_conflict", "Idempotency-Key was already used with a different request")
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	status := http.StatusCreated
	if !created {
		status = http.StatusOK
		w.Header().Set(idempotentReplayed, "true")
	}
	writeJSON(w, status, map[string]any{"message": msg, "deliveries": n})
}

func (s *server) getMessage(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	m, ds, err := s.store.GetMessage(r.Context(), tenantFrom(r), id)
	if ds == nil {
		ds = []store.Delivery{}
	}
	s.respond(w, r, http.StatusOK, map[string]any{"message": m, "deliveries": ds}, err)
}

func (s *server) listAttempts(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	as, err := s.store.ListAttempts(r.Context(), tenantFrom(r), id)
	if as == nil {
		as = []store.Attempt{}
	}
	s.respond(w, r, http.StatusOK, map[string]any{"data": as}, err)
}

func (s *server) replayDelivery(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	d, err := s.store.ReplayDelivery(r.Context(), tenantFrom(r), id)
	if errors.Is(err, store.ErrNotReplayable) {
		writeError(w, http.StatusConflict, "not_replayable", "delivery is still pending")
		return
	}
	s.respond(w, r, http.StatusAccepted, d, err)
}

// respond writes v, or maps a store error to its HTTP response.
func (s *server) respond(w http.ResponseWriter, r *http.Request, status int, v any, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "not found")
	case err != nil:
		s.internalError(w, r, err)
	default:
		writeJSON(w, status, v)
	}
}
