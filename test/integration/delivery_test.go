package integration

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/NatiYoni/hookline/internal/config"
	"github.com/NatiYoni/hookline/internal/delivery"
	"github.com/NatiYoni/hookline/internal/netguard"
	"github.com/NatiYoni/hookline/internal/store"
)

func TestSignedDeliveryEndToEnd(t *testing.T) {
	e := newEnv(t)
	key := e.tenant("acme")
	rcv := newReceiver(t)
	ep := e.endpoint(key, rcv.URL)
	rcv.useSecret(t, ep.Secret)

	msgID, n := e.send(key, "invoice.paid", map[string]any{"invoice": "inv_1", "amount": 1200})
	if n != 1 {
		t.Fatalf("deliveries = %d, want 1", n)
	}
	e.drain()

	got := rcv.got()
	if len(got) != 1 {
		t.Fatalf("receiver got %d requests, want 1", len(got))
	}
	if got[0].Verified != nil {
		t.Fatalf("signature did not verify: %v", got[0].Verified)
	}
	if got[0].ID != msgID {
		t.Fatalf("webhook-id = %s, want message id %s", got[0].ID, msgID)
	}
	if got[0].Body["type"] != "invoice.paid" || got[0].Body["data"].(map[string]any)["invoice"] != "inv_1" {
		t.Fatalf("unexpected envelope: %v", got[0].Body)
	}

	ds := e.deliveries(key, msgID)
	if len(ds) != 1 || ds[0].Status != "succeeded" || ds[0].AttemptCount != 1 {
		t.Fatalf("delivery = %+v, want one succeeded attempt", ds)
	}
	var attempts struct {
		Data []store.Attempt `json:"data"`
	}
	e.call("GET", "/v1/deliveries/"+ds[0].ID+"/attempts", key, nil, &attempts)
	if len(attempts.Data) != 1 || attempts.Data[0].StatusCode == nil || *attempts.Data[0].StatusCode != 200 {
		t.Fatalf("attempts = %+v", attempts.Data)
	}
}

func TestFanOutRespectsEventFilterAndDisabledEndpoints(t *testing.T) {
	e := newEnv(t)
	key := e.tenant("acme")
	all, paid, other, off := newReceiver(t), newReceiver(t), newReceiver(t), newReceiver(t)
	e.endpoint(key, all.URL)
	e.endpoint(key, paid.URL, "invoice.paid")
	e.endpoint(key, other.URL, "user.created")
	disabled := e.endpoint(key, off.URL)
	if r := e.call("DELETE", "/v1/endpoints/"+disabled.ID, key, nil, nil); r.StatusCode != 200 {
		t.Fatalf("disable: %d", r.StatusCode)
	}

	if _, n := e.send(key, "invoice.paid", map[string]int{"n": 1}); n != 2 {
		t.Fatalf("deliveries = %d, want 2 (all + invoice.paid)", n)
	}
	e.drain()
	if len(all.got()) != 1 || len(paid.got()) != 1 || len(other.got()) != 0 || len(off.got()) != 0 {
		t.Fatalf("got all=%d paid=%d other=%d disabled=%d", len(all.got()), len(paid.got()), len(other.got()), len(off.got()))
	}
}

func TestRetriesWithBackoffUntilSuccess(t *testing.T) {
	e := newEnv(t)
	key := e.tenant("acme")
	rcv := newReceiver(t, 500, 503, 200)
	e.endpoint(key, rcv.URL)

	msgID, _ := e.send(key, "order.created", map[string]int{"id": 7})
	e.drain()

	ds := e.deliveries(key, msgID)
	if ds[0].Status != "succeeded" || ds[0].AttemptCount != 3 {
		t.Fatalf("delivery = %+v, want succeeded after 3 attempts", ds[0])
	}
	var attempts struct {
		Data []store.Attempt `json:"data"`
	}
	e.call("GET", "/v1/deliveries/"+ds[0].ID+"/attempts", key, nil, &attempts)
	var codes []int
	for _, a := range attempts.Data {
		codes = append(codes, *a.StatusCode)
	}
	if fmt.Sprint(codes) != "[500 503 200]" {
		t.Fatalf("attempt codes = %v", codes)
	}
}

