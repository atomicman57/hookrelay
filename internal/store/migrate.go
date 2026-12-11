package store

import (
	"context"
	"embed"
	"fmt"
	"io/fs"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
)

//go:embed migrations/*.sql
var migrations embed.FS

func provider(pool *pgxpool.Pool) (*goose.Provider, func() error, error) {
	sub, err := fs.Sub(migrations, "migrations")
	if err != nil {
		return nil, nil, err
	}
	sqlDB := stdlib.OpenDBFromPool(pool)
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, sub)
	if err != nil {
		_ = sqlDB.Close() // provider creation failed; preserve the primary error
		return nil, nil, fmt.Errorf("goose provider: %w", err)
	}
	return p, sqlDB.Close, nil
}

// MigrateUp applies all pending migrations. Returns the versions applied.
func MigrateUp(ctx context.Context, pool *pgxpool.Pool) ([]int64, error) {
	p, closeDB, err := provider(pool)
	if err != nil {
		return nil, err
	}
	defer func() { _ = closeDB() }() // releases the database/sql adapter; the pool remains caller-owned
	res, err := p.Up(ctx)
	return versions(res), err
}

// MigrateDown rolls back every migration (to version 0).
func MigrateDown(ctx context.Context, pool *pgxpool.Pool) ([]int64, error) {
	p, closeDB, err := provider(pool)
	if err != nil {
		return nil, err
	}
	defer func() { _ = closeDB() }() // releases the database/sql adapter; the pool remains caller-owned
	res, err := p.DownTo(ctx, 0)
	return versions(res), err
}

func versions(res []*goose.MigrationResult) []int64 {
	out := make([]int64, 0, len(res))
	for _, r := range res {
		out = append(out, r.Source.Version)
	}
	return out
}
