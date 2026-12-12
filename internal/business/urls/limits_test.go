package urls

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/truvity/quota"
	quotav1alpha1 "github.com/truvity/quota/gen/quota/v1alpha1"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/truvity/url-shortener/internal/business/admission"
	v1 "github.com/truvity/url-shortener/internal/gen/urlshortener/v1"
	"github.com/truvity/url-shortener/internal/gen/urlshortener/v1/urlshortenerv1connect"
)

const meter = admission.MeterLinksCreated

// fakeAdmin is an admission.Admin that answers what it is told and remembers
// what it was asked. It has no customer to remember: Admin takes none.
type fakeAdmin struct {
	stored    admission.StoredLimit
	found     bool
	standing  admission.Standing
	err       error // returned by every method
	setErr    error // returned by SetLimit only, when err is nil
	meters    []string
	sets      []int64
	validFrom []time.Time
	deletes   int
}

func (f *fakeAdmin) GetLimit(_ context.Context, m string) (admission.StoredLimit, bool, error) {
	f.meters = append(f.meters, m)
	return f.stored, f.found && f.err == nil, f.err
}

func (f *fakeAdmin) SetLimit(_ context.Context, m string, ceiling int64, validFrom time.Time) error {
	f.meters = append(f.meters, m)
	if f.err != nil {
		return f.err
	}
	if f.setErr != nil {
		return f.setErr
	}
	f.sets = append(f.sets, ceiling)
	f.validFrom = append(f.validFrom, validFrom)
	f.stored = admission.StoredLimit{Ceiling: ceiling, ValidFrom: validFrom, UpdatedAt: time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)}
	f.found = true
	return nil
}

func (f *fakeAdmin) DeleteLimit(_ context.Context, m string) error {
	f.meters = append(f.meters, m)
	if f.err != nil {
		return f.err
	}
	f.deletes++
	f.stored, f.found = admission.StoredLimit{}, false
	return nil
}

func (f *fakeAdmin) Usage(_ context.Context, m string) (admission.Standing, error) {
	f.meters = append(f.meters, m)
	return f.standing, f.err
}

// logged is a logger whose lines can be read back as JSON objects.
type logged struct {
	buf bytes.Buffer
}

func (l *logged) logger() *slog.Logger { return slog.New(slog.NewJSONHandler(&l.buf, nil)) }

func (l *logged) lines(t *testing.T) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(l.buf.String()), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		out = append(out, m)
	}
	return out
}

func codeOf(err error) connect.Code {
	if err == nil {
		return 0
	}
	return connect.CodeOf(err)
}

