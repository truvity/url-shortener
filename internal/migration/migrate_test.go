package migration_test

import (
	"context"
	"database/sql"
	"log/slog"
	"testing"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	"github.com/truvity/url-shortener/internal/migration"
	"github.com/truvity/url-shortener/internal/pgtest"
)

func TestMain(m *testing.M) { pgtest.Main(m) }

const (
	ownerRole = "url_shortener_owner"
	appRole   = "url_shortener_app"
)

// migrated creates the two roles the platform provides (the owner, which the
// migration SETs ROLE to, and the runtime role), runs the migration as the
// superuser, and returns the database.
func migrated(t *testing.T) *pgtest.DB {
	t.Helper()

	db := pgtest.Current().NewDatabase(t)
	admin := db.Open(t, "")

	for _, role := range []string{ownerRole, appRole} {
		// Roles are cluster-wide: tolerate one a sibling test made.
		if _, err := admin.ExecContext(context.Background(),
			`DO $$ BEGIN IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = '`+role+`') THEN CREATE ROLE `+role+` LOGIN; END IF; END $$`); err != nil {
			t.Fatalf("create role %s: %v", role, err)
		}
	}

	// The owner must be able to create what it owns in this database.
	if _, err := admin.ExecContext(context.Background(), `GRANT CREATE ON DATABASE `+db.Name+` TO `+ownerRole); err != nil {
		t.Fatalf("grant create to the owner: %v", err)
	}

	gdb, err := gorm.Open(postgres.New(postgres.Config{Conn: admin}), &gorm.Config{})
	if err != nil {
		t.Fatalf("open gorm: %v", err)
	}

	if err := migration.Run(context.Background(), slog.Default(), gdb, ownerRole, appRole); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	return db
}

// TestMigrationCreatesWhatTheOwnerOwnsAndTheRuntimeRoleReads proves, against a
// real server, the two things only a database can answer and the cluster
// suite used to ask through a port-forward: the migration created the
// tables (the runtime role can read through them), and the tables belong to
// the owner role rather than to the account the migration connected as.
func TestMigrationCreatesWhatTheOwnerOwnsAndTheRuntimeRoleReads(t *testing.T) {
	db := migrated(t)

	app := db.Open(t, appRole)

	var regclass sql.NullString
	if err := app.QueryRowContext(context.Background(), `SELECT to_regclass('urls.urls')`).Scan(&regclass); err != nil {
		t.Fatalf("query urls.urls as the runtime role: %v", err)
	}

	if !regclass.Valid {
		t.Fatal("urls.urls does not exist: the migration did not create it")
	}

	if _, err := app.ExecContext(context.Background(), `SELECT count(*) FROM urls.urls`); err != nil {
		t.Fatalf("the runtime role cannot read urls.urls: %v", err)
	}

	var owner string
	if err := app.QueryRowContext(context.Background(),
		`SELECT tableowner FROM pg_tables WHERE schemaname = 'urls' AND tablename = 'urls'`).Scan(&owner); err != nil {
		t.Fatalf("read the table's owner: %v", err)
	}

	if owner != ownerRole {
		t.Fatalf("urls.urls belongs to %q, want the owner role %q: a table that belongs to the migration's own account dies with it", owner, ownerRole)
	}
}

// TestTheRuntimeRoleCannotIssueDDL is the role separation: a credential that
// can drop the table it serves reads from is a request-path right nobody
// meant to grant, and the migration exists to keep it off the runtime role.
func TestTheRuntimeRoleCannotIssueDDL(t *testing.T) {
	db := migrated(t)
	app := db.Open(t, appRole)

	for name, stmt := range map[string]string{
		"create a table in the product's schema": `CREATE TABLE urls.should_be_refused (id int)`,
		"drop the product's table":               `DROP TABLE urls.urls`,
		"alter the product's table":              `ALTER TABLE urls.urls ADD COLUMN should_be_refused int`,
	} {
		if _, err := app.ExecContext(context.Background(), stmt); !pgtest.IsPermissionDenied(err) {
			t.Errorf("the runtime role tried to %s: got %v, want a permission-denied error", name, err)
		}
	}

	// And it can write rows, which is the whole of what it is for.
	if _, err := app.ExecContext(context.Background(),
		`INSERT INTO urls.urls (id, url_key, long_url, created_at) VALUES ('h1', 'k1k1k1k1', 'https://example.com/a', now())`); err != nil {
		t.Fatalf("the runtime role cannot insert a row: %v", err)
	}
}

