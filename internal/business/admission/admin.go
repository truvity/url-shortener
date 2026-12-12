package admission

import (
	"context"
	"errors"
	"fmt"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	quotav1alpha1 "github.com/truvity/quota/gen/quota/v1alpha1"
)

// ErrOff is what the admin path answers when quota.mode is off: nothing is
// opened, so there is no limit to read or change. Callers can test for it with
// errors.Is.
var ErrOff = errors.New("admission: quota is off (quota.mode is off), so there is no limit to read or change")

// Where a ceiling came from, as Usage reports it.
const (
	// SourceDefault is the Plan's own ceiling: the customer has no limit in force.
	SourceDefault = "default"
	// SourceCustomer is the customer's stored limit, in force.
	SourceCustomer = "customer"
)

// StoredLimit is the customer's stored limit for a meter, whether or not it
// is in force yet.
type StoredLimit struct {
	// Ceiling is the most units the counter admits in a period. 0 admits
	// nothing, which is how a customer is blocked.
	Ceiling int64
	// UpdatedAt is the time of the write, by the clock of the process that wrote it.
	UpdatedAt time.Time
	// ValidFrom is when the limit takes effect; the zero time means it was in
	// force at once. Before it the Plan's default applies.
	ValidFrom time.Time
}

// Standing is the state of one meter for the customer, in the current period.
//
// The numbers are approximate by the block's contract: a counter is for
// admission, not for billing, and may be dropped and rebuilt. Approximate is
// always true. In ModeAdmin nothing is counted, so Used is always 0 there: the
// standing shows the ceiling in force, not what was used.
type Standing struct {
	Meter  string
	Period string
	Used   int64
	// Ceiling is the stored limit if one is in force, else the Plan's default.
	Ceiling int64
	// Source is SourceCustomer or SourceDefault.
	Source string
	// ResetsAt is the instant the period ends and the counter starts again from 0.
	ResetsAt    time.Time
	Approximate bool
}

// Admin is the admin path of the block for the installation's customer: read,
// set and delete the limit of one meter, and read its standing. The customer
// is configuration (Options.Customer), never an argument, so a caller cannot
// reach another customer's limit.
//
// *Admission implements it; Off is what stands in when quota.mode is off.
// Who may call Admin is the caller's own access rule: the block's rules allow
// the host's process to do it and nothing else (see Rules).
type Admin interface {
	// GetLimit returns the stored limit, and false when none is stored.
	GetLimit(ctx context.Context, meter string) (StoredLimit, bool, error)
	// SetLimit stores the ceiling (0 to 2^53-1), replacing what was stored. A
	// zero validFrom means in force at once.
	SetLimit(ctx context.Context, meter string, ceiling int64, validFrom time.Time) error
	// DeleteLimit removes the stored limit, so the Plan's default applies
	// again. Deleting a limit that is not there is not an error.
	DeleteLimit(ctx context.Context, meter string) error
	// Usage returns the standing of the meter.
	Usage(ctx context.Context, meter string) (Standing, error)
}

var _ Admin = (*Admission)(nil)

// Off returns the Admin of an installation whose quota.mode is off: every
// method answers ErrOff, and nothing is opened.
func Off() Admin { return off{} }

type off struct{}

func (off) GetLimit(context.Context, string) (StoredLimit, bool, error) {
	return StoredLimit{}, false, ErrOff
}
func (off) SetLimit(context.Context, string, int64, time.Time) error { return ErrOff }
func (off) DeleteLimit(context.Context, string) error                { return ErrOff }
func (off) Usage(context.Context, string) (Standing, error)          { return Standing{}, ErrOff }

