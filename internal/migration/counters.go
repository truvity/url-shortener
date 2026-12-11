package migration

import (
	"context"
	"fmt"
	"log/slog"

	atoompostgres "github.com/truvity/atoom/store/postgres"
	"gorm.io/gorm"
)

// RunCounters makes the quota counters' schema in the ADDITIONAL database of
// the product's cluster (database `atoom_primary`, with its own owner and
// runtime role) and grants the runtime role its rights on it. db is connected
// to that database, not to the main one; the main database is Run's.
//
// The script is the DDL the pinned atoom driver prints
// (atoompostgres.SchemaScript), not a copy of it that a driver upgrade would
// leave behind. It is idempotent (CREATE ... IF NOT EXISTS, and the one meta
// row is inserted ON CONFLICT DO NOTHING, so a re-run keeps the change log's
// epoch), as a migration that runs on every release must be. A new driver
// version that changes the tables is not migrated here: the driver refuses
// tables of another schema version at start, and says so.
//
// The runtime role gets USAGE on the schema and SELECT, INSERT, UPDATE and
// DELETE on its tables, and nothing else: no CREATE, no TRUNCATE, no default
// privileges. There is NO grant on sequences: the table of idempotency keys
// has an identity column, and the implicit nextval of an identity column is
// not permission-checked. The grants are repeated on every release, which is
// how a table a newer driver adds gets its rights.
func RunCounters(ctx context.Context, logger *slog.Logger, db *gorm.DB, ownerRole, appRole string) error {
	if ownerRole == "" {
		return fmt.Errorf("no owner role was named for the counters' database, so the objects would belong to the migration's own account")
	}
	if appRole == "" {
		return fmt.Errorf("no runtime role was named for the counters' database: the service would have no rights on the schema it is about to use")
	}

	logger.InfoContext(ctx, "migrating the quota counters",
		slog.String("owner_role", ownerRole), slog.String("schema", QuotaSchema))

	if err := db.Exec("SET ROLE " + pgIdent(ownerRole)).Error; err != nil {
		return fmt.Errorf("set role %s: %w", ownerRole, err)
	}

	defer func() {
		if err := db.Exec("RESET ROLE").Error; err != nil {
			logger.ErrorContext(ctx, "could not reset the role after migrating the counters",
				slog.String("error", err.Error()))
		}
	}()

	script, err := atoompostgres.SchemaScript(QuotaSchema, 0)
	if err != nil {
		return fmt.Errorf("the driver's DDL: %w", err)
	}

	if err := db.Exec(script).Error; err != nil {
		return fmt.Errorf("create the schema %s: %w", QuotaSchema, err)
	}

	var exists bool
	if err := db.Raw("SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = ?)", appRole).Scan(&exists).Error; err != nil {
		return fmt.Errorf("look for the role: %w", err)
	}

	if !exists {
		return fmt.Errorf("no role %q in the counters' database: the service would have no rights on the schema this migration just created", appRole)
	}

	s, r := pgIdent(QuotaSchema), pgIdent(appRole)
	for _, stmt := range []string{
		fmt.Sprintf("GRANT USAGE ON SCHEMA %s TO %s", s, r),
		fmt.Sprintf("GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA %s TO %s", s, r),
	} {
		if err := db.Exec(stmt).Error; err != nil {
			return fmt.Errorf("%s: %w", stmt, err)
		}
	}

	logger.InfoContext(ctx, "granted the counters' runtime role its rights",
		slog.String("app_role", appRole))

	return nil
}