// TestMigratingTwiceChangesNothing: a migration runs on every deployment, not
// only the first, and the grants are idempotent.
func TestMigratingTwiceChangesNothing(t *testing.T) {
	db := migrated(t)
	admin := db.Open(t, "")

	gdb, err := gorm.Open(postgres.New(postgres.Config{Conn: admin}), &gorm.Config{})
	if err != nil {
		t.Fatalf("open gorm: %v", err)
	}

	if err := migration.Run(context.Background(), slog.Default(), gdb, ownerRole, appRole); err != nil {
		t.Fatalf("the second run failed: %v", err)
	}
}

const (
	counterOwnerRole = "atoom_primary_owner"
	counterAppRole   = "atoom_primary_app"
)

// countersMigrated is the counters' database: SEPARATE from the main one, with
// its own owner and runtime role, as the platform provides it. The migration
// runs as the superuser and becomes the owner (RunCounters does the SET ROLE).
func countersMigrated(t *testing.T) *pgtest.DB {
	t.Helper()

	db := pgtest.Current().NewDatabase(t)
	admin := db.Open(t, "")

	for _, role := range []string{counterOwnerRole, counterAppRole} {
		if _, err := admin.ExecContext(context.Background(),
			`DO $$ BEGIN IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = '`+role+`') THEN CREATE ROLE `+role+` LOGIN; END IF; END $$`); err != nil {
			t.Fatalf("create role %s: %v", role, err)
		}
	}

	if _, err := admin.ExecContext(context.Background(), `GRANT CREATE ON DATABASE `+db.Name+` TO `+counterOwnerRole); err != nil {
		t.Fatalf("grant create to the owner: %v", err)
	}

	gdb, err := gorm.Open(postgres.New(postgres.Config{Conn: admin}), &gorm.Config{})
	if err != nil {
		t.Fatalf("open gorm: %v", err)
	}

	if err := migration.RunCounters(context.Background(), slog.Default(), gdb, counterOwnerRole, counterAppRole); err != nil {
		t.Fatalf("migrate the counters: %v", err)
	}

	return db
}

// TestTheMainDatabaseHoldsTheLimitsAndNoCounters: the main migration makes the
// table of the customers' limits, owned by the owner and usable by the runtime
// role, and it makes NO schema `quota`: the counters are in the other database.
func TestTheMainDatabaseHoldsTheLimitsAndNoCounters(t *testing.T) {
	db := migrated(t)
	ctx := context.Background()
	app := db.Open(t, appRole)

	var owner string
	if err := app.QueryRowContext(ctx,
		`SELECT tableowner FROM pg_tables WHERE schemaname = 'urls' AND tablename = 'customer_limits'`).Scan(&owner); err != nil {
		t.Fatalf("read the limits table's owner: %v", err)
	}

	if owner != ownerRole {
		t.Fatalf("urls.customer_limits belongs to %q, want %q", owner, ownerRole)
	}

	for _, stmt := range []string{
		`INSERT INTO urls.customer_limits (product, scope, scope_id, meter, ceiling, updated_at) VALUES ('p', 'customer', 'c', 'm', 3, now())`,
		`UPDATE urls.customer_limits SET ceiling = 4`,
		`SELECT count(*) FROM urls.customer_limits`,
		`DELETE FROM urls.customer_limits`,
	} {
		if _, err := app.ExecContext(ctx, stmt); err != nil {
			t.Errorf("the runtime role cannot %q: %v", stmt, err)
		}
	}

	var schemas int
	if err := app.QueryRowContext(ctx, `SELECT count(*) FROM pg_namespace WHERE nspname = 'quota'`).Scan(&schemas); err != nil {
		t.Fatal(err)
	}

	if schemas != 0 {
		t.Fatal("the main database has a schema quota: the counters belong to the other database")
	}
}

