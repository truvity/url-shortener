package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"

	"github.com/truvity/url-shortener/internal/models"
)

type (
	// Client provides database operations for URL storage using GORM
	// Works with PostgreSQL (Aurora) via IAM authentication
	Client struct {
		db     *gorm.DB
		logger *slog.Logger
		do     Retry
	}

	// Retry runs a unit of work again if the database connection failed under
	// it (a switchover, a crash). It is runtime.Database.Do in the services.
	// The store hands it only units that are safe to run twice; see each
	// write below for why.
	Retry func(ctx context.Context, fn func(context.Context) error) error

	// URLInfo represents URL information from the store
	// Note: Code is used internally for the url_key, URLKey is the API field name
	URLInfo struct {
		Code      string // Internal: url_key
		URLKey    string // API field: url_key
		LongURL   string
		CreatedAt time.Time
		UpdatedAt *time.Time
		DeletedAt *time.Time
		ExpiresAt *time.Time
	}
)

// NewClient creates a new GORM-based store client
// Note: Migrations are handled separately by the migration package.
// The tables it reads are created by the migration, which runs to completion
// before any service starts.
func NewClient(
	ctx context.Context,
	logger *slog.Logger,
	db *gorm.DB,
	retry Retry,
) (*Client, error) {
	if retry == nil {
		retry = func(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) }
	}
	logger.InfoContext(ctx, "creating store client")

	return &Client{
		db:     db,
		logger: logger,
		do:     retry,
	}, nil
}

// hashLongURL calculates SHA256 hash of the long URL for deterministic ID
func hashLongURL(longURL string) string {
	hash := sha256.Sum256([]byte(longURL))
	return hex.EncodeToString(hash[:])
}

// read runs a read-only unit of work inside the retry. A read is idempotent,
// so running it again after the connection broke can only return a later
// answer. A missing row (gorm.ErrRecordNotFound) is an answer, not a broken
// connection: it is not retryable and passes through untouched.
func (c *Client) read(ctx context.Context, fn func(context.Context) error) error {
	return c.do(ctx, fn)
}

// PutURL stores a URL entry (idempotent)
// Note: Stats are NOT created here - they are created lazily by IncrementClickCount (upsert)
// when the first redirect happens, so a reader of the counters needs no
// rights to create them.
//
// The whole unit (look, then insert) is retried when the connection breaks
// under it. That is safe because the row's id is the hash of the long URL: if
// the first insert committed and only its acknowledgement was lost, the
// second run finds the row and succeeds without writing.
func (c *Client) PutURL(ctx context.Context, urlKey, longURL string, expiresAt *time.Time) error {
	_, err := c.PutURLThen(ctx, urlKey, longURL, expiresAt, nil)
	return err
}

// PutURLThen is PutURL with a step between the insert and its commit: then
// runs inside the transaction, only when this call wrote the row, and an
// error from it rolls the row back and is returned. It is how a created link
// is audited: insert, emit, commit, so a link whose record was not made
// durable was not created. inserted says whether this call wrote the row; a
// URL that is already there is the idempotent success, with nothing written
// and then not run. So is one that another call wrote between the look and the
// insert. With inserted false the row's key need not be urlKey: a caller reads
// it by the long URL.
//
// A run retried after its connection broke runs then again. When the first
// run's commit had reached the database, the retry finds the row, writes
// nothing and runs nothing; when it had not, the record of the first run
// stands for a link that does not exist, and the retry's for the one that
// does (or, when another call has written the URL meanwhile, there is no row
// of this call's): one visible over-count, which the security record shows.
func (c *Client) PutURLThen(ctx context.Context, urlKey, longURL string, expiresAt *time.Time,
	then func(context.Context) error,
) (bool, error) {
	// Calculate deterministic hash for ID (idempotency key)
	id := hashLongURL(longURL)
	createdAt := time.Now()

	inserted := false
	err := c.do(ctx, func(ctx context.Context) error {
		inserted = false
		var insertErr error
		err := c.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			// Check if URL already exists (idempotent)
			var existing models.URL
			err := tx.Where("id = ?", id).First(&existing).Error
			if err == nil {
				// URL already exists (idempotent success)
				c.logger.InfoContext(ctx, "URL already exists (idempotent)",
					slog.String("url_key", urlKey),
					slog.String("long_url", longURL),
					slog.String("id", id))
				return nil
			}
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				return fmt.Errorf("failed to check existing URL: %w", err)
			}

			// Create URL
			url := models.URL{
				ID:        id,
				URLKey:    urlKey,
				LongURL:   longURL,
				CreatedAt: createdAt,
				ExpiresAt: expiresAt,
			}
			if err := tx.Create(&url).Error; err != nil {
				insertErr = err
				return fmt.Errorf("failed to create URL: %w", err)
			}
			if then != nil {
				if err := then(ctx); err != nil {
					return err
				}
			}
			inserted = true

			c.logger.InfoContext(ctx, "URL stored successfully",
				slog.String("url_key", urlKey),
				slog.String("long_url", longURL),
				slog.String("id", id))

			return nil
		})
		if !uniqueViolation(insertErr) {
			return err
		}
		// Another call may have written this URL since the look. Asked after
		// the transaction has ended: an aborted one reads nothing. No row for
		// this URL means the key belongs to another one, and the violation
		// stands.
		var winner models.URL
		switch lookErr := c.db.WithContext(ctx).Where("id = ?", id).First(&winner).Error; {
		case lookErr == nil:
			return nil
		case errors.Is(lookErr, gorm.ErrRecordNotFound):
			return err
		default:
			return fmt.Errorf("failed to check existing URL: %w", lookErr)
		}
	})
	if err != nil {
		return false, err
	}
	return inserted, nil
}