func TestDeadLetterThenReplay(t *testing.T) {
	e := newEnv(t, func(c *config.WorkerConfig) { c.MaxAttempts = 3 })
	key := e.tenant("acme")
	rcv := newReceiver(t, 500, 500, 500, 200)
	e.endpoint(key, rcv.URL)

	msgID, _ := e.send(key, "order.created", map[string]int{"id": 1})
	e.drain()
	d := e.deliveries(key, msgID)[0]
	if d.Status != "dead" || d.AttemptCount != 3 || d.LastError == nil || !strings.Contains(*d.LastError, "gave up after 3") {
		t.Fatalf("delivery = %+v, want dead after 3 attempts", d)
	}

	if r := e.call("POST", "/v1/deliveries/"+d.ID+"/replay", key, nil, nil); r.StatusCode != 202 {
		t.Fatalf("replay: %d", r.StatusCode)
	}
	// Replaying a pending delivery is refused.
	if r := e.call("POST", "/v1/deliveries/"+d.ID+"/replay", key, nil, nil); r.StatusCode != 409 {
		t.Fatalf("second replay: %d, want 409", r.StatusCode)
	}
	e.drain()
	d = e.deliveries(key, msgID)[0]
	if d.Status != "succeeded" || d.AttemptCount != 4 {
		t.Fatalf("after replay = %+v, want succeeded on attempt 4", d)
	}
}

func TestGoneIsNotRetried(t *testing.T) {
	e := newEnv(t)
	key := e.tenant("acme")
	rcv := newReceiver(t, 410)
	e.endpoint(key, rcv.URL)
	msgID, _ := e.send(key, "x", map[string]int{"a": 1})
	e.drain()
	d := e.deliveries(key, msgID)[0]
	if d.Status != "dead" || d.AttemptCount != 1 {
		t.Fatalf("delivery = %+v, want dead after 1 attempt", d)
	}
}

func TestRetryWindowGivesUp(t *testing.T) {
	e := newEnv(t, func(c *config.WorkerConfig) {
		c.RetryWindow = time.Millisecond
		c.BackoffBase, c.BackoffMax = time.Second, time.Second
		c.MaxAttempts = 100
	})
	key := e.tenant("acme")
	rcv := newReceiver(t, 500)
	e.endpoint(key, rcv.URL)
	msgID, _ := e.send(key, "x", map[string]int{"a": 1})
	e.drain()
	d := e.deliveries(key, msgID)[0]
	if d.Status != "dead" || d.LastError == nil || !strings.Contains(*d.LastError, "retry window") {
		t.Fatalf("delivery = %+v, want dead by retry window", d)
	}
}

// A worker that dies mid-delivery must not lose the message: once its lease
// expires another worker delivers it, and the dead worker's late result is
// discarded.
func TestCrashedWorkerLeaseExpiresAndMessageIsDelivered(t *testing.T) {
	e := newEnv(t)
	key := e.tenant("acme")
	rcv := newReceiver(t)
	e.endpoint(key, rcv.URL)
	msgID, _ := e.send(key, "x", map[string]int{"a": 1})

	ctx := context.Background()
	crashed, err := testStore.ClaimDue(ctx, 10, 300*time.Millisecond) // claimed, then "crashes"
	if err != nil || len(crashed) != 1 {
		t.Fatalf("claim = %d, %v", len(crashed), err)
	}
	if n, _ := e.worker.RunOnce(ctx); n != 0 {
		t.Fatalf("leased delivery was claimed twice (%d)", n)
	}
	time.Sleep(350 * time.Millisecond)
	e.drain()

	if len(rcv.got()) != 1 {
		t.Fatalf("receiver got %d, want 1", len(rcv.got()))
	}
	d := e.deliveries(key, msgID)[0]
	if d.Status != "succeeded" || d.AttemptCount != 2 {
		t.Fatalf("delivery = %+v, want succeeded on attempt 2", d)
	}
	err = testStore.CompleteAttempt(ctx, crashed[0], store.Attempt{AttemptNo: 1, StartedAt: time.Now()},
		store.Outcome{Status: "dead", Error: "late"})
	if !errors.Is(err, store.ErrLeaseLost) {
		t.Fatalf("late result: %v, want ErrLeaseLost", err)
	}
	if d := e.deliveries(key, msgID)[0]; d.Status != "succeeded" {
		t.Fatalf("late result overwrote delivery: %+v", d)
	}
}