// Each RPC, over a fake Admin: what it asks and what it answers.
func TestEachRPCAnswersWhatAdminSays(t *testing.T) {
	ctx := context.Background()
	updated := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	from := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	resets := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)

	t.Run("GetLimit with a stored limit", func(t *testing.T) {
		f := &fakeAdmin{found: true, stored: admission.StoredLimit{Ceiling: 7, UpdatedAt: updated, ValidFrom: from}}
		h := NewLimits(quiet(), f, admission.ModeOn)
		res, err := h.GetLimit(ctx, connect.NewRequest(&v1.GetLimitRequest{Meter: meter}))
		if err != nil {
			t.Fatal(err)
		}
		l := res.Msg.GetLimit()
		if l.GetCeiling() != 7 || !l.GetUpdatedAt().AsTime().Equal(updated) || !l.GetValidFrom().AsTime().Equal(from) {
			t.Errorf("limit = %v, want ceiling 7, updated %v, valid_from %v", l, updated, from)
		}
	})

	t.Run("GetLimit with none stored leaves the limit unset", func(t *testing.T) {
		h := NewLimits(quiet(), &fakeAdmin{}, admission.ModeOn)
		res, err := h.GetLimit(ctx, connect.NewRequest(&v1.GetLimitRequest{Meter: meter}))
		if err != nil {
			t.Fatal(err)
		}
		if res.Msg.GetLimit() != nil {
			t.Errorf("limit = %v, want unset", res.Msg.GetLimit())
		}
	})

	t.Run("SetLimit stores and answers the stored limit", func(t *testing.T) {
		f := &fakeAdmin{}
		h := NewLimits(quiet(), f, admission.ModeOn)
		res, err := h.SetLimit(ctx, connect.NewRequest(&v1.SetLimitRequest{
			Meter: meter, Ceiling: 250, ValidFrom: timestamppb.New(from),
		}))
		if err != nil {
			t.Fatal(err)
		}
		if len(f.sets) != 1 || f.sets[0] != 250 || !f.validFrom[0].Equal(from) {
			t.Errorf("admin was asked to set %v from %v, want 250 from %v", f.sets, f.validFrom, from)
		}
		if got := res.Msg.GetLimit(); got.GetCeiling() != 250 || !got.GetValidFrom().AsTime().Equal(from) || got.GetUpdatedAt() == nil {
			t.Errorf("answered %v, want the stored limit (250, valid_from %v, updated_at set)", got, from)
		}
	})

	t.Run("SetLimit without valid_from is in force at once; 0 and the maximum are allowed", func(t *testing.T) {
		for _, ceiling := range []int64{0, MaxCeiling} {
			f := &fakeAdmin{}
			h := NewLimits(quiet(), f, admission.ModeOn)
			res, err := h.SetLimit(ctx, connect.NewRequest(&v1.SetLimitRequest{Meter: meter, Ceiling: ceiling}))
			if err != nil {
				t.Fatalf("ceiling %d: %v", ceiling, err)
			}
			if !f.validFrom[0].IsZero() || res.Msg.GetLimit().GetValidFrom() != nil {
				t.Errorf("ceiling %d: valid_from = %v / %v, want none", ceiling, f.validFrom[0], res.Msg.GetLimit().GetValidFrom())
			}
		}
	})

	t.Run("DeleteLimit", func(t *testing.T) {
		f := &fakeAdmin{found: true, stored: admission.StoredLimit{Ceiling: 7}}
		h := NewLimits(quiet(), f, admission.ModeOn)
		if _, err := h.DeleteLimit(ctx, connect.NewRequest(&v1.DeleteLimitRequest{Meter: meter})); err != nil {
			t.Fatal(err)
		}
		if f.deletes != 1 || f.found {
			t.Errorf("deletes = %d, found = %v, want one delete and nothing stored", f.deletes, f.found)
		}
	})

	t.Run("GetUsage from a stored limit", func(t *testing.T) {
		f := &fakeAdmin{standing: admission.Standing{
			Meter: meter, Period: "2026-12", Used: 12, Ceiling: 250, Source: admission.SourceCustomer, ResetsAt: resets, Approximate: true,
		}}
		h := NewLimits(quiet(), f, admission.ModeOn)
		res, err := h.GetUsage(ctx, connect.NewRequest(&v1.GetUsageRequest{Meter: meter}))
		if err != nil {
			t.Fatal(err)
		}
		m := res.Msg
		if m.GetMeter() != meter || m.GetPeriod() != "2026-12" || m.GetUsed() != 12 || m.GetCeiling() != 250 ||
			m.GetSource() != v1.LimitSource_LIMIT_SOURCE_STORED || m.GetMode() != "on" || !m.GetApproximate() ||
			!m.GetResetsAt().AsTime().Equal(resets) {
			t.Errorf("usage = %v", m)
		}
	})

	t.Run("GetUsage from the plan's default, in admin mode", func(t *testing.T) {
		f := &fakeAdmin{standing: admission.Standing{Meter: meter, Period: "2026-12", Ceiling: 100, Source: admission.SourceDefault}}
		h := NewLimits(quiet(), f, admission.ModeAdmin)
		res, err := h.GetUsage(ctx, connect.NewRequest(&v1.GetUsageRequest{Meter: meter}))
		if err != nil {
			t.Fatal(err)
		}
		if m := res.Msg; m.GetSource() != v1.LimitSource_LIMIT_SOURCE_DEFAULT || m.GetMode() != "admin" || m.GetUsed() != 0 || !m.GetApproximate() {
			t.Errorf("usage = %v, want default source, mode admin, used 0, approximate", m)
		}
	})
}

