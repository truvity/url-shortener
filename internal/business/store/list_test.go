package store_test

import (
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	"github.com/truvity/url-shortener/internal/business/store"
	"github.com/truvity/url-shortener/internal/models"
	"github.com/truvity/url-shortener/internal/pgtest"
)

func TestMain(m *testing.M) { pgtest.Main(m) }

// TestListURLsNewestFirst: a real database, because the order and the cursor
// are SQL. The newest entry is on the first page whatever its key, pages join
// without a gap or a repeat (two rows share a timestamp), and liveOnly leaves
// out what has expired.
func TestListURLsNewestFirst(t *testing.T) {
	db := pgtest.Current().NewDatabase(t)
	gdb, err := gorm.Open(postgres.New(postgres.Config{Conn: db.Open(t, "")}), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, gdb.Exec("CREATE SCHEMA urls").Error)
	require.NoError(t, gdb.AutoMigrate(&models.URL{}))

	base := time.Now().Add(-time.Hour).Truncate(time.Second)
	past, future := base, time.Now().Add(time.Hour)
	for _, row := range []struct {
		key       string
		age       time.Duration
		expiresAt *time.Time
		deletedAt *time.Time
	}{
		{key: "aaaaaaaa", age: 0},
		{key: "cccccccc", age: time.Minute},
		{key: "bbbbbbbb", age: time.Minute},
		{key: "expired1", age: 2 * time.Minute, expiresAt: &past},
		{key: "deleted1", age: 3 * time.Minute, deletedAt: &past},
		{key: "zzzzzzzz", age: 4 * time.Minute, expiresAt: &future},
	} {
		require.NoError(t, gdb.Create(&models.URL{
			ID: row.key, URLKey: row.key, LongURL: "https://example.test/" + row.key,
			CreatedAt: base.Add(row.age), ExpiresAt: row.expiresAt, DeletedAt: row.deletedAt,
		}).Error)
	}

	client, err := store.NewClient(t.Context(), slog.New(slog.DiscardHandler), gdb, nil)
	require.NoError(t, err)

	all := func(includeDeleted, liveOnly bool) []string {
		var keys []string
		after := ""
		for {
			page, err := client.ListURLs(t.Context(), 1, after, includeDeleted, liveOnly)
			require.NoError(t, err)
			if len(page) == 0 {
				return keys
			}
			after = page[0].URLKey
			keys = append(keys, after)
		}
	}

	require.Equal(t, []string{"zzzzzzzz", "expired1", "bbbbbbbb", "cccccccc", "aaaaaaaa"}, all(false, false))
	require.Equal(t, []string{"zzzzzzzz", "bbbbbbbb", "cccccccc", "aaaaaaaa"}, all(false, true))
	require.Equal(t, []string{"zzzzzzzz", "deleted1", "expired1", "bbbbbbbb", "cccccccc", "aaaaaaaa"}, all(true, false))
}