// uniqueViolation reports whether err is PostgreSQL's unique_violation.
func uniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// CountStoredLinks counts the links stored at now: live (not deleted) and
// unexpired (no expires_at, or one after now), the links a redirect still
// answers. It is the amount of url-shortener.links.stored, the hourly sample.
func (c *Client) CountStoredLinks(ctx context.Context, now time.Time) (int64, error) {
	var n int64
	err := c.read(ctx, func(ctx context.Context) error {
		n = 0
		return c.db.WithContext(ctx).Model(&models.URL{}).
			Where("deleted_at IS NULL AND (expires_at IS NULL OR expires_at > ?)", now).
			Count(&n).Error
	})
	if err != nil {
		return 0, fmt.Errorf("failed to count the stored links: %w", err)
	}
	return n, nil
}

// GetURL retrieves URL info by url_key
func (c *Client) GetURL(ctx context.Context, urlKey string) (*URLInfo, error) {
	var url models.URL
	err := c.read(ctx, func(ctx context.Context) error {
		return c.db.WithContext(ctx).Where("url_key = ?", urlKey).First(&url).Error
	})
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get URL: %w", err)
	}

	return &URLInfo{
		Code:      url.URLKey,
		URLKey:    url.URLKey,
		LongURL:   url.LongURL,
		CreatedAt: url.CreatedAt,
		UpdatedAt: url.UpdatedAt,
		DeletedAt: url.DeletedAt,
		ExpiresAt: url.ExpiresAt,
	}, nil
}

// ListURLs returns a page of URLs, newest first, and the key to resume from.
//
// Paged by KEYSET rather than by offset. An offset re-reads and discards
// everything before it, so the last page of a large table is the most
// expensive one and the cost grows with the data — and rows inserted while
// somebody pages shift every later offset, which silently skips records.
// Ordering by a unique column and resuming after the last one seen has
// neither problem.
//
// The order is (created_at desc, url_key asc): the newest first, so a link
// just made is on the first page, and the unique key settles rows that share
// a timestamp, which would otherwise repeat or vanish at a page boundary.
// The cursor is still a key; the query looks up its creation time.
//
// With liveOnly an entry whose expires_at has passed is left out.
func (c *Client) ListURLs(ctx context.Context, limit int, after string, includeDeleted, liveOnly bool) ([]URLInfo, error) {
	var urls []models.URL
	// The query is built inside the unit: a gorm chain that has been run
	// carries its clauses, so a second run of the same value is not the
	// same query.
	if err := c.read(ctx, func(ctx context.Context) error {
		query := c.db.WithContext(ctx).Model(&models.URL{}).
			Order("created_at desc").Order("url_key asc").Limit(limit)
		if after != "" {
			query = query.Where(
				"created_at < (SELECT created_at FROM urls.urls WHERE url_key = @key) OR "+
					"(created_at = (SELECT created_at FROM urls.urls WHERE url_key = @key) AND url_key > @key)",
				sql.Named("key", after))
		}
		if !includeDeleted {
			query = query.Where("deleted_at IS NULL")
		}
		if liveOnly {
			query = query.Where("expires_at IS NULL OR expires_at > ?", time.Now())
		}
		urls = nil
		return query.Find(&urls).Error
	}); err != nil {
		return nil, fmt.Errorf("failed to list URLs: %w", err)
	}

	infos := make([]URLInfo, 0, len(urls))
	for _, url := range urls {
		infos = append(infos, URLInfo{
			Code:      url.URLKey,
			URLKey:    url.URLKey,
			LongURL:   url.LongURL,
			CreatedAt: url.CreatedAt,
			UpdatedAt: url.UpdatedAt,
			DeletedAt: url.DeletedAt,
			ExpiresAt: url.ExpiresAt,
		})
	}

	return infos, nil
}

