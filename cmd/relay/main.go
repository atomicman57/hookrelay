// Command relay is HookRelay's single binary: `relay serve|migrate|seed|--version`.
// This file is wiring only; logic lives in internal/.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sync/errgroup"
	"golang.org/x/time/rate"

	"github.com/atomicman57/hookrelay/internal/config"
	"github.com/atomicman57/hookrelay/internal/engine"
	"github.com/atomicman57/hookrelay/internal/httpapi"
	"github.com/atomicman57/hookrelay/internal/store"
	"github.com/atomicman57/hookrelay/internal/telemetry"
	"github.com/atomicman57/hookrelay/internal/webhook"
)

var version = "dev" // set with -ldflags "-X main.version=..."

const usage = "usage: relay serve [-roles api,worker] | migrate [up|down] | seed -tenant NAME | --version"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Stdout)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "relay:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	switch args[0] {
	case "--version", "-version", "version":
		_, err := fmt.Fprintln(out, version)
		return err
	case "healthcheck":
		return healthcheck(ctx)
	case "serve":
		return serve(ctx, args[1:])
	case "migrate":
		return migrate(ctx, args[1:], out)
	case "seed":
		return seed(ctx, args[1:], out)
	default:
		return fmt.Errorf("unknown command %q\n%s", args[0], usage)
	}
}

func serve(ctx context.Context, args []string) error { return serveOn(ctx, args, nil) }

func serveOn(ctx context.Context, args []string, listener net.Listener) error {
	cfg, err := config.FromEnv()
	if err != nil {
		return err
	}
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.StringVar(&cfg.Roles, "roles", cfg.Roles, "comma list of roles: api,worker")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := cfg.ValidateServe(); err != nil {
		return err
	}
	log := telemetry.NewLogger(os.Stdout, cfg.LogLevel)
	log.Info("starting relay", append([]any{"version", version}, cfg.Redacted()...)...)
	shutdownTracing, err := telemetry.SetupTracing(ctx, "hookrelay", version, cfg.OTLPEndpoint)
	if err != nil {
		return err
	}
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := shutdownTracing(shutdownCtx); err != nil {
			log.Error("shutdown tracing failed")
		}
	}()

	pool, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	s := store.New(pool)
	sealer, err := store.NewSealer(cfg.SecretsKey)
	if err != nil {
		return err
	}
	reg, metrics := newRegistry(s)

	var draining atomic.Bool
	srv := &http.Server{Addr: cfg.HTTPAddr, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: time.Minute, MaxHeaderBytes: 32 << 10, Handler: httpapi.NewServer(httpapi.Deps{
		Store: s, Sealer: sealer, Log: log, Gatherer: reg, Draining: draining.Load, Notify: cfg.Notify,
		AllowInsecureTargets: cfg.AllowInsecureTargets, RateLimit: rate.Limit(cfg.RateLimitRPS),
		RateBurst: cfg.RateLimitBurst, OpsOnly: !cfg.HasRole("api"),
	})}
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		log.Info("http listening", "addr", cfg.HTTPAddr, "api", cfg.HasRole("api"))
		var serveErr error
		if listener == nil {
			serveErr = srv.ListenAndServe()
		} else {
			serveErr = srv.Serve(listener)
		}
		if !errors.Is(serveErr, http.ErrServerClosed) {
			return serveErr
		}
		return nil
	})
	g.Go(func() error {
		<-gctx.Done()
		draining.Store(true) // /readyz -> 503 so load balancers stop sending traffic
		sctx, cancel := context.WithTimeout(context.WithoutCancel(gctx), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(sctx); err != nil {
			_ = srv.Close() // force active connections closed after the grace period
			return fmt.Errorf("shutdown HTTP: %w", err)
		}
		return nil
	})
	if cfg.HasRole("worker") {
		sender := webhook.NewSender(webhook.Options{Timeout: cfg.AttemptTimeout,
			AllowInsecureTargets: cfg.AllowInsecureTargets, RetryAfterCap: cfg.RetryAfterCap, UserAgent: "hookrelay/" + version})
		eng := engine.New(engineConfig(cfg), s, sender, sealer.Open, log.With("component", "engine"), metrics)
		g.Go(func() error { return runWorker(gctx, log, eng.Run) })
	}
	err = g.Wait()
	log.Info("relay stopped")
	return err
}