// Several workers polling the same queue deliver every message exactly once
// in normal operation (FOR UPDATE SKIP LOCKED).
func TestConcurrentWorkersDeliverEachMessageOnce(t *testing.T) {
	e := newEnv(t)
	key := e.tenant("acme")

	var mu sync.Mutex
	seen := map[string]int{}
	rcv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen[r.Header.Get("webhook-id")]++
		mu.Unlock()
	}))
	defer rcv.Close()
	e.endpoint(key, rcv.URL)

	const messages = 300
	for i := 0; i < messages; i++ {
		e.send(key, "bulk", map[string]int{"i": i})
	}

	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		w := delivery.NewWorker(testStore, e.wcfg, netguard.Policy{AllowPrivate: true}, discardLog())
		wg.Add(1)
		go func() { defer wg.Done(); w.Run(ctx) }()
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		st, err := testStore.Stats(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if st.Pending == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("still pending: %+v", st)
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	wg.Wait()

	mu.Lock()
	defer mu.Unlock()
	if len(seen) != messages {
		t.Fatalf("distinct messages delivered = %d, want %d", len(seen), messages)
	}
	for id, n := range seen {
		if n != 1 {
			t.Fatalf("message %s delivered %d times", id, n)
		}
	}
}

// SSRF protection holds at dial time even if a private URL got into the
// database (for example through DNS rebinding after the URL was checked).
func TestPrivateAddressBlockedAtDialTime(t *testing.T) {
	e := newEnv(t)
	key := e.tenant("acme")
	rcv := newReceiver(t)
	e.endpoint(key, rcv.URL)
	msgID, _ := e.send(key, "x", map[string]int{"a": 1})

	strict := delivery.NewWorker(testStore, e.wcfg, netguard.Policy{}, discardLog())
	if _, err := strict.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(rcv.got()) != 0 {
		t.Fatal("request reached a loopback address")
	}
	d := e.deliveries(key, msgID)[0]
	if d.Status != "dead" || d.LastError == nil || !strings.Contains(*d.LastError, "not allowed") {
		t.Fatalf("delivery = %+v, want dead with blocked error", d)
	}
}

func TestDisablingEndpointGivesUpPendingDeliveries(t *testing.T) {
	e := newEnv(t)
	key := e.tenant("acme")
	rcv := newReceiver(t)
	ep := e.endpoint(key, rcv.URL)
	msgID, _ := e.send(key, "x", map[string]int{"a": 1})
	e.call("DELETE", "/v1/endpoints/"+ep.ID, key, nil, nil)
	e.drain()
	d := e.deliveries(key, msgID)[0]
	if d.Status != "dead" || len(rcv.got()) != 0 {
		t.Fatalf("delivery = %+v, receiver got %d", d, len(rcv.got()))
	}
}

func TestUnreachableEndpointIsRetried(t *testing.T) {
	e := newEnv(t, func(c *config.WorkerConfig) { c.MaxAttempts = 2 })
	key := e.tenant("acme")
	dead := httptest.NewServer(http.NotFoundHandler())
	url := dead.URL
	dead.Close() // nothing listens here any more
	e.endpoint(key, url)
	msgID, _ := e.send(key, "x", map[string]int{"a": 1})
	e.drain()
	d := e.deliveries(key, msgID)[0]
	if d.Status != "dead" || d.AttemptCount != 2 || d.LastError == nil || !strings.Contains(*d.LastError, "connect") {
		t.Fatalf("delivery = %+v, want dead after 2 connection failures", d)
	}
}

func TestMigrateIsIdempotent(t *testing.T) {
	if err := testStore.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestStoreNotFoundPaths(t *testing.T) {
	newEnv(t)
	ctx := context.Background()
	if _, err := testStore.ReplayDelivery(ctx, uuid.New(), uuid.New()); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("replay unknown: %v", err)
	}
	if _, err := testStore.ListAttempts(ctx, uuid.New(), uuid.New()); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("attempts unknown: %v", err)
	}
	if _, err := testStore.TenantForAPIKey(ctx, "hk_nope"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("api key unknown: %v", err)
	}
}