// A request that is wrong is refused before Admin is asked anything.
func TestABadRequestIsInvalidArgumentAndAsksNothing(t *testing.T) {
	ctx := context.Background()
	cases := map[string]func(h *LimitsHandler) error{
		"get, empty meter": func(h *LimitsHandler) error {
			_, err := h.GetLimit(ctx, connect.NewRequest(&v1.GetLimitRequest{}))
			return err
		},
		"get, another meter": func(h *LimitsHandler) error {
			_, err := h.GetLimit(ctx, connect.NewRequest(&v1.GetLimitRequest{Meter: "other.meter"}))
			return err
		},
		"set, empty meter": func(h *LimitsHandler) error {
			_, err := h.SetLimit(ctx, connect.NewRequest(&v1.SetLimitRequest{Ceiling: 1}))
			return err
		},
		"set, another meter": func(h *LimitsHandler) error {
			_, err := h.SetLimit(ctx, connect.NewRequest(&v1.SetLimitRequest{Meter: "other.meter", Ceiling: 1}))
			return err
		},
		"set, negative ceiling": func(h *LimitsHandler) error {
			_, err := h.SetLimit(ctx, connect.NewRequest(&v1.SetLimitRequest{Meter: meter, Ceiling: -1}))
			return err
		},
		"set, ceiling above 2^53-1": func(h *LimitsHandler) error {
			_, err := h.SetLimit(ctx, connect.NewRequest(&v1.SetLimitRequest{Meter: meter, Ceiling: MaxCeiling + 1}))
			return err
		},
		"set, valid_from out of range": func(h *LimitsHandler) error {
			_, err := h.SetLimit(ctx, connect.NewRequest(&v1.SetLimitRequest{
				Meter: meter, Ceiling: 1, ValidFrom: &timestamppb.Timestamp{Seconds: 1 << 40},
			}))
			return err
		},
		"delete, another meter": func(h *LimitsHandler) error {
			_, err := h.DeleteLimit(ctx, connect.NewRequest(&v1.DeleteLimitRequest{Meter: "other.meter"}))
			return err
		},
		"usage, empty meter": func(h *LimitsHandler) error {
			_, err := h.GetUsage(ctx, connect.NewRequest(&v1.GetUsageRequest{}))
			return err
		},
	}
	for name, call := range cases {
		t.Run(name, func(t *testing.T) {
			f := &fakeAdmin{}
			if got := codeOf(call(NewLimits(quiet(), f, admission.ModeOn))); got != connect.CodeInvalidArgument {
				t.Errorf("code = %v, want invalid_argument", got)
			}
			if len(f.meters) != 0 {
				t.Errorf("admin was asked %v, want nothing", f.meters)
			}
		})
	}
}

