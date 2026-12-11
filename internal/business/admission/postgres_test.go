package admission_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	atoompostgres "github.com/truvity/atoom/store/postgres"
	"github.com/truvity/quota"

	"github.com/truvity/url-shortener/internal/business/admission"
	"github.com/truvity/url-shortener/internal/migration"
	"github.com/truvity/url-shortener/internal/pgtest"
)

func TestMain(m *testing.M) { pgtest.Main(m) }

const (
	ownerRole = "url_shortener_owner"
	appRole   = "url_shortener_app"
)

var quiet = slog.New(slog.DiscardHandler)

// appPool runs the migration as the owner, the way the migration Job does, and
// returns a pool that connects as the runtime role: the role the service has,
// which may use the quota tables and may not make them.
func appPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()

	db := pgtest.Current().NewDatabase(t)
	admin := db.Open(t, "")
	for _, role := range []string{ownerRole, appRole} {
		// Roles are cluster-wide: tolerate one a sibling test made.
		if _, err := admin.ExecContext(ctx,
			`DO $$ BEGIN IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = '`+role+`') THEN CREATE ROLE `+role+` LOGIN; END IF; END $$`); err != nil {
			t.Fatalf("create role %s: %v", role, err)
		}
	}
	if _, err := admin.ExecContext(ctx, `GRANT CREATE ON DATABASE `+db.Name+` TO `+ownerRole); err != nil {
		t.Fatalf("grant create to the owner: %v", err)
	}
	gdb, err := gorm.Open(postgres.New(postgres.Config{Conn: admin}), &gorm.Config{})
	if err != nil {
		t.Fatalf("open gorm: %v", err)
	}
	if err := migration.Run(ctx, quiet, gdb, ownerRole, appRole); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	pool, err := pgxpool.New(ctx, db.URL(appRole))
	if err != nil {
		t.Fatalf("open the pool as %s: %v", appRole, err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// setLimit stores a customer's limit, which is what the admin path will do (the
// service has none yet, and the host's rules refuse it, so the test goes round
// them with quota itself, over the same counters).
func setLimit(t *testing.T, pool *pgxpool.Pool, ceiling int64) {
	t.Helper()
	counter, stop, err := admission.OpenCounter(context.Background(), quiet, pool)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	plan, err := admission.Plan()
	if err != nil {
		t.Fatal(err)
	}
	q, err := quota.New(counter, []*quota.Plan{plan})
	if err != nil {
		t.Fatal(err)
	}
	if err := q.SetLimit(context.Background(), quota.SetLimitRequest{
		Product: admission.Product, Scope: quota.ScopeCustomer, ScopeID: admission.DefaultCustomer,
		Meter: admission.MeterLinksCreated, Ceiling: ceiling,
	}); err != nil {
		t.Fatalf("set the limit: %v", err)
	}
}

func open(t *testing.T, pool *pgxpool.Pool, mode admission.Mode) *admission.Admission {
	t.Helper()
	a, err := admission.OpenPostgres(context.Background(), quiet, pool, admission.Options{Mode: mode})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	return a
}

// On the service's own PostgreSQL, as the runtime role, with a limit of 3: three
// links are admitted and the fourth is refused with the 402-shaped decision,
// and the refusal counts nothing.
func TestOnPostgresAdmitsUpToTheLimitAndRefusesTheNext(t *testing.T) {
	pool := appPool(t)
	setLimit(t, pool, 3)
	a := open(t, pool, admission.ModeOn)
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
	pool := appPool(t)
	a := open(t, pool, admission.ModeOn)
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
	pool := appPool(t)
	setLimit(t, pool, 3)
	ctx := context.Background()

	admin := open(t, pool, admission.ModeAdmin)
	for i := 1; i <= 5; i++ {
		d, err := admin.Admit(ctx, operationID(t))
		if err != nil {
			t.Fatalf("admit %d: %v", i, err)
		}
		if d.Outcome != admission.Admitted || d.HTTPStatus != 200 || d.Total != 0 {
			t.Fatalf("admit %d: %+v, want admitted and not counted", i, d)
		}
	}

	d, err := open(t, pool, admission.ModeOn).Admit(ctx, operationID(t))
	if err != nil {
		t.Fatal(err)
	}
	if d.Outcome != admission.Admitted || d.Total != 1 || d.Ceiling != 3 {
		t.Fatalf("the first counted admit = %+v, want total 1 of 3: admin mode counted", d)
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

	a, err := admission.OpenPostgres(context.Background(), quiet, pool, admission.Options{Mode: admission.ModeOn})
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
	if _, err := admission.New(quota.NewMemory(), admission.Options{Mode: admission.ModeOff}); err == nil {
		t.Fatal("New built an admission for mode off")
	}
}
