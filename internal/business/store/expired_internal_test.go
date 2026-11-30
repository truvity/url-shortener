package store

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestExpired(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	before, after := now.Add(-time.Nanosecond), now.Add(time.Nanosecond)

	assert.False(t, expired(nil, now), "no expires_at never expires")
	assert.False(t, expired(&after, now), "a future expiry still redirects")
	assert.True(t, expired(&now, now), "the expiry instant itself is expired")
	assert.True(t, expired(&before, now), "a past expiry is expired")
}