// What a fault of the admin path is to the caller, for every RPC. The
// decision, in one place: the rules refusing and the block refusing the request
// are both invalid_argument; the store away is unavailable; quota off is
// failed_precondition; anything else is internal with the cause kept in the log.
func TestTheErrorMapping(t *testing.T) {
	ctx := context.Background()
	rpcs := map[string]func(h *LimitsHandler) error{
		"GetLimit": func(h *LimitsHandler) error {
			_, err := h.GetLimit(ctx, connect.NewRequest(&v1.GetLimitRequest{Meter: meter}))
			return err
		},
		"SetLimit": func(h *LimitsHandler) error {
			_, err := h.SetLimit(ctx, connect.NewRequest(&v1.SetLimitRequest{Meter: meter, Ceiling: 5}))
			return err
		},
		"DeleteLimit": func(h *LimitsHandler) error {
			_, err := h.DeleteLimit(ctx, connect.NewRequest(&v1.DeleteLimitRequest{Meter: meter}))
			return err
		},
		"GetUsage": func(h *LimitsHandler) error {
			_, err := h.GetUsage(ctx, connect.NewRequest(&v1.GetUsageRequest{Meter: meter}))
			return err
		},
	}
	faults := []struct {
		name string
		err  error
		want connect.Code
	}{
		{"off", admission.ErrOff, connect.CodeFailedPrecondition},
		{"off, wrapped", fmt.Errorf("get limit: %w", admission.ErrOff), connect.CodeFailedPrecondition},
		{"rules refused", fmt.Errorf("set limit: %w", connect.NewError(connect.CodePermissionDenied, errors.New("rule"))), connect.CodeInvalidArgument},
		{"block refused the request", fmt.Errorf("set limit: %w", connect.NewError(connect.CodeInvalidArgument, errors.New("ceiling"))), connect.CodeInvalidArgument},
		{"store away", fmt.Errorf("usage: %w", connect.NewError(connect.CodeUnavailable, errors.New("store"))), connect.CodeUnavailable},
		{"canceled", fmt.Errorf("usage: %w", connect.NewError(connect.CodeCanceled, errors.New("c"))), connect.CodeCanceled},
		{"deadline", fmt.Errorf("usage: %w", connect.NewError(connect.CodeDeadlineExceeded, errors.New("d"))), connect.CodeDeadlineExceeded},
		{"block fault", connect.NewError(connect.CodeInternal, errors.New("secret detail")), connect.CodeInternal},
		{"anything else", errors.New("secret detail: password hunter2"), connect.CodeInternal},
	}
	for rpc, call := range rpcs {
		for _, fault := range faults {
			t.Run(rpc+"/"+fault.name, func(t *testing.T) {
				var l logged
				// The mode is on here: the admin says it is off, as it would
				// if the two were ever out of step. ErrOff is told as off.
				err := call(NewLimits(l.logger(), &fakeAdmin{err: fault.err}, admission.ModeOn))
				if got := codeOf(err); got != fault.want {
					t.Fatalf("code = %v (%v), want %v", got, err, fault.want)
				}
				if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "hunter2") {
					t.Errorf("a detail of the cause reached the caller: %v", err)
				}
				if fault.want == connect.CodeInternal && !strings.Contains(l.buf.String(), "secret detail") {
					t.Errorf("the cause of an internal fault is not in the log: %s", l.buf.String())
				}
				if fault.want == connect.CodeFailedPrecondition && !strings.Contains(err.Error(), "quota is off") {
					t.Errorf("err = %v, want it to say quota is off", err)
				}
			})
		}
	}
}

// A failed write is not logged as a change, and a store that cannot be read
// before the write is not written to.
func TestAFailedSetIsNotLoggedAndAnUnreadableStoreIsNotWritten(t *testing.T) {
	ctx := context.Background()
	var l logged
	f := &fakeAdmin{setErr: connect.NewError(connect.CodeUnavailable, errors.New("store"))}
	h := NewLimits(l.logger(), f, admission.ModeOn)
	_, err := h.SetLimit(ctx, connect.NewRequest(&v1.SetLimitRequest{Meter: meter, Ceiling: 5}))
	if codeOf(err) != connect.CodeUnavailable {
		t.Fatalf("code = %v, want unavailable", codeOf(err))
	}
	if len(l.lines(t)) != 0 {
		t.Errorf("a change was logged for a write that failed: %s", l.buf.String())
	}

	f = &fakeAdmin{err: connect.NewError(connect.CodeUnavailable, errors.New("store"))}
	h = NewLimits(quiet(), f, admission.ModeOn)
	if _, err := h.SetLimit(ctx, connect.NewRequest(&v1.SetLimitRequest{Meter: meter, Ceiling: 5})); codeOf(err) != connect.CodeUnavailable {
		t.Fatalf("code = %v, want unavailable", codeOf(err))
	}
	if len(f.sets) != 0 {
		t.Errorf("a limit was written to a store that could not be read: %v", f.sets)
	}
}

// With quota off every call answers failed_precondition "quota is off", with
// the real Off admin and whatever the request holds (even a meter that is
// wrong): the answer is about the installation, not the request.
func TestModeOffIsFailedPreconditionForEveryRPC(t *testing.T) {
	ctx := context.Background()
	h := NewLimits(quiet(), admission.Off(), admission.ModeOff)
	for name, call := range map[string]func() error{
		"GetLimit": func() error {
			_, err := h.GetLimit(ctx, connect.NewRequest(&v1.GetLimitRequest{Meter: meter}))
			return err
		},
		"SetLimit": func() error {
			_, err := h.SetLimit(ctx, connect.NewRequest(&v1.SetLimitRequest{Meter: "wrong", Ceiling: -5}))
			return err
		},
		"DeleteLimit": func() error {
			_, err := h.DeleteLimit(ctx, connect.NewRequest(&v1.DeleteLimitRequest{Meter: meter}))
			return err
		},
		"GetUsage": func() error {
			_, err := h.GetUsage(ctx, connect.NewRequest(&v1.GetUsageRequest{}))
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			err := call()
			if codeOf(err) != connect.CodeFailedPrecondition || !strings.Contains(err.Error(), "quota is off") {
				t.Errorf("err = %v, want failed_precondition \"quota is off\"", err)
			}
		})
	}
}