// GetLimit reads the customer's stored limit for the meter. The errors are the
// block's, wrapped: use connect.CodeOf for the code (invalid_argument,
// permission_denied by the rules, unavailable when the store is away).
func (a *Admission) GetLimit(ctx context.Context, meter string) (StoredLimit, bool, error) {
	res, err := a.client.GetLimit(ctx, connect.NewRequest(&quotav1alpha1.GetLimitRequest{
		Product: Product,
		Scope:   quotav1alpha1.Scope_SCOPE_CUSTOMER,
		ScopeId: a.customer,
		Meter:   meter,
	}))
	if err != nil {
		return StoredLimit{}, false, fmt.Errorf("get limit: %w", err)
	}
	m := res.Msg
	if !m.GetFound() {
		return StoredLimit{}, false, nil
	}
	l := StoredLimit{Ceiling: m.GetCeiling()}
	if t := m.GetUpdatedAt(); t != nil {
		l.UpdatedAt = t.AsTime().UTC()
	}
	if t := m.GetValidFrom(); t != nil {
		l.ValidFrom = t.AsTime().UTC()
	}
	return l, true, nil
}

// SetLimit stores the customer's ceiling for the meter, replacing the stored
// limit whole (the last write wins). A ceiling outside 0 to 2^53-1 is
// invalid_argument. Setting it works in ModeAdmin, which is what that mode is
// for: a limit can be set before counting starts.
func (a *Admission) SetLimit(ctx context.Context, meter string, ceiling int64, validFrom time.Time) error {
	req := &quotav1alpha1.SetLimitRequest{
		Product: Product,
		Scope:   quotav1alpha1.Scope_SCOPE_CUSTOMER,
		ScopeId: a.customer,
		Meter:   meter,
		Ceiling: ceiling,
	}
	if !validFrom.IsZero() {
		req.ValidFrom = timestamppb.New(validFrom)
	}
	if _, err := a.client.SetLimit(ctx, connect.NewRequest(req)); err != nil {
		return fmt.Errorf("set limit: %w", err)
	}
	return nil
}

// DeleteLimit removes the customer's stored limit for the meter: the Plan's
// default applies again.
func (a *Admission) DeleteLimit(ctx context.Context, meter string) error {
	if _, err := a.client.DeleteLimit(ctx, connect.NewRequest(&quotav1alpha1.DeleteLimitRequest{
		Product: Product,
		Scope:   quotav1alpha1.Scope_SCOPE_CUSTOMER,
		ScopeId: a.customer,
		Meter:   meter,
	})); err != nil {
		return fmt.Errorf("delete limit: %w", err)
	}
	return nil
}

// Usage returns the standing of the meter for the customer: the counter, the
// ceiling in force and where it came from, and when the period ends.
//
// The numbers are approximate (see Standing). In ModeAdmin nothing is counted,
// so Used is 0 whatever the customer did; the ceiling and its source are
// still real. A meter that is not the Plan's is an error.
func (a *Admission) Usage(ctx context.Context, meter string) (Standing, error) {
	res, err := a.client.Usage(ctx, connect.NewRequest(&quotav1alpha1.UsageRequest{
		Product: Product,
		Scope:   quotav1alpha1.Scope_SCOPE_CUSTOMER,
		ScopeId: a.customer,
	}))
	if err != nil {
		return Standing{}, fmt.Errorf("usage: %w", err)
	}
	for _, u := range res.Msg.GetMeters() {
		if u.GetMeter() != meter {
			continue
		}
		s := Standing{
			Meter:       u.GetMeter(),
			Period:      u.GetPeriod(),
			Used:        u.GetUsed(),
			Ceiling:     u.GetCeiling(),
			Approximate: u.GetApproximate(),
		}
		switch u.GetLimitSource() {
		case quotav1alpha1.LimitSource_LIMIT_SOURCE_CUSTOMER:
			s.Source = SourceCustomer
		case quotav1alpha1.LimitSource_LIMIT_SOURCE_DEFAULT:
			s.Source = SourceDefault
		default:
			return Standing{}, fmt.Errorf("usage: the block answered with limit source %v", u.GetLimitSource())
		}
		if t := u.GetResetsAt(); t != nil {
			s.ResetsAt = t.AsTime().UTC()
		}
		return s, nil
	}
	return Standing{}, fmt.Errorf("usage: no meter %q in the plan", meter)
}
