package urls

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/truvity/quota"

	"github.com/truvity/url-shortener/internal/business/admission"
	v1 "github.com/truvity/url-shortener/internal/gen/urlshortener/v1"
)

// recordingAdmitter asks the real admission over quota's Memory counter and
// remembers every decision it was given.
type recordingAdmitter struct {
	inner     admission.Admitter
	decisions []admission.Decision
}

func (r *recordingAdmitter) Admit(ctx context.Context, id string) (admission.Decision, error) {
	d, err := r.inner.Admit(ctx, id)
	r.decisions = append(r.decisions, d)
	return d, err
}

func memoryAdmission(t *testing.T) *recordingAdmitter {
	t.Helper()
	a, err := admission.New(quota.NewMemory(), quota.NewMemoryLimits(), admission.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	return &recordingAdmitter{inner: a}
}

// uuidV7At is a canonical lower-case UUIDv7 whose time is at.
func uuidV7At(at time.Time, tail uint16) string {
	ms := uint64(at.UnixMilli())
	return fmt.Sprintf("%08x-%04x-7000-8000-%012x", ms>>16, ms&0xffff, tail)
}

func create(id string) *v1.CreateRequest {
	return &v1.CreateRequest{LongUrl: "https://example.com/a", OperationId: id}
}

// The same operation_id sent twice (a client's retry) is counted once; a
// different one is counted again.
func TestTheSameOperationIDTwiceCountsOnce(t *testing.T) {
	rec := memoryAdmission(t)
	h := New(quiet(), nil, "urls", nil, WithAdmission(rec))
	id := uuidV7At(time.Now(), 1)

	for range 2 {
		sent, fromClient, err := h.operationID(create(id))
		if err != nil || sent != id || !fromClient {
			t.Fatalf("operationID = %q, %v, %v; want the client's id", sent, fromClient, err)
		}
		if err := h.admitCreate(context.Background(), sent, fromClient); err != nil {
			t.Fatalf("admit: %v", err)
		}
	}
	if len(rec.decisions) != 2 {
		t.Fatalf("%d decisions, want 2", len(rec.decisions))
	}
	first, retry := rec.decisions[0], rec.decisions[1]
	if first.Replayed || first.Total != 1 {
		t.Errorf("first = %+v, want counted once (total 1)", first)
	}
	if !retry.Replayed || retry.Total != 1 {
		t.Errorf("retry = %+v, want a replay that counted nothing (total 1)", retry)
	}

	// A new operation counts: the retry took nothing.
	next := uuidV7At(time.Now(), 2)
	if err := h.admitCreate(context.Background(), next, true); err != nil {
		t.Fatalf("admit next: %v", err)
	}
	if got := rec.decisions[2]; got.Replayed || got.Total != 2 {
		t.Errorf("next = %+v, want total 2", got)
	}
}

// Without an operation_id, each Create makes its own, so a retry counts again.
// That is today's behaviour and the reason a client should send one.
func TestWithoutAnOperationIDEachCreateMakesItsOwn(t *testing.T) {
	rec := memoryAdmission(t)
	h := New(quiet(), nil, "urls", nil, WithAdmission(rec))

	var seen []string
	for range 2 {
		id, fromClient, err := h.operationID(create(""))
		if err != nil || fromClient || !admission.ValidOperationID(id) {
			t.Fatalf("operationID = %q, %v, %v; want a made, valid id", id, fromClient, err)
		}
		seen = append(seen, id)
		if err := h.admitCreate(context.Background(), id, fromClient); err != nil {
			t.Fatal(err)
		}
	}
	if seen[0] == seen[1] {
		t.Error("two Creates made the same id")
	}
	if got := rec.decisions[1].Total; got != 2 {
		t.Errorf("total = %d, want 2 (no id sent, so both count)", got)
	}
}

// With admission off and no id there is nothing to make.
func TestWithAdmissionOffNoIDIsMade(t *testing.T) {
	h := New(quiet(), nil, "urls", nil)
	id, fromClient, err := h.operationID(create(""))
	if err != nil || id != "" || fromClient {
		t.Fatalf("operationID = %q, %v, %v; want nothing", id, fromClient, err)
	}
}

// An operation_id that is not a canonical lower-case UUIDv7 is the caller's
// fault: invalid_argument, whether admission is on or off.
func TestAnInvalidOperationIDIsRefused(t *testing.T) {
	valid := uuidV7At(time.Now(), 3)
	for _, c := range []struct{ name, id string }{
		{"not a uuid", "retry-1"},
		{"upper case", strings.ToUpper(valid)},
		{"braced", "{" + valid + "}"},
		{"no hyphens", strings.ReplaceAll(valid, "-", "")},
		{"a UUIDv4", "3f2b8c1e-5d4a-4b7e-9c3d-1a2b3c4d5e6f"},
		{"a UUID of version 0", "0190a0a0-0000-0000-8000-00000000000a"},
		{"a trailing space", valid + " "},
	} {
		for _, on := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/admission-on=%v", c.name, on), func(t *testing.T) {
				var opts []Option
				if on {
					opts = append(opts, WithAdmission(memoryAdmission(t)))
				}
				h := New(quiet(), nil, "urls", nil, opts...)
				_, _, err := h.operationID(create(c.id))
				var ce *connect.Error
				if !errors.As(err, &ce) || ce.Code() != connect.CodeInvalidArgument {
					t.Fatalf("got %v, want invalid_argument", err)
				}
			})
		}
	}
}