// One INFO line for each Set and each Delete: the meter, the old and new
// ceiling and valid_from. Reads log nothing.
func TestSetAndDeleteAreLoggedOnceAtInfo(t *testing.T) {
	ctx := context.Background()
	from := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	var l logged
	f := &fakeAdmin{found: true, stored: admission.StoredLimit{Ceiling: 7}}
	h := NewLimits(l.logger(), f, admission.ModeOn)

	if _, err := h.GetLimit(ctx, connect.NewRequest(&v1.GetLimitRequest{Meter: meter})); err != nil {
		t.Fatal(err)
	}
	if _, err := h.GetUsage(ctx, connect.NewRequest(&v1.GetUsageRequest{Meter: meter})); err != nil {
		t.Fatal(err)
	}
	if n := len(l.lines(t)); n != 0 {
		t.Fatalf("%d lines logged by reads, want none", n)
	}

	if _, err := h.SetLimit(ctx, connect.NewRequest(&v1.SetLimitRequest{Meter: meter, Ceiling: 250, ValidFrom: timestamppb.New(from)})); err != nil {
		t.Fatal(err)
	}
	lines := l.lines(t)
	if len(lines) != 1 {
		t.Fatalf("%d lines after a set, want 1: %s", len(lines), l.buf.String())
	}
	set := lines[0]
	if set["level"] != "INFO" || set["msg"] != "limit set" || set["meter"] != meter ||
		set["old_ceiling"] != float64(7) || set["old_stored"] != true || set["new_ceiling"] != float64(250) ||
		set["valid_from"] != "2027-01-01T00:00:00Z" {
		t.Errorf("set line = %v", set)
	}

	if _, err := h.DeleteLimit(ctx, connect.NewRequest(&v1.DeleteLimitRequest{Meter: meter})); err != nil {
		t.Fatal(err)
	}
	lines = l.lines(t)
	if len(lines) != 2 {
		t.Fatalf("%d lines after a delete, want 2: %s", len(lines), l.buf.String())
	}
	del := lines[1]
	if del["level"] != "INFO" || del["msg"] != "limit deleted" || del["meter"] != meter ||
		del["old_ceiling"] != float64(250) || del["old_stored"] != true || del["new_ceiling"] != "default" {
		t.Errorf("delete line = %v", del)
	}
}

// ---- The customer is never the caller's ----

// forbidden are the names a request field must not have: a customer, a scope,
// or anything that could name whose limit it is.
var forbidden = []string{"customer", "scope", "organization", "organisation", "tenant", "product", "account", "owner"}

// namesWhose returns the fields of md, and of any message inside it, whose name
// says whose limit a request is about.
func namesWhose(path string, md protoreflect.MessageDescriptor, seen map[protoreflect.FullName]bool) []string {
	if seen[md.FullName()] {
		return nil
	}
	seen[md.FullName()] = true
	var found []string
	fields := md.Fields()
	for i := range fields.Len() {
		f := fields.Get(i)
		name := strings.ToLower(string(f.Name()))
		for _, bad := range forbidden {
			if strings.Contains(name, bad) {
				found = append(found, path+"."+string(f.Name()))
			}
		}
		if f.Message() != nil {
			found = append(found, namesWhose(path+"."+string(f.Name()), f.Message(), seen)...)
		}
	}
	return found
}

// No request of LimitsService has a customer, scope or scope_id field (or any
// field like one), so there is nothing for a caller to choose the customer by.
// Every method of the service is checked, so a method added later is too.
func TestNoRequestCanNameACustomer(t *testing.T) {
	service := v1.File_urlshortener_v1_limits_proto.Services().ByName("LimitsService")
	if service == nil {
		t.Fatal("LimitsService is not in limits.proto")
	}
	methods := service.Methods()
	if methods.Len() < 4 {
		t.Fatalf("%d methods, want at least GetLimit, SetLimit, DeleteLimit, GetUsage", methods.Len())
	}
	for i := range methods.Len() {
		m := methods.Get(i)
		for _, f := range namesWhose(string(m.Name()), m.Input(), map[protoreflect.FullName]bool{}) {
			t.Errorf("%s: a request must not name whose limit it is", f)
		}
	}
}

