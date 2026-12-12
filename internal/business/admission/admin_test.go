package admission_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"connectrpc.com/connect"

	"github.com/truvity/quota"

	"github.com/truvity/url-shortener/internal/business/admission"
)

const meter = admission.MeterLinksCreated

// admitN admits n creates and fails the test on anything but "admitted".
func admitN(t *testing.T, a *admission.Admission, n int) {
	t.Helper()
	for i := 1; i <= n; i++ {
		d, err := a.Admit(context.Background(), operationID(t))
		if err != nil || d.Outcome != admission.Admitted {
			t.Fatalf("admit %d: %+v, %v; want admitted", i, d, err)
		}
	}
}

// A limit that is set is the one that counts: three are admitted and the
// fourth is refused.
func TestASetLimitIsTheCeilingOfTheNextAdmits(t *testing.T) {
	a := newAdmission(t, quota.NewMemory())
	ctx := context.Background()

	if err := a.SetLimit(ctx, meter, 3, time.Time{}); err != nil {
		t.Fatal(err)
	}
	admitN(t, a, 3)
	d, err := a.Admit(ctx, operationID(t))
	if err != nil || d.Outcome != admission.Exhausted || d.HTTPStatus != 402 || d.Ceiling != 3 {
		t.Fatalf("admit 4 = %+v, %v; want exhausted (402) at 3", d, err)
	}
}

// 0 is a limit: it blocks every create.
func TestALimitOfZeroBlocks(t *testing.T) {
	a := newAdmission(t, quota.NewMemory())
	ctx := context.Background()
	if err := a.SetLimit(ctx, meter, 0, time.Time{}); err != nil {
		t.Fatal(err)
	}
	d, err := a.Admit(ctx, operationID(t))
	if err != nil || d.Outcome != admission.Exhausted {
		t.Fatalf("admit = %+v, %v; want exhausted", d, err)
	}
	l, found, err := a.GetLimit(ctx, meter)
	if err != nil || !found || l.Ceiling != 0 {
		t.Fatalf("GetLimit = %+v, %v, %v; want a stored 0", l, found, err)
	}
}

// Deleting the limit puts the Plan's default (100) back.
func TestDeletingTheLimitRestoresThePlansDefault(t *testing.T) {
	a := newAdmission(t, quota.NewMemory())
	ctx := context.Background()
	if err := a.SetLimit(ctx, meter, 1, time.Time{}); err != nil {
		t.Fatal(err)
	}
	admitN(t, a, 1)
	if d, _ := a.Admit(ctx, operationID(t)); d.Outcome != admission.Exhausted {
		t.Fatalf("admit 2 = %+v, want exhausted at 1", d)
	}

	if err := a.DeleteLimit(ctx, meter); err != nil {
		t.Fatal(err)
	}
	if _, found, err := a.GetLimit(ctx, meter); err != nil || found {
		t.Fatalf("GetLimit after delete: found %v, %v; want none", found, err)
	}
	d, err := a.Admit(ctx, operationID(t))
	if err != nil || d.Outcome != admission.Admitted || d.Ceiling != 100 {
		t.Fatalf("admit after delete = %+v, %v; want admitted under the default 100", d, err)
	}
	// Deleting what is not there is the same answer.
	if err := a.DeleteLimit(ctx, meter); err != nil {
		t.Errorf("a second delete: %v", err)
	}
}

// GetLimit returns what was stored, and says so when nothing was.
func TestGetLimitReturnsTheStoredLimit(t *testing.T) {
	a := newAdmission(t, quota.NewMemory())
	ctx := context.Background()
	if _, found, err := a.GetLimit(ctx, meter); err != nil || found {
		t.Fatalf("before any set: found %v, %v; want none", found, err)
	}

	from := time.Now().Add(48 * time.Hour).Truncate(time.Second).UTC()
	if err := a.SetLimit(ctx, meter, 7, from); err != nil {
		t.Fatal(err)
	}
	l, found, err := a.GetLimit(ctx, meter)
	if err != nil || !found {
		t.Fatalf("GetLimit = %+v, %v, %v", l, found, err)
	}
	if l.Ceiling != 7 || !l.ValidFrom.Equal(from) || l.UpdatedAt.IsZero() {
		t.Errorf("limit = %+v, want ceiling 7, valid from %v and an update time", l, from)
	}

	// Last write wins, and a write without valid_from is in force at once.
	if err := a.SetLimit(ctx, meter, 9, time.Time{}); err != nil {
		t.Fatal(err)
	}
	l, _, _ = a.GetLimit(ctx, meter)
	if l.Ceiling != 9 || !l.ValidFrom.IsZero() {
		t.Errorf("limit = %+v, want ceiling 9 in force at once", l)
	}
}

