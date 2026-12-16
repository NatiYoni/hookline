// Command receiver is a tiny webhook endpoint for local testing. It verifies
// each request's Standard Webhooks signature and prints the event.
//
//	HOOKLINE_SECRET=whsec_... go run ./examples/receiver
package main

import (
	"io"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/NatiYoni/hookline/internal/signing"
)

func main() {
	secret, err := signing.ParseSecret(os.Getenv("HOOKLINE_SECRET"))
	if err != nil {
		log.Fatalf("set HOOKLINE_SECRET to the endpoint secret: %v", err)
	}
	addr := os.Getenv("LISTEN_ADDR")
	if addr == "" {
		addr = ":9000"
	}
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			http.Error(w, "read error", http.StatusBadRequest)
			return
		}
		if err := signing.Verify(r.Header, body, time.Now(), signing.DefaultTolerance, secret); err != nil {
			log.Printf("rejected %s: %v", r.Header.Get(signing.HeaderID), err)
			http.Error(w, "bad signature", http.StatusUnauthorized)
			return
		}
		// Hookline delivers at least once: dedupe on webhook-id in real code.
		log.Printf("verified %s: %s", r.Header.Get(signing.HeaderID), body)
		w.WriteHeader(http.StatusNoContent)
	})
	log.Printf("receiver listening on %s", addr)
	srv := &http.Server{Addr: addr, ReadHeaderTimeout: 5 * time.Second}
	log.Fatal(srv.ListenAndServe())
}
