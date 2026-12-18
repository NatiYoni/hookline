// Package demo serves Hookline's public demo: a dashboard at /, throwaway
// tenants for visitors, and built-in test receivers that verify signatures
// and can be told to fail, so a visitor can watch retries, dead letters and
// replay happen against the real API, workers and database.
//
// It is only mounted when HOOKLINE_DEMO is on. Because anyone can use it,
// it closes the routes that would let a visitor point Hookline at an
// arbitrary URL (creating or deleting endpoints) and rate-limits sessions
// and messages.
package demo

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/NatiYoni/hookline/internal/signing"
	"github.com/NatiYoni/hookline/internal/store"
)

//go:embed static/index.html
var static embed.FS

// Receiver modes. Each demo session gets one endpoint of each.
const (
	ModeOK    = "ok"    // always answers 204
	ModeFlaky = "flaky" // answers 503 to the first flakyFailures attempts of each message
	ModeDown  = "down"  // answers 500 until the visitor brings it back up
)

var modes = []string{ModeOK, ModeFlaky, ModeDown}

const (
	flakyFailures   = 2
	maxReceived     = 100 // per session, newest kept
	maxSessions     = 1000
	sessionTTL      = 24 * time.Hour
	maxReceiverBody = 64 << 10
)

// Store is what the demo needs from the database.
type Store interface {
	CreateTenant(ctx context.Context, name string) (store.Tenant, string, error)
	CreateEndpoint(ctx context.Context, e store.Endpoint) (store.Endpoint, error)
}

// Limits caps what one visitor, and everyone together, can do.
type Limits struct {
	SessionsPerIP   int           // new sessions per IP per Window
	SessionsTotal   int           // new sessions per Window, all visitors
	MessagesPerKey  int           // POST /v1/messages per API key per Window
	MessagesTotal   int           // POST /v1/messages per Window, all visitors
	Window          time.Duration // the rate-limit window
	ReceiverLatency time.Duration // simulated work in each receiver call
}

// DefaultLimits suit a small free instance.
var DefaultLimits = Limits{
	SessionsPerIP: 10, SessionsTotal: 300, MessagesPerKey: 60, MessagesTotal: 2000,
	Window: time.Hour, ReceiverLatency: 30 * time.Millisecond,
}

// Options configures the demo.
type Options struct {
	PublicURL string // e.g. https://hookline-demo.onrender.com, no trailing slash
	Limits    Limits
	Log       *slog.Logger
	Now       func() time.Time
}

// Received is one request a demo receiver got.
type Received struct {
	At        time.Time       `json:"at"`
	Mode      string          `json:"mode"`
	WebhookID string          `json:"webhook_id"`
	Verified  bool            `json:"verified"`
	Status    int             `json:"status"`
	Duplicate bool            `json:"duplicate"`
	Body      json.RawMessage `json:"body,omitempty"`
}

type session struct {
	created   time.Time
	secrets   map[string]signing.Secret // mode -> secret
	downIsUp  bool
	attempts  map[string]int  // mode + webhook-id -> requests seen
	delivered map[string]bool // mode + webhook-id -> answered 2xx
	received  []Received
}

// Demo holds the in-memory state of the demo receivers.
type Demo struct {
	st   Store
	opts Options

	mu       sync.Mutex
	sessions map[string]*session
	limiter  *limiter
}

