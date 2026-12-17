// Package audited_test holds what url-shortener audits against a real database: the create order (insert, emit, commit),
// what a create carries, and the links the hourly sample counts. Its own package, because a package whose TestMain starts
// PostgreSQL skips every test in it on a machine that has none.
package audited_test

import (
	"context"
	"database/sql"
	"log/slog"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	"github.com/truvity/url-shortener/internal/audit"
	"github.com/truvity/url-shortener/internal/audit/audittest"
	"github.com/truvity/url-shortener/internal/business/store"
	"github.com/truvity/url-shortener/internal/business/urls"
	v1 "github.com/truvity/url-shortener/internal/gen/urlshortener/v1"
	"github.com/truvity/url-shortener/internal/migration"
	"github.com/truvity/url-shortener/internal/pgtest"
)

func TestMain(m *testing.M) { pgtest.Main(m) }

const (
	ownerRole = "url_shortener_owner"
	appRole   = "url_shortener_app"
)

// migrated is a fresh database with the tables, and the store over it.
func migrated(t *testing.T) (*store.Client, *sql.DB) {
	t.Helper()
	db := pgtest.Current().NewDatabase(t)
	admin := db.Open(t, "")
	for _, role := range []string{ownerRole, appRole} {
		_, err := admin.ExecContext(context.Background(),
			`DO $$ BEGIN IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = '`+role+`') THEN CREATE ROLE `+role+` LOGIN; END IF; END $$`)
		require.NoError(t, err)
	}
	_, err := admin.ExecContext(context.Background(), `GRANT CREATE ON DATABASE `+db.Name+` TO `+ownerRole)
	require.NoError(t, err)
	gdb, err := gorm.Open(postgres.New(postgres.Config{Conn: admin}), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, migration.Run(context.Background(), slog.New(slog.DiscardHandler), gdb, ownerRole, appRole))
	c, err := store.NewClient(context.Background(), slog.New(slog.DiscardHandler), gdb, nil)
	require.NoError(t, err)
	return c, admin
}

func handler(t *testing.T, c *store.Client, tr *audittest.Transport) *urls.Handler {
	t.Helper()
	return urls.New(slog.New(slog.DiscardHandler), c, "urls", func() (string, string) { return "1.0.0", "x" },
		urls.WithAudit(audittest.New(t, tr, "urls")))
}

func create(ctx context.Context, h *urls.Handler, longURL, key string) (*connect.Response[v1.CreateResponse], error) {
	return h.Create(ctx, connect.NewRequest(&v1.CreateRequest{LongUrl: longURL, Key: key}))
}

func web() context.Context { return audit.WithCaller(context.Background(), "web") }

// A row written is one record with links.created; the same URL again is a reuse with none.
func TestACreateIsMeteredOnceAndAReuseNotAtAll(t *testing.T) {
	c, _ := migrated(t)
	tr := &audittest.Transport{}
	h := handler(t, c, tr)

	first, err := create(web(), h, "https://example.com/a", "")
	require.NoError(t, err)
	again, err := create(web(), h, "https://example.com/a", "")
	require.NoError(t, err)
	assert.Equal(t, first.Msg.GetUrl().GetKey(), again.Msg.GetUrl().GetKey())

	ms := tr.Messages(t)
	require.Len(t, ms, 2)
	assert.Equal(t, audit.ActionLinkCreate, ms[0].Action())
	require.Len(t, ms[0].Usage, 1)
	assert.Equal(t, audit.MeterLinksCreated, ms[0].Usage[0]["type"])
	assert.Equal(t, first.Msg.GetUrl().GetKey(), ms[0].Record["entity"].(map[string]any)["uid"])
	assert.Equal(t, true, ms[1].Object()["reused"])
	assert.Empty(t, ms[1].Usage)
}