// A limit whose valid_from is ahead is stored but not in force: the default
// applies until then.
func TestALimitNotYetValidKeepsTheDefault(t *testing.T) {
	a := newAdmission(t, quota.NewMemory())
	ctx := context.Background()
	if err := a.SetLimit(ctx, meter, 1, time.Now().Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	admitN(t, a, 2) // over 1, under the default 100
	s, err := a.Usage(ctx, meter)
	if err != nil || s.Ceiling != 100 || s.Source != admission.SourceDefault {
		t.Fatalf("usage = %+v, %v; want the default 100", s, err)
	}
	if _, found, err := a.GetLimit(ctx, meter); err != nil || !found {
		t.Fatalf("the stored limit is still readable: found %v, %v", found, err)
	}
}

// Usage shows the counter, the ceiling in force, where it came from and when
// the period ends.
func TestUsageShowsTheStanding(t *testing.T) {
	a := newAdmission(t, quota.NewMemory())
	ctx := context.Background()

	s, err := a.Usage(ctx, meter)
	if err != nil {
		t.Fatal(err)
	}
	if s.Meter != meter || s.Used != 0 || s.Ceiling != 100 || s.Source != admission.SourceDefault || !s.Approximate {
		t.Fatalf("fresh usage = %+v, want 0 of the default 100, approximate", s)
	}
	if s.Period == "" || !s.ResetsAt.After(time.Now()) {
		t.Errorf("usage = %+v, want a period and a reset in the future", s)
	}

	if err := a.SetLimit(ctx, meter, 5, time.Time{}); err != nil {
		t.Fatal(err)
	}
	admitN(t, a, 3)
	s, err = a.Usage(ctx, meter)
	if err != nil || s.Used != 3 || s.Ceiling != 5 || s.Source != admission.SourceCustomer {
		t.Fatalf("usage = %+v, %v; want 3 of 5 from the customer's limit", s, err)
	}
}

// A ceiling lowered below what was used refuses at once, and Usage shows used
// above the ceiling.
func TestLoweringTheLimitBelowUsageRefuses(t *testing.T) {
	a := newAdmission(t, quota.NewMemory())
	ctx := context.Background()
	admitN(t, a, 4)
	if err := a.SetLimit(ctx, meter, 2, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if d, _ := a.Admit(ctx, operationID(t)); d.Outcome != admission.Exhausted {
		t.Fatalf("admit = %+v, want exhausted: 4 used, ceiling 2", d)
	}
	s, err := a.Usage(ctx, meter)
	if err != nil || s.Used != 4 || s.Ceiling != 2 {
		t.Fatalf("usage = %+v, %v; want 4 used of 2", s, err)
	}
}

// The admin path only reaches the service's own customer: another customer's
// counter is untouched by a limit set here.
func TestTheLimitIsOfTheConfiguredCustomer(t *testing.T) {
	limits := quota.NewMemoryLimits()
	counter := quota.NewMemory()
	mine, err := admission.New(counter, limits, admission.Options{Customer: "lane-a"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mine.Close)
	other, err := admission.New(counter, limits, admission.Options{Customer: "lane-b"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(other.Close)

	ctx := context.Background()
	if err := mine.SetLimit(ctx, meter, 1, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if _, found, err := other.GetLimit(ctx, meter); err != nil || found {
		t.Fatalf("the other customer sees the limit: found %v, %v", found, err)
	}
	if s, err := other.Usage(ctx, meter); err != nil || s.Ceiling != 100 || s.Source != admission.SourceDefault {
		t.Fatalf("the other customer's usage = %+v, %v; want the default", s, err)
	}
}

// A ceiling outside 0 to 2^53-1 is the caller's fault, and the block says so.
func TestABadCeilingIsInvalidArgument(t *testing.T) {
	a := newAdmission(t, quota.NewMemory())
	for _, c := range []int64{-1, 1 << 53} {
		err := a.SetLimit(context.Background(), meter, c, time.Time{})
		if connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("ceiling %d: got %v, want invalid_argument", c, err)
		}
	}
	if _, found, err := a.GetLimit(context.Background(), meter); err != nil || found {
		t.Errorf("a refused ceiling was stored: found %v, %v", found, err)
	}
}

// The wrapper asks the block for this service's meter only, and the rules are
// what refuse another: a meter that is not the Plan's never reaches the store.
func TestAnotherMeterIsRefused(t *testing.T) {
	a := newAdmission(t, quota.NewMemory())
	ctx := context.Background()
	const other = "url-shortener.redirects.served"

	if err := a.SetLimit(ctx, other, 1, time.Time{}); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("SetLimit: got %v, want permission_denied", err)
	}
	if _, _, err := a.GetLimit(ctx, other); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("GetLimit: got %v, want permission_denied", err)
	}
	if err := a.DeleteLimit(ctx, other); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("DeleteLimit: got %v, want permission_denied", err)
	}
	if _, err := a.Usage(ctx, other); err == nil {
		t.Error("Usage of a meter that is not the Plan's succeeded")
	}
}

// brokenLimits is a limits store that does not answer.
type brokenLimits struct{ quota.Limits }

func (brokenLimits) GetLimit(context.Context, quota.LimitRequest) (quota.Limit, bool, error) {
	return quota.Limit{}, false, errors.New("the store is away")
}
func (brokenLimits) PutLimit(context.Context, quota.LimitRequest, quota.Limit) error {
	return errors.New("the store is away")
}
func (brokenLimits) DeleteLimit(context.Context, quota.LimitRequest) error {
	return errors.New("the store is away")
}

// A store that does not answer is unavailable: the admin path shows an error
// and never guesses.
func TestAStoreThatIsAwayIsUnavailable(t *testing.T) {
	a, err := admission.New(quota.NewMemory(), brokenLimits{quota.NewMemoryLimits()}, admission.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	ctx := context.Background()

	if err := a.SetLimit(ctx, meter, 1, time.Time{}); connect.CodeOf(err) != connect.CodeUnavailable {
		t.Errorf("SetLimit: got %v, want unavailable", err)
	}
	if _, _, err := a.GetLimit(ctx, meter); connect.CodeOf(err) != connect.CodeUnavailable {
		t.Errorf("GetLimit: got %v, want unavailable", err)
	}
	if err := a.DeleteLimit(ctx, meter); connect.CodeOf(err) != connect.CodeUnavailable {
		t.Errorf("DeleteLimit: got %v, want unavailable", err)
	}
	if _, err := a.Usage(ctx, meter); connect.CodeOf(err) != connect.CodeUnavailable {
		t.Errorf("Usage: got %v, want unavailable", err)
	}
}

// With quota off nothing is opened, and every admin call says so.
func TestTheAdminPathIsOffWhenQuotaIsOff(t *testing.T) {
	a := admission.Off()
	ctx := context.Background()

	if _, _, err := a.GetLimit(ctx, meter); !errors.Is(err, admission.ErrOff) {
		t.Errorf("GetLimit: got %v, want ErrOff", err)
	}
	if err := a.SetLimit(ctx, meter, 1, time.Time{}); !errors.Is(err, admission.ErrOff) {
		t.Errorf("SetLimit: got %v, want ErrOff", err)
	}
	if err := a.DeleteLimit(ctx, meter); !errors.Is(err, admission.ErrOff) {
		t.Errorf("DeleteLimit: got %v, want ErrOff", err)
	}
	if _, err := a.Usage(ctx, meter); !errors.Is(err, admission.ErrOff) {
		t.Errorf("Usage: got %v, want ErrOff", err)
	}
}