// New returns a demo backed by st.
func New(st Store, opts Options) *Demo {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Limits == (Limits{}) {
		opts.Limits = DefaultLimits
	}
	if opts.Log == nil {
		opts.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &Demo{st: st, opts: opts, sessions: map[string]*session{}, limiter: newLimiter(opts.Now, opts.Limits.Window)}
}

// Wrap mounts the demo routes in front of the API handler.
func (d *Demo) Wrap(api http.Handler) http.Handler {
	r := chi.NewRouter()
	r.Get("/", d.index)
	r.Post("/demo/session", d.createSession)
	r.Get("/demo/hooks/{sid}", d.listReceived)
	r.Post("/demo/hooks/{sid}/down/toggle", d.toggleDown)
	r.Post("/demo/hooks/{sid}/{mode}", d.receive)
	r.NotFound(d.guard(api).ServeHTTP)
	r.MethodNotAllowed(d.guard(api).ServeHTTP)
	return r
}

func (d *Demo) index(w http.ResponseWriter, _ *http.Request) {
	page, _ := static.ReadFile("static/index.html")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self'")
	_, _ = w.Write(page)
}

// guard closes the API routes that are unsafe on a public instance and
// rate-limits message intake.
func (d *Demo) guard(api http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimRight(r.URL.Path, "/")
		switch {
		case p == "/v1/endpoints" && r.Method == http.MethodPost,
			strings.HasPrefix(p, "/v1/endpoints/") && r.Method == http.MethodDelete:
			writeError(w, http.StatusForbidden, "demo_read_only",
				"endpoints are fixed in the public demo; run Hookline yourself to add your own")
			return
		case p == "/v1/messages" && r.Method == http.MethodPost:
			lim := d.opts.Limits
			if !d.limiter.allow(quota{"msg-all", lim.MessagesTotal}, quota{"msg:" + bearer(r), lim.MessagesPerKey}) {
				w.Header().Set("Retry-After", "60")
				writeError(w, http.StatusTooManyRequests, "rate_limited", "the public demo's message limit was reached; try again later")
				return
			}
		}
		api.ServeHTTP(w, r)
	})
}

type endpointInfo struct {
	ID   string `json:"id"`
	Mode string `json:"mode"`
	URL  string `json:"url"`
}

func (d *Demo) createSession(w http.ResponseWriter, r *http.Request) {
	lim := d.opts.Limits
	if !d.limiter.allow(quota{"sess-all", lim.SessionsTotal}, quota{"sess:" + clientIP(r), lim.SessionsPerIP}) {
		w.Header().Set("Retry-After", "300")
		writeError(w, http.StatusTooManyRequests, "rate_limited", "too many demo sessions from here; try again later")
		return
	}
	sid := randomID()
	t, key, err := d.st.CreateTenant(r.Context(), "demo-"+sid)
	if err != nil {
		d.internal(w, err)
		return
	}
	s := &session{created: d.opts.Now(), secrets: map[string]signing.Secret{}, attempts: map[string]int{}, delivered: map[string]bool{}}
	var eps []endpointInfo
	for _, m := range modes {
		raw, err := signing.NewSecret()
		if err != nil {
			d.internal(w, err)
			return
		}
		sec, _ := signing.ParseSecret(raw)
		url := d.opts.PublicURL + "/demo/hooks/" + sid + "/" + m
		e, err := d.st.CreateEndpoint(r.Context(), store.Endpoint{
			TenantID: t.ID, URL: url, Description: describe(m), Secret: raw, EventTypes: []string{},
		})
		if err != nil {
			d.internal(w, err)
			return
		}
		s.secrets[m] = sec
		eps = append(eps, endpointInfo{ID: e.ID.String(), Mode: m, URL: url})
	}

	d.mu.Lock()
	d.evictLocked()
	d.sessions[sid] = s
	d.mu.Unlock()

	writeJSON(w, http.StatusCreated, map[string]any{"session_id": sid, "api_key": key, "endpoints": eps})
}

func describe(mode string) string {
	switch mode {
	case ModeFlaky:
		return "Demo receiver: fails the first two attempts of every message"
	case ModeDown:
		return "Demo receiver: returns 500 until brought back up"
	}
	return "Demo receiver: always succeeds"
}

// evictLocked drops expired sessions, then the oldest if still full.
func (d *Demo) evictLocked() {
	now := d.opts.Now()
	var oldest string
	for id, s := range d.sessions {
		if now.Sub(s.created) > sessionTTL {
			delete(d.sessions, id)
			continue
		}
		if oldest == "" || s.created.Before(d.sessions[oldest].created) {
			oldest = id
		}
	}
	if len(d.sessions) >= maxSessions && oldest != "" {
		delete(d.sessions, oldest)
	}
}