// The check above bites: the quota block's own SetLimitRequest, which does take
// a scope and a scope id, is caught by it.
func TestTheCustomerCheckFindsACustomerField(t *testing.T) {
	md := (&quotav1alpha1.SetLimitRequest{}).ProtoReflect().Descriptor()
	found := namesWhose("SetLimit", md, map[protoreflect.FullName]bool{})
	want := map[string]bool{"SetLimit.scope": true, "SetLimit.scope_id": true, "SetLimit.product": true}
	for _, f := range found {
		delete(want, f)
	}
	if len(want) != 0 {
		t.Errorf("the check missed %v (found %v)", want, found)
	}
}

// recordingLimits is a quota.Limits that remembers the scope id of every call.
type recordingLimits struct {
	quota.Limits
	mu       sync.Mutex
	requests []quota.LimitRequest
}

func (r *recordingLimits) note(req quota.LimitRequest) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.requests = append(r.requests, req)
}

func (r *recordingLimits) GetLimit(ctx context.Context, req quota.LimitRequest) (quota.Limit, bool, error) {
	r.note(req)
	return r.Limits.GetLimit(ctx, req)
}

func (r *recordingLimits) PutLimit(ctx context.Context, req quota.LimitRequest, l quota.Limit) error {
	r.note(req)
	return r.Limits.PutLimit(ctx, req, l)
}

func (r *recordingLimits) DeleteLimit(ctx context.Context, req quota.LimitRequest) error {
	r.note(req)
	return r.Limits.DeleteLimit(ctx, req)
}

// realLimits is the handler over the REAL admission on quota's memory stores,
// for the installation's customer `acme`, served over HTTP and called with the
// generated client. A second customer, `other`, has a limit stored beside it.
type realLimits struct {
	client urlshortenerv1connect.LimitsServiceClient
	url    string
	limits *recordingLimits
	log    *logged
}

const (
	pinned      = "acme"
	otherCust   = "other"
	otherCeil   = int64(7)
	procPrefix  = "/urlshortener.v1.LimitsService/"
	jsonContent = "application/json"
)

func newRealLimits(t *testing.T, mode admission.Mode) *realLimits {
	t.Helper()
	limits := &recordingLimits{Limits: quota.NewMemoryLimits()}
	a, err := admission.New(quota.NewMemory(), limits, admission.Options{Mode: mode, Customer: pinned})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)

	// Another customer's limit, written straight to the store.
	if err := limits.Limits.PutLimit(context.Background(), quota.LimitRequest{
		Product: admission.Product, Scope: quota.ScopeCustomer, ScopeID: otherCust, Meter: meter,
	}, quota.Limit{Ceiling: otherCeil, UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}

	var l logged
	mux := http.NewServeMux()
	mux.Handle(urlshortenerv1connect.NewLimitsServiceHandler(NewLimits(l.logger(), a, mode)))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return &realLimits{
		client: urlshortenerv1connect.NewLimitsServiceClient(srv.Client(), srv.URL),
		url:    srv.URL, limits: limits, log: &l,
	}
}

func (r *realLimits) otherCeiling(t *testing.T) int64 {
	t.Helper()
	l, ok, err := r.limits.Limits.GetLimit(context.Background(), quota.LimitRequest{
		Product: admission.Product, Scope: quota.ScopeCustomer, ScopeID: otherCust, Meter: meter,
	})
	if err != nil || !ok {
		t.Fatalf("the other customer's limit: found %v, err %v", ok, err)
	}
	return l.Ceiling
}

