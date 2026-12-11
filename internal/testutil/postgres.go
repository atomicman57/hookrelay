// Package testutil is the shared Postgres test harness.
//
// One container per test binary (package) via TestMain, a fresh database per
// test, goose migrations applied. Set HOOKRELAY_TEST_DSN to use an existing
// server instead of Testcontainers (the role needs CREATEDB). If neither is
// available (no Docker daemon), DB tests t.Skip with a clear reason.
package testutil

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/atomicman57/hookrelay/internal/store"
)

// PostgresImage is the image used by Testcontainers (same major as deploy/compose.yaml).
const PostgresImage = "postgres:17"

var (
	adminDSN   string
	skipReason = "testutil.Main was not called from TestMain"
)

// Main starts the shared Postgres (or uses HOOKRELAY_TEST_DSN), runs the
// tests and tears the container down. Use it as: func TestMain(m *testing.M) { testutil.Main(m) }
func Main(m *testing.M) {
	os.Exit(run(m))
}

func run(m *testing.M) int {
	if dsn := os.Getenv("HOOKRELAY_TEST_DSN"); dsn != "" {
		adminDSN = dsn
		return m.Run()
	}
	ctx := context.Background()
	ctr, err := startContainer(ctx)
	if err != nil {
		skipReason = fmt.Sprintf("Postgres unavailable (Docker not running? set HOOKRELAY_TEST_DSN to use an existing server): %v", err)
		return m.Run()
	}
	defer func() { _ = testcontainers.TerminateContainer(ctr) }()
	dsn, err := ctr.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		skipReason = fmt.Sprintf("container connection string: %v", err)
		return m.Run()
	}
	adminDSN = dsn
	return m.Run()
}

func startContainer(ctx context.Context) (ctr *tcpostgres.PostgresContainer, err error) {
	defer func() { // older testcontainers versions panic without a Docker host
		if r := recover(); r != nil {
			err = fmt.Errorf("testcontainers panic: %v", r)
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	return tcpostgres.Run(ctx, PostgresImage,
		tcpostgres.WithDatabase("hookrelay"),
		tcpostgres.WithUsername("hookrelay"),
		tcpostgres.WithPassword("hookrelay-test"),
		tcpostgres.BasicWaitStrategies(),
	)
}

// Available reports whether DB tests can run, and why not.
func Available() (bool, string) { return adminDSN != "", skipReason }

// NewPool returns a pool on a brand-new, fully migrated database.
func NewPool(t testing.TB) *pgxpool.Pool {
	t.Helper()
	pool := NewEmptyPool(t)
	if _, err := store.MigrateUp(t.Context(), pool); err != nil {
		t.Fatalf("migrate up: %v", err)
	}
	return pool
}

// NewDSN creates a brand-new empty database and returns its connection string
// (for tests that drive the relay binary's own open/migrate path).
func NewDSN(t testing.TB) string {
	t.Helper()
	name := newDatabase(t)
	if u, err := url.Parse(adminDSN); err == nil && (u.Scheme == "postgres" || u.Scheme == "postgresql") {
		u.Path = "/" + name
		return u.String()
	}
	return adminDSN + " dbname=" + name // keyword/value DSN
}

// NewEmptyPool returns a pool on a brand-new database with no migrations applied.
func NewEmptyPool(t testing.TB) *pgxpool.Pool {
	t.Helper()
	name := newDatabase(t)
	cfg, err := pgxpool.ParseConfig(adminDSN)
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	cfg.ConnConfig.Database = name
	cfg.MaxConns = 60 // the concurrency tests run 50 claimers
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatalf("open test pool: %v", err)
	}
	t.Cleanup(pool.Close) // runs before the DROP registered by newDatabase (LIFO)
	return pool
}

// newDatabase creates a uniquely named database and drops it when the test ends.
func newDatabase(t testing.TB) string {
	t.Helper()
	if adminDSN == "" {
		t.Skip(skipReason)
	}
	name := "t_" + randHex(8)
	exec(t, adminDSN, "CREATE DATABASE "+name)
	t.Cleanup(func() { exec(t, adminDSN, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)") })
	return name
}

func exec(t testing.TB, dsn, sql string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect admin: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, sql); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
