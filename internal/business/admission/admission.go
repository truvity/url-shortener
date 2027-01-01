// Package admission asks truvity/quota whether a link may be created, before
// it is.
//
// quota is a block in atoom's sense: this binary links it and calls it through
// the in-process client (quotablock.Block.InProcess), so moving it behind a
// socket later is a change of one line here and nothing in the handler. Its
// counters are the items of the schema `quota` in an ADDITIONAL database of the
// service's own cluster, reached through atoom's PostgreSQL driver, also in
// process (see OpenPostgres). The customers' limits are product data and stay
// in the MAIN database (see Limits).
//
// What the service asks, and no more:
//
//   - one product, `url-shortener`, and one meter, `url-shortener.links.created`
//     (plan.json, embedded so that the binary answers with the Plan it shipped
//     with, and a deployment cannot mount another);
//   - one customer, the installation's single customer (`internal` by default),
//     whose id is configuration, not something a caller of the RPC may choose;
//   - Admit, and the admin path for that one customer and that one meter: read,
//     set and delete its limit, and read its usage (see Admin). Everything else
//     the block can do, for another product, meter, scope or customer, the
//     rules refuse.
//
// How much of this runs is the mode (see Mode): off opens nothing, admin opens
// the store and the block and counts nothing, on counts and refuses.
//
// Admission consumes on attempt: a refusal counts nothing, and a link that
// fails after it was admitted still counts. The operation id is made once for
// each Create and is what makes a replay of that one attempt count once.
package admission

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"go.opentelemetry.io/otel/metric"

	"github.com/truvity/audit/emitter"
	"github.com/truvity/quota"
	quotav1alpha1 "github.com/truvity/quota/gen/quota/v1alpha1"
	"github.com/truvity/quota/gen/quota/v1alpha1/quotav1alpha1connect"
	"github.com/truvity/quota/quotablock"
)

const (
	// Product is the one product this service names.
	Product = "url-shortener"
	// MeterLinksCreated counts the links this service creates.
	MeterLinksCreated = "url-shortener.links.created"
	// DefaultCustomer is the installation's single customer.
	DefaultCustomer = "internal"
)

// planJSON is the Plan of this product, as the binary ships it.
//
// The Plan is embedded in the binary and trusted by its delivery path: it is
// reviewed and released with the code (owner decision, 2026-12-10), so it is
// as trusted as the binary.
//
//go:embed plan.json
var planJSON []byte

// Plan returns the embedded Plan, parsed and validated.
func Plan() (*quota.Plan, error) { return quota.ParsePlan(planJSON) }

// Mode says how far admission goes.
type Mode string

const (
	// ModeOff is no admission at all: nothing is opened and Create runs as it
	// always did. It is the default.
	ModeOff Mode = "off"
	// ModeAdmin opens the counter store and the quota block, so that a limit
	// can be set (see Admin) before counting starts, and counts nothing: every
	// Admit is admitted without touching a counter, so Usage shows 0 used.
	ModeAdmin Mode = "admin"
	// ModeOn counts creates and refuses at the ceiling.
	ModeOn Mode = "on"
)

// CheckCustomer refuses a `quota.customer` that quota would refuse at every call
// (scope_id): a customer's id has the form of audit's customer_id. Empty is
// DefaultCustomer and is accepted. The error never holds the value, which may be
// somebody's e-mail address.
func CheckCustomer(customer string) error {
	if customer != "" && !emitter.ValidCustomerID(customer) {
		return errors.New("admission: quota.customer has the wrong form: it must be 1 to 128 characters of " +
			"A-Z a-z 0-9 . _ : + = @ ~ * -, with no '/', and neither an e-mail address nor a pseudonym")
	}
	return nil
}