// Every call the handler makes reaches the store for the configured customer,
// and a second customer's limit is never read, written or deleted, whatever the
// request carries: here, a request that even tries to name one in its JSON.
func TestEveryCallActsForTheConfiguredCustomerAndNoOther(t *testing.T) {
	ctx := context.Background()
	r := newRealLimits(t, admission.ModeOn)

	if _, err := r.client.SetLimit(ctx, connect.NewRequest(&v1.SetLimitRequest{Meter: meter, Ceiling: 3})); err != nil {
		t.Fatal(err)
	}
	got, err := r.client.GetLimit(ctx, connect.NewRequest(&v1.GetLimitRequest{Meter: meter}))
	if err != nil || got.Msg.GetLimit().GetCeiling() != 3 {
		t.Fatalf("get = %v, %v, want the configured customer's 3 (not the other's %d)", got, err, otherCeil)
	}
	if _, err := r.client.GetUsage(ctx, connect.NewRequest(&v1.GetUsageRequest{Meter: meter})); err != nil {
		t.Fatal(err)
	}

	// A hand-made request that names a customer in every way a field could: the
	// message has no such fields, so they are not read.
	// In this order, and not a map's: the check below needs SetLimit to run
	// before DeleteLimit, and a map ranges in a different order every run.
	for _, call := range []struct{ proc, body string }{
		{"SetLimit", `{"meter":"` + meter + `","ceiling":"99","customer":"other","customerId":"other","scope":"SCOPE_CUSTOMER","scopeId":"other","scope_id":"other","product":"other"}`},
		{"GetLimit", `{"meter":"` + meter + `","customer":"other","scopeId":"other"}`},
		{"GetUsage", `{"meter":"` + meter + `","customer":"other","scopeId":"other"}`},
		{"DeleteLimit", `{"meter":"` + meter + `","customer":"other","scopeId":"other"}`},
	} {
		proc, body := call.proc, call.body
		res, err := http.Post(r.url+procPrefix+proc, jsonContent, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("%s: %d %s", proc, res.StatusCode, b)
		}
	}
	// SetLimit(99) then DeleteLimit ran on the configured customer.
	if got, err := r.client.GetLimit(ctx, connect.NewRequest(&v1.GetLimitRequest{Meter: meter})); err != nil || got.Msg.GetLimit() != nil {
		t.Errorf("after the delete the configured customer has %v, %v, want none", got, err)
	}

	if len(r.limits.requests) == 0 {
		t.Fatal("the store saw no call")
	}
	for _, req := range r.limits.requests {
		if req.ScopeID != pinned || req.Product != admission.Product || req.Scope != quota.ScopeCustomer || req.Meter != meter {
			t.Errorf("a call reached the store as %+v, want customer %q of this product and meter", req, pinned)
		}
	}
	if got := r.otherCeiling(t); got != otherCeil {
		t.Errorf("the other customer's ceiling = %d, want it unchanged at %d", got, otherCeil)
	}
}

// Admin has no customer in any method, so the handler could not pass one if it
// tried: what it passes down is the meter (and for a set, the ceiling and
// valid_from), and the meter is always this service's own.
func TestTheHandlerPassesDownOnlyTheMeter(t *testing.T) {
	f := &fakeAdmin{}
	h := NewLimits(quiet(), f, admission.ModeOn)
	ctx := context.Background()
	_, _ = h.GetLimit(ctx, connect.NewRequest(&v1.GetLimitRequest{Meter: meter}))
	_, _ = h.SetLimit(ctx, connect.NewRequest(&v1.SetLimitRequest{Meter: meter, Ceiling: 1}))
	_, _ = h.DeleteLimit(ctx, connect.NewRequest(&v1.DeleteLimitRequest{Meter: meter}))
	_, _ = h.GetUsage(ctx, connect.NewRequest(&v1.GetUsageRequest{Meter: meter}))
	if len(f.meters) == 0 {
		t.Fatal("admin was asked nothing")
	}
	for _, m := range f.meters {
		if m != meter {
			t.Errorf("admin was asked about %q, want only %q", m, meter)
		}
	}
}

