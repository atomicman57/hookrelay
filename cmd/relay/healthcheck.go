package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"time"
)

// healthcheck works in the distroless image without a shell or curl.
func healthcheck(ctx context.Context) error {
	addr := cmp.Or(os.Getenv("RELAY_HTTP_ADDR"), ":8080")
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return errors.New("healthcheck: invalid HTTP address")
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return checkReadiness(ctx, "http://"+net.JoinHostPort(host, port)+"/readyz")
}

func checkReadiness(ctx context.Context, target string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil) //nolint:gosec // target is the operator-configured local readiness probe, never request input
	if err != nil {
		return fmt.Errorf("healthcheck request: %w", err)
	}
	client := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{Proxy: nil}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	resp, err := client.Do(req) //nolint:gosec // probe target comes only from operator config or an httptest server
	if err != nil {
		return errors.New("healthcheck: API unavailable")
	}
	defer func() { _ = resp.Body.Close() }()                    // probe outcome is determined by status; close is best effort
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024)) // bounded best-effort drain
	if resp.StatusCode != http.StatusOK {
		return errors.New("healthcheck: API not ready")
	}
	return nil
}
