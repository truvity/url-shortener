package urls

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"connectrpc.com/connect"

	"github.com/truvity/url-shortener/internal/business/admission"
)

// fakeAdmitter answers what it is told and remembers what it was asked.
type fakeAdmitter struct {
	decision admission.Decision
	err      error
	asked    []string
}

func (f *fakeAdmitter) Admit(_ context.Context, id string) (admission.Decision, error) {
	f.asked = append(f.asked, id)
	return f.decision, f.err
}

func quiet() *slog.Logger { return slog.New(slog.DiscardHandler) }

// With admission off (no admitter, which is every release that does not turn
// it on) a Create asks nothing and refuses nothing.
func TestWithAdmissionOffNothingIsAsked(t *testing.T) {
	h := New(quiet(), nil, "urls", nil)
	if h.admit != nil {
		t.Fatal("a handler built without WithAdmission has an admitter")
	}
	if err := h.admitCreate(context.Background(), "", false); err != nil {
		t.Fatalf("admission off refused: %v", err)
	}
	if h := New(quiet(), nil, "urls", nil, WithAdmission(nil)); h.admit != nil {
		t.Fatal("WithAdmission(nil) turned admission on")
	}
}

// What a caller is told for each decision of the block.
func TestWhatACreateIsToldForEachAdmissionDecision(t *testing.T) {
	for _, c := range []struct {
		name     string
		decision admission.Decision
		err      error
		wantCode connect.Code // 0 means admitted
		wantHTTP string       // the Quota-Http-Status header of the error
	}{
		{"admitted", admission.Decision{Outcome: admission.Admitted, HTTPStatus: 200}, nil, 0, ""},
		{"admitted but flagged (fail open, store away)", admission.Decision{Outcome: admission.Admitted, Flagged: true}, nil, 0, ""},
		{"a replay of an admitted attempt", admission.Decision{Outcome: admission.Admitted, Replayed: true}, nil, 0, ""},
		{"the ceiling is reached", admission.Decision{Outcome: admission.Exhausted, ResetsAt: "2027-01-01T00:00:00Z"}, nil, connect.CodeResourceExhausted, "402"},
		{"the store is away and the meter fails closed", admission.Decision{Outcome: admission.Unavailable}, nil, connect.CodeUnavailable, "503"},
		{"the block failed", admission.Decision{}, errors.New("rules refused"), connect.CodeInternal, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := &fakeAdmitter{decision: c.decision, err: c.err}
			h := New(quiet(), nil, "urls", nil, WithAdmission(f))
			err := h.admitCreate(context.Background(), "0190a0a0-0000-7000-8000-00000000000a", false)
			if len(f.asked) != 1 || f.asked[0] != "0190a0a0-0000-7000-8000-00000000000a" {
				t.Fatalf("asked %v, want the operation id once", f.asked)
			}
			if c.wantCode == 0 {
				if err != nil {
					t.Fatalf("refused: %v", err)
				}
				return
			}
			var ce *connect.Error
			if !errors.As(err, &ce) || ce.Code() != c.wantCode {
				t.Fatalf("got %v, want code %v", err, c.wantCode)
			}
			if got := ce.Meta().Get("Quota-Http-Status"); got != c.wantHTTP {
				t.Errorf("Quota-Http-Status = %q, want %q", got, c.wantHTTP)
			}
			if c.decision.Outcome == admission.Exhausted && ce.Meta().Get("Quota-Resets-At") == "" {
				t.Error("an exhausted answer names when the period resets")
			}
			if c.err != nil && ce.Error() != "internal: admission failed" {
				t.Errorf("a fault of the block leaked its detail: %q", ce.Error())
			}
		})
	}
}