// receive is a demo webhook receiver. It verifies the Standard Webhooks
// signature, then answers according to its mode.
func (d *Demo) receive(w http.ResponseWriter, r *http.Request) {
	sid, mode := chi.URLParam(r, "sid"), chi.URLParam(r, "mode")
	body, err := io.ReadAll(io.LimitReader(r.Body, maxReceiverBody))
	if err != nil {
		http.Error(w, "read error", http.StatusBadRequest)
		return
	}
	if d.opts.Limits.ReceiverLatency > 0 {
		time.Sleep(d.opts.Limits.ReceiverLatency)
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	s, ok := d.sessions[sid]
	sec, known := s.secretFor(mode)
	if !ok || !known {
		// 410 tells Hookline to stop retrying (sessions do not survive a restart).
		http.Error(w, "unknown demo session", http.StatusGone)
		return
	}
	rec := Received{At: d.opts.Now(), Mode: mode, WebhookID: r.Header.Get(signing.HeaderID)}
	if signing.Verify(r.Header, body, d.opts.Now(), signing.DefaultTolerance, sec) != nil {
		rec.Status = http.StatusUnauthorized
		s.record(rec)
		http.Error(w, "bad signature", http.StatusUnauthorized)
		return
	}
	rec.Verified = true
	rec.Body = json.RawMessage(body)
	key := mode + "|" + rec.WebhookID
	s.attempts[key]++
	rec.Duplicate = s.delivered[key]

	switch {
	case mode == ModeFlaky && s.attempts[key] <= flakyFailures:
		rec.Status = http.StatusServiceUnavailable
		w.Header().Set("Retry-After", "2")
	case mode == ModeDown && !s.downIsUp:
		rec.Status = http.StatusInternalServerError
	default:
		rec.Status = http.StatusNoContent
		s.delivered[key] = true
	}
	s.record(rec)
	w.WriteHeader(rec.Status)
}

func (s *session) secretFor(mode string) (signing.Secret, bool) {
	if s == nil {
		return nil, false
	}
	sec, ok := s.secrets[mode]
	return sec, ok
}

func (s *session) record(r Received) {
	s.received = append(s.received, r)
	if len(s.received) > maxReceived {
		s.received = s.received[len(s.received)-maxReceived:]
	}
}

func (d *Demo) listReceived(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	s, ok := d.sessions[chi.URLParam(r, "sid")]
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "unknown demo session")
		return
	}
	out := make([]Received, len(s.received))
	for i, rec := range s.received {
		out[len(out)-1-i] = rec // newest first
	}
	writeJSON(w, http.StatusOK, map[string]any{"down_is_up": s.downIsUp, "received": out})
}

func (d *Demo) toggleDown(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	s, ok := d.sessions[chi.URLParam(r, "sid")]
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "unknown demo session")
		return
	}
	s.downIsUp = !s.downIsUp
	writeJSON(w, http.StatusOK, map[string]any{"down_is_up": s.downIsUp})
}

func (d *Demo) internal(w http.ResponseWriter, err error) {
	d.opts.Log.Error("demo error", "err", err)
	writeError(w, http.StatusInternalServerError, "internal", "internal error")
}

// --- rate limiting: fixed windows, in memory, good enough for one instance ---

type window struct {
	start time.Time
	n     int
}

type limiter struct {
	mu     sync.Mutex
	now    func() time.Time
	size   time.Duration
	counts map[string]*window
}

func newLimiter(now func() time.Time, size time.Duration) *limiter {
	return &limiter{now: now, size: size, counts: map[string]*window{}}
}

type quota struct {
	key string
	max int
}

// allow counts one use against every quota, or none if any is exhausted.
func (l *limiter) allow(qs ...quota) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if len(l.counts) > 10000 {
		for k, w := range l.counts {
			if now.Sub(w.start) >= l.size {
				delete(l.counts, k)
			}
		}
	}
	ws := make([]*window, len(qs))
	for i, q := range qs {
		w, ok := l.counts[q.key]
		if !ok || now.Sub(w.start) >= l.size {
			w = &window{start: now}
			l.counts[q.key] = w
		}
		if w.n >= q.max {
			return false
		}
		ws[i] = w
	}
	for _, w := range ws {
		w.n++
	}
	return true
}

// --- helpers ---

// clientIP prefers the first X-Forwarded-For hop, which is what hosting
// proxies such as Render's set.
func clientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		return strings.TrimSpace(strings.Split(xff, ",")[0])
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func bearer(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if len(h) > 7 && strings.EqualFold(h[:7], "bearer ") {
		return strings.TrimSpace(h[7:])
	}
	return ""
}

func randomID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": msg}})
}
