// Command migrate brings the database schema up to date and exits.
//
// It runs as a job before the components that read the schema, which is why
// it has no listener and no probes: a job that runs once and exits is not a
// service, and a probe endpoint it never serves would be configuration a
// deployment can set and watch do nothing.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"

	policytelemetry "github.com/truvity/policy/telemetry"

	"github.com/truvity/url-shortener/internal/config"
	"github.com/truvity/url-shortener/internal/migration"
	"github.com/truvity/url-shortener/internal/runtime"
)

func main() {
	if err := run(); err != nil {
		// Before the logger exists there is no structured log to write to,
		// and a configuration error is the most likely failure here.
		fmt.Fprintln(os.Stderr, err.Error())
		os.Exit(1)
	}
}

func run() error {
	path := flag.String("config", os.Getenv("CONFIG_FILE"), "path to the configuration file")
	flag.Parse()
	if *path == "" {
		return fmt.Errorf("no configuration file: pass -config or set CONFIG_FILE")
	}

	cfg, err := config.LoadMigrate(*path)
	if err != nil {
		return err
	}

	log := runtime.Logger(cfg.Log.Level)
	version, commit := runtime.Version()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Telemetry, from OpenTelemetry's own environment (decision 0006).
	// With no endpoint configured this installs exporters that do nothing,
	// so a laptop and a cluster run the same code down the same path.
	shutdownTelemetry, err := policytelemetry.Start(ctx)
	if err != nil {
		return err
	}
	defer func() {
		// A short grace of its own: the context above is already cancelled
		// by the time this runs, and a flush on a cancelled context sends
		// nothing -- which loses exactly the spans that describe the
		// shutdown somebody is looking into.
		flush, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := shutdownTelemetry(flush); err != nil {
			log.WarnContext(ctx, "telemetry did not flush", slog.String("error", err.Error()))
		}
	}()

	log.InfoContext(ctx, "starting", slog.String("component", "migrate"),
		slog.String("version", version), slog.String("commit", commit))

	// The same client the services use, as the owner role: only PGUSER and
	// the password differ.
	dbConfig, err := runtime.DatabaseConfig(os.Getenv)
	if err != nil {
		return err
	}
	db, closeDB, err := runtime.OpenDatabase(ctx, log, dbConfig)
	if err != nil {
		return err
	}
	defer closeDB()

	if err := withSpan(ctx, "migrate.run", func(ctx context.Context) error {
		return migration.Run(ctx, log, db.Gorm, cfg.OwnerRole, cfg.AppRole)
	}); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}

	// The counters' database, when the release names one. Absent, the second
	// database is not read from the environment, not dialled and not mentioned.
	if cfg.Counters != nil {
		if err := migrateCounters(ctx, log, cfg.Counters); err != nil {
			return err
		}
	}

	log.InfoContext(ctx, "migrated")
	return nil
}

// migrateCounters connects to the counters' database as its owner role (the
// same client, the ATOOM_-prefixed environment) and makes the schema `quota`
// there.
func migrateCounters(ctx context.Context, log *slog.Logger, c *config.MigrateCounters) error {
	cfg, err := runtime.DatabaseConfig(runtime.Prefixed(runtime.CounterEnvPrefix, os.Getenv))
	if err != nil {
		return fmt.Errorf("the counters' database: %w (the chart sets the %s variables from postgres.extraDatabases.atoom)", err, runtime.CounterEnvPrefix)
	}
	db, closeDB, err := runtime.OpenDatabase(ctx, log, cfg)
	if err != nil {
		return err
	}
	defer closeDB()

	if err := withSpan(ctx, "migrate.counters", func(ctx context.Context) error {
		return migration.RunCounters(ctx, log, db.Gorm, c.OwnerRole, c.AppRole)
	}); err != nil {
		return fmt.Errorf("migrate the counters: %w", err)
	}
	return nil
}

// withSpan runs a step inside a span, and marks the span an error when the
// step fails.
//
// This Job started telemetry, connected to the gateway, flushed on the way
// out -- and created no span, so it exported nothing and looked exactly like
// a Job that ran and was never observed. A provider is where spans GO; it is
// not what makes them. The same was found in three other services, each
// found the same way: absent from the trace store's list of services while
// every dashboard said the pipeline was healthy.
//
// One span for the run, because that is the unit somebody asks about: did
// the migration happen, how long did it take, and did it fail. The failure
// is recorded on the span itself, or a trace of a Job that failed reads as
// one that succeeded.
func withSpan(ctx context.Context, name string, step func(context.Context) error) error {
	ctx, span := otel.Tracer("github.com/truvity/url-shortener").Start(ctx, name)
	defer span.End()

	if err := step(ctx); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())

		return err
	}

	return nil
}