// GetURLByLongURL retrieves the entry for a long URL, or nil if there is none.
//
// The row's identity IS the hash of its long URL, so this is a primary-key
// lookup, not a scan -- and it is the question Create has to ask before it
// decides anything, because PutURL treats a URL that already exists as a
// success and stores nothing. A caller that skips this and reads back the
// key it just generated is reading a key that was never written.
//
// A retired entry is returned like any other: it still occupies the row, so
// the URL cannot be shortened again, and the caller has to be told that
// rather than shown a success.
func (c *Client) GetURLByLongURL(ctx context.Context, longURL string) (*URLInfo, error) {
	var url models.URL
	err := c.read(ctx, func(ctx context.Context) error {
		return c.db.WithContext(ctx).Where("id = ?", hashLongURL(longURL)).First(&url).Error
	})
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get URL by long URL: %w", err)
	}

	return &URLInfo{
		Code:      url.URLKey,
		URLKey:    url.URLKey,
		LongURL:   url.LongURL,
		CreatedAt: url.CreatedAt,
		UpdatedAt: url.UpdatedAt,
		DeletedAt: url.DeletedAt,
		ExpiresAt: url.ExpiresAt,
	}, nil
}

// GetURLString retrieves long URL string by url_key (for redirect).
//
// A deleted entry and an expired one (expires_at at or before now) give no
// long URL: both are an error, so a redirect answers them as it answers a
// key it does not know (404). The owner's reads of the entry (GetURL,
// ListURLs) still return it with its expires_at.
func (c *Client) GetURLString(ctx context.Context, urlKey string) (string, error) {
	info, err := c.GetURL(ctx, urlKey)
	if err != nil {
		return "", err
	}
	if info == nil {
		return "", nil
	}
	if info.DeletedAt != nil {
		return "", fmt.Errorf("URL was deleted: %s", urlKey)
	}
	if expired(info.ExpiresAt, time.Now()) {
		return "", fmt.Errorf("URL has expired: %s", urlKey)
	}
	return info.LongURL, nil
}

// expired reports whether an entry with this expires_at no longer redirects
// at now. No expires_at never expires; the expiry instant itself is expired.
func expired(expiresAt *time.Time, now time.Time) bool {
	return expiresAt != nil && !expiresAt.After(now)
}

// FindURLByLongURL finds URL by long_url (for idempotency check)
func (c *Client) FindURLByLongURL(ctx context.Context, longURL string) (*URLInfo, error) {
	id := hashLongURL(longURL)

	var url models.URL
	err := c.read(ctx, func(ctx context.Context) error {
		return c.db.WithContext(ctx).Where("id = ?", id).First(&url).Error
	})
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to find URL: %w", err)
	}

	return &URLInfo{
		Code:      url.URLKey,
		URLKey:    url.URLKey,
		LongURL:   url.LongURL,
		CreatedAt: url.CreatedAt,
		UpdatedAt: url.UpdatedAt,
		DeletedAt: url.DeletedAt,
		ExpiresAt: url.ExpiresAt,
	}, nil
}

// GetClickCount retrieves click count for a URL
func (c *Client) GetClickCount(ctx context.Context, urlKey string) (int64, error) {
	// Get URL to find ID
	urlInfo, err := c.GetURL(ctx, urlKey)
	if err != nil {
		return 0, fmt.Errorf("failed to get URL for click count: %w", err)
	}
	if urlInfo == nil {
		return 0, nil
	}

	id := hashLongURL(urlInfo.LongURL)

	var stat models.Stat
	err = c.read(ctx, func(ctx context.Context) error {
		return c.db.WithContext(ctx).Where("id = ?", id).First(&stat).Error
	})
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("failed to get click count: %w", err)
	}

	return stat.ClickCount, nil
}

// IncrementClickCount increments click count (atomic)
//
// Deliberately NOT retried: it adds one to a counter, so a run that committed
// before its connection broke would count the click twice. A click lost to a
// switchover is the lesser error for a statistic; the redirect does not wait
// on it.
// Uses upsert to handle the case where Stat record doesn't exist yet
func (c *Client) IncrementClickCount(ctx context.Context, longURL string) error {
	id := hashLongURL(longURL)
	now := time.Now()

	// Get table name from model (schema-qualified for PostgreSQL)
	tableName := models.Stat{}.TableName()

	// Use upsert: INSERT ... ON CONFLICT DO UPDATE
	// This handles the case where Stat record doesn't exist yet
	query := fmt.Sprintf(`
		INSERT INTO %s (id, click_count, last_click_at)
		VALUES (?, 1, ?)
		ON CONFLICT (id) DO UPDATE SET
			click_count = %s.click_count + 1,
			last_click_at = EXCLUDED.last_click_at
	`, tableName, tableName)

	result := c.db.WithContext(ctx).Exec(query, id, now)

	if result.Error != nil {
		return fmt.Errorf("failed to increment click count: %w", result.Error)
	}

	c.logger.DebugContext(ctx, "incremented click count", slog.String("id", id))
	return nil
}