// Over the wire, against the real Admission: set, usage, the link creation it
// changes, and delete, with the plan's default of 100 behind it.
func TestRoundTripOverTheWire(t *testing.T) {
	ctx := context.Background()
	r := newRealLimits(t, admission.ModeOn)

	// Nothing stored: the plan's default.
	u, err := r.client.GetUsage(ctx, connect.NewRequest(&v1.GetUsageRequest{Meter: meter}))
	if err != nil {
		t.Fatal(err)
	}
	if m := u.Msg; m.GetCeiling() != 100 || m.GetSource() != v1.LimitSource_LIMIT_SOURCE_DEFAULT || m.GetUsed() != 0 ||
		m.GetMode() != "on" || !m.GetApproximate() || m.GetPeriod() == "" || m.GetResetsAt() == nil {
		t.Errorf("usage = %v, want default ceiling 100, used 0, mode on, approximate, a period and a reset", m)
	}
	if got, err := r.client.GetLimit(ctx, connect.NewRequest(&v1.GetLimitRequest{Meter: meter})); err != nil || got.Msg.GetLimit() != nil {
		t.Errorf("get = %v, %v, want none stored", got, err)
	}

	set, err := r.client.SetLimit(ctx, connect.NewRequest(&v1.SetLimitRequest{Meter: meter, Ceiling: 3}))
	if err != nil {
		t.Fatal(err)
	}
	if l := set.Msg.GetLimit(); l.GetCeiling() != 3 || l.GetUpdatedAt() == nil {
		t.Errorf("set answered %v", l)
	}
	u, err = r.client.GetUsage(ctx, connect.NewRequest(&v1.GetUsageRequest{Meter: meter}))
	if err != nil {
		t.Fatal(err)
	}
	if m := u.Msg; m.GetCeiling() != 3 || m.GetSource() != v1.LimitSource_LIMIT_SOURCE_STORED {
		t.Errorf("usage after set = %v, want ceiling 3 from the stored limit", m)
	}

	// A limit in the future is stored and not in force: the default stays.
	later := time.Now().Add(24 * time.Hour)
	if _, err := r.client.SetLimit(ctx, connect.NewRequest(&v1.SetLimitRequest{Meter: meter, Ceiling: 3, ValidFrom: timestamppb.New(later)})); err != nil {
		t.Fatal(err)
	}
	u, _ = r.client.GetUsage(ctx, connect.NewRequest(&v1.GetUsageRequest{Meter: meter}))
	if m := u.Msg; m.GetCeiling() != 100 || m.GetSource() != v1.LimitSource_LIMIT_SOURCE_DEFAULT {
		t.Errorf("usage with a limit that is not in force yet = %v, want the default", m)
	}

	if _, err := r.client.DeleteLimit(ctx, connect.NewRequest(&v1.DeleteLimitRequest{Meter: meter})); err != nil {
		t.Fatal(err)
	}
	// Deleting what is not there is not an error.
	if _, err := r.client.DeleteLimit(ctx, connect.NewRequest(&v1.DeleteLimitRequest{Meter: meter})); err != nil {
		t.Errorf("second delete: %v", err)
	}
	if got, _ := r.client.GetLimit(ctx, connect.NewRequest(&v1.GetLimitRequest{Meter: meter})); got.Msg.GetLimit() != nil {
		t.Errorf("a limit is stored after the delete: %v", got.Msg.GetLimit())
	}

	// Refusals arrive as Connect codes on the wire.
	_, err = r.client.SetLimit(ctx, connect.NewRequest(&v1.SetLimitRequest{Meter: meter, Ceiling: -1}))
	if codeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("a negative ceiling: %v, want invalid_argument", err)
	}
	_, err = r.client.GetUsage(ctx, connect.NewRequest(&v1.GetUsageRequest{Meter: "other.meter"}))
	if codeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("another meter: %v, want invalid_argument", err)
	}
}

// In admin mode nothing is counted: used is 0 and the mode says admin, while a
// limit can be set and is the ceiling in force.
func TestAdminModeShowsTheCeilingAndCountsNothing(t *testing.T) {
	ctx := context.Background()
	r := newRealLimits(t, admission.ModeAdmin)
	if _, err := r.client.SetLimit(ctx, connect.NewRequest(&v1.SetLimitRequest{Meter: meter, Ceiling: 40})); err != nil {
		t.Fatal(err)
	}
	u, err := r.client.GetUsage(ctx, connect.NewRequest(&v1.GetUsageRequest{Meter: meter}))
	if err != nil {
		t.Fatal(err)
	}
	if m := u.Msg; m.GetUsed() != 0 || m.GetCeiling() != 40 || m.GetMode() != "admin" || !m.GetApproximate() {
		t.Errorf("usage = %v, want used 0, ceiling 40, mode admin, approximate", m)
	}
}
