package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/atomicman57/hookrelay/internal/config"
	"github.com/atomicman57/hookrelay/internal/httpapi"
	"github.com/atomicman57/hookrelay/internal/store"
	"github.com/atomicman57/hookrelay/internal/store/db"
)

func migrate(ctx context.Context, args []string, out io.Writer) error {
	cfg, err := config.FromEnv()
	if err != nil {
		return err
	}
	pool, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	dir := "up"
	if len(args) > 0 {
		dir = args[0]
	}
	var applied []int64
	switch dir {
	case "up":
		applied, err = store.MigrateUp(ctx, pool)
	case "down":
		applied, err = store.MigrateDown(ctx, pool)
	default:
		return fmt.Errorf("migrate: want up or down, got %q", dir)
	}
	_, writeErr := fmt.Fprintf(out, "migrate %s: applied versions %v\n", dir, applied)
	return errors.Join(err, writeErr)
}

func seed(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("seed", flag.ContinueOnError)
	name := fs.String("tenant", "demo", "tenant name")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.FromEnv()
	if err != nil {
		return err
	}
	pool, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return err
	}
	key := "hr_" + base64.RawURLEncoding.EncodeToString(raw)
	t, err := store.New(pool).Q.CreateTenant(ctx, db.CreateTenantParams{Name: *name, ApiKeyHash: httpapi.HashAPIKey(key)})
	if err != nil {
		return fmt.Errorf("create tenant: %w", err)
	}
	_, err = fmt.Fprintf(out, "tenant %s (%s)\nAPI key (shown once): %s\n", t.Name, t.ID, key)
	return err
}
