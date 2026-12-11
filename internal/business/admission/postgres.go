package admission

import (
	"context"
	"fmt"
	"log/slog"
	"sync"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/truvity/atoom/common/call"
	"github.com/truvity/atoom/socket"
	"github.com/truvity/atoom/store/gen/atoom/store/v1alpha1/storev1alpha1connect"
	atoompostgres "github.com/truvity/atoom/store/postgres"

	"github.com/truvity/quota"
	"github.com/truvity/quota/atoomstore"
)

// Schema is the PostgreSQL schema of the counters, in the additional database
// of this service's cluster. The migration makes it (package migration) and
// grants the runtime role its rights on it; this binary never makes a table.
const Schema = "quota"

// OpenCounter returns the quota counter over the schema `quota` of the
// additional database: atoom's PostgreSQL driver linked into this process (no
// sidecar, no socket), and quota's adapter over the driver's item port.
//
// pool is a pool of its own to that database, as the counters' runtime role
// (certificate login and verify-full, like the main database's). The role holds
// SELECT, INSERT, UPDATE and DELETE on the schema's tables and cannot create
// any, which is why this calls CheckSchema and not EnsureSchema: it refuses to
// start on tables that are missing or of another version, and the migration is
// what makes them.
//
// The driver's sweeper (it frees expired counters and trims its change log)
// runs until ctx ends or stop is called, whichever is first. stop waits for
// it, so call it before the pool is closed.
func OpenCounter(ctx context.Context, log *slog.Logger, pool *pgxpool.Pool) (counter quota.Counter, stop func(), err error) {
	if err := atoompostgres.CheckSchema(ctx, pool, Schema); err != nil {
		return nil, nil, fmt.Errorf("the quota tables: %w", err)
	}
	svc, err := atoompostgres.New(atoompostgres.Options{Pool: pool, Schema: Schema, Logger: log})
	if err != nil {
		return nil, nil, fmt.Errorf("the PostgreSQL item driver: %w", err)
	}

	hc, stopStore := socket.InProcess(svc.Handler())
	client := storev1alpha1connect.NewItemServiceClient(hc, "http://store", call.ClientOptions()...)
	c, err := atoomstore.New(client)
	if err != nil {
		stopStore()
		return nil, nil, err
	}
	// Capabilities is answered by the driver itself: this holds it to what
	// quota needs (counters, with their idempotency key) at start.
	if err := c.Check(ctx); err != nil {
		stopStore()
		return nil, nil, err
	}

	sweepCtx, cancel := context.WithCancel(ctx)
	var swept sync.WaitGroup
	swept.Go(func() { svc.RunSweeper(sweepCtx, atoompostgres.SweepOptions{}) })

	return c, func() {
		cancel()
		swept.Wait()
		stopStore()
	}, nil
}

// OpenPostgres returns the Admission over the counters in the additional
// database (counterPool, see OpenCounter) and the customers' limits in the main
// one (limits, see NewLimits), with opts. Close it when the process ends,
// before the pools are closed.
func OpenPostgres(ctx context.Context, log *slog.Logger, counterPool *pgxpool.Pool, limits quota.Limits, opts Options) (*Admission, error) {
	counter, stopCounter, err := OpenCounter(ctx, log, counterPool)
	if err != nil {
		return nil, err
	}
	a, err := New(counter, limits, opts)
	if err != nil {
		stopCounter()
		return nil, err
	}
	closeBlock := a.stop
	a.stop = func() {
		closeBlock()
		stopCounter()
	}
	return a, nil
}
