package store_test

import (
	"database/sql/driver"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestGetURLStringExpiry: the redirect lookup gives the long URL only for an
// entry that is neither deleted nor expired.
func TestGetURLStringExpiry(t *testing.T) {
	now := time.Now()
	past := now.Add(-time.Minute)
	future := now.Add(time.Hour)

	for name, tc := range map[string]struct {
		deletedAt driver.Value
		expiresAt driver.Value
		wantURL   string
		wantErr   string
	}{
		"no expiry":   {expiresAt: nil, wantURL: "https://example.test"},
		"not expired": {expiresAt: future, wantURL: "https://example.test"},
		"expired":     {expiresAt: past, wantErr: "URL has expired: abc"},
		"deleted":     {deletedAt: past, expiresAt: future, wantErr: "URL was deleted: abc"},
	} {
		t.Run(name, func(t *testing.T) {
			c, _ := newClient(t, func(_ int, _ string) ([][]driver.Value, int64, error) {
				return [][]driver.Value{{"id", "abc", "https://example.test", now, nil, tc.deletedAt, tc.expiresAt}}, 0, nil
			})
			got, err := c.GetURLString(t.Context(), "abc")
			if tc.wantErr != "" {
				require.EqualError(t, err, tc.wantErr)
				assert.Empty(t, got)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantURL, got)
		})
	}
}
