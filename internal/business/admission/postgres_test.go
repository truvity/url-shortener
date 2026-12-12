package admission_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	atoompostgres "github.com/truvity/atoom/store/postgres"
	"github.com/truvity/quota"
	"github.com/truvity/quota/limitstest"

	"github.com/truvity/url-shortener/internal/business/admission"
	"github.com/truvity/url-shortener/internal/migration"
	"github.com/truvity/url-shortener/internal/pgtest"
)

func TestMain(m *testing.M) { pgtest.Main(m) }

const (
	ownerRole = "url_shortener_owner"
	appRole   = "url_shortener_app"

	// The roles of the additional database, as the platform names them.
	counterOwnerRole = "atoom_primary_owner"
	counterAppRole   = "atoom_primary_app"
)

var quiet = slog.New(slog.DiscardHandler)

// createRoles makes the roles a database release makes, tolerating one a
// sibling test made (roles are cluster-wide), and lets the owner create what
// it owns in db.
func createRoles(t *testing.T, db *pgtest.DB, owner, app string) {
	t.Helper()
	ctx := context.Background()
	admin := db.Open(t, "")
	for _, role := range []string{owner, app} {
		if _, err := admin.ExecContext(ctx,
			`DO $$ BEGIN IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = '`+role+`') THEN CREATE ROLE `+role+` LOGIN; END IF; END $$`); err != nil {
			t.Fatalf("create role %s: %v", role, err)
		}
	}
	if _, err := admin.ExecContext(ctx, `GRANT CREATE ON DATABASE `+db.Name+` TO `+owner); err != nil {
		t.Fatalf("grant create to the owner: %v", err)
	}
}

func gormOf(t *testing.T, db *pgtest.DB) *gorm.DB {
	t.Helper()
	gdb, err := gorm.Open(postgres.New(postgres.Config{Conn: db.Open(t, "")}), &gorm.Config{})
	if err != nil {
		t.Fatalf("open gorm: %v", err)
	}
	return gdb
}

func poolAs(t *testing.T, db *pgtest.DB, role string) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), db.URL(role))
	if err != nil {
		t.Fatalf("open the pool as %s: %v", role, err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// mainPool runs the main database's migration as the owner, the way the
// migration Job does, and returns a pool that connects as the runtime role.
func mainPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	db := pgtest.Current().NewDatabase(t)
	createRoles(t, db, ownerRole, appRole)
	if err := migration.Run(context.Background(), quiet, gormOf(t, db), ownerRole, appRole); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return poolAs(t, db, appRole)
}

// counterPool runs the counters' migration in a SEPARATE database, as the
// owner of that database, and returns a pool that connects as its runtime role:
// the role the service has, which may use the quota tables and may not make
// them.
func counterPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	db := pgtest.Current().NewDatabase(t)
	createRoles(t, db, counterOwnerRole, counterAppRole)
	if err := migration.RunCounters(context.Background(), quiet, gormOf(t, db), counterOwnerRole, counterAppRole); err != nil {
		t.Fatalf("migrate the counters: %v", err)
	}
	return poolAs(t, db, counterAppRole)
}

// setLimit stores a customer's limit in the MAIN database straight through the
// Limits, as a fixture: the admin path (Admission.SetLimit) is tested on its own.
func setLimit(t *testing.T, limits quota.Limits, ceiling int64) {
	t.Helper()
	if err := limits.PutLimit(context.Background(), quota.LimitRequest{
		Product: admission.Product, Scope: quota.ScopeCustomer, ScopeID: admission.DefaultCustomer,
		Meter: admission.MeterLinksCreated,
	}, quota.Limit{Ceiling: ceiling, UpdatedAt: time.Now().Truncate(time.Millisecond)}); err != nil {
		t.Fatalf("set the limit: %v", err)
	}
}

func open(t *testing.T, counters *pgxpool.Pool, limits quota.Limits, mode admission.Mode) *admission.Admission {
	t.Helper()
	a, err := admission.OpenPostgres(context.Background(), quiet, counters, limits, admission.Options{Mode: mode})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	return a
}

// The Limits over the main database passes quota's own contract: a limit put
// is the limit got, whole, and the four parts of a request are the identity of
// a limit. Each subtest gets a database of its own, migrated, and the pool is
// the runtime role's, so the rights the migration grants are the ones tested.
func TestLimitsOverTheMainDatabasePassTheContract(t *testing.T) {
	limitstest.Run(t, func(t *testing.T) quota.Limits {
		return admission.NewLimits(mainPool(t))
	})
}