// ParseMode reads the `quota.mode` setting. Empty is ModeOff; anything but the
// three names is an error, so that a typo cannot turn admission off, or on,
// by accident.
func ParseMode(s string) (Mode, error) {
	switch m := Mode(s); m {
	case "":
		return ModeOff, nil
	case ModeOff, ModeAdmin, ModeOn:
		return m, nil
	}
	return "", fmt.Errorf("quota.mode %q is not one of off, admin, on", s)
}

// Outcome is what the handler needs of a decision.
type Outcome int

// The outcomes of Admit.
const (
	// Admitted: create the link.
	Admitted Outcome = iota
	// Exhausted: the customer's ceiling is reached. Nothing was counted.
	Exhausted
	// Unavailable: the counter did not answer and the meter fails closed.
	Unavailable
)

// Decision is the answer of one Admit, as the handler uses it.
type Decision struct {
	Outcome Outcome
	// Flagged is true when the meter failed open and the store did not answer:
	// the link may be created, and it was not counted.
	Flagged bool
	// Replayed is true when an earlier attempt of the same operation was counted.
	Replayed bool
	// Period and Ceiling say which counter it was and its ceiling, when known.
	Period  string
	Ceiling int64
	Total   int64
	// ResetsAt is the instant the counter starts again, RFC 3339 in UTC.
	ResetsAt string
	// HTTPStatus is what the block says a product answers: 200, 402 or 503.
	HTTPStatus int
}

// Admitter is what the URL handler asks. nil in the handler means admission
// is off, which is how a release that does not turn it on behaves exactly as
// before. (In ModeAdmin the handler has an Admitter that admits everything.)
type Admitter interface {
	Admit(ctx context.Context, operationID string) (Decision, error)
}

// NewOperationID makes the id of one operation: a canonical lower-case UUIDv7,
// made once and kept for every retry of that operation. Its time picks the
// period, so a retry just after midnight UTC at a month's end counts once, in
// the month of the first attempt.
func NewOperationID() (string, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return "", fmt.Errorf("make an operation id: %w", err)
	}
	return id.String(), nil
}

// ValidOperationID reports whether id is what Admit takes: a canonical
// lower-case UUIDv7. It is the check the quota block makes of the id's form,
// made earlier so that a caller's malformed id is refused as the caller's
// fault, before anything is read or written. (The id's time is checked by the
// block, against its clock.)
func ValidOperationID(id string) bool {
	u, err := uuid.Parse(id)
	return err == nil && u.Version() == 7 && u.Variant() == uuid.RFC4122 && u.String() == id
}

// Rules are the host's rules for the block (deny by default): the only caller
// is this binary, and it may Admit one unit of its own meter, and read, set and
// delete the limit of that meter and read its usage (the admin path, see
// Admin), all for a customer scope. Usage names no meter, so it is allowed for
// this product and customer scope alone. Everything else is refused.
//
// The rules do not pin the customer: every call goes through Admission, which
// always sends the configured one, and no caller of this package chooses it.
func Rules() quotablock.Rules {
	return quotablock.RulesFunc(func(_ context.Context, r quotablock.Request) error {
		if r.Product != Product || r.Scope != quota.ScopeCustomer {
			return errRefused
		}
		switch r.Op {
		case quotablock.OpAdmit, quotablock.OpSetLimit, quotablock.OpGetLimit, quotablock.OpDeleteLimit:
			if r.Meter != MeterLinksCreated {
				return errRefused
			}
		case quotablock.OpUsage:
			if r.Meter != "" {
				return errRefused
			}
		default:
			return errRefused
		}
		return nil
	})
}

var errRefused = errors.New("admission: refused by the host's rules")

// Options are what New takes besides the counter and the limits.
type Options struct {
	// Mode is ModeOn (or empty, which is the same) to count, or ModeAdmin to
	// open the block and count nothing. New refuses ModeOff: off opens nothing.
	Mode Mode
	// Customer is the scope id of the counter. Empty is DefaultCustomer.
	Customer string
	// QuotaOptions are the options of quota.New (clock, id bounds, limit cache).
	QuotaOptions []quota.Option
	// Log is where the cause of a store that gave no answer is written.
	// Nil is slog.Default (OpenPostgres gives its own logger).
	Log *slog.Logger
	// MeterProvider records DecisionMetric. Nil is the global provider.
	MeterProvider metric.MeterProvider
}

