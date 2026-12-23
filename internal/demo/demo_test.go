package demo

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/NatiYoni/hookline/internal/signing"
	"github.com/NatiYoni/hookline/internal/store"
)

// fakeStore records endpoints so tests can sign requests with their secrets.
type fakeStore struct {
	mu        sync.Mutex
	endpoints map[string]store.Endpoint // url -> endpoint
	fail      bool
}

func (f *fakeStore) CreateTenant(context.Context, string) (store.Tenant, string, error) {
	if f.fail {
		return store.Tenant{}, "", errors.New("db down")
	}
	return store.Tenant{ID: uuid.New()}, "hk_test", nil
}

func (f *fakeStore) CreateEndpoint(_ context.Context, e store.Endpoint) (store.Endpoint, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	e.ID = uuid.New()
	f.endpoints[e.URL] = e
	return e, nil
}

type fixture struct {
	t     *testing.T
	st    *fakeStore
	d     *Demo
	h     http.Handler
	api   int // requests that reached the wrapped API
	clock time.Time
}

func newFixture(t *testing.T, lim Limits) *fixture {
	f := &fixture{t: t, st: &fakeStore{endpoints: map[string]store.Endpoint{}}, clock: time.Now()}
	f.d = New(f.st, Options{PublicURL: "https://demo.test", Limits: lim, Now: func() time.Time { return f.clock }})
	f.h = f.d.Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		f.api++
		w.WriteHeader(http.StatusTeapot)
	}))
	return f
}

func (f *fixture) do(method, path, body string, hdr http.Header) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	for k, v := range hdr {
		r.Header[k] = v
	}
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	return w
}

type sessionResp struct {
	SessionID string         `json:"session_id"`
	APIKey    string         `json:"api_key"`
	Endpoints []endpointInfo `json:"endpoints"`
}

func (f *fixture) session() sessionResp {
	w := f.do("POST", "/demo/session", "", nil)
	if w.Code != http.StatusCreated {
		f.t.Fatalf("create session: %d %s", w.Code, w.Body)
	}
	var s sessionResp
	if err := json.Unmarshal(w.Body.Bytes(), &s); err != nil {
		f.t.Fatal(err)
	}
	return s
}

// deliver sends a correctly signed webhook to the session's receiver.
func (f *fixture) deliver(s sessionResp, mode, msgID string) int {
	url := "https://demo.test/demo/hooks/" + s.SessionID + "/" + mode
	sec, err := signing.ParseSecret(f.st.endpoints[url].Secret)
	if err != nil {
		f.t.Fatal(err)
	}
	body := []byte(`{"type":"invoice.paid","data":{}}`)
	h := http.Header{}
	sec.SetHeaders(h, msgID, f.clock, body)
	return f.do("POST", "/demo/hooks/"+s.SessionID+"/"+mode, string(body), h).Code
}