// DeleteURL soft deletes a URL
//
// Retried, with the one difference that makes it safe: a second run after the
// first committed finds nothing left to delete, which on the first run is an
// error ("not found or already deleted") and on a retry is the success the
// first run already achieved. So a retry that matches no row accepts a row
// that is now deleted.
func (c *Client) DeleteURL(ctx context.Context, urlKey string) error {
	now := time.Now()
	attempt := 0
	err := c.do(ctx, func(ctx context.Context) error {
		attempt++
		result := c.db.WithContext(ctx).
			Model(&models.URL{}).
			Where("url_key = ? AND deleted_at IS NULL", urlKey).
			Update("deleted_at", now)

		if result.Error != nil {
			return fmt.Errorf("failed to delete URL: %w", result.Error)
		}
		if result.RowsAffected == 0 {
			if attempt > 1 {
				return c.settled(ctx, urlKey, true, fmt.Errorf("URL not found or already deleted: %s", urlKey))
			}
			return fmt.Errorf("URL not found or already deleted: %s", urlKey)
		}
		return nil
	})
	if err != nil {
		return err
	}

	c.logger.InfoContext(ctx, "deleted URL", slog.String("url_key", urlKey))
	return nil
}

// settled is the retry's answer to "no row matched": nil when the row is in
// the state the write was aiming at (deleted when wantDeleted, live
// otherwise), because then an earlier run of the same write did the work;
// otherwise notFound. A failure of the lookup itself is returned as it is, so
// a connection error still gets its retry.
func (c *Client) settled(ctx context.Context, urlKey string, wantDeleted bool, notFound error) error {
	var url models.URL
	err := c.db.WithContext(ctx).Where("url_key = ?", urlKey).First(&url).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return notFound
	}
	if err != nil {
		return fmt.Errorf("failed to check URL: %w", err)
	}
	if (url.DeletedAt != nil) == wantDeleted {
		return nil
	}
	return notFound
}

// RestoreURL restores a deleted URL
//
// Retried on the same terms as DeleteURL: a retry that matches no row accepts
// a row that is now live.
func (c *Client) RestoreURL(ctx context.Context, urlKey string) error {
	now := time.Now()
	attempt := 0
	err := c.do(ctx, func(ctx context.Context) error {
		attempt++
		result := c.db.WithContext(ctx).
			Model(&models.URL{}).
			Where("url_key = ? AND deleted_at IS NOT NULL", urlKey).
			Updates(map[string]interface{}{
				"deleted_at": nil,
				"updated_at": now,
			})

		if result.Error != nil {
			return fmt.Errorf("failed to restore URL: %w", result.Error)
		}
		if result.RowsAffected == 0 {
			if attempt > 1 {
				return c.settled(ctx, urlKey, false, fmt.Errorf("URL not found or not deleted: %s", urlKey))
			}
			return fmt.Errorf("URL not found or not deleted: %s", urlKey)
		}
		return nil
	})
	if err != nil {
		return err
	}

	c.logger.InfoContext(ctx, "restored URL", slog.String("url_key", urlKey))
	return nil
}

// UpdateURL updates URL metadata (expires_at only, not long_url)
func (c *Client) UpdateURL(ctx context.Context, urlKey string, longURL *string, expiresAt *time.Time) (*URLInfo, error) {
	// Reject long_url changes (would change ID hash)
	if longURL != nil {
		return nil, fmt.Errorf("changing long_url is not allowed (ID is hash-based). Create new URL instead")
	}

	now := time.Now()
	updates := map[string]interface{}{
		"updated_at": now,
	}

	if expiresAt != nil {
		updates["expires_at"] = expiresAt
	} else {
		updates["expires_at"] = nil
	}

	// Retried: the same absolute values (the timestamp is taken once, above)
	// are written to the same row, so a second run after a committed first
	// changes nothing and still matches the row.
	err := c.do(ctx, func(ctx context.Context) error {
		result := c.db.WithContext(ctx).
			Model(&models.URL{}).
			Where("url_key = ? AND deleted_at IS NULL", urlKey).
			Updates(updates)

		if result.Error != nil {
			return fmt.Errorf("failed to update URL: %w", result.Error)
		}
		if result.RowsAffected == 0 {
			return fmt.Errorf("URL not found or already deleted: %s", urlKey)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	// Fetch updated URL
	return c.GetURL(ctx, urlKey)
}