// The limit table belongs to the owner and the runtime role may only use it.
func TestTheLimitsTableIsUsedByTheRuntimeRoleAndNotMadeByIt(t *testing.T) {
	pool := mainPool(t)
	ctx := context.Background()
	setLimit(t, admission.NewLimits(pool), 5)
	if _, err := pool.Exec(ctx, `CREATE TABLE urls.should_be_refused (id int)`); !pgtest.IsPermissionDenied(err) {
		t.Errorf("the runtime role made a table: %v", err)
	}
	if _, err := pool.Exec(ctx, `DROP TABLE urls.customer_limits`); !pgtest.IsPermissionDenied(err) {
		t.Errorf("the runtime role dropped the limits table: %v", err)
	}
}

// On the counters' database, as its runtime role, with a limit of 3 in the main one: three
// links are admitted and the fourth is refused with the 402-shaped decision,
// and the refusal counts nothing.
func TestOnPostgresAdmitsUpToTheLimitAndRefusesTheNext(t *testing.T) {
	counters, limits := counterPool(t), admission.NewLimits(mainPool(t))
	setLimit(t, limits, 3)
	a := open(t, counters, limits, admission.ModeOn)
	ctx := context.Background()

	for i := 1; i <= 3; i++ {
		d, err := a.Admit(ctx, operationID(t))
		if err != nil {
			t.Fatalf("admit %d: %v", i, err)
		}
		if d.Outcome != admission.Admitted || d.HTTPStatus != 200 || d.Total != int64(i) || d.Ceiling != 3 {
			t.Fatalf("admit %d: %+v, want admitted, total %d of 3", i, d, i)
		}
	}

	for range 2 {
		d, err := a.Admit(ctx, operationID(t))
		if err != nil {
			t.Fatalf("admit 4: %v", err)
		}
		if d.Outcome != admission.Exhausted || d.HTTPStatus != 402 || d.ResetsAt == "" {
			t.Fatalf("admit 4: %+v, want exhausted (402) with a reset time", d)
		}
	}
}

// A retry of the same operation counts once on PostgreSQL too: the driver keeps
// the idempotency key.
func TestOnPostgresARetryCountsOnce(t *testing.T) {
	a := open(t, counterPool(t), admission.NewLimits(mainPool(t)), admission.ModeOn)
	id := operationID(t)

	first, err := a.Admit(context.Background(), id)
	if err != nil || first.Total != 1 || first.Replayed {
		t.Fatalf("first = %+v, %v", first, err)
	}
	again, err := a.Admit(context.Background(), id)
	if err != nil || again.Total != 1 || !again.Replayed {
		t.Fatalf("retry = %+v, %v; want a replay of total 1", again, err)
	}
}

// In admin mode the store and the block are open and nothing is counted: past
// the limit every create is still admitted, and when counting starts the
// counter is where it was.
func TestAdminModeDoesNotCount(t *testing.T) {
	counters, limits := counterPool(t), admission.NewLimits(mainPool(t))
	setLimit(t, limits, 3)
	ctx := context.Background()

	admin := open(t, counters, limits, admission.ModeAdmin)
	for i := 1; i <= 5; i++ {
		d, err := admin.Admit(ctx, operationID(t))
		if err != nil {
			t.Fatalf("admit %d: %v", i, err)
		}
		if d.Outcome != admission.Admitted || d.HTTPStatus != 200 || d.Total != 0 {
			t.Fatalf("admit %d: %+v, want admitted and not counted", i, d)
		}
	}

	d, err := open(t, counters, limits, admission.ModeOn).Admit(ctx, operationID(t))
	if err != nil {
		t.Fatal(err)
	}
	if d.Outcome != admission.Admitted || d.Total != 1 || d.Ceiling != 3 {
		t.Fatalf("the first counted admit = %+v, want total 1 of 3: admin mode counted", d)
	}
}