// A well-formed id whose time the counter refuses (2 minutes ahead of the
// clock or an hour behind it at most) is also invalid_argument, and a client's
// own id never turns into "internal". An id made here that failed would.
func TestAnOperationIDOutsideTheTimeWindowIsRefused(t *testing.T) {
	for _, c := range []struct {
		name string
		at   time.Time
	}{
		{"3 minutes ahead", time.Now().Add(3 * time.Minute)},
		{"2 hours behind", time.Now().Add(-2 * time.Hour)},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := New(quiet(), nil, "urls", nil, WithAdmission(memoryAdmission(t)))
			id, fromClient, err := h.operationID(create(uuidV7At(c.at, 4)))
			if err != nil {
				t.Fatalf("a well-formed id was refused up front: %v", err)
			}
			err = h.admitCreate(context.Background(), id, fromClient)
			var ce *connect.Error
			if !errors.As(err, &ce) || ce.Code() != connect.CodeInvalidArgument {
				t.Fatalf("got %v, want invalid_argument", err)
			}
		})
	}
}

// Within the window a retry still replays: 59 minutes behind is fine.
func TestAnOperationIDAlmostAnHourOldStillReplays(t *testing.T) {
	rec := memoryAdmission(t)
	h := New(quiet(), nil, "urls", nil, WithAdmission(rec))
	id := uuidV7At(time.Now().Add(-59*time.Minute), 5)
	for range 2 {
		if err := h.admitCreate(context.Background(), id, true); err != nil {
			t.Fatal(err)
		}
	}
	if !rec.decisions[1].Replayed || rec.decisions[1].Total != 1 {
		t.Errorf("retry = %+v, want a replay of total 1", rec.decisions[1])
	}
}

// Through Create itself: an invalid id is refused before the store is touched
// (the handler here has no store, so reaching it would panic).
func TestCreateRefusesAnInvalidOperationIDBeforeTheStore(t *testing.T) {
	h := New(quiet(), nil, "urls", nil)
	_, err := h.Create(context.Background(), connect.NewRequest(create("not-a-uuid")))
	var ce *connect.Error
	if !errors.As(err, &ce) || ce.Code() != connect.CodeInvalidArgument {
		t.Fatalf("got %v, want invalid_argument", err)
	}
}
