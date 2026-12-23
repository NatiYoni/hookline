// Command hookline runs the Hookline API and delivery workers.
//
//	hookline serve    run migrations, then the API and/or workers (HOOKLINE_ROLE)
//	hookline migrate  apply migrations and exit
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/NatiYoni/hookline/internal/api"
	"github.com/NatiYoni/hookline/internal/config"
	"github.com/NatiYoni/hookline/internal/delivery"
	"github.com/NatiYoni/hookline/internal/demo"
	"github.com/NatiYoni/hookline/internal/netguard"
	"github.com/NatiYoni/hookline/internal/store"
)

// shutdownGrace bounds how long in-flight HTTP requests get on shutdown.
const shutdownGrace = 20 * time.Second

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(log, os.Args[1:]); err != nil {
		log.Error("exiting", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger, args []string) error {
	cmd := "serve"
	if len(args) > 0 {
		cmd = args[0]
	}
	if cmd != "serve" && cmd != "migrate" {
		return fmt.Errorf("unknown command %q (want serve or migrate)", cmd)
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	st, err := store.OpenInSchema(ctx, cfg.DatabaseURL, cfg.DBSchema)
	if err != nil {
		return err
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		return err
	}
	log.Info("migrations applied")
	if cmd == "migrate" {
		return nil
	}

	policy := netguard.Policy{AllowPrivate: cfg.AllowPrivateNetworks}
	if policy.AllowPrivate {
		log.Warn("HOOKLINE_ALLOW_PRIVATE_NETWORKS is on: SSRF protection is disabled")
	}

	var wg sync.WaitGroup
	errc := make(chan error, 1)

	if cfg.Role == "all" || cfg.Role == "worker" {
		w := delivery.NewWorker(st, cfg.Worker, policy, log.With("component", "worker"))
		wg.Add(1)
		go func() { defer wg.Done(); w.Run(ctx) }()
		log.Info("worker started", "concurrency", cfg.Worker.Concurrency)
	}

	if cfg.Role == "all" || cfg.Role == "api" {
		handler := api.NewHandler(st, api.Options{
			AdminToken: cfg.AdminToken, MaxPayloadBytes: cfg.MaxPayloadBytes,
			Policy: policy, Log: log.With("component", "api"),
		})
		if cfg.Demo {
			handler = demo.New(st, demo.Options{PublicURL: cfg.PublicURL, Log: log.With("component", "demo")}).Wrap(handler)
			log.Info("public demo enabled", "url", cfg.PublicURL)
		}
		srv := &http.Server{
			Addr:              cfg.ListenAddr,
			Handler:           handler,
			ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout:       30 * time.Second,
			WriteTimeout:      30 * time.Second,
			IdleTimeout:       120 * time.Second,
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			log.Info("api listening", "addr", cfg.ListenAddr)
			if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errc <- err
				stop()
			}
		}()
		go func() {
			<-ctx.Done()
			sctx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
			defer cancel()
			_ = srv.Shutdown(sctx)
		}()
	}

	<-ctx.Done()
	log.Info("shutting down")
	wg.Wait()
	select {
	case err := <-errc:
		return err
	default:
		return nil
	}
}
