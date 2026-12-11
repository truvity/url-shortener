package admission

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/truvity/quota"

	"github.com/truvity/url-shortener/internal/models"
)

// Limits is quota.Limits over the table of customer limits in the service's
// MAIN database (models.CustomerLimitTable): a customer's limit is product
// data, so it lives beside the product's other data and in its backups, and
// never in the counters' database. The migration makes the table and gives the
// runtime role its rights on it.
//
// Every call is a point read or write by the four parts of the request, and
// the pool is the service's own, so the certificate login, the verify-full rule
// and the connection ceiling are the ones of the rest of the service.
type Limits struct{ pool *pgxpool.Pool }

// NewLimits returns the Limits over pool, the main database's pool.
func NewLimits(pool *pgxpool.Pool) *Limits { return &Limits{pool: pool} }

var _ quota.Limits = (*Limits)(nil)

// GetLimit reads the limit of r, in force or not, and says whether there is one.
func (l *Limits) GetLimit(ctx context.Context, r quota.LimitRequest) (quota.Limit, bool, error) {
	var (
		lim  quota.Limit
		from *time.Time
	)
	err := l.pool.QueryRow(ctx,
		`SELECT ceiling, updated_at, valid_from FROM `+models.CustomerLimitTable+
			` WHERE product = $1 AND scope = $2 AND scope_id = $3 AND meter = $4`,
		r.Product, string(r.Scope), r.ScopeID, r.Meter).Scan(&lim.Ceiling, &lim.UpdatedAt, &from)
	if errors.Is(err, pgx.ErrNoRows) {
		return quota.Limit{}, false, nil
	}
	if err != nil {
		// The store did not answer: the meter's fail mode decides.
		return quota.Limit{}, false, fmt.Errorf("read the limit: %w", err)
	}
	lim.UpdatedAt = lim.UpdatedAt.UTC()
	if from != nil {
		lim.ValidFrom = from.UTC()
	}
	return lim, true, nil
}

// PutLimit stores lim as the limit of r, replacing what is there whole: the
// ceiling, UpdatedAt and ValidFrom. The zero ValidFrom is stored as NULL.
func (l *Limits) PutLimit(ctx context.Context, r quota.LimitRequest, lim quota.Limit) error {
	var from *time.Time
	if !lim.ValidFrom.IsZero() {
		v := lim.ValidFrom.UTC()
		from = &v
	}
	_, err := l.pool.Exec(ctx,
		`INSERT INTO `+models.CustomerLimitTable+` (product, scope, scope_id, meter, ceiling, updated_at, valid_from)
		 VALUES ($1, $2, $3, $4, $5, $6, $7)
		 ON CONFLICT (product, scope, scope_id, meter)
		 DO UPDATE SET ceiling = EXCLUDED.ceiling, updated_at = EXCLUDED.updated_at, valid_from = EXCLUDED.valid_from`,
		r.Product, string(r.Scope), r.ScopeID, r.Meter, lim.Ceiling, lim.UpdatedAt.UTC(), from)
	if err != nil {
		return fmt.Errorf("write the limit: %w", err)
	}
	return nil
}

// DeleteLimit removes the limit of r. A limit that is not there is not an error.
func (l *Limits) DeleteLimit(ctx context.Context, r quota.LimitRequest) error {
	_, err := l.pool.Exec(ctx,
		`DELETE FROM `+models.CustomerLimitTable+
			` WHERE product = $1 AND scope = $2 AND scope_id = $3 AND meter = $4`,
		r.Product, string(r.Scope), r.ScopeID, r.Meter)
	if err != nil {
		return fmt.Errorf("delete the limit: %w", err)
	}
	return nil
}