// The admin path over the real stores: the limit goes to the main database
// as the runtime role, the counters to the additional one, and a round trip of
// set, read, admit, usage and delete holds.
func TestOnPostgresTheAdminPathRoundTrips(t *testing.T) {
	counters, limits := counterPool(t), admission.NewLimits(mainPool(t))
	a := open(t, counters, limits, admission.ModeOn)
	ctx := context.Background()

	if _, found, err := a.GetLimit(ctx, admission.MeterLinksCreated); err != nil || found {
		t.Fatalf("before a set: found %v, %v; want none", found, err)
	}
	if err := a.SetLimit(ctx, admission.MeterLinksCreated, 2, time.Time{}); err != nil {
		t.Fatal(err)
	}
	l, found, err := a.GetLimit(ctx, admission.MeterLinksCreated)
	if err != nil || !found || l.Ceiling != 2 || l.UpdatedAt.IsZero() || !l.ValidFrom.IsZero() {
		t.Fatalf("GetLimit = %+v, %v, %v; want a stored 2 in force at once", l, found, err)
	}

	for i := 1; i <= 2; i++ {
		if d, err := a.Admit(ctx, operationID(t)); err != nil || d.Outcome != admission.Admitted {
			t.Fatalf("admit %d: %+v, %v", i, d, err)
		}
	}
	if d, err := a.Admit(ctx, operationID(t)); err != nil || d.Outcome != admission.Exhausted {
		t.Fatalf("admit 3 = %+v, %v; want exhausted at 2", d, err)
	}
	s, err := a.Usage(ctx, admission.MeterLinksCreated)
	if err != nil || s.Used != 2 || s.Ceiling != 2 || s.Source != admission.SourceCustomer || !s.Approximate {
		t.Fatalf("usage = %+v, %v; want 2 of 2 from the customer's limit", s, err)
	}

	// A limit that is not in force yet is stored, and the default shows.
	if err := a.SetLimit(ctx, admission.MeterLinksCreated, 1, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if s, err := a.Usage(ctx, admission.MeterLinksCreated); err != nil || s.Ceiling != 100 || s.Source != admission.SourceDefault {
		t.Fatalf("usage with a limit ahead = %+v, %v; want the default", s, err)
	}

	if err := a.DeleteLimit(ctx, admission.MeterLinksCreated); err != nil {
		t.Fatal(err)
	}
	if _, found, err := a.GetLimit(ctx, admission.MeterLinksCreated); err != nil || found {
		t.Fatalf("after the delete: found %v, %v; want none", found, err)
	}
	if err := a.DeleteLimit(ctx, admission.MeterLinksCreated); err != nil {
		t.Errorf("a second delete: %v", err)
	}
}

// In admin mode the limit can be set and read, and usage says 0 used because
// nothing is counted; when counting starts the limit is already there.
func TestOnPostgresAdminModeSetsALimitAndShowsNothingUsed(t *testing.T) {
	counters, limits := counterPool(t), admission.NewLimits(mainPool(t))
	admin := open(t, counters, limits, admission.ModeAdmin)
	ctx := context.Background()

	if err := admin.SetLimit(ctx, admission.MeterLinksCreated, 3, time.Time{}); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		if _, err := admin.Admit(ctx, operationID(t)); err != nil {
			t.Fatal(err)
		}
	}
	s, err := admin.Usage(ctx, admission.MeterLinksCreated)
	if err != nil || s.Used != 0 || s.Ceiling != 3 || s.Source != admission.SourceCustomer {
		t.Fatalf("usage in admin mode = %+v, %v; want 0 used of the stored 3", s, err)
	}

	d, err := open(t, counters, limits, admission.ModeOn).Admit(ctx, operationID(t))
	if err != nil || d.Outcome != admission.Admitted || d.Ceiling != 3 || d.Total != 1 {
		t.Fatalf("the first counted admit = %+v, %v; want total 1 of the stored 3", d, err)
	}
}

// The service refuses to start when the quota tables are not there (the
// migration has not run), rather than failing its first link.
func TestOpenPostgresRefusesWithoutTheTables(t *testing.T) {
	db := pgtest.Current().NewDatabase(t)
	pool, err := pgxpool.New(context.Background(), db.URL(""))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	a, err := admission.OpenPostgres(context.Background(), quiet, pool, quota.NewMemoryLimits(), admission.Options{Mode: admission.ModeOn})
	if !errors.Is(err, atoompostgres.ErrNoSchema) {
		if a != nil {
			a.Close()
		}
		t.Fatalf("got %v, want ErrNoSchema", err)
	}
}

func TestParseMode(t *testing.T) {
	for in, want := range map[string]admission.Mode{
		"": admission.ModeOff, "off": admission.ModeOff, "admin": admission.ModeAdmin, "on": admission.ModeOn,
	} {
		if got, err := admission.ParseMode(in); err != nil || got != want {
			t.Errorf("ParseMode(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"ON", "true", "enabled", "yes", " on"} {
		if _, err := admission.ParseMode(in); err == nil {
			t.Errorf("ParseMode(%q) was accepted", in)
		}
	}
}

// Off opens nothing, so New has nothing to build for it.
func TestNewRefusesModeOff(t *testing.T) {
	if _, err := admission.New(quota.NewMemory(), quota.NewMemoryLimits(), admission.Options{Mode: admission.ModeOff}); err == nil {
		t.Fatal("New built an admission for mode off")
	}
}

// The two databases do not share tables: the counters' database has no table of
// the product and the main database has no schema `quota`. The limit is where
// the product keeps its data, the counters are where the driver keeps its own.
func TestTheCountersAndTheLimitsAreInDifferentDatabases(t *testing.T) {
	ctx := context.Background()
	var n int
	if err := mainPool(t).QueryRow(ctx, `SELECT count(*) FROM pg_namespace WHERE nspname = 'quota'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("the main database has a schema quota (%d, %v)", n, err)
	}
	if err := counterPool(t).QueryRow(ctx,
		`SELECT count(*) FROM pg_namespace WHERE nspname IN ('urls', 'stats')`).Scan(&n); err != nil || n != 0 {
		t.Errorf("the counters' database has a schema of the product (%d, %v)", n, err)
	}
}