// TestTheQuotaTablesBelongToTheOwnerAndTheRuntimeRoleOnlyUsesThem: the
// counters' migration makes the schema `quota` and atoom's store tables in it,
// as the owner, and the runtime role gets row rights on them and nothing else:
// it cannot make, change or drop a table, which is why the service checks the
// tables at start and never makes them.
func TestTheQuotaTablesBelongToTheOwnerAndTheRuntimeRoleOnlyUsesThem(t *testing.T) {
	db := countersMigrated(t)
	ctx := context.Background()
	app := db.Open(t, counterAppRole)

	var owners int
	if err := app.QueryRowContext(ctx,
		`SELECT count(*) FROM pg_tables WHERE schemaname = 'quota' AND tableowner = $1`, counterOwnerRole).Scan(&owners); err != nil {
		t.Fatalf("read the owners: %v", err)
	}

	if owners == 0 {
		t.Fatal("the migration made no table in the schema quota, or none belongs to the owner role")
	}

	var others int
	if err := app.QueryRowContext(ctx,
		`SELECT count(*) FROM pg_tables WHERE schemaname = 'quota' AND tableowner <> $1`, counterOwnerRole).Scan(&others); err != nil {
		t.Fatal(err)
	}

	if others != 0 {
		t.Fatalf("%d tables of the schema quota do not belong to the owner role", others)
	}

	for _, stmt := range []string{
		`SELECT count(*) FROM quota.items`,
		`SELECT count(*) FROM quota.meta`,
		`DELETE FROM quota.items`,
	} {
		if _, err := app.ExecContext(ctx, stmt); err != nil {
			t.Errorf("the runtime role cannot %q: %v", stmt, err)
		}
	}

	for name, stmt := range map[string]string{
		"create a table in the schema quota": `CREATE TABLE quota.should_be_refused (id int)`,
		"drop a table of the schema quota":   `DROP TABLE quota.items`,
		"truncate a table of the schema":     `TRUNCATE quota.items`,
		"create a schema":                    `CREATE SCHEMA should_be_refused`,
	} {
		if _, err := app.ExecContext(ctx, stmt); !pgtest.IsPermissionDenied(err) {
			t.Errorf("the runtime role tried to %s: got %v, want a permission-denied error", name, err)
		}
	}

	// The counters' database has no table of the product.
	var product int
	if err := app.QueryRowContext(ctx, `SELECT count(*) FROM pg_namespace WHERE nspname IN ('urls', 'stats')`).Scan(&product); err != nil {
		t.Fatal(err)
	}

	if product != 0 {
		t.Fatal("the counters' database has a schema of the product")
	}
}

// TestMigratingTheCountersTwiceKeepsTheLogEpoch: the driver's change log has an
// epoch that a watcher holds on to, and the migration runs on every release.
// A second run must find the tables and leave the epoch alone.
func TestMigratingTheCountersTwiceKeepsTheLogEpoch(t *testing.T) {
	db := countersMigrated(t)
	admin := db.Open(t, "")
	ctx := context.Background()

	var before int64
	if err := admin.QueryRowContext(ctx, `SELECT log_epoch FROM quota.meta`).Scan(&before); err != nil {
		t.Fatalf("read the epoch: %v", err)
	}

	gdb, err := gorm.Open(postgres.New(postgres.Config{Conn: admin}), &gorm.Config{})
	if err != nil {
		t.Fatalf("open gorm: %v", err)
	}

	if err := migration.RunCounters(ctx, slog.Default(), gdb, counterOwnerRole, counterAppRole); err != nil {
		t.Fatalf("the second run failed: %v", err)
	}

	var after int64
	if err := admin.QueryRowContext(ctx, `SELECT log_epoch FROM quota.meta`).Scan(&after); err != nil {
		t.Fatal(err)
	}

	if before != after {
		t.Fatalf("the log epoch moved from %d to %d on a second run", before, after)
	}
}

// TestTheCountersGetNoSequenceGrant: the table of idempotency keys has an
// identity column, and quota's own CI proves its inserts need no grant on the
// sequence, so none is given.
func TestTheCountersGetNoSequenceGrant(t *testing.T) {
	db := countersMigrated(t)
	ctx := context.Background()

	var granted int
	if err := db.Open(t, "").QueryRowContext(ctx,
		`SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		 WHERE n.nspname = 'quota' AND c.relkind = 'S'
		   AND CASE WHEN c.relkind = 'S' THEN has_sequence_privilege($1, c.oid, 'USAGE') ELSE false END`, counterAppRole).Scan(&granted); err != nil {
		t.Fatal(err)
	}

	if granted != 0 {
		t.Fatalf("the runtime role holds USAGE on %d sequences of the schema quota", granted)
	}
}

// TestAMissingRuntimeRoleIsRefused: granting rights to a role that does not
// exist would leave the services with no rights on what was just created.
func TestAMissingRuntimeRoleIsRefused(t *testing.T) {
	db := pgtest.Current().NewDatabase(t)
	admin := db.Open(t, "")

	if _, err := admin.ExecContext(context.Background(),
		`DO $$ BEGIN IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = '`+ownerRole+`') THEN CREATE ROLE `+ownerRole+` LOGIN; END IF; END $$`); err != nil {
		t.Fatal(err)
	}

	if _, err := admin.ExecContext(context.Background(), `GRANT CREATE ON DATABASE `+db.Name+` TO `+ownerRole); err != nil {
		t.Fatal(err)
	}

	gdb, err := gorm.Open(postgres.New(postgres.Config{Conn: admin}), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}

	if err := migration.Run(context.Background(), slog.Default(), gdb, ownerRole, "no_such_role_anywhere"); err == nil {
		t.Fatal("a missing runtime role was accepted")
	}
}