// A refused create is recorded as a failure with its code, and carries no usage.
func TestARefusedCreateCarriesNoUsage(t *testing.T) {
	c, _ := migrated(t)
	tr := &audittest.Transport{}
	h := handler(t, c, tr)

	_, err := create(web(), h, "https://example.com/b", "short")
	require.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
	_, err = create(web(), h, "https://example.com/c", "taken123")
	require.NoError(t, err)
	_, err = create(web(), h, "https://example.com/d", "taken123")
	require.Equal(t, connect.CodeAlreadyExists, connect.CodeOf(err))

	ms := tr.Messages(t)
	require.Len(t, ms, 3)
	for _, i := range []int{0, 2} {
		assert.Equal(t, 2, ms[i].Status())
		assert.Empty(t, ms[i].Usage)
	}
	assert.Equal(t, "invalid_argument", ms[0].Record["status_code"])
	assert.Equal(t, "already_exists", ms[2].Record["status_code"])
}

// The prober's create is recorded with its caller, and not metered.
func TestTheProbersCreateIsNotMetered(t *testing.T) {
	c, _ := migrated(t)
	tr := &audittest.Transport{}
	_, err := create(audit.WithCaller(context.Background(), audit.CallerProber), handler(t, c, tr), "https://example.com/p", "")
	require.NoError(t, err)
	ms := tr.Messages(t)
	require.Len(t, ms, 1)
	assert.Equal(t, audit.CallerProber, ms[0].Object()["caller"])
	assert.Empty(t, ms[0].Usage)
}

// Insert, emit, commit: when the record is not made durable the call answers Unavailable and the row is rolled back.
func TestAnEmitFailureFailsTheCreateAndWritesNothing(t *testing.T) {
	c, _ := migrated(t)
	tr := &audittest.Transport{Fail: audittest.ErrDown}
	_, err := create(web(), handler(t, c, tr), "https://example.com/e", "")
	require.Equal(t, connect.CodeUnavailable, connect.CodeOf(err))
	got, err := c.GetURLByLongURL(context.Background(), "https://example.com/e")
	require.NoError(t, err)
	assert.Nil(t, got, "the row was committed without its record")
}

// Audit off: creates as they always were.
func TestAuditOffCreatesAsBefore(t *testing.T) {
	c, _ := migrated(t)
	h := urls.New(slog.New(slog.DiscardHandler), c, "urls", func() (string, string) { return "1.0.0", "x" })
	_, err := create(context.Background(), h, "https://example.com/f", "")
	require.NoError(t, err)
}

// The sample counts the links live and unexpired at its time: not a deleted one, not an expired one.
func TestLinksStoredCountsLiveAndUnexpiredOnly(t *testing.T) {
	c, _ := migrated(t)
	ctx := context.Background()
	now := time.Now()
	h := urls.New(slog.New(slog.DiscardHandler), c, "urls", func() (string, string) { return "1.0.0", "x" })
	add := func(longURL, key string, expires *time.Time) {
		t.Helper()
		req := &v1.CreateRequest{LongUrl: longURL, Key: key}
		if expires != nil {
			req.ExpiresAt = timestamppb.New(*expires)
		}
		_, err := h.Create(ctx, connect.NewRequest(req))
		require.NoError(t, err)
	}
	past, future := now.Add(-time.Hour), now.Add(time.Hour)
	add("https://example.com/live", "live1234", nil)
	add("https://example.com/later", "later123", &future)
	add("https://example.com/expired", "expired1", &past)
	add("https://example.com/deleted", "deleted1", nil)
	_, err := h.Delete(ctx, connect.NewRequest(&v1.DeleteRequest{Key: "deleted1"}))
	require.NoError(t, err)

	n, err := c.CountStoredLinks(ctx, now)
	require.NoError(t, err)
	assert.EqualValues(t, 2, n, "live and unexpired: live1234 and later123")

	n, err = c.CountStoredLinks(ctx, future.Add(time.Minute))
	require.NoError(t, err)
	assert.EqualValues(t, 1, n, "later123 has expired by then")

	tr := &audittest.Transport{}
	require.NoError(t, audittest.New(t, tr, "urls").Sampled(ctx, n))
	ms := tr.Messages(t)
	require.Len(t, ms, 1)
	require.Len(t, ms[0].Usage, 1)
	assert.EqualValues(t, 1, ms[0].Usage[0]["data"].(map[string]any)["amount"])
}