func (f *fixture) received(s sessionResp) (bool, []Received) {
	w := f.do("GET", "/demo/hooks/"+s.SessionID, "", nil)
	var out struct {
		DownIsUp bool       `json:"down_is_up"`
		Received []Received `json:"received"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		f.t.Fatal(err)
	}
	return out.DownIsUp, out.Received
}

func TestSessionCreatesOneEndpointPerMode(t *testing.T) {
	f := newFixture(t, Limits{})
	s := f.session()
	if s.APIKey != "hk_test" || len(s.Endpoints) != 3 {
		t.Fatalf("unexpected session: %+v", s)
	}
	for i, m := range modes {
		want := "https://demo.test/demo/hooks/" + s.SessionID + "/" + m
		if s.Endpoints[i].Mode != m || s.Endpoints[i].URL != want {
			t.Fatalf("endpoint %d = %+v, want mode %s url %s", i, s.Endpoints[i], m, want)
		}
	}
}

func TestReceiverModes(t *testing.T) {
	f := newFixture(t, Limits{})
	s := f.session()

	if c := f.deliver(s, ModeOK, "msg_1"); c != http.StatusNoContent {
		t.Fatalf("ok receiver: %d", c)
	}
	for i := 1; i <= flakyFailures; i++ {
		if c := f.deliver(s, ModeFlaky, "msg_1"); c != http.StatusServiceUnavailable {
			t.Fatalf("flaky attempt %d: %d", i, c)
		}
	}
	if c := f.deliver(s, ModeFlaky, "msg_1"); c != http.StatusNoContent {
		t.Fatalf("flaky after failures: %d", c)
	}
	if c := f.deliver(s, ModeDown, "msg_1"); c != http.StatusInternalServerError {
		t.Fatalf("down receiver: %d", c)
	}

	w := f.do("POST", "/demo/hooks/"+s.SessionID+"/down/toggle", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("toggle: %d", w.Code)
	}
	if c := f.deliver(s, ModeDown, "msg_1"); c != http.StatusNoContent {
		t.Fatalf("down receiver after toggle: %d", c)
	}
	// A redelivery of the same message is flagged, as a receiver deduping on webhook-id would.
	f.deliver(s, ModeOK, "msg_1")

	up, rec := f.received(s)
	if !up || len(rec) != 7 {
		t.Fatalf("down_is_up=%v, %d received", up, len(rec))
	}
	if rec[0].Mode != ModeOK || !rec[0].Duplicate || !rec[0].Verified {
		t.Fatalf("newest entry should be a verified duplicate on ok: %+v", rec[0])
	}
	if rec[len(rec)-1].Duplicate {
		t.Fatalf("first delivery is not a duplicate: %+v", rec[len(rec)-1])
	}
}

func TestReceiverRejectsBadSignaturesAndUnknownSessions(t *testing.T) {
	f := newFixture(t, Limits{})
	s := f.session()
	h := http.Header{}
	signing.Secret("0123456789abcdef0123").SetHeaders(h, "msg_x", f.clock, []byte("{}"))
	if w := f.do("POST", "/demo/hooks/"+s.SessionID+"/ok", "{}", h); w.Code != http.StatusUnauthorized {
		t.Fatalf("wrong secret: %d", w.Code)
	}
	if _, rec := f.received(s); len(rec) != 1 || rec[0].Verified {
		t.Fatalf("bad signature should be logged unverified: %+v", rec)
	}
	if w := f.do("POST", "/demo/hooks/nope/ok", "{}", nil); w.Code != http.StatusGone {
		t.Fatalf("unknown session: %d", w.Code)
	}
	if w := f.do("POST", "/demo/hooks/"+s.SessionID+"/other", "{}", nil); w.Code != http.StatusGone {
		t.Fatalf("unknown mode: %d", w.Code)
	}
	if w := f.do("GET", "/demo/hooks/nope", "", nil); w.Code != http.StatusNotFound {
		t.Fatalf("list unknown session: %d", w.Code)
	}
	if w := f.do("POST", "/demo/hooks/nope/down/toggle", "", nil); w.Code != http.StatusNotFound {
		t.Fatalf("toggle unknown session: %d", w.Code)
	}
}

func TestGuardClosesEndpointWritesAndPassesTheRest(t *testing.T) {
	f := newFixture(t, Limits{})
	for _, tc := range []struct{ method, path string }{
		{"POST", "/v1/endpoints"},
		{"POST", "/v1/endpoints/"},
		{"DELETE", "/v1/endpoints/" + uuid.NewString()},
	} {
		if w := f.do(tc.method, tc.path, "{}", nil); w.Code != http.StatusForbidden {
			t.Fatalf("%s %s: %d", tc.method, tc.path, w.Code)
		}
	}
	if f.api != 0 {
		t.Fatalf("blocked requests reached the API")
	}
	for _, tc := range []struct{ method, path string }{
		{"GET", "/v1/endpoints"}, {"GET", "/healthz"}, {"POST", "/v1/messages"}, {"PUT", "/demo/session"},
	} {
		if w := f.do(tc.method, tc.path, "{}", nil); w.Code != http.StatusTeapot {
			t.Fatalf("%s %s should reach the API, got %d", tc.method, tc.path, w.Code)
		}
	}
}

func TestRateLimits(t *testing.T) {
	lim := Limits{SessionsPerIP: 2, SessionsTotal: 100, MessagesPerKey: 2, MessagesTotal: 3, Window: time.Minute}
	f := newFixture(t, lim)
	ip := http.Header{"X-Forwarded-For": {"198.51.100.7, 10.0.0.1"}}
	for i := 0; i < 2; i++ {
		if w := f.do("POST", "/demo/session", "", ip); w.Code != http.StatusCreated {
			t.Fatalf("session %d: %d", i, w.Code)
		}
	}
	if w := f.do("POST", "/demo/session", "", ip); w.Code != http.StatusTooManyRequests {
		t.Fatalf("third session from one IP: %d", w.Code)
	}
	if w := f.do("POST", "/demo/session", "", http.Header{"X-Forwarded-For": {"203.0.113.9"}}); w.Code != http.StatusCreated {
		t.Fatalf("another IP: %d", w.Code)
	}

	key := func(k string) http.Header { return http.Header{"Authorization": {"Bearer " + k}} }
	codes := []int{
		f.do("POST", "/v1/messages", "{}", key("a")).Code,
		f.do("POST", "/v1/messages", "{}", key("a")).Code,
		f.do("POST", "/v1/messages", "{}", key("a")).Code, // per-key limit
		f.do("POST", "/v1/messages", "{}", key("b")).Code,
		f.do("POST", "/v1/messages", "{}", key("c")).Code, // global limit
	}
	want := []int{418, 418, 429, 418, 429}
	for i := range want {
		if codes[i] != want[i] {
			t.Fatalf("message codes = %v, want %v", codes, want)
		}
	}
	f.clock = f.clock.Add(time.Minute)
	if w := f.do("POST", "/v1/messages", "{}", key("a")); w.Code != http.StatusTeapot {
		t.Fatalf("after the window: %d", w.Code)
	}
}

func TestIndexAndStoreErrors(t *testing.T) {
	f := newFixture(t, Limits{})
	w := f.do("GET", "/", "", nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Hookline") || w.Header().Get("Content-Security-Policy") == "" {
		t.Fatalf("index: %d", w.Code)
	}
	f.st.fail = true
	w = f.do("POST", "/demo/session", "", nil)
	if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "db down") {
		t.Fatalf("store error should be a generic 500: %d %s", w.Code, w.Body)
	}
}

func TestSessionsExpireAndAreCapped(t *testing.T) {
	f := newFixture(t, Limits{SessionsPerIP: 1 << 20, SessionsTotal: 1 << 20, MessagesPerKey: 1, MessagesTotal: 1, Window: time.Hour})
	first := f.session()
	f.clock = f.clock.Add(sessionTTL + time.Minute)
	f.session()
	if w := f.do("GET", "/demo/hooks/"+first.SessionID, "", nil); w.Code != http.StatusNotFound {
		t.Fatalf("expired session still listed: %d", w.Code)
	}
	for i := 0; i < maxSessions+5; i++ {
		f.clock = f.clock.Add(time.Millisecond)
		f.session()
	}
	if n := len(f.d.sessions); n > maxSessions {
		t.Fatalf("%d sessions kept, cap is %d", n, maxSessions)
	}
}

func TestClientIP(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "192.0.2.1:5555"
	if got := clientIP(r); got != "192.0.2.1" {
		t.Fatalf("clientIP = %q", got)
	}
	r.RemoteAddr = "garbage"
	if got := clientIP(r); got != "garbage" {
		t.Fatalf("clientIP = %q", got)
	}
}
