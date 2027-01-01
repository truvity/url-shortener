package admission_test

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/truvity/audit/emitter"
	"github.com/truvity/quota"
	"github.com/truvity/quota/quotablock"

	"github.com/truvity/url-shortener/internal/business/admission"
)

func newAdmission(t *testing.T, counter quota.Counter) *admission.Admission {
	t.Helper()
	a, err := admission.New(counter, quota.NewMemoryLimits(), admission.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	return a
}

func operationID(t *testing.T) string {
	t.Helper()
	id, err := admission.NewOperationID()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// The Plan the binary ships is the one decided: one meter, a month,
// per customer, 100, and the store being away refuses.
func TestTheEmbeddedPlanIsTheDecidedOne(t *testing.T) {
	plan, err := admission.Plan()
	if err != nil {
		t.Fatal(err)
	}
	line, ok := plan.Line(admission.MeterLinksCreated)
	if !ok || plan.Product != admission.Product || len(plan.Lines) != 1 {
		t.Fatalf("plan = %+v, want product %q with exactly the meter %q", plan, admission.Product, admission.MeterLinksCreated)
	}
	want := quota.Line{
		Meter: admission.MeterLinksCreated, Period: quota.PeriodMonth, Ceiling: 100,
		Scope: quota.ScopeCustomer, Fail: quota.FailClosed,
	}
	if line != want {
		t.Errorf("line = %+v, want %+v", line, want)
	}
}

// The product and meter names pass quota's form: New builds the block from the
// Plan, which is refused when it is read if a name breaks it.
func TestTheNamesHaveAuditsForm(t *testing.T) {
	if _, err := admission.Plan(); err != nil {
		t.Fatal(err)
	}
	if !emitter.ValidProductID(admission.Product) || !emitter.ValidMeter(admission.MeterLinksCreated) {
		t.Errorf("product %q or meter %q is not one audit takes", admission.Product, admission.MeterLinksCreated)
	}
}

// A customer's id that quota refuses as scope_id stops the block from being
// built, in either mode that opens it, and the error does not repeat it.
func TestACustomerOfTheWrongFormIsRefusedAtStart(t *testing.T) {
	for name, customer := range map[string]string{
		"an address":     "somebody@example.com",
		"a slash":        "somebody/else",
		"129 characters": strings.Repeat("s", 129),
		"a pseudonym":    "x:p1.202612." + strings.Repeat("A", 22),
	} {
		for _, mode := range []admission.Mode{admission.ModeOn, admission.ModeAdmin} {
			_, err := admission.New(quota.NewMemory(), quota.NewMemoryLimits(), admission.Options{Mode: mode, Customer: customer})
			if err == nil || !strings.Contains(err.Error(), "quota.customer") {
				t.Errorf("%s, mode %s: err = %v, want a refusal that names quota.customer", name, mode, err)
				continue
			}
			if strings.Contains(err.Error(), customer) {
				t.Errorf("%s: the error repeats the value", name)
			}
		}
	}
	for _, customer := range []string{"", admission.DefaultCustomer, "cust-1", "@team"} {
		if err := admission.CheckCustomer(customer); err != nil {
			t.Errorf("%q is refused: %v", customer, err)
		}
	}
}

// Under the ceiling a link is admitted; at it, the next is refused, and the
// refusal is a decision (402), not an error.
func TestAdmitsUnderTheCeilingAndRefusesAtIt(t *testing.T) {
	a := newAdmission(t, quota.NewMemory())
	ctx := context.Background()

	for i := 1; i <= 100; i++ {
		d, err := a.Admit(ctx, operationID(t))
		if err != nil {
			t.Fatalf("admit %d: %v", i, err)
		}
		if d.Outcome != admission.Admitted || d.HTTPStatus != 200 {
			t.Fatalf("admit %d: %+v, want admitted", i, d)
		}
		if d.Total != int64(i) || d.Ceiling != 100 {
			t.Fatalf("admit %d: total %d ceiling %d, want %d of 100", i, d.Total, d.Ceiling, i)
		}
	}

	d, err := a.Admit(ctx, operationID(t))
	if err != nil {
		t.Fatalf("admit 101: %v", err)
	}
	if d.Outcome != admission.Exhausted || d.HTTPStatus != 402 {
		t.Fatalf("admit 101: %+v, want exhausted (402)", d)
	}
	if d.ResetsAt == "" {
		t.Error("an exhausted decision names when the period ends")
	}
}

// A retry of the same operation counts once, and says it was a replay.
func TestARetryWithTheSameIDCountsOnce(t *testing.T) {
	a := newAdmission(t, quota.NewMemory())
	ctx := context.Background()
	id := operationID(t)

	first, err := a.Admit(ctx, id)
	if err != nil || first.Outcome != admission.Admitted || first.Replayed || first.Total != 1 {
		t.Fatalf("first = %+v, %v", first, err)
	}
	again, err := a.Admit(ctx, id)
	if err != nil || again.Outcome != admission.Admitted || !again.Replayed || again.Total != 1 {
		t.Fatalf("retry = %+v, %v; want a replay of total 1", again, err)
	}
	other, err := a.Admit(ctx, operationID(t))
	if err != nil || other.Total != 2 {
		t.Fatalf("next operation = %+v, %v; want total 2 (the retry counted nothing)", other, err)
	}
}

// A refusal counts nothing: after it, the counter is where it was.
func TestARefusalIsNotCounted(t *testing.T) {
	counter := quota.NewMemory()
	a := newAdmission(t, counter)
	ctx := context.Background()
	var last admission.Decision
	for range 100 {
		last, _ = a.Admit(ctx, operationID(t))
	}
	for range 5 {
		if d, _ := a.Admit(ctx, operationID(t)); d.Outcome != admission.Exhausted {
			t.Fatalf("got %+v, want exhausted", d)
		}
	}
	// The key is product/scope-id/meter/period (the block's contract).
	key := admission.Product + "/" + admission.DefaultCustomer + "/" + admission.MeterLinksCreated + "/" + last.Period
	total, found, err := counter.Get(ctx, key)
	if err != nil || !found || total != 100 {
		t.Fatalf("counter %q = %d (found %v, err %v), want 100: a refusal counts nothing", key, total, found, err)
	}
}

// brokenCounter is a store that does not answer.
type brokenCounter struct{ quota.Counter }

func (brokenCounter) Add(context.Context, string, int64, int64, time.Time, string) (quota.AddResult, error) {
	return quota.AddResult{}, errors.New("the store is away")
}

// The meter fails closed: an outage is unavailable (503), never exhausted.
func TestAnOutageIsUnavailableNotExhausted(t *testing.T) {
	a := newAdmission(t, brokenCounter{quota.NewMemory()})
	d, err := a.Admit(context.Background(), operationID(t))
	if err != nil {
		t.Fatal(err)
	}
	if d.Outcome != admission.Unavailable || d.HTTPStatus != 503 || d.Flagged {
		t.Fatalf("got %+v, want unavailable (503), not flagged", d)
	}
}

// A malformed id is an error, not a decision, and counts nothing.
func TestAMalformedIDIsAnErrorAndCountsNothing(t *testing.T) {
	a := newAdmission(t, quota.NewMemory())
	for _, id := range []string{"", "not-a-uuid", "00000000-0000-4000-8000-00000000000a"} {
		if d, err := a.Admit(context.Background(), id); err == nil {
			t.Errorf("id %q: got decision %+v, want an error", id, d)
		}
	}
}

var uuidv7 = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// The operation id is the canonical lower-case UUIDv7 that quota asks for.
func TestTheOperationIDIsALowerCaseUUIDv7(t *testing.T) {
	seen := map[string]bool{}
	for range 50 {
		id := operationID(t)
		if !uuidv7.MatchString(id) {
			t.Fatalf("%q is not a lower-case UUIDv7", id)
		}
		seen[id] = true
	}
	if len(seen) != 50 {
		t.Errorf("50 ids gave %d distinct", len(seen))
	}
}

// Deny by default: only this product's own meter, for a customer scope, may be
// admitted, read, set or deleted, and only its usage (which names no meter)
// may be read; every other name and operation is refused.
func TestTheRulesAllowOnlyThisProductsAdmitAndAdminPath(t *testing.T) {
	ctx := context.Background()
	for _, op := range []quotablock.Op{quotablock.OpAdmit, quotablock.OpSetLimit, quotablock.OpGetLimit, quotablock.OpDeleteLimit} {
		ok := quotablock.Request{Op: op, Product: admission.Product, Scope: quota.ScopeCustomer, ScopeID: "internal", Meter: admission.MeterLinksCreated}
		if err := admission.Rules().Decide(ctx, ok); err != nil {
			t.Errorf("%s of the service's own meter was refused: %v", op, err)
		}
		for name, mutate := range map[string]func(*quotablock.Request){
			"another product":    func(r *quotablock.Request) { r.Product = "another-product" },
			"another meter":      func(r *quotablock.Request) { r.Meter = "url-shortener.redirects.served" },
			"no meter":           func(r *quotablock.Request) { r.Meter = "" },
			"organization scope": func(r *quotablock.Request) { r.Scope = quota.ScopeOrganization },
		} {
			r := ok
			mutate(&r)
			if err := admission.Rules().Decide(ctx, r); err == nil {
				t.Errorf("%s, %s: allowed, want refused", op, name)
			}
		}
	}

	usage := quotablock.Request{Op: quotablock.OpUsage, Product: admission.Product, Scope: quota.ScopeCustomer, ScopeID: "internal"}
	if err := admission.Rules().Decide(ctx, usage); err != nil {
		t.Errorf("usage of the service's own customer was refused: %v", err)
	}
	for name, mutate := range map[string]func(*quotablock.Request){
		"another product":    func(r *quotablock.Request) { r.Product = "another-product" },
		"a meter":            func(r *quotablock.Request) { r.Meter = admission.MeterLinksCreated },
		"organization scope": func(r *quotablock.Request) { r.Scope = quota.ScopeOrganization },
	} {
		r := usage
		mutate(&r)
		if err := admission.Rules().Decide(ctx, r); err == nil {
			t.Errorf("usage, %s: allowed, want refused", name)
		}
	}

	unknown := quotablock.Request{Op: quotablock.Op("something_new"), Product: admission.Product, Scope: quota.ScopeCustomer, ScopeID: "internal", Meter: admission.MeterLinksCreated}
	if err := admission.Rules().Decide(ctx, unknown); err == nil {
		t.Error("an unknown operation was allowed, want refused")
	}
}

// ValidOperationID is exactly what the block accepts as a form: a canonical
// lower-case UUIDv7.
func TestValidOperationID(t *testing.T) {
	made := operationID(t)
	for id, want := range map[string]bool{
		made:                                            true,
		"0190a0a0-0000-7000-8000-00000000000a":          true,
		"0190A0A0-0000-7000-8000-00000000000A":          false, // upper case
		"0190a0a0-0000-4000-8000-00000000000a":          false, // version 4
		"0190a0a0-0000-7000-c000-00000000000a":          false, // variant 110
		"{0190a0a0-0000-7000-8000-00000000000a}":        false,
		"urn:uuid:0190a0a0-0000-7000-8000-00000000000a": false,
		"0190a0a000007000800000000000000a":              false,
		"":                                              false,
	} {
		if got := admission.ValidOperationID(id); got != want {
			t.Errorf("ValidOperationID(%q) = %v, want %v", id, got, want)
		}
	}
}