// Admission asks the in-process quota block.
type Admission struct {
	client   quotav1alpha1connect.QuotaServiceClient
	stop     func()
	customer string
	counting bool
}

// New builds the block over counter, limits and the embedded Plan, with the
// host's rules. Both are required: quota refuses a block without a Limits. Call
// Close when the process ends.
func New(counter quota.Counter, limits quota.Limits, opts Options) (*Admission, error) {
	switch opts.Mode {
	case "", ModeOn, ModeAdmin:
	case ModeOff:
		return nil, errors.New("admission: mode off opens nothing, so there is nothing to build")
	default:
		return nil, fmt.Errorf("admission: unknown mode %q", opts.Mode)
	}
	if err := CheckCustomer(opts.Customer); err != nil {
		return nil, err
	}
	plan, err := Plan()
	if err != nil {
		return nil, fmt.Errorf("the embedded plan: %w", err)
	}
	observed, err := newObserver(opts.Log, opts.MeterProvider)
	if err != nil {
		return nil, err
	}
	block, err := quotablock.New(quotablock.Options{
		Counter:      counter,
		Limits:       limits,
		Plans:        []*quota.Plan{plan},
		Rules:        Rules(),
		QuotaOptions: append(slices.Clone(opts.QuotaOptions), quota.WithObserver(observed.observe)),
	})
	if err != nil {
		return nil, fmt.Errorf("the quota block: %w", err)
	}
	client, stop := block.InProcess()
	customer := opts.Customer
	if customer == "" {
		customer = DefaultCustomer
	}
	return &Admission{client: client, stop: stop, customer: customer, counting: opts.Mode != ModeAdmin}, nil
}

// Close stops the in-process transport.
func (a *Admission) Close() { a.stop() }

// Admit asks for one unit of the meter. In ModeAdmin it asks nothing: the
// answer is "admitted", no counter is read or written, and the decision names
// no period, ceiling or total. A decision that cannot be taken
// (a malformed id, a refusal by the rules, a fault of the block) is an error,
// never a Decision: only the block's own answers are one.
func (a *Admission) Admit(ctx context.Context, operationID string) (Decision, error) {
	if !a.counting {
		return Decision{Outcome: Admitted, HTTPStatus: 200}, nil
	}
	res, err := a.client.Admit(ctx, connect.NewRequest(&quotav1alpha1.AdmitRequest{
		Product: Product,
		Scope:   quotav1alpha1.Scope_SCOPE_CUSTOMER,
		ScopeId: a.customer,
		Meter:   MeterLinksCreated,
		Amount:  1,
		Id:      operationID,
	}))
	if err != nil {
		return Decision{}, fmt.Errorf("admit: %w", err)
	}
	m := res.Msg
	d := Decision{
		Flagged:    m.GetFlagged(),
		Replayed:   m.GetReplayed(),
		Period:     m.GetPeriod(),
		Ceiling:    m.GetCeiling(),
		Total:      m.GetTotal(),
		HTTPStatus: int(m.GetHttpStatus()),
	}
	if t := m.GetResetsAt(); t != nil {
		d.ResetsAt = t.AsTime().UTC().Format("2006-01-02T15:04:05Z")
	}
	switch m.GetOutcome() {
	case quotav1alpha1.Outcome_OUTCOME_ADMITTED:
		d.Outcome = Admitted
	case quotav1alpha1.Outcome_OUTCOME_EXHAUSTED:
		d.Outcome = Exhausted
	case quotav1alpha1.Outcome_OUTCOME_UNAVAILABLE:
		d.Outcome = Unavailable
	default:
		return Decision{}, fmt.Errorf("admit: the block answered with outcome %v", m.GetOutcome())
	}
	return d, nil
}
