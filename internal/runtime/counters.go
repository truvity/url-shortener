package runtime

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/truvity/cnpg/v2/clients/go/pgclient"
)

// CounterEnvPrefix is put before every name of the libpq environment
// (PGHOST, PGDATABASE, PGSSLCERT, ...) to say the ADDITIONAL database, the one
// that holds the quota counters, as opposed to the main one: ATOOM_PGHOST names
// its host, and so on. The names are the same ones the platform's client library
// reads, so the second connection is built by the same code as the first and
// with the same refusals (verify-full or nothing).
const CounterEnvPrefix = "ATOOM_"

// CounterPoolMax is the ceiling of the counters' pool. The counters see one
// small write for each link created and nothing else, so the pool is a fraction
// of the main one's.
const CounterPoolMax = 4

// ErrNoCounterDatabase is returned when the counters' database is asked for and
// the environment does not name one.
var ErrNoCounterDatabase = errors.New("the counters' database is not configured")

// Prefixed returns getenv with prefix put before every name it is asked for.
func Prefixed(prefix string, getenv func(string) string) func(string) string {
	return func(name string) string { return getenv(prefix + name) }
}

// CounterDatabaseConfigured reports whether the environment names the
// counters' database at all (ATOOM_PGHOST is set). It is the one thing that
// tells a release with the second database from a release without it.
func CounterDatabaseConfigured(getenv func(string) string) bool {
	return getenv(CounterEnvPrefix+"PGHOST") != ""
}

// CounterDatabaseConfig reads the connection to the counters' database from the
// prefixed libpq environment (see CounterEnvPrefix), as the runtime role, with
// its pool held to CounterPoolMax. It returns ErrNoCounterDatabase, wrapped with
// what to set, when the environment does not name a database: nothing is
// guessed from the main database's variables.
func CounterDatabaseConfig(getenv func(string) string) (pgclient.Config, error) {
	if !CounterDatabaseConfigured(getenv) {
		return pgclient.Config{}, fmt.Errorf("%w: %sPGHOST is not set (the chart sets it from postgres.extraDatabases.atoom)", ErrNoCounterDatabase, CounterEnvPrefix)
	}
	cfg, err := DatabaseConfig(Prefixed(CounterEnvPrefix, getenv))
	if err != nil {
		return pgclient.Config{}, fmt.Errorf("the counters' database: %w", err)
	}
	cfg.MaxConns = CounterPoolMax
	if cfg.MinConns > cfg.MaxConns {
		cfg.MinConns = cfg.MaxConns
	}
	return cfg, cfg.Validate()
}

// OpenPool connects to the counters' database, waiting for the server per
// cfg.Retry, and returns the pgx pool with the function that closes it. It is a
// bare pool and no gorm handle: the counters speak pgx (atoom's store driver).
func OpenPool(ctx context.Context, log *slog.Logger, cfg pgclient.Config) (*pgxpool.Pool, func(), error) {
	cfg.Retry.OnRetry = LogRetry(ctx, log)
	pool, err := pgclient.New(ctx, cfg)
	if err != nil {
		return nil, nil, fmt.Errorf("connect to the counters' database: %w", err)
	}
	log.InfoContext(ctx, "counters' database connected",
		slog.String("host", cfg.Host), slog.String("database", cfg.Database), slog.String("user", cfg.User))
	return pool.Pool, pool.Close, nil
}
