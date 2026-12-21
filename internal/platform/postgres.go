// Everthing microservices uses this 
package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func NewPool(ctx context.Context, dsn string, maxConns int32) (*pgxpool.Pool, error) {

	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("Postgres : parse dsn : %w", err)
	}
	cfg.MinConns = min(2, maxConns)
	cfg.MaxConns = maxConns
	// Recycle connections now and then, so lead rebalances after a failover
	// The jitter stops every connection from reconnecting at the same time
	cfg.MaxConnLifetime = time.Hour
	cfg.MaxConnLifetimeJitter = 5 * time.Minute
	cfg.MaxConnIdleTime = 15 * time.Minute
	cfg.HealthCheckPeriod = 30 * time.Second
	cfg.ConnConfig.ConnectTimeout = 5 * time.Second

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("Postgres : create pool : %w", err)
	}
	// The pool connects lazily. Ping now, so a bad DSN or a db that is down fails
	// at startup,instead of on the first request
	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("Postgres : ping : %w", err)
	}
	return pool, nil
}
